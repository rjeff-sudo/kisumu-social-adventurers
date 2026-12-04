package notify

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
)

func TestMain(m *testing.M) {
	os.Exit(testutil.RunTestMain(m, "notify"))
}

func getTestDB(t *testing.T) *db.DB {
	return testutil.ConnectTestDB(t)
}

func TestNotifyServiceInitialization(t *testing.T) {
	cfg := &config.Config{
		AppBaseURL:    "https://kisumusocialadventures.co.ke",
		EmailFrom:     "no-reply@kisumusocialadventures.co.ke",
		EmailProvider: "resend",
		EmailAPIKey:   "re_test_key_123",
	}
	svc := NewService(nil, cfg)
	if svc == nil {
		t.Fatal("expected non-nil Notify Service")
	}
	if svc.emailSender == nil {
		t.Fatal("expected ResendClient to be initialized as emailSender")
	}
}

func TestResendClientSuccess(t *testing.T) {
	var receivedAuth, receivedContent, receivedIdempotency string
	var reqBody resendRequest

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/emails" {
			http.NotFound(w, r)
			return
		}
		receivedAuth = r.Header.Get("Authorization")
		receivedContent = r.Header.Get("Content-Type")
		receivedIdempotency = r.Header.Get("Idempotency-Key")

		_ = json.NewDecoder(r.Body).Decode(&reqBody)

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id": "re_success_123"}`))
	}))
	defer server.Close()

	client := NewResendClient("re_secret_api_key_456", "no-reply@kisumusocialadventures.co.ke")
	client.SetBaseURL(server.URL)

	payload, _ := json.Marshal(map[string]any{
		"reference":   "KSA-TEST99",
		"event_title": "Lake Victoria Sunset Cruise",
		"seats":       2,
		"total_kes":   5000,
		"tickets_url": "https://kisumusocialadventures.co.ke/tickets/KSA-TEST99",
	})

	n := gen.Notification{
		ID:        42,
		Kind:      "booking_confirmed",
		Channel:   "email",
		ToAddress: "member@example.com",
		Payload:   payload,
	}

	err := client.SendEmail(context.Background(), n)
	if err != nil {
		t.Fatalf("expected nil error, got: %v", err)
	}

	if receivedAuth != "Bearer re_secret_api_key_456" {
		t.Errorf("expected Authorization header with Bearer token, got: %s", receivedAuth)
	}
	if receivedContent != "application/json" {
		t.Errorf("expected Content-Type application/json, got: %s", receivedContent)
	}
	if receivedIdempotency != "ksa-notification-42" {
		t.Errorf("expected Idempotency-Key ksa-notification-42, got: %s", receivedIdempotency)
	}
	if len(reqBody.To) != 1 || reqBody.To[0] != "member@example.com" {
		t.Errorf("expected recipient member@example.com, got: %v", reqBody.To)
	}
	if reqBody.From != "no-reply@kisumusocialadventures.co.ke" {
		t.Errorf("expected sender no-reply@kisumusocialadventures.co.ke, got: %s", reqBody.From)
	}
	if !strings.Contains(reqBody.Subject, "You're in! Your Event Pass for Lake Victoria Sunset Cruise - KSA-TEST99") {
		t.Errorf("expected new Event Pass subject, got: %s", reqBody.Subject)
	}
	if !strings.Contains(reqBody.Text, "KSA-TEST99") {
		t.Errorf("expected text body to contain reference, got: %s", reqBody.Text)
	}
}

func TestResendClient4xx(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"statusCode": 422, "message": "Domain not verified", "name": "validation_error"}`))
	}))
	defer server.Close()

	client := NewResendClient("re_secret_key_789", "no-reply@unverified.com")
	client.SetBaseURL(server.URL)

	n := gen.Notification{
		ID:        100,
		Kind:      "booking_confirmed",
		Channel:   "email",
		ToAddress: "user@example.com",
		Payload:   []byte(`{"reference":"REF1"}`),
	}

	err := client.SendEmail(context.Background(), n)
	if err == nil {
		t.Fatal("expected 4xx error, got nil")
	}

	errMsg := err.Error()
	if !strings.Contains(errMsg, "422") || !strings.Contains(errMsg, "Domain not verified") {
		t.Errorf("expected error message to contain 422 and Resend error detail, got: %s", errMsg)
	}
	// Guarantee API key is never exposed
	if strings.Contains(errMsg, "re_secret_key_789") {
		t.Errorf("security leak: API key exposed in error message: %s", errMsg)
	}
}

func TestResendClient5xx(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"statusCode": 500, "message": "Internal Server Error"}`))
	}))
	defer server.Close()

	client := NewResendClient("re_secret_key_555", "no-reply@kisumusocialadventures.co.ke")
	client.SetBaseURL(server.URL)

	n := gen.Notification{
		ID:        101,
		Kind:      "booking_confirmed",
		Channel:   "email",
		ToAddress: "user@example.com",
		Payload:   []byte(`{"reference":"REF1"}`),
	}

	err := client.SendEmail(context.Background(), n)
	if err == nil {
		t.Fatal("expected 5xx error, got nil")
	}
	if !strings.Contains(err.Error(), "500") {
		t.Errorf("expected error to mention 500 status code, got: %v", err)
	}
}

func TestResendClientTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := NewResendClient("re_timeout_key", "no-reply@kisumusocialadventures.co.ke")
	client.SetBaseURL(server.URL)
	// Configure aggressive 20ms timeout to trigger timeout error
	client.SetHTTPClient(&http.Client{
		Timeout: 20 * time.Millisecond,
	})

	n := gen.Notification{
		ID:        102,
		Kind:      "booking_confirmed",
		Channel:   "email",
		ToAddress: "user@example.com",
		Payload:   []byte(`{"reference":"REF1"}`),
	}

	err := client.SendEmail(context.Background(), n)
	if err == nil {
		t.Fatal("expected timeout error, got nil")
	}
	if !strings.Contains(err.Error(), "deadline exceeded") && !strings.Contains(err.Error(), "timeout") && !strings.Contains(err.Error(), "Client.Timeout") {
		t.Errorf("expected timeout/deadline exceeded error, got: %v", err)
	}
}

func TestResendIdempotencyNoDuplicateOnRetry(t *testing.T) {
	var requestCount int32
	var idempotencyKeys []string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count := atomic.AddInt32(&requestCount, 1)
		idempotencyKeys = append(idempotencyKeys, r.Header.Get("Idempotency-Key"))

		if count == 1 {
			// First attempt fails with 503
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"message": "temporary overload"}`))
			return
		}

		// Second retry attempt succeeds
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id": "re_retry_ok"}`))
	}))
	defer server.Close()

	client := NewResendClient("re_retry_key", "no-reply@kisumusocialadventures.co.ke")
	client.SetBaseURL(server.URL)

	n := gen.Notification{
		ID:        777,
		Kind:      "booking_confirmed",
		Channel:   "email",
		ToAddress: "member@example.com",
		Payload:   []byte(`{"reference":"KSA-RETRY77"}`),
	}

	// Attempt 1 fails
	err1 := client.SendEmail(context.Background(), n)
	if err1 == nil {
		t.Fatal("expected attempt 1 to fail")
	}

	// Attempt 2 retries
	err2 := client.SendEmail(context.Background(), n)
	if err2 != nil {
		t.Fatalf("expected retry attempt 2 to succeed, got: %v", err2)
	}

	if len(idempotencyKeys) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(idempotencyKeys))
	}

	expectedKey := "ksa-notification-777"
	if idempotencyKeys[0] != expectedKey {
		t.Errorf("expected attempt 1 key %s, got %s", expectedKey, idempotencyKeys[0])
	}
	if idempotencyKeys[1] != expectedKey {
		t.Errorf("expected attempt 2 key %s, got %s", expectedKey, idempotencyKeys[1])
	}
}

func TestProductionLoggingSanitizesSensitiveData(t *testing.T) {
	var logBuf bytes.Buffer
	testLogger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	origLogger := slog.Default()
	slog.SetDefault(testLogger)
	defer slog.SetDefault(origLogger)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id": "re_ok"}`))
	}))
	defer server.Close()

	cfg := &config.Config{
		AppEnv:        "production",
		EmailProvider: "resend",
		EmailAPIKey:   "re_secret_live_key_999",
		EmailFrom:     "no-reply@kisumusocialadventures.co.ke",
	}

	client := NewResendClient(cfg.EmailAPIKey, cfg.EmailFrom)
	client.SetBaseURL(server.URL)

	svc := NewService(nil, cfg)
	svc.SetEmailSender(client)

	sensitiveURL := "https://kisumusocialadventures.co.ke/reset?token=SUPER_SECRET_TOKEN_XYZ"
	sensitiveRecipient := "confidential_member@example.com"
	sensitiveTicket := "https://kisumusocialadventures.co.ke/tickets/KSA-SENSITIVE"

	payload, _ := json.Marshal(map[string]any{
		"reset_url":   sensitiveURL,
		"tickets_url": sensitiveTicket,
		"reference":   "KSA-SENSITIVE",
	})

	n := gen.Notification{
		ID:        999,
		Kind:      "password_reset",
		Channel:   "email",
		ToAddress: sensitiveRecipient,
		Payload:   payload,
	}

	// Dispatch
	err := svc.sendEmail(context.Background(), n)
	if err != nil {
		t.Fatalf("sendEmail failed: %v", err)
	}

	// Also simulate what dispatchDue logs
	svc.logDispatched(n)

	logOutput := logBuf.String()

	// Sensitive strings that MUST NOT be present in production log
	forbidden := []string{
		"SUPER_SECRET_TOKEN_XYZ",
		"reset?token=",
		"confidential_member@example.com",
		"re_secret_live_key_999",
		"KSA-SENSITIVE",
	}

	for _, str := range forbidden {
		if strings.Contains(logOutput, str) {
			t.Errorf("Production log leaked sensitive information %q: %s", str, logOutput)
		}
	}

	// Must contain id, kind, channel, result
	required := []string{
		`"id":999`,
		`"kind":"password_reset"`,
		`"channel":"email"`,
		`"result":"sent"`,
	}
	for _, req := range required {
		if !strings.Contains(logOutput, req) {
			t.Errorf("Production log missing required field %q: %s", req, logOutput)
		}
	}
}

// helper method on Service for test verification of log format
func (s *Service) logDispatched(n gen.Notification) {
	if s.isDevLogging() {
		slog.Info("notification dispatched successfully", "id", n.ID, "kind", n.Kind, "channel", n.Channel, "to", n.ToAddress)
	} else {
		slog.Info("notification dispatched successfully", "id", n.ID, "kind", n.Kind, "channel", n.Channel, "result", "sent")
	}
}

func TestProductionSMSReturnsError(t *testing.T) {
	cfg := &config.Config{
		AppEnv:        "production",
		EmailProvider: "resend",
		EmailAPIKey:   "re_test_key",
		EmailFrom:     "no-reply@kisumusocialadventures.co.ke",
	}
	svc := NewService(nil, cfg)

	n := gen.Notification{
		ID:        555,
		Kind:      "booking_confirmed",
		Channel:   "sms",
		ToAddress: "+254712345678",
		Payload:   []byte(`{"reference":"REF1"}`),
	}

	err := svc.sendSMS(context.Background(), n)
	if err == nil {
		t.Fatal("expected error for SMS in production, got nil")
	}
	if err.Error() != "sms not configured" {
		t.Errorf("expected 'sms not configured', got: %v", err)
	}
}

func TestNotificationWorkerRetryAndBackoffWithDB(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	// Create test notification in database
	payload := []byte(`{"reference":"KSA-BACKOFF1","event_title":"Boat Safari"}`)
	dedupe := testutil.NextDedupeKey("backoff")

	notif, err := database.Queries.QueueNotification(ctx, gen.QueueNotificationParams{
		Kind:      "booking_confirmed",
		Channel:   "email",
		UserID:    pgtype.UUID{Valid: false},
		ToAddress: "retry_test@example.com",
		Payload:   payload,
		DedupeKey: &dedupe,
	})
	if err != nil {
		t.Fatalf("queue notification: %v", err)
	}

	// Mock server that returns 500 error
	var attemptsCount int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attemptsCount, 1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"message": "simulated 500"}`))
	}))
	defer server.Close()

	cfg := &config.Config{
		AppEnv:        "production",
		EmailProvider: "resend",
		EmailAPIKey:   "re_retry_test_key",
		EmailFrom:     "no-reply@kisumusocialadventures.co.ke",
	}
	client := NewResendClient(cfg.EmailAPIKey, cfg.EmailFrom)
	client.SetBaseURL(server.URL)

	svc := NewService(database.Queries, cfg)
	svc.SetEmailSender(client)
	svc.SetMaxAttempts(2) // Max attempts: 2 to test transition to dead

	// Ensure this test notification is ordered first ahead of any leftover rows from prior runs.
	if _, err := database.Pool.Exec(ctx, "UPDATE notifications SET next_attempt_at = now() - interval '1 year' WHERE id = $1", notif.ID); err != nil {
		t.Fatalf("prioritize test notification: %v", err)
	}

	// Attempt 1: should fail and enter 'failed' status with attempts = 1
	svc.dispatchDue(ctx)

	// Fetch updated notification from DB
	row := database.Pool.QueryRow(ctx, "SELECT status, attempts, last_error, next_attempt_at FROM notifications WHERE id = $1", notif.ID)
	var status, lastError string
	var attempts int16
	var nextAttemptAt time.Time
	if err := row.Scan(&status, &attempts, &lastError, &nextAttemptAt); err != nil {
		t.Fatalf("fetch notification: %v", err)
	}

	if status != "failed" {
		t.Errorf("expected status 'failed' after 1st failure, got: %s", status)
	}
	if attempts != 1 {
		t.Errorf("expected attempts 1, got: %d", attempts)
	}
	if !strings.Contains(lastError, "500") {
		t.Errorf("expected lastError to mention 500, got: %s", lastError)
	}
	if nextAttemptAt.Before(time.Now()) {
		t.Errorf("expected next_attempt_at to be in future, got: %v", nextAttemptAt)
	}

	// Reset next_attempt_at well in the past to simulate backoff passing and keep ordering deterministic
	_, _ = database.Pool.Exec(ctx, "UPDATE notifications SET next_attempt_at = now() - interval '1 year' WHERE id = $1", notif.ID)

	// Attempt 2: since maxAttempts is 2, attempts + 1 >= 2 will trigger status = 'dead'
	svc.dispatchDue(ctx)

	row2 := database.Pool.QueryRow(ctx, "SELECT status, attempts FROM notifications WHERE id = $1", notif.ID)
	if err := row2.Scan(&status, &attempts); err != nil {
		t.Fatalf("fetch notification attempt 2: %v", err)
	}

	if status != "dead" {
		t.Errorf("expected status 'dead' after reaching max attempts (2), got: %s", status)
	}
	if attempts != 2 {
		t.Errorf("expected attempts 2, got: %d", attempts)
	}

	// Verify it shows up in Admin Attention Queue query
	failedList, err := database.Queries.ListFailedNotificationsAdmin(ctx)
	if err != nil {
		t.Fatalf("ListFailedNotificationsAdmin: %v", err)
	}
	found := false
	for _, fn := range failedList {
		if fn.ID == notif.ID {
			found = true
			if fn.Status != "dead" {
				t.Errorf("expected failed list status 'dead', got: %s", fn.Status)
			}
			break
		}
	}
	if !found {
		t.Errorf("expected dead notification #%d to appear in ListFailedNotificationsAdmin", notif.ID)
	}
}

func TestNotificationWorker_ScrubsResetURLOnSendAndDead(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	t.Run("scrubs token on send", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id": "re_sent_scrub"}`))
		}))
		defer server.Close()

		cfg := &config.Config{
			AppEnv:        "production",
			EmailProvider: "resend",
			EmailAPIKey:   "re_scrub_key",
			EmailFrom:     "no-reply@kisumusocialadventures.co.ke",
		}
		client := NewResendClient(cfg.EmailAPIKey, cfg.EmailFrom)
		client.SetBaseURL(server.URL)

		svc := NewService(database.Queries, cfg)
		svc.SetEmailSender(client)

		secretToken := fmt.Sprintf("RESET_TOK_SENT_%s_%d", testutil.RunID(), testutil.NextSeq())
		resetURL := "https://test.example.com/reset-password?token=" + secretToken
		dedupe := testutil.NextDedupeKey("scrub-sent")
		notif, err := database.Queries.QueueNotification(ctx, gen.QueueNotificationParams{
			Kind:      "password_reset",
			Channel:   "email",
			UserID:    pgtype.UUID{Valid: false},
			ToAddress: "scrub_sent@example.com",
			Payload:   []byte(fmt.Sprintf(`{"reset_url":%q,"expires_in_minutes":60}`, resetURL)),
			DedupeKey: &dedupe,
		})
		if err != nil {
			t.Fatalf("queue notification: %v", err)
		}

		if _, err := database.Pool.Exec(ctx, "UPDATE notifications SET next_attempt_at = now() - interval '1 year' WHERE id = $1", notif.ID); err != nil {
			t.Fatalf("prioritize sent scrub notification: %v", err)
		}

		svc.dispatchDue(ctx)

		var status string
		var payloadRaw []byte
		if err := database.Pool.QueryRow(ctx, "SELECT status, payload FROM notifications WHERE id = $1", notif.ID).Scan(&status, &payloadRaw); err != nil {
			t.Fatalf("query notification: %v", err)
		}
		if status != "sent" {
			t.Errorf("expected status 'sent', got %s", status)
		}
		if strings.Contains(string(payloadRaw), secretToken) || strings.Contains(string(payloadRaw), "reset_url") {
			t.Fatalf("token leaked in DB payload after send: %s", string(payloadRaw))
		}
	})

	t.Run("scrubs token on final dead failure", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message": "permanent fail"}`))
		}))
		defer server.Close()

		cfg := &config.Config{
			AppEnv:        "production",
			EmailProvider: "resend",
			EmailAPIKey:   "re_scrub_dead_key",
			EmailFrom:     "no-reply@kisumusocialadventures.co.ke",
		}
		client := NewResendClient(cfg.EmailAPIKey, cfg.EmailFrom)
		client.SetBaseURL(server.URL)

		svc := NewService(database.Queries, cfg)
		svc.SetEmailSender(client)
		svc.SetMaxAttempts(1)

		secretToken := fmt.Sprintf("RESET_TOK_DEAD_%s_%d", testutil.RunID(), testutil.NextSeq())
		resetURL := "https://test.example.com/reset-password?token=" + secretToken
		dedupe := testutil.NextDedupeKey("scrub-dead")
		notif, err := database.Queries.QueueNotification(ctx, gen.QueueNotificationParams{
			Kind:      "password_reset",
			Channel:   "email",
			UserID:    pgtype.UUID{Valid: false},
			ToAddress: "scrub_dead@example.com",
			Payload:   []byte(fmt.Sprintf(`{"reset_url":%q,"expires_in_minutes":60}`, resetURL)),
			DedupeKey: &dedupe,
		})
		if err != nil {
			t.Fatalf("queue notification: %v", err)
		}

		if _, err := database.Pool.Exec(ctx, "UPDATE notifications SET next_attempt_at = now() - interval '1 year' WHERE id = $1", notif.ID); err != nil {
			t.Fatalf("prioritize sent scrub notification: %v", err)
		}

		svc.dispatchDue(ctx)

		var status string
		var payloadRaw []byte
		if err := database.Pool.QueryRow(ctx, "SELECT status, payload FROM notifications WHERE id = $1", notif.ID).Scan(&status, &payloadRaw); err != nil {
			t.Fatalf("query notification: %v", err)
		}
		if status != "dead" {
			t.Errorf("expected status 'dead', got %s", status)
		}
		if strings.Contains(string(payloadRaw), secretToken) || strings.Contains(string(payloadRaw), "reset_url") {
			t.Fatalf("token leaked in DB payload after dead failure: %s", string(payloadRaw))
		}
	})
}

func TestBookingConfirmedEmail_EmbedsPerSeatQRAndScrubsAfterSend(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()

	var captured resendRequest
	resendServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &captured)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"em_qr_test_123"}`))
	}))
	defer resendServer.Close()

	cfg := &config.Config{
		AppBaseURL:    "https://kisumusocialadventures.co.ke",
		EmailFrom:     "tickets@kisumusocialadventures.co.ke",
		EmailProvider: "resend",
		EmailAPIKey:   "re_test_key_qr",
	}
	client := NewResendClient(cfg.EmailAPIKey, cfg.EmailFrom)
	client.SetBaseURL(resendServer.URL)
	client.SetHTTPClient(resendServer.Client())

	svc := NewService(database.Queries, cfg)
	svc.SetEmailSender(client)

	phone := testutil.NextPhone()
	email := testutil.NextEmail("qrmember")
	u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: email, PasswordHash: "hash", FullName: "QR Member", Phone: &phone, Role: "member", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	ref := testutil.NextBookingRef()
	code1 := fmt.Sprintf("KSA1:%s", strings.Repeat("a1", 24))
	code2 := fmt.Sprintf("KSA1:%s", strings.Repeat("b2", 24))

	// QR payload codes contain no personal data (no name, email, phone, or booking ref)
	for _, code := range []string{code1, code2} {
		if strings.Contains(code, email) || strings.Contains(code, phone) || strings.Contains(code, "QR Member") || strings.Contains(code, ref) {
			t.Fatalf("ticket code %q unexpectedly contains personal data or booking ref", code)
		}
	}

	startsAt := time.Date(2026, 12, 20, 9, 30, 0, 0, time.FixedZone("EAT", 3*3600))
	svc.SendBookingConfirmed(ctx, u.ID, email, "", ref, "Dunga Sunset Cruise", startsAt, "Dunga Pier Main Gate", 2, 5000, []TicketQRInfo{
		{SeatNo: 1, Code: code1},
		{SeatNo: 2, Code: code2},
	})

	// Prioritize email notification and dispatch
	if _, err := database.Pool.Exec(ctx, "UPDATE notifications SET next_attempt_at = now() - interval '1 year' WHERE to_address = $1", email); err != nil {
		t.Fatalf("prioritize email: %v", err)
	}
	svc.dispatchDue(ctx)

	// 1. Verify HTML & text contain booking metadata + fallback website link + NO data: URI
	if strings.Contains(captured.HTML, "data:image") {
		t.Errorf("email HTML must not use data: URIs for Gmail compatibility")
	}
	for _, mustContain := range []string{ref, "Dunga Sunset Cruise", "Dunga Pier Main Gate", "Slot 1", "Slot 2", "View on the website", fmt.Sprintf("cid:ticket-%s-seat-1", ref), fmt.Sprintf("cid:ticket-%s-seat-2", ref)} {
		if !strings.Contains(captured.HTML, mustContain) {
			t.Errorf("expected email HTML to contain %q, got: %s", mustContain, captured.HTML)
		}
	}
	for _, mustText := range []string{ref, "Dunga Sunset Cruise", "Dunga Pier Main Gate", "Slot 1", "Slot 2"} {
		if !strings.Contains(captured.Text, mustText) {
			t.Errorf("expected email text to contain %q", mustText)
		}
	}

	// 2. Verify 2 PNG attachments with matching Content-IDs and valid PNG headers
	if len(captured.Attachments) != 2 {
		t.Fatalf("expected 2 QR attachments, got %d", len(captured.Attachments))
	}
	for idx, att := range captured.Attachments {
		expectedCID := fmt.Sprintf("ticket-%s-seat-%d", ref, idx+1)
		if att.ContentID != expectedCID {
			t.Errorf("attachment %d expected content_id %q, got %q", idx, expectedCID, att.ContentID)
		}
		pngData, err := base64.StdEncoding.DecodeString(att.Content)
		if err != nil {
			t.Fatalf("decode attachment %d base64: %v", idx, err)
		}
		if len(pngData) < 8 || string(pngData[:4]) != "\x89PNG" {
			t.Errorf("attachment %d is not a valid PNG (len=%d)", idx, len(pngData))
		}
		if len(pngData) > maxQRAttachmentBytes {
			t.Errorf("attachment %d exceeded byte cap: %d", idx, len(pngData))
		}
	}

	// 3. Verify stored notification payload was scrubbed of ticket codes after sending
	var status string
	var storedPayload []byte
	if err := database.Pool.QueryRow(ctx, "SELECT status, payload FROM notifications WHERE to_address = $1 AND kind = 'booking_confirmed'", email).Scan(&status, &storedPayload); err != nil {
		t.Fatalf("query sent notification: %v", err)
	}
	if status != "sent" {
		t.Errorf("expected status 'sent', got %s", status)
	}
	if strings.Contains(string(storedPayload), code1) || strings.Contains(string(storedPayload), code2) || strings.Contains(string(storedPayload), `"tickets"`) {
		t.Errorf("expected ticket codes scrubbed from sent notification payload, got: %s", string(storedPayload))
	}

	// 4. Verify dev log sanitizer strips tickets & ticket URLs
	sanitized := sanitizePayloadForLog([]byte(fmt.Sprintf(`{"tickets":[{"seat_no":1,"code":%q}],"tickets_url":"https://kisumusocialadventures.co.ke/tickets/%s"}`, code1, ref)))
	if strings.Contains(sanitized, code1) || strings.Contains(sanitized, "/tickets/") {
		t.Errorf("expected log sanitizer to redact ticket codes and URLs, got: %s", sanitized)
	}
	_ = uuid.Nil
}

func TestBookingConfirmedEmail_Redesign_1Slot_3Slot_EmptyName_XSS(t *testing.T) {
	// 1. 1-slot booking with full name and support phone
	subj1, text1, html1, err := RenderBookingConfirmedEmailForPreview(map[string]any{
		"reference":     "KSA-ONE111",
		"event_title":   "Dunga Sunset Cruise",
		"event_date":    "Mon 07 Dec 2026 at 4:33 PM (Nairobi time)",
		"venue":         "Kisumu",
		"meeting_point": "Dunga Pier Gate",
		"holder_name":   "Jane Doe",
		"support_phone": "0714 434 805",
		"seats":         1,
		"total_kes":     1999,
		"tickets":       []map[string]any{{"seat_no": 1, "code": "CODE1"}},
	})
	if err != nil {
		t.Fatalf("1-slot render: %v", err)
	}
	if subj1 != "You're in! Your Event Pass for Dunga Sunset Cruise - KSA-ONE111" {
		t.Errorf("unexpected subject: %q", subj1)
	}
	for _, want := range []string{
		"Hi Jane,",
		"Dunga Sunset Cruise",
		"Mon 07 Dec 2026 at 4:33 PM (Nairobi time)",
		"Kisumu",
		"Dunga Pier Gate (Please arrive 15 minutes early for departure/check-in)",
		"Jane Doe",
		"- Ticket No.: KSA-ONE111-1",
		"KSh 1,999 via M-Pesa",
		"PAID - VALID",
		"0714 434 805",
		"@kisumusocialadventures | Kisumu, Kenya",
	} {
		if !strings.Contains(text1, want) {
			t.Errorf("1-slot text missing %q", want)
		}
		htmlWant := want
		if want == "- Ticket No.: KSA-ONE111-1" {
			htmlWant = "<strong>Ticket No.:</strong> KSA-ONE111-1"
		}
		if !strings.Contains(html1, htmlWant) {
			t.Errorf("1-slot html missing %q", htmlWant)
		}
	}
	for _, forbid := range []string{"non-transferable", "transfer a slot", "WHAT TO BRING"} {
		if strings.Contains(strings.ToLower(text1), strings.ToLower(forbid)) || strings.Contains(strings.ToLower(html1), strings.ToLower(forbid)) {
			t.Errorf("email must NOT contain %q", forbid)
		}
	}

	// 2. 3-slot booking with empty name -> "Hi there," and all 3 ticket numbers
	_, text3, html3, err := RenderBookingConfirmedEmailForPreview(map[string]any{
		"reference":     "KSA-TRI333",
		"event_title":   "Kit Mikayi Hike",
		"event_date":    "Sat 12 Dec 2026 at 7:00 AM (Nairobi time)",
		"venue":         "Seme",
		"meeting_point": "Main Gate",
		"holder_name":   "",
		"support_phone": "0714 434 805",
		"seats":         3,
		"total_kes":     4500,
		"tickets": []map[string]any{
			{"seat_no": 1, "code": "C1"},
			{"seat_no": 2, "code": "C2"},
			{"seat_no": 3, "code": "C3"},
		},
	})
	if err != nil {
		t.Fatalf("3-slot render: %v", err)
	}
	for _, want := range []string{"Hi there,", "Ticket No.: KSA-TRI333-1, KSA-TRI333-2, KSA-TRI333-3", "KSh 4,500 via M-Pesa"} {
		htmlWant := want
		if strings.HasPrefix(want, "Ticket No.: ") {
			htmlWant = "<strong>Ticket No.:</strong> KSA-TRI333-1, KSA-TRI333-2, KSA-TRI333-3"
		}
		if !strings.Contains(text3, want) || !strings.Contains(html3, htmlWant) {
			t.Errorf("3-slot email missing %q", want)
		}
	}

	// 3. XSS escaping when <script> is in holder name and event name
	_, _, htmlXSS, err := RenderBookingConfirmedEmailForPreview(map[string]any{
		"reference":     "KSA-XSS123",
		"event_title":   `<script>alert("ev")</script>`,
		"holder_name":   `<script>alert("name")</script>`,
		"meeting_point": "Gate",
		"seats":         1,
		"total_kes":     1000,
	})
	if err != nil {
		t.Fatalf("xss render: %v", err)
	}
	if strings.Contains(htmlXSS, "<script>") {
		t.Errorf("HTML body must escape <script> tags, got: %s", htmlXSS)
	}
	if !strings.Contains(htmlXSS, "&lt;script&gt;") {
		t.Errorf("expected HTML-escaped &lt;script&gt; in HTML body")
	}
}

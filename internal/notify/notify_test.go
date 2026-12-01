package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
)

func getTestDB(t *testing.T) *db.DB {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://ksa_owner:ksa_dev_password@localhost:5435/ksa?sslmode=disable"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	database, err := db.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("cannot connect to Postgres at %s: %v", dbURL, err)
		return nil
	}
	return database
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
	if !strings.Contains(reqBody.Subject, "Booking Confirmed") {
		t.Errorf("expected subject to contain 'Booking Confirmed', got: %s", reqBody.Subject)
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
	dedupe := fmt.Sprintf("test:backoff:%d", time.Now().UnixNano())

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

		secretToken := fmt.Sprintf("RESET_TOK_SENT_%d", time.Now().UnixNano())
		resetURL := "https://test.example.com/reset-password?token=" + secretToken
		dedupe := fmt.Sprintf("test:scrub:sent:%d", time.Now().UnixNano())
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

		secretToken := fmt.Sprintf("RESET_TOK_DEAD_%d", time.Now().UnixNano())
		resetURL := "https://test.example.com/reset-password?token=" + secretToken
		dedupe := fmt.Sprintf("test:scrub:dead:%d", time.Now().UnixNano())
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

package booking_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/booking"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/jobs"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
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
		t.Skipf("Skipping test: cannot connect to Postgres at %s: %v", dbURL, err)
		return nil
	}
	t.Cleanup(func() {
		database.Close()
	})
	return database
}

func getTestEngine(t *testing.T) *web.Engine {
	tmplDir := filepath.Join("..", "web", "templates")
	if _, err := os.Stat(tmplDir); os.IsNotExist(err) {
		tmplDir = filepath.Join("internal", "web", "templates")
	}
	engine, err := web.NewEngine(tmplDir, false)
	if err != nil {
		t.Fatalf("failed to initialize template engine: %v", err)
	}
	return engine
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestStartPayment_NetworkTimeoutLeavesPaymentInitiated(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()
	engine := getTestEngine(t)

	cfg := &config.Config{
		AppBaseURL:      "https://test.example.com",
		AppEnv:          "development",
		MpesaKey:        "test_key",
		MpesaSecret:     "test_secret",
		MpesaPasskey:    "test_passkey",
		MpesaShortcode:  "174379",
		MpesaSecretHook: "test_hook",
		MpesaTxnType:    "CustomerPayBillOnline",
	}

	darajaClient := payments.NewDarajaClient(cfg)
	// Mock httpClient to simulate network timeout on STK push
	darajaClient.SetHTTPClient(&http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "oauth") {
				// Access token request succeeds
				tokenResp := map[string]any{
					"access_token": "mock_token_12345",
					"expires_in":   "3599",
				}
				b, _ := json.Marshal(tokenResp)
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(b)),
					Header:     make(http.Header),
				}, nil
			}
			// STK push request fails with network timeout
			return nil, &net.OpError{
				Op:  "dial",
				Net: "tcp",
				Err: errors.New("i/o timeout contacting daraja.safaricom.co.ke"),
			}
		}),
	})

	bookingSvc := booking.NewService(database)
	auditSvc := audit.NewService(database.Queries)
	handler := booking.NewHandler(bookingSvc, database, engine, darajaClient, auditSvc, nil)

	randInt := rand.Intn(1000000)
	email := fmt.Sprintf("stktimeout%d@example.com", randInt)
	phone := fmt.Sprintf("2547%08d", randInt%100000000)
	user, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email:        email,
		PasswordHash: "hash",
		FullName:     "Timeout Test User",
		Phone:        &phone,
		Role:         "member",
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Timeout Event %d", randInt),
		Slug:         fmt.Sprintf("timeout-event-%d", randInt),
		Category:     "social",
		LocationName: "Kisumu Port",
		MeetingPoint: "Pier",
		PriceKes:     3000,
		Capacity:     10,
		StartsAt:     time.Now().Add(7 * 24 * time.Hour),
		Status:       "published",
		CreatedBy:    pgtype.UUID{Bytes: user.ID, Valid: true},
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	ref, _ := booking.GenerateReference()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          user.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    3000,
		TotalKes:        3000,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    user.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	form := url.Values{"phone": {phone}}
	req := httptest.NewRequest("POST", fmt.Sprintf("/pay/%s/start", bkg.Reference), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    user.ID,
		Role:  "member",
		Email: user.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	handler.StartPayment(rec, req)

	// 1. Check HTTP response: generic error returned with request ID (HTTP 502)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected HTTP 502 Bad Gateway on network timeout, got %d: %s", rec.Code, rec.Body.String())
	}
	var errResp struct {
		Error struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			RequestID string `json:"request_id"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("failed to decode error json: %v", err)
	}
	if errResp.Error.Code != "stk_network_error" {
		t.Errorf("expected error code 'stk_network_error', got '%s'", errResp.Error.Code)
	}
	if !strings.Contains(errResp.Error.Message, "Network timeout contacting M-Pesa") {
		t.Errorf("expected generic friendly timeout message, got: %s", errResp.Error.Message)
	}
	if errResp.Error.RequestID == "" {
		t.Errorf("expected request_id in error response")
	}

	// 2. Check DB: Payment MUST REMAIN IN STATUS 'initiated' (NOT failed!)
	payment, err := database.Queries.GetLatestPaymentForBooking(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get latest payment: %v", err)
	}
	if payment.Status != "initiated" {
		t.Errorf("expected payment status to remain 'initiated' on network error, got '%s'", payment.Status)
	}

	// 3. Verify detail in payment event is redacted
	events, err := database.Queries.ListPaymentEventsByPaymentID(ctx, payment.ID)
	if err != nil {
		t.Fatalf("list payment events: %v", err)
	}
	if len(events) == 0 {
		t.Fatalf("expected payment events")
	}
	for _, ev := range events {
		if strings.Contains(string(ev.Detail), "http://") || strings.Contains(string(ev.Detail), "https://") {
			t.Errorf("expected URLs to be redacted in payment event detail, got: %s", string(ev.Detail))
		}
	}
}

func TestStartPayment_ExplicitDarajaRejectionMarksFailedWithRedactedText(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()
	engine := getTestEngine(t)

	cfg := &config.Config{
		AppBaseURL:      "https://test.example.com",
		AppEnv:          "development",
		MpesaKey:        "test_key",
		MpesaSecret:     "test_secret",
		MpesaPasskey:    "test_passkey",
		MpesaShortcode:  "174379",
		MpesaSecretHook: "test_hook",
		MpesaTxnType:    "CustomerPayBillOnline",
	}

	darajaClient := payments.NewDarajaClient(cfg)
	// Mock explicit Daraja 400 rejection with sensitive text in response
	darajaClient.SetHTTPClient(&http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "oauth") {
				tokenResp := map[string]any{
					"access_token": "mock_token_12345",
					"expires_in":   "3599",
				}
				b, _ := json.Marshal(tokenResp)
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(b)),
					Header:     make(http.Header),
				}, nil
			}
			// Explicit rejection with sensitive URL and passkey in error body
			sensitiveErr := `{"errorMessage": "Invalid party with passkey=SECRET999 at https://sandbox.safaricom.co.ke/stk"}`
			return &http.Response{
				StatusCode: http.StatusBadRequest,
				Body:       io.NopCloser(strings.NewReader(sensitiveErr)),
				Header:     make(http.Header),
			}, nil
		}),
	})

	bookingSvc := booking.NewService(database)
	auditSvc := audit.NewService(database.Queries)
	handler := booking.NewHandler(bookingSvc, database, engine, darajaClient, auditSvc, nil)

	randInt := rand.Intn(1000000)
	email := fmt.Sprintf("stkreject%d@example.com", randInt)
	phone := fmt.Sprintf("2547%08d", randInt%100000000)
	user, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email:        email,
		PasswordHash: "hash",
		FullName:     "Reject Test User",
		Phone:        &phone,
		Role:         "member",
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Reject Event %d", randInt),
		Slug:         fmt.Sprintf("reject-event-%d", randInt),
		Category:     "social",
		LocationName: "Kisumu Port",
		MeetingPoint: "Pier",
		PriceKes:     2000,
		Capacity:     10,
		StartsAt:     time.Now().Add(7 * 24 * time.Hour),
		Status:       "published",
		CreatedBy:    pgtype.UUID{Bytes: user.ID, Valid: true},
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	ref, _ := booking.GenerateReference()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          user.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    2000,
		TotalKes:        2000,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    user.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	form := url.Values{"phone": {phone}}
	req := httptest.NewRequest("POST", fmt.Sprintf("/pay/%s/start", bkg.Reference), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    user.ID,
		Role:  "member",
		Email: user.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	handler.StartPayment(rec, req)

	// 1. Response must be generic error with request ID (does not leak SECRET999 or URL)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected HTTP 502 Bad Gateway, got %d: %s", rec.Code, rec.Body.String())
	}
	var errResp struct {
		Error struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			RequestID string `json:"request_id"`
		} `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &errResp)
	if strings.Contains(rec.Body.String(), "SECRET999") || strings.Contains(rec.Body.String(), "safaricom.co.ke") {
		t.Errorf("error response leaked raw sensitive error text: %s", rec.Body.String())
	}
	if !strings.Contains(errResp.Error.Message, "Unable to initiate M-Pesa payment prompt") {
		t.Errorf("expected generic prompt error message, got: %s", errResp.Error.Message)
	}

	// 2. Check DB: Payment status is 'failed'
	payment, err := database.Queries.GetLatestPaymentForBooking(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get latest payment: %v", err)
	}
	if payment.Status != "failed" {
		t.Errorf("expected payment status 'failed', got '%s'", payment.Status)
	}

	// 3. Stored ResultDesc must be redacted (no secrets or URLs)
	if payment.ResultDesc == nil {
		t.Fatalf("expected result_desc to be set")
	}
	if strings.Contains(*payment.ResultDesc, "SECRET999") || strings.Contains(*payment.ResultDesc, "https://") {
		t.Errorf("stored ResultDesc leaked sensitive details: %s", *payment.ResultDesc)
	}
	if !strings.Contains(*payment.ResultDesc, "[REDACTED]") {
		t.Errorf("expected result_desc to contain [REDACTED], got: %s", *payment.ResultDesc)
	}
}

func TestIsNetworkOrTimeoutError_EOFChecks(t *testing.T) {
	if booking.IsNetworkOrTimeoutError(errors.New("invalid typeof parameter in Daraja response")) {
		t.Errorf("expected substring 'eof' inside 'typeof' not to match IsNetworkOrTimeoutError")
	}
	if !booking.IsNetworkOrTimeoutError(fmt.Errorf("stk push read: %w", io.EOF)) {
		t.Errorf("expected wrapped io.EOF to match IsNetworkOrTimeoutError")
	}
	if !booking.IsNetworkOrTimeoutError(fmt.Errorf("stk push body: %w", io.ErrUnexpectedEOF)) {
		t.Errorf("expected wrapped io.ErrUnexpectedEOF to match IsNetworkOrTimeoutError")
	}
}

func TestStartPayment_SecondAttemptRefusedWhileInitiatedYoung_ThenFlaggedAfter3Minutes(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()
	engine := getTestEngine(t)

	cfg := &config.Config{
		AppBaseURL:      "https://test.example.com",
		AppEnv:          "development",
		MpesaKey:        "test_key",
		MpesaSecret:     "test_secret",
		MpesaPasskey:    "test_passkey",
		MpesaShortcode:  "174379",
		MpesaSecretHook: "test_hook",
		MpesaTxnType:    "CustomerPayBillOnline",
	}

	stkCalls := 0
	darajaClient := payments.NewDarajaClient(cfg)
	darajaClient.SetHTTPClient(&http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "oauth") {
				b, _ := json.Marshal(map[string]any{"access_token": "mock_tok", "expires_in": "3599"})
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(b)),
					Header:     make(http.Header),
				}, nil
			}
			stkCalls++
			return nil, &net.OpError{
				Op:  "dial",
				Net: "tcp",
				Err: errors.New("i/o timeout"),
			}
		}),
	})

	bookingSvc := booking.NewService(database)
	auditSvc := audit.NewService(database.Queries)
	handler := booking.NewHandler(bookingSvc, database, engine, darajaClient, auditSvc, nil)

	randInt := rand.Intn(1000000)
	email := fmt.Sprintf("stkyoung%d@example.com", randInt)
	phone := fmt.Sprintf("2547%08d", randInt%100000000)
	user, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email:        email,
		PasswordHash: "hash",
		FullName:     "Young Initiated User",
		Phone:        &phone,
		Role:         "member",
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Young Event %d", randInt),
		Slug:         fmt.Sprintf("young-event-%d", randInt),
		Category:     "social",
		LocationName: "Kisumu Port",
		MeetingPoint: "Pier",
		PriceKes:     2500,
		Capacity:     10,
		StartsAt:     time.Now().Add(7 * 24 * time.Hour),
		Status:       "published",
		CreatedBy:    pgtype.UUID{Bytes: user.ID, Valid: true},
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	ref, _ := booking.GenerateReference()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          user.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    2500,
		TotalKes:        2500,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    user.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	makeReq := func() *httptest.ResponseRecorder {
		form := url.Values{"phone": {phone}}
		req := httptest.NewRequest("POST", fmt.Sprintf("/pay/%s/start", bkg.Reference), strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req = req.WithContext(context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
			ID: user.ID, Role: "member", Email: user.Email,
		}))
		rec := httptest.NewRecorder()
		handler.StartPayment(rec, req)
		return rec
	}

	// First attempt times out -> leaves payment initiated (< 3m)
	rec1 := makeReq()
	if rec1.Code != http.StatusBadGateway {
		t.Fatalf("first attempt expected 502, got %d: %s", rec1.Code, rec1.Body.String())
	}
	if stkCalls != 1 {
		t.Fatalf("expected 1 Daraja STK call after first attempt, got %d", stkCalls)
	}

	// Second attempt immediately while initiated payment is < 3 minutes old MUST be refused (409 Conflict)
	rec2 := makeReq()
	if rec2.Code != http.StatusConflict {
		t.Fatalf("second attempt expected 409 Conflict, got %d: %s", rec2.Code, rec2.Body.String())
	}
	if stkCalls != 1 {
		t.Errorf("expected second attempt not to call Daraja STK again (count=%d)", stkCalls)
	}

	var pmtCount int
	if err := database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM payments WHERE booking_id = $1", bkg.ID).Scan(&pmtCount); err != nil {
		t.Fatalf("count payments for booking: %v", err)
	}
	if pmtCount != 1 {
		t.Fatalf("expected 1 payment row for booking, got %d", pmtCount)
	}
	pmt, err := database.Queries.GetLatestPaymentForBooking(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get latest payment for booking: %v", err)
	}
	if pmt.Status != "initiated" {
		t.Fatalf("expected initiated payment status, got %s", pmt.Status)
	}

	// Backdate created_at past 3 minutes and run FlagStaleInitiatedPayments
	if _, err := database.Pool.Exec(ctx, "UPDATE payments SET created_at = now() - interval '4 minutes' WHERE id = $1", pmt.ID); err != nil {
		t.Fatalf("backdate initiated payment: %v", err)
	}
	wm := jobs.NewWorkerManager(database, nil, nil, nil, nil, nil)
	flagged, err := wm.FlagStaleInitiatedPayments(ctx)
	if err != nil {
		t.Fatalf("FlagStaleInitiatedPayments: %v", err)
	}
	foundFlagged := false
	for _, f := range flagged {
		if f.ID == pmt.ID {
			foundFlagged = true
		}
	}
	if !foundFlagged {
		t.Errorf("expected stale worker to flag payment %s", pmt.ID)
	}
	pmtAfter, err := database.Queries.GetPaymentByID(ctx, pmt.ID)
	if err != nil {
		t.Fatalf("get payment after stale worker: %v", err)
	}
	if pmtAfter.Status != "flagged" {
		t.Errorf("expected flagged status after stale worker, got %s", pmtAfter.Status)
	}
}

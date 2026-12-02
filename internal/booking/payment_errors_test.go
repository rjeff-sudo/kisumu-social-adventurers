package booking_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/admin"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/booking"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/jobs"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

func TestMain(m *testing.M) {
	os.Exit(testutil.RunTestMain(m, "booking"))
}

func getTestDB(t *testing.T) *db.DB {
	return testutil.ConnectTestDB(t)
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

	seq := testutil.NextSeq()
	email := testutil.NextEmail("stktimeout")
	phone := testutil.NextPhone()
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
		Title:        fmt.Sprintf("Timeout Event %d", seq),
		Slug:         testutil.NextSlug("timeout-event"),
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

	ref := testutil.NextBookingRef()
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

	seq := testutil.NextSeq()
	email := testutil.NextEmail("stkreject")
	phone := testutil.NextPhone()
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
		Title:        fmt.Sprintf("Reject Event %d", seq),
		Slug:         testutil.NextSlug("reject-event"),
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

	ref := testutil.NextBookingRef()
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

	seq := testutil.NextSeq()
	email := testutil.NextEmail("stkyoung")
	phone := testutil.NextPhone()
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
		Title:        fmt.Sprintf("Young Event %d", seq),
		Slug:         testutil.NextSlug("young-event"),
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

	ref := testutil.NextBookingRef()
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

func setupStartPaymentTestEnv(t *testing.T, stkHandler func(calls int64) (*http.Response, error)) (*db.DB, *booking.Handler, *admin.Handler, *int64) {
	t.Helper()
	database := getTestDB(t)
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

	var stkCalls int64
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
			n := atomic.AddInt64(&stkCalls, 1)
			if stkHandler != nil {
				return stkHandler(n)
			}
			b, _ := json.Marshal(map[string]any{
				"MerchantRequestID":   testutil.NextMerchantID("PAY"),
				"CheckoutRequestID":   testutil.NextCheckoutID("PAY"),
				"ResponseCode":        "0",
				"ResponseDescription": "Success. Request accepted for processing",
				"CustomerMessage":     "Success. Request accepted for processing",
			})
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(b)),
				Header:     make(http.Header),
			}, nil
		}),
	})

	bookingSvc := booking.NewService(database)
	auditSvc := audit.NewService(database.Queries)
	handler := booking.NewHandler(bookingSvc, database, engine, darajaClient, auditSvc, nil)
	adminHandler := admin.NewHandler(database, engine, auditSvc, nil, nil)
	return database, handler, adminHandler, &stkCalls
}

func createBookingTestMemberAndEvent(ctx context.Context, t *testing.T, database *db.DB, priceKes int32, allowInstalments bool) (gen.User, gen.Event) {
	t.Helper()
	seq := testutil.NextSeq()
	email := testutil.NextEmail("paytest")
	phone := testutil.NextPhone()
	user, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email:        email,
		PasswordHash: "hash",
		FullName:     "Payment Flow User",
		Phone:        &phone,
		Role:         "member",
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:            fmt.Sprintf("Pay Test Event %d", seq),
		Slug:             testutil.NextSlug("pay-test-event"),
		Category:         "social",
		LocationName:     "Kisumu Port",
		MeetingPoint:     "Pier",
		PriceKes:         priceKes,
		Capacity:         20,
		StartsAt:         time.Now().Add(7 * 24 * time.Hour),
		Status:           "published",
		CreatedBy:        pgtype.UUID{Bytes: user.ID, Valid: true},
		AllowInstalments: allowInstalments,
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}
	return user, event
}

func postStartPayment(handler *booking.Handler, user gen.User, ref string, phone string, extra url.Values) *httptest.ResponseRecorder {
	form := url.Values{"phone": {phone}}
	for k, vs := range extra {
		for _, v := range vs {
			form.Add(k, v)
		}
	}
	req := httptest.NewRequest("POST", fmt.Sprintf("/pay/%s/start", ref), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID: user.ID, Role: user.Role, Email: user.Email,
	}))
	rec := httptest.NewRecorder()
	handler.StartPayment(rec, req)
	return rec
}

func createBookingTestAdmin(ctx context.Context, t *testing.T, database *db.DB) gen.User {
	t.Helper()
	phone := testutil.NextPhone()
	adm, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email:           testutil.NextEmail("adm"),
		PasswordHash:    "hash",
		FullName:        "Admin Reviewer",
		Phone:           &phone,
		Role:            "admin",
		TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create test admin: %v", err)
	}
	return adm
}

func TestStartPayment_UnresolvedFlaggedPaymentBlocked_ThenAllowedAfterAdminReject(t *testing.T) {
	database, handler, adminHandler, stkCalls := setupStartPaymentTestEnv(t, nil)
	ctx := context.Background()

	user, event := createBookingTestMemberAndEvent(ctx, t, database, 3000, false)
	adminUser := createBookingTestAdmin(ctx, t, database)

	_, err := database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: event.ID, SeatsHeld: 1})
	if err != nil {
		t.Fatalf("hold seat: %v", err)
	}
	ref := testutil.NextBookingRef()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          user.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    3000,
		TotalKes:        3000,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(20 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    user.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	// Simulate query-success flagged payment (status='flagged', resolved_at IS NULL)
	coID := testutil.NextCheckoutID("FLAGBLK")
	pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         bkg.ID,
		AmountKes:         3000,
		Phone:             *user.Phone,
		CheckoutRequestID: &coID,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}
	qsReason := payments.FlagReasonVerifyStatement
	_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:            pmt.ID,
		Status:        "flagged",
		FlaggedReason: &qsReason,
	})
	if err != nil {
		t.Fatalf("flag payment: %v", err)
	}

	// 1. Attempt StartPayment while flagged payment is unresolved -> 409, 0 new rows, 0 STK calls
	rec1 := postStartPayment(handler, user, bkg.Reference, *user.Phone, nil)
	if rec1.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when unresolved flagged payment exists, got %d: %s", rec1.Code, rec1.Body.String())
	}
	if !strings.Contains(rec1.Body.String(), `"code":"live_payment_exists"`) {
		t.Errorf("expected error code live_payment_exists, got: %s", rec1.Body.String())
	}
	if !strings.Contains(rec1.Body.String(), "being verified") {
		t.Errorf("expected verification message, got: %s", rec1.Body.String())
	}
	if atomic.LoadInt64(stkCalls) != 0 {
		t.Errorf("expected 0 STK calls when blocked by flagged payment, got %d", atomic.LoadInt64(stkCalls))
	}
	var pmtCount int
	if err := database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM payments WHERE booking_id = $1", bkg.ID).Scan(&pmtCount); err != nil {
		t.Fatalf("count payments: %v", err)
	}
	if pmtCount != 1 {
		t.Fatalf("expected 1 payment row (no second row created), got %d", pmtCount)
	}

	// Also verify stale-worker flagged payment blocks StartPayment even without checkout ID
	if _, err := database.Pool.Exec(ctx, "UPDATE payments SET flagged_reason = 'Stale initiated payment: dispatch unconfirmed after 3 minutes' WHERE id = $1", pmt.ID); err != nil {
		t.Fatalf("switch flagged_reason to stale: %v", err)
	}
	recStale := postStartPayment(handler, user, bkg.Reference, *user.Phone, nil)
	if recStale.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when stale-flagged payment exists, got %d: %s", recStale.Code, recStale.Body.String())
	}

	// Switch back to query-success flag so RejectFlaggedPayment requires confirmation, then reject cleanly
	_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID: pmt.ID, Status: "flagged", FlaggedReason: &qsReason,
	})
	rejForm := url.Values{
		"reason":            {"Confirmed absent from M-Pesa statement"},
		"statement_confirm": {"I checked the M-Pesa statement and no money was received"},
	}
	reqRej := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/reject", pmt.ID), strings.NewReader(rejForm.Encode()))
	reqRej.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqRej = reqRej.WithContext(context.WithValue(reqRej.Context(), httpx.UserKey, &httpx.UserContext{
		ID: adminUser.ID, Role: "admin", Email: adminUser.Email,
	}))
	recRej := httptest.NewRecorder()
	adminHandler.RejectFlaggedPayment(recRej, reqRej)
	if recRej.Code != http.StatusSeeOther {
		t.Fatalf("expected admin RejectFlaggedPayment 303, got %d: %s", recRej.Code, recRej.Body.String())
	}

	// 2. After admin rejects and resolves it, a new payment CAN start
	rec2 := postStartPayment(handler, user, bkg.Reference, *user.Phone, nil)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 OK after admin rejected flagged payment, got %d: %s", rec2.Code, rec2.Body.String())
	}
	if atomic.LoadInt64(stkCalls) != 1 {
		t.Errorf("expected 1 STK call after allowed retry, got %d", atomic.LoadInt64(stkCalls))
	}
	if err := database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM payments WHERE booking_id = $1", bkg.ID).Scan(&pmtCount); err != nil {
		t.Fatalf("count payments after retry: %v", err)
	}
	if pmtCount != 2 {
		t.Errorf("expected 2 total payment rows (1 failed, 1 new pending), got %d", pmtCount)
	}
}

func TestStartPayment_AfterAdminConfirm_FullConfirmedAndInstalmentReservedFollowNormalRules(t *testing.T) {
	database, handler, adminHandler, stkCalls := setupStartPaymentTestEnv(t, nil)
	ctx := context.Background()

	adminUser := createBookingTestAdmin(ctx, t, database)
	adminCtx := context.WithValue(ctx, httpx.UserKey, &httpx.UserContext{
		ID: adminUser.ID, Role: "admin", Email: adminUser.Email,
	})

	t.Run("full_plan_confirmed_blocks_new_payment", func(t *testing.T) {
		user, event := createBookingTestMemberAndEvent(ctx, t, database, 3000, false)
		_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: event.ID, SeatsHeld: 1})
		ref := testutil.NextBookingRef()
		bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
			Reference: ref, UserID: user.ID, EventID: event.ID, Seats: 1,
			UnitPriceKes: 3000, TotalKes: 3000,
			ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(20 * time.Minute), Valid: true},
			Plan:      "full", TermsVersion: user.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		})
		if err != nil {
			t.Fatalf("create full booking: %v", err)
		}
		pmt, _ := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
			BookingID: bkg.ID, AmountKes: 3000, Phone: *user.Phone,
		})
		reason := payments.FlagReasonVerifyStatement
		_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
			ID: pmt.ID, Status: "flagged", FlaggedReason: &reason,
		})

		rcpt := testutil.NextReceipt10()
		form := url.Values{"receipt": {rcpt}, "amount": {"3000"}}
		req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmt.ID), strings.NewReader(form.Encode())).WithContext(adminCtx)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		adminHandler.ConfirmFlaggedPayment(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("ConfirmFlaggedPayment expected 303, got %d: %s", rec.Code, rec.Body.String())
		}

		bkgAfter, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
		if bkgAfter.Status != "confirmed" {
			t.Fatalf("expected booking status 'confirmed', got %s", bkgAfter.Status)
		}

		beforeSTK := atomic.LoadInt64(stkCalls)
		recPay := postStartPayment(handler, user, bkg.Reference, *user.Phone, nil)
		if recPay.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 Bad Request for already-confirmed booking, got %d: %s", recPay.Code, recPay.Body.String())
		}
		if atomic.LoadInt64(stkCalls) != beforeSTK {
			t.Errorf("expected no STK call for confirmed booking")
		}
	})

	t.Run("instalment_plan_reserved_follows_instalment_rules", func(t *testing.T) {
		user, event := createBookingTestMemberAndEvent(ctx, t, database, 4000, true)
		_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: event.ID, SeatsHeld: 1})
		ref := testutil.NextBookingRef()
		bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
			Reference: ref, UserID: user.ID, EventID: event.ID, Seats: 1,
			UnitPriceKes: 4000, TotalKes: 4000,
			ExpiresAt:    pgtype.Timestamptz{Time: time.Now().Add(20 * time.Minute), Valid: true},
			BalanceDueAt: pgtype.Timestamptz{Time: time.Now().Add(48 * time.Hour), Valid: true},
			Plan:         "instalment", TermsVersion: user.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		})
		if err != nil {
			t.Fatalf("create instalment booking: %v", err)
		}
		pmt, _ := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
			BookingID: bkg.ID, AmountKes: 2000, Phone: *user.Phone,
		})
		reason := payments.FlagReasonVerifyStatement
		_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
			ID: pmt.ID, Status: "flagged", FlaggedReason: &reason,
		})

		rcpt := testutil.NextReceipt10()
		form := url.Values{"receipt": {rcpt}, "amount": {"2000"}}
		req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmt.ID), strings.NewReader(form.Encode())).WithContext(adminCtx)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		adminHandler.ConfirmFlaggedPayment(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("ConfirmFlaggedPayment expected 303, got %d: %s", rec.Code, rec.Body.String())
		}

		bkgAfter, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
		if bkgAfter.Status != "reserved" || bkgAfter.PaidKes != 2000 {
			t.Fatalf("expected booking reserved with PaidKes=2000, got status=%s paid=%d", bkgAfter.Status, bkgAfter.PaidKes)
		}

		// Below-minimum subsequent instalment (KES 200 < min 500) must follow normal instalment rules and fail
		recTooSmall := postStartPayment(handler, user, bkg.Reference, *user.Phone, url.Values{"amount": {"200"}})
		if recTooSmall.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for below-minimum instalment, got %d: %s", recTooSmall.Code, recTooSmall.Body.String())
		}

		// Valid remaining balance payment (KES 2000) starts cleanly
		beforeSTK := atomic.LoadInt64(stkCalls)
		recOk := postStartPayment(handler, user, bkg.Reference, *user.Phone, url.Values{"amount": {"2000"}})
		if recOk.Code != http.StatusOK {
			t.Fatalf("expected 200 OK for valid instalment balance payment, got %d: %s", recOk.Code, recOk.Body.String())
		}
		if atomic.LoadInt64(stkCalls) != beforeSTK+1 {
			t.Errorf("expected 1 STK call for valid balance payment")
		}
	})
}

func TestStartPayment_ConcurrentRequestsCreateAtMostOneLivePayment(t *testing.T) {
	database, handler, _, stkCalls := setupStartPaymentTestEnv(t, nil)
	ctx := context.Background()

	user, event := createBookingTestMemberAndEvent(ctx, t, database, 3000, false)
	_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: event.ID, SeatsHeld: 1})
	ref := testutil.NextBookingRef()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: ref, UserID: user.ID, EventID: event.ID, Seats: 1,
		UnitPriceKes: 3000, TotalKes: 3000,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(20 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: user.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	const n = 5
	startGate := make(chan struct{})
	var wg sync.WaitGroup
	codes := make([]int, n)
	bodies := make([]string, n)

	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startGate
			rec := postStartPayment(handler, user, bkg.Reference, *user.Phone, nil)
			codes[idx] = rec.Code
			bodies[idx] = rec.Body.String()
		}(i)
	}

	close(startGate)
	wg.Wait()

	okCount := 0
	conflictCount := 0
	for i, code := range codes {
		switch code {
		case http.StatusOK:
			okCount++
		case http.StatusConflict:
			conflictCount++
		case http.StatusTooManyRequests:
			// Also safe if rate limit counted before all 5 entered tx, though startGate usually lets all 5 enter tx
		default:
			t.Errorf("goroutine %d unexpected status %d: %s", i, code, bodies[i])
		}
	}

	if okCount != 1 {
		t.Errorf("expected exactly 1 request to win and start payment, got %d (codes=%v)", okCount, codes)
	}
	if conflictCount == 0 {
		t.Errorf("expected losing concurrent requests to receive 409 Conflict (codes=%v)", codes)
	}
	if atomic.LoadInt64(stkCalls) != 1 {
		t.Errorf("expected at most 1 Daraja STK call, got %d", atomic.LoadInt64(stkCalls))
	}

	var liveCount int
	if err := database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM payments WHERE booking_id = $1 AND status IN ('initiated','pending')", bkg.ID).Scan(&liveCount); err != nil {
		t.Fatalf("count live payments: %v", err)
	}
	if liveCount != 1 {
		t.Errorf("expected exactly 1 live payment row in DB, got %d", liveCount)
	}
}

func TestStartPayment_RefusedWhilePendingAfter4999_AndWhenFlagged(t *testing.T) {
	database, handler, _, stkCalls := setupStartPaymentTestEnv(t, nil)
	ctx := context.Background()

	user, event := createBookingTestMemberAndEvent(ctx, t, database, 3000, false)
	_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: event.ID, SeatsHeld: 1})
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: testutil.NextBookingRef(), UserID: user.ID, EventID: event.ID, Seats: 1,
		UnitPriceKes: 3000, TotalKes: 3000,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(20 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: user.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	// First Pay succeeds -> payment is pending
	rec1 := postStartPayment(handler, user, bkg.Reference, *user.Phone, nil)
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected first StartPayment 200 OK, got %d: %s", rec1.Code, rec1.Body.String())
	}

	// Simulate 4999 poll result recorded on pending payment
	pmt, err := database.Queries.GetLatestPaymentForBooking(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get payment: %v", err)
	}
	code4999 := "4999"
	desc4999 := "The transaction is still under processing"
	if err := database.Queries.UpdatePaymentQueryAttempt(ctx, gen.UpdatePaymentQueryAttemptParams{
		ID: pmt.ID, LastQueriedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}, ResultCode: &code4999, ResultDesc: &desc4999,
	}); err != nil {
		t.Fatalf("update query attempt: %v", err)
	}

	// Second Pay click while pending must be refused with 409 and 0 extra STK calls
	rec2 := postStartPayment(handler, user, bkg.Reference, *user.Phone, nil)
	if rec2.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict while pending, got %d: %s", rec2.Code, rec2.Body.String())
	}
	if atomic.LoadInt64(stkCalls) != 1 {
		t.Errorf("expected still 1 STK call, got %d", atomic.LoadInt64(stkCalls))
	}

	// Once flagged as unconfirmed past 10 minutes, second Pay click is still refused
	reason := payments.FlagReasonPendingUnconfirmed
	if _, err := database.Queries.FlagPendingPaymentByID(ctx, gen.FlagPendingPaymentByIDParams{
		ID: pmt.ID, FlaggedReason: &reason, ResultCode: &code4999, ResultDesc: &desc4999,
	}); err != nil {
		t.Fatalf("flag pending payment: %v", err)
	}
	rec3 := postStartPayment(handler, user, bkg.Reference, *user.Phone, nil)
	if rec3.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict while flagged, got %d: %s", rec3.Code, rec3.Body.String())
	}
	if atomic.LoadInt64(stkCalls) != 1 {
		t.Errorf("expected still 1 STK call when flagged, got %d", atomic.LoadInt64(stkCalls))
	}
}

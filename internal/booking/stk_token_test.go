package booking_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/booking"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
)

func TestStartPayment_TokenTimeout_Vs_STKTimeout_And_Counters(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()
	engine := newPolicyEngine(t, database)
	auditSvc := audit.NewService(database.Queries)
	svc := booking.NewService(database)

	var tokenMode atomic.Value
	tokenMode.Store("timeout") // "timeout" or "ok"
	var stkMode atomic.Value
	stkMode.Store("ok") // "ok" or "timeout"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/v1/generate":
			if tokenMode.Load().(string) == "timeout" {
				time.Sleep(120 * time.Millisecond)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"access_token": "fake-oauth-token",
				"expires_in":   "3600",
			})
		case "/mpesa/stkpush/v1/processrequest":
			if stkMode.Load().(string) == "timeout" {
				time.Sleep(120 * time.Millisecond)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"MerchantRequestID":   "MR-FAKE-1",
				"CheckoutRequestID":   "CR-FAKE-" + testutil.NextBookingRef(),
				"ResponseCode":        "0",
				"ResponseDescription": "Success",
				"CustomerMessage":     "Success",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	daraja := payments.NewDarajaClient(&config.Config{
		AppEnv:          "development",
		AppBaseURL:      "https://example.test",
		MpesaEnv:        "sandbox",
		MpesaKey:        "test-key",
		MpesaSecret:     "test-secret",
		MpesaShortcode:  "174379",
		MpesaPasskey:    "test-passkey",
		MpesaTxnType:    "CustomerPayBillOnline",
		MpesaSecretHook: "test-hook",
	})
	daraja.SetBaseURL(srv.URL)
	daraja.SetHTTPClient(&http.Client{Timeout: 40 * time.Millisecond})

	h := booking.NewHandler(svc, database, engine, daraja, auditSvc, nil)

	phone := testutil.NextPhone()
	u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: testutil.NextEmail("stktok"), PasswordHash: "hash", FullName: "STK Tester",
		Phone: &phone, Role: "member", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "STK Token Event", Slug: testutil.NextSlug("stk-tok"), Category: "social",
		StartsAt: time.Now().Add(48 * time.Hour), PriceKes: 1500, Capacity: 20, Status: "published",
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}
	ref := testutil.NextBookingRef()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: ref, UserID: u.ID, EventID: ev.ID, Seats: 1,
		UnitPriceKes: 1500, TotalKes: 1500,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: u.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	callStart := func() *httptest.ResponseRecorder {
		form := url.Values{"phone": {phone}}
		req := withMemberCtx(httptest.NewRequest("POST", "/pay/"+ref+"/start", strings.NewReader(form.Encode())), u)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.StartPayment(rec, req)
		return rec
	}

	listPaymentStatuses := func() []string {
		rows, qErr := database.Pool.Query(ctx, "SELECT status FROM payments WHERE booking_id = $1 ORDER BY created_at ASC", bkg.ID)
		if qErr != nil {
			t.Fatalf("query payments: %v", qErr)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var st string
			if sErr := rows.Scan(&st); sErr != nil {
				t.Fatalf("scan status: %v", sErr)
			}
			out = append(out, st)
		}
		return out
	}

	// 1. Token timeout -> 502 stk_unavailable, payment failed, counters unchanged
	rec1 := callStart()
	if rec1.Code != http.StatusBadGateway || !strings.Contains(rec1.Body.String(), `"stk_unavailable"`) {
		t.Fatalf("expected 502 stk_unavailable on token timeout, got %d: %s", rec1.Code, rec1.Body.String())
	}
	pmts1 := listPaymentStatuses()
	if len(pmts1) != 1 || pmts1[0] != "failed" {
		t.Fatalf("expected 1 failed payment after token timeout, got %+v", pmts1)
	}
	phoneStats, _ := database.Queries.CountRecentSTKPushAttemptsForPhone(ctx, gen.CountRecentSTKPushAttemptsForPhoneParams{
		Phone: phone, CreatedAt: time.Now().Add(-60 * time.Minute),
	})
	if phoneStats.AttemptCount != 0 {
		t.Errorf("expected 0 phone stk_push_attempts after token timeout, got %d", phoneStats.AttemptCount)
	}
	failStats, _ := database.Queries.CountRecentFinalFailedPaymentsForBooking(ctx, gen.CountRecentFinalFailedPaymentsForBookingParams{
		BookingID: bkg.ID, CompletedAt: pgtype.Timestamptz{Time: time.Now().Add(-60 * time.Minute), Valid: true},
	})
	if failStats.FailureCount != 0 {
		t.Errorf("expected 0 booking failure count after token timeout, got %d", failStats.FailureCount)
	}

	// 2. Second Pay tap is NOT 409 and creates a new payment; if STK itself times out after good token, payment stays 'initiated'
	tokenMode.Store("ok")
	stkMode.Store("timeout")
	rec2 := callStart()
	if rec2.Code != http.StatusBadGateway || !strings.Contains(rec2.Body.String(), `"stk_network_error"`) {
		t.Fatalf("expected 502 stk_network_error on STK push timeout, got %d: %s", rec2.Code, rec2.Body.String())
	}
	pmts2 := listPaymentStatuses()
	if len(pmts2) != 2 {
		t.Fatalf("expected 2 payments (failed + initiated), got %d (%+v)", len(pmts2), pmts2)
	}
	hasInitiated := false
	for _, st := range pmts2 {
		if st == "initiated" {
			hasInitiated = true
		}
	}
	if !hasInitiated {
		t.Errorf("expected STK push timeout payment to remain 'initiated', got %+v", pmts2)
	}
}


func TestStartPayment_TokenUnavailable_DoesNotOverwriteMovedPayment(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()
	engine := newPolicyEngine(t, database)
	auditSvc := audit.NewService(database.Queries)
	svc := booking.NewService(database)

	phone := testutil.NextPhone()
	u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: testutil.NextEmail("movedpmt"), PasswordHash: "hash", FullName: "Moved Tester",
		Phone: &phone, Role: "member", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Moved Payment Event", Slug: testutil.NextSlug("moved-pmt"), Category: "social",
		StartsAt: time.Now().Add(48 * time.Hour), PriceKes: 1500, Capacity: 20, Status: "published",
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}
	ref := testutil.NextBookingRef()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: ref, UserID: u.ID, EventID: ev.ID, Seats: 1,
		UnitPriceKes: 1500, TotalKes: 1500,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: u.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/v1/generate" {
			// Simulate the payment moving on concurrently before the token error is handled.
			_, _ = database.Pool.Exec(context.Background(), "UPDATE payments SET status = 'pending' WHERE booking_id = $1 AND status = 'initiated'", bkg.ID)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	daraja := payments.NewDarajaClient(&config.Config{
		AppEnv:          "development",
		AppBaseURL:      "https://example.test",
		MpesaEnv:        "sandbox",
		MpesaKey:        "test-key",
		MpesaSecret:     "test-secret",
		MpesaShortcode:  "174379",
		MpesaPasskey:    "test-passkey",
		MpesaTxnType:    "CustomerPayBillOnline",
		MpesaSecretHook: "test-hook",
	})
	daraja.SetBaseURL(srv.URL)

	h := booking.NewHandler(svc, database, engine, daraja, auditSvc, nil)

	form := url.Values{"phone": {phone}}
	req := withMemberCtx(httptest.NewRequest("POST", "/pay/"+ref+"/start", strings.NewReader(form.Encode())), u)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.StartPayment(rec, req)

	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"stk_unavailable"`) {
		t.Fatalf("expected 502 stk_unavailable, got %d: %s", rec.Code, rec.Body.String())
	}

	var status string
	if err := database.Pool.QueryRow(ctx, "SELECT status FROM payments WHERE booking_id = $1", bkg.ID).Scan(&status); err != nil {
		t.Fatalf("query payment status: %v", err)
	}
	if status != "pending" {
		t.Errorf("expected moved payment status to remain 'pending', got %q", status)
	}

	phoneStats, _ := database.Queries.CountRecentSTKPushAttemptsForPhone(ctx, gen.CountRecentSTKPushAttemptsForPhoneParams{
		Phone: phone, CreatedAt: time.Now().Add(-60 * time.Minute),
	})
	if phoneStats.AttemptCount != 0 {
		t.Errorf("expected stk_push_attempts row deleted even when payment moved on, got %d", phoneStats.AttemptCount)
	}
}

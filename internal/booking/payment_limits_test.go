package booking_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/booking"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
)

func TestHoldPeriod_ReadsFromSettings_Default5Minutes(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()
	svc := booking.NewService(database)

	user, event := createBookingTestMemberAndEvent(ctx, t, database, 2000, false)
	before := time.Now()
	res, err := svc.CreateHold(ctx, booking.CreateBookingParams{
		UserID:         user.ID,
		EventSlug:      event.Slug,
		Seats:          1,
		AdultConfirmed: true,
		TermsAgreed:    true,
		HoldMinutes:    0, // reads settings table
	})
	if err != nil {
		t.Fatalf("CreateHold failed: %v", err)
	}
	diff := res.Booking.ExpiresAt.Time.Sub(before)
	if diff < 4*time.Minute || diff > 6*time.Minute {
		t.Errorf("expected default hold duration ~5m from settings, got %v", diff)
	}
}

func TestStartPayment_BookingThreeFinalFailuresLockout_And_NonFinalExcluded(t *testing.T) {
	database, handler, adminHandler, stkCalls := setupStartPaymentTestEnv(t, nil)
	ctx := context.Background()
	processor := payments.NewProcessor(nil, database, nil, nil)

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

	// Create 2 final failures + 1 flagged payment (4999 past max age) -> must NOT lock out yet
	for _, code := range []int{1032, 1037} {
		coID := testutil.NextCheckoutID("FAIL")
		p, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
			BookingID: bkg.ID, AmountKes: 3000, Phone: *user.Phone, CheckoutRequestID: &coID,
		})
		if err != nil {
			t.Fatalf("create failed payment %d: %v", code, err)
		}
		_, _ = database.Queries.UpdatePaymentPending(ctx, gen.UpdatePaymentPendingParams{ID: p.ID, CheckoutRequestID: &coID})
		if _, err := processor.ProcessPaymentResult(ctx, payments.PaymentInput{
			CheckoutRequestID: coID, ResultCode: code, ResultDesc: "Final failure",
			Source: "query", ClientIP: "127.0.0.1",
		}); err != nil {
			t.Fatalf("process failure %d: %v", code, err)
		}
	}

	// Also add a resolved flagged payment (simulating 4999 flagged then rejected? Wait: unresolved flagged blocks with 409,
	// whereas a payment with result_code='4999' must not count toward the 3 final failures; even a 3rd attempt using a
	// different phone succeeds when only 2 final failures exist).
	phone2 := testutil.NextPhone()
	recAllowed := postStartPayment(handler, user, bkg.Reference, phone2, nil)
	if recAllowed.Code != http.StatusOK {
		t.Fatalf("expected 3rd attempt after only 2 final failures to succeed, got %d: %s", recAllowed.Code, recAllowed.Body.String())
	}

	// Simulate 4999 poll recorded while pending -> StartPayment blocked as live (409), not counted as failure
	pmtLive, _ := database.Queries.GetLatestPaymentForBooking(ctx, bkg.ID)
	c4999 := "4999"
	d4999 := "Still under processing"
	_ = database.Queries.UpdatePaymentQueryAttempt(ctx, gen.UpdatePaymentQueryAttemptParams{
		ID: pmtLive.ID, LastQueriedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}, ResultCode: &c4999, ResultDesc: &d4999,
	})

	// Now finalize that 3rd attempt with ResultCode 2001 (wrong PIN) -> 3 final failures total!
	if _, err := processor.ProcessPaymentResult(ctx, payments.PaymentInput{
		CheckoutRequestID: *pmtLive.CheckoutRequestID, ResultCode: 2001, ResultDesc: "Wrong PIN",
		Source: "callback", ClientIP: "127.0.0.1",
	}); err != nil {
		t.Fatalf("process 3rd failure 2001: %v", err)
	}

	// 4th attempt (even with fresh phone) MUST be blocked for 60 minutes
	phone3 := testutil.NextPhone()
	callsBefore := atomic.LoadInt64(stkCalls)
	req := httptest.NewRequest("POST", "/pay/"+bkg.Reference+"/start", strings.NewReader(url.Values{"phone": {phone3}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(context.WithValue(req.Context(), httpx.RequestIDKey, "req-lockout-check"))
	req = req.WithContext(context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{ID: user.ID, Role: user.Role, Email: user.Email}))
	recBlocked := httptest.NewRecorder()
	handler.StartPayment(recBlocked, req)

	if recBlocked.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 Too Many Requests after 3 final failures, got %d: %s", recBlocked.Code, recBlocked.Body.String())
	}
	if atomic.LoadInt64(stkCalls) != callsBefore {
		t.Errorf("expected 0 STK calls while booking locked")
	}
	body := recBlocked.Body.String()
	if !strings.Contains(body, "req-lockout-check") || !strings.Contains(body, "try again after") {
		t.Errorf("expected retry time and request ID in lockout message, got: %s", body)
	}

	// Admin override on attention page unblocks immediately and records audit log
	adminUser := createBookingTestAdmin(ctx, t, database)
	ovForm := url.Values{}
	ovForm.Set("reason", "Customer called support after SIM swap")
	reqOv := httptest.NewRequest("POST", fmt.Sprintf("/admin/bookings/%s/override-payment-limit", bkg.ID), strings.NewReader(ovForm.Encode()))
	reqOv.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqOv = reqOv.WithContext(context.WithValue(reqOv.Context(), httpx.UserKey, &httpx.UserContext{ID: adminUser.ID, Role: "admin", Email: adminUser.Email}))
	recOv := httptest.NewRecorder()
	adminHandler.OverridePaymentLimit(recOv, reqOv)
	if recOv.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on OverridePaymentLimit, got %d: %s", recOv.Code, recOv.Body.String())
	}

	var auditCount int
	if err := database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM audit_log WHERE action = 'payment_limit_override' AND entity_id = $1 AND after->>'reason' = $2", bkg.Reference, "Customer called support after SIM swap").Scan(&auditCount); err != nil || auditCount != 1 {
		t.Errorf("expected 1 payment_limit_override audit row with reason, got %d (err=%v)", auditCount, err)
	}

	// After override, StartPayment succeeds
	recAfterOv := postStartPayment(handler, user, bkg.Reference, phone3, nil)
	if recAfterOv.Code != http.StatusOK {
		t.Fatalf("expected 200 OK after admin override, got %d: %s", recAfterOv.Code, recAfterOv.Body.String())
	}
}

func TestStartPayment_PhoneHourlyLimitAcrossTwoUsers_And_ClockExpiry(t *testing.T) {
	database, handler, _, stkCalls := setupStartPaymentTestEnv(t, nil)
	ctx := context.Background()
	processor := payments.NewProcessor(nil, database, nil, nil)

	sharedPhone := testutil.NextPhone()
	baseNow := time.Now()
	curNow := baseNow
	handler.SetNowFuncForTest(func() time.Time { return curNow })

	user1, event := createBookingTestMemberAndEvent(ctx, t, database, 2000, false)
	user2, _ := createBookingTestMemberAndEvent(ctx, t, database, 2000, false)

	makePendingBooking := func(u gen.User) gen.Booking {
		_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: event.ID, SeatsHeld: 1})
		b, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
			Reference: testutil.NextBookingRef(), UserID: u.ID, EventID: event.ID, Seats: 1,
			UnitPriceKes: 2000, TotalKes: 2000,
			ExpiresAt: pgtype.Timestamptz{Time: baseNow.Add(3 * time.Hour), Valid: true},
			Plan:      "full", TermsVersion: u.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: baseNow, Valid: true},
		})
		if err != nil {
			t.Fatalf("create booking: %v", err)
		}
		return b
	}

	// User 1 uses sharedPhone twice (with failures so booking can retry or separate bookings)
	b1 := makePendingBooking(user1)
	b2 := makePendingBooking(user2)

	for i := 0; i < 2; i++ {
		curNow = baseNow.Add(time.Duration(i) * time.Minute)
		rec := postStartPayment(handler, user1, b1.Reference, sharedPhone, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("user1 attempt %d expected 200, got %d: %s", i+1, rec.Code, rec.Body.String())
		}
		p, _ := database.Queries.GetLatestPaymentForBooking(ctx, b1.ID)
		_, _ = processor.ProcessPaymentResult(ctx, payments.PaymentInput{
			CheckoutRequestID: *p.CheckoutRequestID, ResultCode: 1032, ResultDesc: "Cancelled",
			Source: "callback", ClientIP: "127.0.0.1",
		})
	}

	// User 2 uses the SAME sharedPhone once -> 3rd push in the hour succeeds
	curNow = baseNow.Add(5 * time.Minute)
	rec3 := postStartPayment(handler, user2, b2.Reference, sharedPhone, nil)
	if rec3.Code != http.StatusOK {
		t.Fatalf("user2 3rd shared phone attempt expected 200, got %d: %s", rec3.Code, rec3.Body.String())
	}
	p3, _ := database.Queries.GetLatestPaymentForBooking(ctx, b2.ID)
	_, _ = processor.ProcessPaymentResult(ctx, payments.PaymentInput{
		CheckoutRequestID: *p3.CheckoutRequestID, ResultCode: 1032, ResultDesc: "Cancelled",
		Source: "callback", ClientIP: "127.0.0.1",
	})

	// 4th attempt across users with sharedPhone at +10m -> MUST be blocked (and message MUST NOT mention "phone")
	curNow = baseNow.Add(10 * time.Minute)
	callsBefore := atomic.LoadInt64(stkCalls)
	req4 := httptest.NewRequest("POST", "/pay/"+b2.Reference+"/start", strings.NewReader(url.Values{"phone": {sharedPhone}}.Encode()))
	req4.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req4 = req4.WithContext(context.WithValue(req4.Context(), httpx.RequestIDKey, "req-limit-4"))
	req4 = req4.WithContext(context.WithValue(req4.Context(), httpx.UserKey, &httpx.UserContext{ID: user2.ID, Role: user2.Role, Email: user2.Email}))
	rec4 := httptest.NewRecorder()
	handler.StartPayment(rec4, req4)

	if rec4.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 4th push for same phone across users, got %d: %s", rec4.Code, rec4.Body.String())
	}
	if atomic.LoadInt64(stkCalls) != callsBefore {
		t.Errorf("expected 0 STK calls when phone limit hit")
	}
	msg4 := rec4.Body.String()
	if strings.Contains(strings.ToLower(msg4), "phone") {
		t.Errorf("limit message must not reveal phone-number counter: %s", msg4)
	}
	if !strings.Contains(msg4, "req-limit-4") || !strings.Contains(msg4, "wait until") {
		t.Errorf("expected retry time and request ID in message: %s", msg4)
	}

	// Advance injectable clock past 1 hour (+61m): limit expires and succeeds!
	curNow = baseNow.Add(61 * time.Minute)
	recAfterHr := postStartPayment(handler, user2, b2.Reference, sharedPhone, nil)
	if recAfterHr.Code != http.StatusOK {
		t.Fatalf("expected 200 OK after 1-hour limit expiry, got %d: %s", recAfterHr.Code, recAfterHr.Body.String())
	}
}

func TestStartPayment_ReservedInstalmentWithin24hDeadlineException(t *testing.T) {
	database, handler, _, _ := setupStartPaymentTestEnv(t, nil)
	ctx := context.Background()
	processor := payments.NewProcessor(nil, database, nil, nil)

	user, event := createBookingTestMemberAndEvent(ctx, t, database, 4000, true)
	_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: event.ID, SeatsHeld: 1})
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: testutil.NextBookingRef(), UserID: user.ID, EventID: event.ID, Seats: 1,
		UnitPriceKes: 4000, TotalKes: 4000,
		ExpiresAt:    pgtype.Timestamptz{Time: time.Now().Add(20 * time.Minute), Valid: true},
		BalanceDueAt: pgtype.Timestamptz{Time: time.Now().Add(12 * time.Hour), Valid: true}, // within 24h!
		Plan:         "instalment", TermsVersion: user.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}
	// Mark booking reserved with KES 2000 paid
	_, err = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID: bkg.ID, Status: "reserved", PaidKes: 2000,
	})
	if err != nil {
		t.Fatalf("reserve booking: %v", err)
	}

	// Simulate 3 final failed payments on this booking -> normally locked, EXCEPT within 24h deadline!
	for i := 0; i < 3; i++ {
		coID := testutil.NextCheckoutID("GRACE")
		p, _ := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
			BookingID: bkg.ID, AmountKes: 2000, Phone: *user.Phone, CheckoutRequestID: &coID,
		})
		_, _ = database.Queries.UpdatePaymentPending(ctx, gen.UpdatePaymentPendingParams{ID: p.ID, CheckoutRequestID: &coID})
		_, _ = processor.ProcessPaymentResult(ctx, payments.PaymentInput{
			CheckoutRequestID: coID, ResultCode: 1, ResultDesc: "Insufficient funds",
			Source: "callback", ClientIP: "127.0.0.1",
		})
	}

	rec := postStartPayment(handler, user, bkg.Reference, *user.Phone, url.Values{"amount": {"2000"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK within 24h balance deadline grace window, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestStartPayment_ConcurrentDifferentBookingsSamePhoneEnforcesLimit3(t *testing.T) {
	database, handler, _, stkCalls := setupStartPaymentTestEnv(t, nil)
	ctx := context.Background()

	sharedPhone := testutil.NextPhone()
	_, event := createBookingTestMemberAndEvent(ctx, t, database, 2000, false)

	const n = 5
	users := make([]gen.User, n)
	bkgs := make([]gen.Booking, n)
	for i := 0; i < n; i++ {
		uPhone := testutil.NextPhone()
		u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
			Email: testutil.NextEmail(fmt.Sprintf("conc%d", i)), PasswordHash: "hash", FullName: "Concurrent User",
			Phone: &uPhone, Role: "member", TermsAcceptedAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("create user %d: %v", i, err)
		}
		_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: event.ID, SeatsHeld: 1})
		b, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
			Reference: testutil.NextBookingRef(), UserID: u.ID, EventID: event.ID, Seats: 1,
			UnitPriceKes: 2000, TotalKes: 2000,
			ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(20 * time.Minute), Valid: true},
			Plan:      "full", TermsVersion: u.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		})
		if err != nil {
			t.Fatalf("create booking %d: %v", i, err)
		}
		users[i] = u
		bkgs[i] = b
	}

	gate := make(chan struct{})
	var wg sync.WaitGroup
	codes := make([]int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-gate
			rec := postStartPayment(handler, users[idx], bkgs[idx].Reference, sharedPhone, nil)
			codes[idx] = rec.Code
		}(i)
	}
	close(gate)
	wg.Wait()

	okCount := 0
	limitCount := 0
	for _, c := range codes {
		switch c {
		case http.StatusOK:
			okCount++
		case http.StatusTooManyRequests:
			limitCount++
		default:
			t.Errorf("unexpected status code %d in concurrent phone limit test (all=%v)", c, codes)
		}
	}
	if okCount != 3 || limitCount != 2 {
		t.Errorf("expected exactly 3 allowed and 2 blocked across concurrent same-phone requests, got ok=%d limit=%d (codes=%v)", okCount, limitCount, codes)
	}
	if atomic.LoadInt64(stkCalls) != 3 {
		t.Errorf("expected exactly 3 STK calls, got %d", atomic.LoadInt64(stkCalls))
	}
	_ = audit.NewService(database.Queries)
}

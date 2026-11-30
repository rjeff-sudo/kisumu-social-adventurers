package admin_test

import (
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/admin"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/booking"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
)

func TestRejectFlaggedPayment_UnblocksHoldExpiry(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	auditSvc := audit.NewService(database.Queries)
	adminHandler := admin.NewHandler(database, nil, auditSvc, nil, nil)
	adminUser := createTestAdminUser(ctx, t, database)
	memberUser := createTestMemberUser(ctx, t, database)

	randInt := rand.Intn(1000000)
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Reject Test Event %d", randInt),
		Slug:         fmt.Sprintf("reject-test-event-%d", randInt),
		Category:     "social",
		LocationName: "Kisumu Port",
		MeetingPoint: "Pier",
		PriceKes:     3000,
		Capacity:     20,
		StartsAt:     time.Now().Add(7 * 24 * time.Hour),
		Status:       "published",
		CreatedBy:    pgtype.UUID{Bytes: adminUser.ID, Valid: true},
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	_, err = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{
		ID:        event.ID,
		SeatsHeld: 2,
	})
	if err != nil {
		t.Fatalf("hold seats: %v", err)
	}

	ref, _ := booking.GenerateReference()
	expiredAt := time.Now().Add(-10 * time.Minute)
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          memberUser.ID,
		EventID:         event.ID,
		Seats:           2,
		UnitPriceKes:    3000,
		TotalKes:        6000,
		ExpiresAt:       pgtype.Timestamptz{Time: expiredAt, Valid: true},
		Plan:            "full",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	// Flagged payment
	flagReason := "verify in the M-Pesa statement"
	checkoutID := fmt.Sprintf("ws_CO_REJ_%d", randInt)
	pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         bkg.ID,
		AmountKes:         6000,
		Phone:             *memberUser.Phone,
		CheckoutRequestID: &checkoutID,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}
	_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:            pmt.ID,
		Status:        "flagged",
		FlaggedReason: &flagReason,
	})
	if err != nil {
		t.Fatalf("update payment flagged: %v", err)
	}

	// 1. Verify that while flagged, ExpireHeldBookings ignores this booking
	expiredBefore, err := database.Queries.ExpireHeldBookings(ctx)
	if err != nil {
		t.Fatalf("ExpireHeldBookings failed: %v", err)
	}
	for _, eb := range expiredBefore {
		if eb.ID == bkg.ID {
			t.Fatalf("expected booking %s to be blocked by flagged payment, but was expired", bkg.ID)
		}
	}

	// 2. Admin rejects the flagged payment
	form := url.Values{}
	form.Set("reason", "Customer never sent payment after 24h")

	req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/reject", pmt.ID), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.RejectFlaggedPayment(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Verify payment is failed and resolved
	pmtCheck, err := database.Queries.GetPaymentByID(ctx, pmt.ID)
	if err != nil {
		t.Fatalf("get payment: %v", err)
	}
	if pmtCheck.Status != "failed" {
		t.Errorf("expected payment status 'failed', got '%s'", pmtCheck.Status)
	}
	if !pmtCheck.ResolvedAt.Valid {
		t.Errorf("expected resolved_at to be valid")
	}
	if pmtCheck.ResolutionNote == nil || *pmtCheck.ResolutionNote != "Customer never sent payment after 24h" {
		t.Errorf("expected resolution note to match, got %v", pmtCheck.ResolutionNote)
	}

	// 4. Verify booking hold was expired and seats released
	bkgCheck, err := database.Queries.GetBookingByID(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get booking: %v", err)
	}
	if bkgCheck.Status != "expired" {
		t.Errorf("expected booking to be 'expired' after unblocking, got '%s'", bkgCheck.Status)
	}

	evCheck, _ := database.Queries.GetEventByID(ctx, event.ID)
	if evCheck.SeatsHeld != 0 {
		t.Errorf("expected 0 seats held after expiry, got %d", evCheck.SeatsHeld)
	}
}

func TestRejectPayment_StaleInitiatedWithNoCheckoutID(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	auditSvc := audit.NewService(database.Queries)
	adminHandler := admin.NewHandler(database, nil, auditSvc, nil, nil)
	adminUser := createTestAdminUser(ctx, t, database)
	memberUser := createTestMemberUser(ctx, t, database)

	randInt := rand.Intn(1000000)
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Stale Initiated Event %d", randInt),
		Slug:         fmt.Sprintf("stale-initiated-event-%d", randInt),
		Category:     "social",
		LocationName: "Kisumu Port",
		MeetingPoint: "Pier",
		PriceKes:     2000,
		Capacity:     10,
		StartsAt:     time.Now().Add(7 * 24 * time.Hour),
		Status:       "published",
		CreatedBy:    pgtype.UUID{Bytes: adminUser.ID, Valid: true},
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	ref, _ := booking.GenerateReference()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          memberUser.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    2000,
		TotalKes:        2000,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(30 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	// Initiated payment with NO checkout ID
	pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         bkg.ID,
		AmountKes:         2000,
		Phone:             *memberUser.Phone,
		CheckoutRequestID: nil,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}

	// Verify that unique index prevents another live payment attempt
	_, err = database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg.ID,
		AmountKes: 2000,
		Phone:     *memberUser.Phone,
	})
	if err == nil {
		t.Fatalf("expected create payment to fail due to payments_one_live_per_booking")
	}

	// Admin rejects the stale initiated payment
	req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/reject", pmt.ID), strings.NewReader("reason=Daraja+never+dispatched+STK"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.RejectFlaggedPayment(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect, got %d: %s", rec.Code, rec.Body.String())
	}

	pmtCheck, _ := database.Queries.GetPaymentByID(ctx, pmt.ID)
	if pmtCheck.Status != "failed" {
		t.Errorf("expected status 'failed', got '%s'", pmtCheck.Status)
	}

	// Now another payment attempt can be created cleanly
	newCheckoutID := fmt.Sprintf("ws_CO_NEW_%d", randInt)
	newPmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         bkg.ID,
		AmountKes:         2000,
		Phone:             *memberUser.Phone,
		CheckoutRequestID: &newCheckoutID,
	})
	if err != nil {
		t.Fatalf("failed to create new payment after rejecting stale payment: %v", err)
	}
	if newPmt.Status != "initiated" {
		t.Errorf("expected new payment status 'initiated', got '%s'", newPmt.Status)
	}
}

func TestLatePaymentArrivingAfterAdminReject_ExpiredBookingQueuesRefund(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	auditSvc := audit.NewService(database.Queries)
	adminHandler := admin.NewHandler(database, nil, auditSvc, nil, nil)
	processor := payments.NewProcessor(nil, database, auditSvc, nil)

	adminUser := createTestAdminUser(ctx, t, database)
	memberUser := createTestMemberUser(ctx, t, database)

	randInt := rand.Intn(1000000)
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Late Payment Event %d", randInt),
		Slug:         fmt.Sprintf("late-payment-event-%d", randInt),
		Category:     "social",
		LocationName: "Kisumu Port",
		MeetingPoint: "Pier",
		PriceKes:     5000,
		Capacity:     10,
		StartsAt:     time.Now().Add(7 * 24 * time.Hour),
		Status:       "published",
		CreatedBy:    pgtype.UUID{Bytes: adminUser.ID, Valid: true},
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: event.ID, SeatsHeld: 1})

	ref, _ := booking.GenerateReference()
	expiredAt := time.Now().Add(-20 * time.Minute)
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          memberUser.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    5000,
		TotalKes:        5000,
		ExpiresAt:       pgtype.Timestamptz{Time: expiredAt, Valid: true},
		Plan:            "full",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	checkoutID := fmt.Sprintf("ws_CO_LATE_%d", randInt)
	flagReason := "verify in the M-Pesa statement"
	pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         bkg.ID,
		AmountKes:         5000,
		Phone:             *memberUser.Phone,
		CheckoutRequestID: &checkoutID,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}
	_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:            pmt.ID,
		Status:        "flagged",
		FlaggedReason: &flagReason,
	})

	// Admin rejects payment -> payment becomes failed, booking hold expires
	req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/reject", pmt.ID), strings.NewReader("reason=Payment+timed+out"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()
	adminHandler.RejectFlaggedPayment(rec, req)

	bkgAfterReject, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
	if bkgAfterReject.Status != "expired" {
		t.Fatalf("expected booking to be 'expired', got '%s'", bkgAfterReject.Status)
	}

	// Now a real M-Pesa success callback arrives for this checkoutID!
	realReceipt := fmt.Sprintf("REAL%d", randInt%100000)
	input := payments.PaymentInput{
		CheckoutRequestID: checkoutID,
		ResultCode:        0,
		ResultDesc:        "The service request is processed successfully.",
		MpesaReceipt:      realReceipt,
		AmountPaid:        5000,
		PhonePaid:         *memberUser.Phone,
		TransactionAt:     time.Now(),
		Source:            "callback",
	}

	result, err := processor.ProcessPaymentResult(ctx, input)
	if err != nil {
		t.Fatalf("ProcessPaymentResult failed: %v", err)
	}
	if result != payments.ResultApplied {
		t.Errorf("expected result 'applied', got '%s'", result)
	}

	// Verify payment is now 'succeeded' with real receipt
	pmtAfterCallback, _ := database.Queries.GetPaymentByID(ctx, pmt.ID)
	if pmtAfterCallback.Status != "succeeded" {
		t.Errorf("expected payment status 'succeeded', got '%s'", pmtAfterCallback.Status)
	}
	if pmtAfterCallback.MpesaReceipt == nil || *pmtAfterCallback.MpesaReceipt != realReceipt {
		t.Errorf("expected receipt '%s', got %v", realReceipt, pmtAfterCallback.MpesaReceipt)
	}
	if pmtAfterCallback.FlaggedReason == nil || *pmtAfterCallback.FlaggedReason != "duplicate_or_overpayment" {
		t.Errorf("expected flagged_reason 'duplicate_or_overpayment', got %v", pmtAfterCallback.FlaggedReason)
	}

	// Verify booking was NOT reactivated (remains 'expired')
	bkgAfterCallback, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
	if bkgAfterCallback.Status != "expired" {
		t.Errorf("expected booking to remain 'expired', got '%s'", bkgAfterCallback.Status)
	}

	// Verify NO tickets were issued
	tickets, _ := database.Queries.GetTicketsForBooking(ctx, bkg.ID)
	if len(tickets) != 0 {
		t.Errorf("expected 0 tickets for expired booking, got %d", len(tickets))
	}

	// Verify refund was queued for admin review
	refunds, err := database.Queries.GetRefundsForBooking(ctx, bkg.ID)
	if err != nil || len(refunds) == 0 {
		t.Fatalf("failed to find queued refund: %v", err)
	}
	if refunds[0].AmountKes != 5000 {
		t.Errorf("expected refund amount 5000, got %d", refunds[0].AmountKes)
	}
	if refunds[0].Status != "due" {
		t.Errorf("expected refund status 'due', got '%s'", refunds[0].Status)
	}
}

func TestLatePaymentArrivingAfterAdminReject_ActiveBookingConfirmed(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	auditSvc := audit.NewService(database.Queries)
	adminHandler := admin.NewHandler(database, nil, auditSvc, nil, nil)
	processor := payments.NewProcessor(nil, database, auditSvc, nil)

	adminUser := createTestAdminUser(ctx, t, database)
	memberUser := createTestMemberUser(ctx, t, database)

	randInt := rand.Intn(1000000)
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Active Late Payment Event %d", randInt),
		Slug:         fmt.Sprintf("active-late-event-%d", randInt),
		Category:     "social",
		LocationName: "Kisumu Port",
		MeetingPoint: "Pier",
		PriceKes:     4000,
		Capacity:     10,
		StartsAt:     time.Now().Add(7 * 24 * time.Hour),
		Status:       "published",
		CreatedBy:    pgtype.UUID{Bytes: adminUser.ID, Valid: true},
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: event.ID, SeatsHeld: 1})

	ref, _ := booking.GenerateReference()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          memberUser.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    4000,
		TotalKes:        4000,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(30 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	checkoutID := fmt.Sprintf("ws_CO_ACTIVE_%d", randInt)
	flagReason := "verify in the M-Pesa statement"
	pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         bkg.ID,
		AmountKes:         4000,
		Phone:             *memberUser.Phone,
		CheckoutRequestID: &checkoutID,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}
	_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:            pmt.ID,
		Status:        "flagged",
		FlaggedReason: &flagReason,
	})

	// Admin rejects payment mistakenly
	req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/reject", pmt.ID), strings.NewReader("reason=Mistaken+rejection"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()
	adminHandler.RejectFlaggedPayment(rec, req)

	// Booking is still pending_payment because hold has not expired
	bkgAfterReject, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
	if bkgAfterReject.Status != "pending_payment" {
		t.Fatalf("expected booking to remain 'pending_payment', got '%s'", bkgAfterReject.Status)
	}

	// Now real callback arrives
	realReceipt := fmt.Sprintf("ACTREAL%d", randInt%100000)
	input := payments.PaymentInput{
		CheckoutRequestID: checkoutID,
		ResultCode:        0,
		ResultDesc:        "The service request is processed successfully.",
		MpesaReceipt:      realReceipt,
		AmountPaid:        4000,
		PhonePaid:         *memberUser.Phone,
		TransactionAt:     time.Now(),
		Source:            "callback",
	}

	result, err := processor.ProcessPaymentResult(ctx, input)
	if err != nil {
		t.Fatalf("ProcessPaymentResult failed: %v", err)
	}
	if result != payments.ResultApplied {
		t.Errorf("expected result 'applied', got '%s'", result)
	}

	// Verify payment succeeded with real receipt
	pmtAfterCallback, _ := database.Queries.GetPaymentByID(ctx, pmt.ID)
	if pmtAfterCallback.Status != "succeeded" {
		t.Errorf("expected payment status 'succeeded', got '%s'", pmtAfterCallback.Status)
	}

	// Verify booking was confirmed and tickets issued
	bkgAfterCallback, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
	if bkgAfterCallback.Status != "confirmed" {
		t.Errorf("expected booking 'confirmed', got '%s'", bkgAfterCallback.Status)
	}
	if bkgAfterCallback.PaidKes != 4000 {
		t.Errorf("expected paid_kes 4000, got %d", bkgAfterCallback.PaidKes)
	}

	tickets, _ := database.Queries.GetTicketsForBooking(ctx, bkg.ID)
	if len(tickets) != 1 {
		t.Errorf("expected 1 ticket issued, got %d", len(tickets))
	}
}

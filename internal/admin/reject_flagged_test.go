package admin_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/admin"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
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

	randInt := int(testutil.NextSeq())
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Reject Test Event %d", randInt),
		Slug:         testutil.NextSlug("reject-test-event"),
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

	ref := testutil.NextBookingRef()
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
	form.Set("statement_confirm", "I checked the M-Pesa statement and no money was received")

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

	randInt := int(testutil.NextSeq())
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Stale Initiated Event %d", randInt),
		Slug:         testutil.NextSlug("stale-initiated-event"),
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

	ref := testutil.NextBookingRef()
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

	randInt := int(testutil.NextSeq())
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Late Payment Event %d", randInt),
		Slug:         testutil.NextSlug("late-payment-event"),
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

	ref := testutil.NextBookingRef()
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
	form := url.Values{}
	form.Set("reason", "Payment timed out")
	form.Set("statement_confirm", "I checked the M-Pesa statement and no money was received")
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

	randInt := int(testutil.NextSeq())
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Active Late Payment Event %d", randInt),
		Slug:         testutil.NextSlug("active-late-event"),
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

	ref := testutil.NextBookingRef()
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
	form := url.Values{}
	form.Set("reason", "Mistaken rejection")
	form.Set("statement_confirm", "I checked the M-Pesa statement and no money was received")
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

func TestRejectFlaggedPayment_QuerySuccessRequiresConfirmationAndLeavesTransactionAtNull(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	auditSvc := audit.NewService(database.Queries)
	adminHandler := admin.NewHandler(database, nil, auditSvc, nil, nil)
	adminUser := createTestAdminUser(ctx, t, database)
	memberUser := createTestMemberUser(ctx, t, database)

	randInt := int(testutil.NextSeq())
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Query Success Reject Event %d", randInt),
		Slug:         testutil.NextSlug("query-success-reject"),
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
	_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: event.ID, SeatsHeld: 2})

	ref := testutil.NextBookingRef()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          memberUser.ID,
		EventID:         event.ID,
		Seats:           2,
		UnitPriceKes:    3000,
		TotalKes:        6000,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(-10 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	checkoutID := fmt.Sprintf("ws_CO_QS_%d", randInt)
	flagReason := payments.FlagReasonVerifyStatement
	pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         bkg.ID,
		AmountKes:         6000,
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

	ctxWithUser := context.WithValue(context.Background(), httpx.UserKey, &httpx.UserContext{
		ID: adminUser.ID, Role: "admin", Email: adminUser.Email,
	})

	// 1. Missing typed reason fails cleanly and changes nothing
	reqNoReason := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/reject", pmt.ID), strings.NewReader("statement_confirm=I+checked+the+M-Pesa+statement+and+no+money+was+received"))
	reqNoReason.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqNoReason = reqNoReason.WithContext(ctxWithUser)
	recNoReason := httptest.NewRecorder()
	adminHandler.RejectFlaggedPayment(recNoReason, reqNoReason)
	if recNoReason.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when reason is blank, got %d: %s", recNoReason.Code, recNoReason.Body.String())
	}

	// 2. Rejecting query-success payment WITHOUT explicit statement confirmation fails and changes nothing
	formNoConfirm := url.Values{}
	formNoConfirm.Set("reason", "Tried rejecting without statement check")
	reqNoConfirm := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/reject", pmt.ID), strings.NewReader(formNoConfirm.Encode()))
	reqNoConfirm.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqNoConfirm = reqNoConfirm.WithContext(ctxWithUser)
	recNoConfirm := httptest.NewRecorder()
	adminHandler.RejectFlaggedPayment(recNoConfirm, reqNoConfirm)

	if recNoConfirm.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request when query-success confirmation is missing, got %d: %s", recNoConfirm.Code, recNoConfirm.Body.String())
	}

	// Verify nothing changed
	pmtCheck1, _ := database.Queries.GetPaymentByID(ctx, pmt.ID)
	if pmtCheck1.Status != "flagged" || pmtCheck1.ResolvedAt.Valid {
		t.Errorf("expected payment to remain unresolved flagged, got status=%s resolved_at=%v", pmtCheck1.Status, pmtCheck1.ResolvedAt)
	}
	bkgCheck1, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
	if bkgCheck1.Status != "pending_payment" {
		t.Errorf("expected booking to remain pending_payment, got %s", bkgCheck1.Status)
	}
	evCheck1, _ := database.Queries.GetEventByID(ctx, event.ID)
	if evCheck1.SeatsHeld != 2 {
		t.Errorf("expected seats_held 2 unchanged, got %d", evCheck1.SeatsHeld)
	}

	// 3. Rejecting WITH typed reason + exact confirmation succeeds, leaves TransactionAt NULL, and writes audit log
	formOk := url.Values{}
	formOk.Set("reason", "Verified M-Pesa statement shows zero credit")
	formOk.Set("statement_confirm", "I checked the M-Pesa statement and no money was received")
	reqOk := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/reject", pmt.ID), strings.NewReader(formOk.Encode()))
	reqOk.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqOk = reqOk.WithContext(ctxWithUser)
	recOk := httptest.NewRecorder()
	adminHandler.RejectFlaggedPayment(recOk, reqOk)

	if recOk.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect with confirmation, got %d: %s", recOk.Code, recOk.Body.String())
	}

	pmtCheck2, _ := database.Queries.GetPaymentByID(ctx, pmt.ID)
	if pmtCheck2.Status != "failed" {
		t.Errorf("expected payment status 'failed', got %s", pmtCheck2.Status)
	}
	if pmtCheck2.TransactionAt.Valid {
		t.Errorf("expected TransactionAt to remain NULL on rejected/failed payment, got %v", pmtCheck2.TransactionAt.Time)
	}

	logs, _ := database.Queries.ListAuditLogs(ctx, gen.ListAuditLogsParams{Limit: 10, Offset: 0})
	foundAudit := false
	for _, l := range logs {
		if l.Action == "reject_flagged_payment" && l.EntityID == pmt.ID.String() {
			foundAudit = true
			break
		}
	}
	if !foundAudit {
		t.Errorf("expected audit log entry for reject_flagged_payment")
	}
}

func TestRejectFlaggedPayment_PendingUnconfirmedRequiresStatementConfirmation(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()

	auditSvc := audit.NewService(database.Queries)
	adminHandler := admin.NewHandler(database, nil, auditSvc, nil, nil)
	adminUser := createTestAdminUser(ctx, t, database)
	memberUser := createTestMemberUser(ctx, t, database)

	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: fmt.Sprintf("Unconfirmed Reject Event %d", testutil.NextSeq()), Slug: testutil.NextSlug("unconfirmed-reject"),
		Category: "social", LocationName: "Kisumu Port", MeetingPoint: "Pier", PriceKes: 3000, Capacity: 20,
		StartsAt: time.Now().Add(7 * 24 * time.Hour), Status: "published",
		CreatedBy: pgtype.UUID{Bytes: adminUser.ID, Valid: true},
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}
	_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: event.ID, SeatsHeld: 1})
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: testutil.NextBookingRef(), UserID: memberUser.ID, EventID: event.ID, Seats: 1,
		UnitPriceKes: 3000, TotalKes: 3000,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		Plan: "full", TermsVersion: memberUser.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}
	coID := testutil.NextCheckoutID("UNCONF")
	pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg.ID, AmountKes: 3000, Phone: *memberUser.Phone, CheckoutRequestID: &coID,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}
	flagReason := payments.FlagReasonPendingUnconfirmed
	_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID: pmt.ID, Status: "flagged", FlaggedReason: &flagReason,
	})

	ctxWithUser := context.WithValue(context.Background(), httpx.UserKey, &httpx.UserContext{
		ID: adminUser.ID, Role: "admin", Email: adminUser.Email,
	})

	// 1. Without statement_confirm -> 400 and payment remains flagged
	formNoConfirm := url.Values{"reason": {"No confirmation yet"}}
	reqNoConfirm := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/reject", pmt.ID), strings.NewReader(formNoConfirm.Encode()))
	reqNoConfirm.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqNoConfirm = reqNoConfirm.WithContext(ctxWithUser)
	recNoConfirm := httptest.NewRecorder()
	adminHandler.RejectFlaggedPayment(recNoConfirm, reqNoConfirm)
	if recNoConfirm.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without statement_confirm on FlagReasonPendingUnconfirmed, got %d: %s", recNoConfirm.Code, recNoConfirm.Body.String())
	}
	pStillFlagged, _ := database.Queries.GetPaymentByID(ctx, pmt.ID)
	if pStillFlagged.Status != "flagged" || pStillFlagged.ResolvedAt.Valid {
		t.Fatalf("expected payment to remain unresolved flagged, got status=%s resolved=%v", pStillFlagged.Status, pStillFlagged.ResolvedAt)
	}

	// 2. With statement_confirm -> 303 and payment becomes failed
	formOk := url.Values{
		"reason":            {"Checked statement after 10m timeout"},
		"statement_confirm": {"I checked the M-Pesa statement and no money was received"},
	}
	reqOk := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/reject", pmt.ID), strings.NewReader(formOk.Encode()))
	reqOk.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqOk = reqOk.WithContext(ctxWithUser)
	recOk := httptest.NewRecorder()
	adminHandler.RejectFlaggedPayment(recOk, reqOk)
	if recOk.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 with statement_confirm, got %d: %s", recOk.Code, recOk.Body.String())
	}
	pDone, _ := database.Queries.GetPaymentByID(ctx, pmt.ID)
	if pDone.Status != "failed" || !pDone.ResolvedAt.Valid {
		t.Errorf("expected payment failed and resolved, got status=%s resolved=%v", pDone.Status, pDone.ResolvedAt)
	}
}

func TestRejectFlaggedPayment_ReleaseFailureRollsBackCompletely(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	auditSvc := audit.NewService(database.Queries)
	adminHandler := admin.NewHandler(database, nil, auditSvc, nil, nil)
	adminUser := createTestAdminUser(ctx, t, database)
	memberUser := createTestMemberUser(ctx, t, database)

	randInt := int(testutil.NextSeq())
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Rollback Reject Event %d", randInt),
		Slug:         testutil.NextSlug("rollback-reject"),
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
	_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: event.ID, SeatsHeld: 2})

	ref := testutil.NextBookingRef()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          memberUser.ID,
		EventID:         event.ID,
		Seats:           2,
		UnitPriceKes:    3000,
		TotalKes:        6000,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(-15 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	flagReason := "Amount mismatch"
	pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg.ID,
		AmountKes: 6000,
		Phone:     *memberUser.Phone,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}
	_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID: pmt.ID, Status: "flagged", FlaggedReason: &flagReason,
	})

	// Inject forced failure during ReleaseSeats inside the expiry release loop
	adminHandler.SetExpiryReleaseHooksForTest(db.ExpiryReleaseHooks{
		ReleaseSeats: func(ctx context.Context, q *gen.Queries, eventID uuid.UUID, seats int32) error {
			return errors.New("simulated release seats DB failure")
		},
	})

	form := url.Values{}
	form.Set("reason", "Payment rejected after mismatch")
	req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/reject", pmt.ID), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID: adminUser.ID, Role: "admin", Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.RejectFlaggedPayment(rec, req)
	if rec.Code == http.StatusSeeOther {
		t.Fatalf("expected reject to fail and roll back when ReleaseSeats errors, got 303 redirect")
	}

	// Verify full rollback: payment is still flagged, booking is still pending_payment, seats_held is still 2
	pmtAfter, _ := database.Queries.GetPaymentByID(ctx, pmt.ID)
	if pmtAfter.Status != "flagged" || pmtAfter.ResolvedAt.Valid {
		t.Errorf("expected payment rolled back to unresolved 'flagged', got status=%s resolved_at=%v", pmtAfter.Status, pmtAfter.ResolvedAt)
	}
	bkgAfter, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
	if bkgAfter.Status != "pending_payment" {
		t.Errorf("expected no half-expired booking (must stay pending_payment), got %s", bkgAfter.Status)
	}
	evAfter, _ := database.Queries.GetEventByID(ctx, event.ID)
	if evAfter.SeatsHeld != 2 {
		t.Errorf("expected seats_held 2 preserved on rollback, got %d", evAfter.SeatsHeld)
	}
}

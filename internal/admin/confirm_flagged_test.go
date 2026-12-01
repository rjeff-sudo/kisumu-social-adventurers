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
)

func TestConfirmFlaggedPayment_Success(t *testing.T) {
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
	startsAt := time.Now().Add(7 * 24 * time.Hour)
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Confirm Test Event %d", randInt),
		Slug:         fmt.Sprintf("confirm-test-event-%d", randInt),
		Category:     "social",
		LocationName: "Kisumu Port",
		MeetingPoint: "Pier",
		PriceKes:     3000,
		Capacity:     20,
		StartsAt:     startsAt,
		Status:       "published",
		CreatedBy:    pgtype.UUID{Bytes: adminUser.ID, Valid: true},
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	// Hold seats for event
	_, err = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{
		ID:        event.ID,
		SeatsHeld: 2,
	})
	if err != nil {
		t.Fatalf("hold seats: %v", err)
	}

	ref, _ := booking.GenerateReference()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          memberUser.ID,
		EventID:         event.ID,
		Seats:           2,
		UnitPriceKes:    3000,
		TotalKes:        6000,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	// Create payment and set status to flagged
	checkoutID := fmt.Sprintf("ws_CO_TEST_%d", randInt)
	merchantID := fmt.Sprintf("MR_TEST_%d", randInt)
	pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         bkg.ID,
		AmountKes:         6000,
		Phone:             *memberUser.Phone,
		MerchantRequestID: &merchantID,
		CheckoutRequestID: &checkoutID,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}

	flagReason := "verify in the M-Pesa statement"
	_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:            pmt.ID,
		Status:        "flagged",
		FlaggedReason: &flagReason,
	})
	if err != nil {
		t.Fatalf("update payment flagged: %v", err)
	}

	receipt := fmt.Sprintf("CONF%06d", randInt%1000000)
	form := url.Values{}
	form.Set("receipt", receipt)
	form.Set("amount", "6000")

	req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmt.ID), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.ConfirmFlaggedPayment(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected redirect (303), got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify payment updated to succeeded
	updatedPmt, err := database.Queries.GetPaymentByID(ctx, pmt.ID)
	if err != nil {
		t.Fatalf("get payment: %v", err)
	}
	if updatedPmt.Status != "succeeded" {
		t.Errorf("expected payment status succeeded, got %s", updatedPmt.Status)
	}
	if updatedPmt.MpesaReceipt == nil || *updatedPmt.MpesaReceipt != receipt {
		t.Errorf("expected receipt %s, got %v", receipt, updatedPmt.MpesaReceipt)
	}
	if !updatedPmt.ResolvedBy.Valid || updatedPmt.ResolvedBy.Bytes != adminUser.ID {
		t.Errorf("expected resolved_by %s, got %v", adminUser.ID, updatedPmt.ResolvedBy)
	}
	if !updatedPmt.ResolvedAt.Valid {
		t.Errorf("expected resolved_at to be valid")
	}

	// Verify booking updated to confirmed
	updatedBkg, err := database.Queries.GetBookingByID(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get booking: %v", err)
	}
	if updatedBkg.Status != "confirmed" {
		t.Errorf("expected booking status confirmed, got %s", updatedBkg.Status)
	}
	if updatedBkg.PaidKes != 6000 {
		t.Errorf("expected paid_kes 6000, got %d", updatedBkg.PaidKes)
	}

	// Verify tickets issued
	tickets, err := database.Queries.GetTicketsForBooking(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get tickets: %v", err)
	}
	if len(tickets) != 2 {
		t.Errorf("expected 2 tickets issued, got %d", len(tickets))
	}

	// Verify audit log entry
	logs, err := database.Queries.ListAuditLogs(ctx, gen.ListAuditLogsParams{
		Limit:  10,
		Offset: 0,
	})
	if err != nil {
		t.Fatalf("list audit log: %v", err)
	}
	foundAudit := false
	for _, l := range logs {
		if l.Action == "confirm_flagged_payment" && l.EntityID == pmt.ID.String() {
			foundAudit = true
			break
		}
	}
	if !foundAudit {
		t.Errorf("audit log entry for confirm_flagged_payment not found")
	}
}

func TestConfirmFlaggedPayment_RefuseAlreadyUsedReceipt(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	adminHandler := admin.NewHandler(database, nil, nil, nil, nil)
	adminUser := createTestAdminUser(ctx, t, database)
	memberUser := createTestMemberUser(ctx, t, database)
	memberUser2 := createTestMemberUser(ctx, t, database)

	randInt := rand.Intn(1000000)
	startsAt := time.Now().Add(7 * 24 * time.Hour)
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Receipt Invariant Event %d", randInt),
		Slug:         fmt.Sprintf("receipt-invariant-event-%d", randInt),
		Category:     "social",
		LocationName: "Kisumu Beach",
		MeetingPoint: "Gate",
		PriceKes:     2000,
		Capacity:     20,
		StartsAt:     startsAt,
		Status:       "published",
		CreatedBy:    pgtype.UUID{Bytes: adminUser.ID, Valid: true},
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	ref1, _ := booking.GenerateReference()
	bkg1, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref1,
		UserID:          memberUser.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    2000,
		TotalKes:        2000,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking 1: %v", err)
	}

	usedReceipt := fmt.Sprintf("USED%06d", randInt%1000000)
	// Create an existing payment with this receipt
	pmt1, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg1.ID,
		AmountKes: 2000,
		Phone:     *memberUser.Phone,
	})
	if err != nil {
		t.Fatalf("create payment 1: %v", err)
	}
	_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:            pmt1.ID,
		Status:        "succeeded",
		MpesaReceipt:  &usedReceipt,
		TransactionAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("update payment 1: %v", err)
	}

	// Create flagged payment for another booking
	ref2, _ := booking.GenerateReference()
	bkg2, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref2,
		UserID:          memberUser2.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    2000,
		TotalKes:        2000,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    memberUser2.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking 2: %v", err)
	}

	pmt2, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg2.ID,
		AmountKes: 2000,
		Phone:     *memberUser.Phone,
	})
	if err != nil {
		t.Fatalf("create payment 2: %v", err)
	}
	flagReason := "review needed"
	_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:            pmt2.ID,
		Status:        "flagged",
		FlaggedReason: &flagReason,
	})
	if err != nil {
		t.Fatalf("update payment 2 flagged: %v", err)
	}

	// Try confirming pmt2 with the same receipt
	form := url.Values{}
	form.Set("receipt", usedReceipt)
	form.Set("amount", "3000")

	req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmt2.ID), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.ConfirmFlaggedPayment(rec, req)
	if rec.Code == http.StatusSeeOther {
		t.Fatalf("expected error response when receipt is already used, got 303 redirect")
	}

	// Verify pmt2 is still flagged
	checkPmt2, err := database.Queries.GetPaymentByID(ctx, pmt2.ID)
	if err != nil {
		t.Fatalf("get payment 2: %v", err)
	}
	if checkPmt2.Status != "flagged" {
		t.Errorf("expected payment 2 to remain flagged, got %s", checkPmt2.Status)
	}
}

func TestHoldExpiry_ProtectedWhenPaymentFlagged(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	adminUser := createTestAdminUser(ctx, t, database)
	memberUser := createTestMemberUser(ctx, t, database)

	randInt := rand.Intn(1000000)
	startsAt := time.Now().Add(7 * 24 * time.Hour)
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Hold Expiry Event %d", randInt),
		Slug:         fmt.Sprintf("hold-expiry-event-%d", randInt),
		Category:     "social",
		LocationName: "Kisumu Beach",
		MeetingPoint: "Gate",
		PriceKes:     2000,
		Capacity:     20,
		StartsAt:     startsAt,
		Status:       "published",
		CreatedBy:    pgtype.UUID{Bytes: adminUser.ID, Valid: true},
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	// Create a booking whose expires_at is 10 minutes in the past
	ref, _ := booking.GenerateReference()
	pastExpiry := time.Now().Add(-10 * time.Minute)
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          memberUser.ID,
		EventID:         event.ID,
		Seats:           2,
		UnitPriceKes:    2000,
		TotalKes:        4000,
		ExpiresAt:       pgtype.Timestamptz{Time: pastExpiry, Valid: true},
		Plan:            "full",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	// Create a payment with status 'flagged'
	pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg.ID,
		AmountKes: 4000,
		Phone:     *memberUser.Phone,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}
	flagReason := "held payment under review"
	_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:            pmt.ID,
		Status:        "flagged",
		FlaggedReason: &flagReason,
	})
	if err != nil {
		t.Fatalf("update payment flagged: %v", err)
	}

	// Call ExpireHeldBookings
	expiredBookings, err := database.Queries.ExpireHeldBookings(ctx)
	if err != nil {
		t.Fatalf("ExpireHeldBookings failed: %v", err)
	}

	// Verify our booking was NOT expired because it has a flagged payment
	for _, eb := range expiredBookings {
		if eb.ID == bkg.ID {
			t.Fatalf("booking %s with flagged payment was erroneously expired by ExpireHeldBookings", bkg.ID)
		}
	}

	bkgCheck, err := database.Queries.GetBookingByID(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get booking: %v", err)
	}
	if bkgCheck.Status != "pending_payment" {
		t.Errorf("expected booking to remain pending_payment while payment is flagged, got status %s", bkgCheck.Status)
	}

	// Now change payment status to 'failed'
	failReason := "Payment cancelled by user"
	resCode := "1032"
	_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:         pmt.ID,
		Status:     "failed",
		ResultCode: &resCode,
		ResultDesc: &failReason,
	})
	if err != nil {
		t.Fatalf("update payment failed: %v", err)
	}

	// Call ExpireHeldBookings again
	expiredBookingsAfterFail, err := database.Queries.ExpireHeldBookings(ctx)
	if err != nil {
		t.Fatalf("ExpireHeldBookings second call failed: %v", err)
	}

	foundExpired := false
	for _, eb := range expiredBookingsAfterFail {
		if eb.ID == bkg.ID {
			foundExpired = true
			break
		}
	}
	if !foundExpired {
		t.Errorf("expected booking %s to be expired once payment is failed, but was not in expired list", bkg.ID)
	}

	bkgAfterFail, err := database.Queries.GetBookingByID(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get booking after fail: %v", err)
	}
	if bkgAfterFail.Status != "expired" {
		t.Errorf("expected booking status 'expired' after hold expired, got %s", bkgAfterFail.Status)
	}
}

func TestConfirmFlaggedPayment_NeverReactivateInactiveBookings(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	auditSvc := audit.NewService(database.Queries)
	adminHandler := admin.NewHandler(database, nil, auditSvc, nil, nil)
	adminUser := createTestAdminUser(ctx, t, database)

	inactiveStatuses := []string{"cancelled", "expired", "refunded", "needs_refund", "forfeited"}

	for _, bStatus := range inactiveStatuses {
		t.Run("Status_"+bStatus, func(t *testing.T) {
			memberUser := createTestMemberUser(ctx, t, database)
			randInt := rand.Intn(1000000)
			slugStatus := strings.ReplaceAll(bStatus, "_", "-")
			startsAt := time.Now().Add(7 * 24 * time.Hour)
			event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
				Title:        fmt.Sprintf("Inactive Booking Event %s %d", bStatus, randInt),
				Slug:         fmt.Sprintf("inactive-booking-%s-%d", slugStatus, randInt),
				Category:     "social",
				LocationName: "Kisumu Point",
				MeetingPoint: "Gate",
				PriceKes:     3000,
				Capacity:     20,
				StartsAt:     startsAt,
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
				Seats:           2,
				UnitPriceKes:    3000,
				TotalKes:        6000,
				ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
				Plan:            "full",
				TermsVersion:    memberUser.TermsVersion,
				TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
			})
			if err != nil {
				t.Fatalf("create booking: %v", err)
			}

			// Force booking into inactive status
			cancelReason := "status setup for test"
			_, err = database.Queries.UpdateBookingStatus(ctx, gen.UpdateBookingStatusParams{
				ID:           bkg.ID,
				Status:       bStatus,
				CancelReason: &cancelReason,
			})
			if err != nil {
				t.Fatalf("set status: %v", err)
			}

			// Create flagged payment for this booking
			pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
				BookingID: bkg.ID,
				AmountKes: 6000,
				Phone:     *memberUser.Phone,
			})
			if err != nil {
				t.Fatalf("create payment: %v", err)
			}
			flagReason := "unconfirmed payment under review"
			_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
				ID:            pmt.ID,
				Status:        "flagged",
				FlaggedReason: &flagReason,
			})
			if err != nil {
				t.Fatalf("flag payment: %v", err)
			}

			// Admin confirms the flagged payment with real receipt (10 chars)
			receipt := fmt.Sprintf("RL%s%05d", strings.ToUpper(bStatus[:3]), randInt%100000)
			form := url.Values{}
			form.Set("receipt", receipt)
			form.Set("amount", "6000")

			req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmt.ID), strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
				ID:    adminUser.ID,
				Role:  "admin",
				Email: adminUser.Email,
			})
			req = req.WithContext(ctxWithUser)
			rec := httptest.NewRecorder()

			adminHandler.ConfirmFlaggedPayment(rec, req)
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("expected 303 redirect, got %d: %s", rec.Code, rec.Body.String())
			}

			// 1. Verify payment status is 'succeeded' with real receipt recorded
			pmtCheck, err := database.Queries.GetPaymentByID(ctx, pmt.ID)
			if err != nil {
				t.Fatalf("get payment: %v", err)
			}
			if pmtCheck.Status != "succeeded" {
				t.Errorf("expected payment status 'succeeded', got '%s'", pmtCheck.Status)
			}
			if pmtCheck.MpesaReceipt == nil || *pmtCheck.MpesaReceipt != receipt {
				t.Errorf("expected receipt %s, got %v", receipt, pmtCheck.MpesaReceipt)
			}

			// 2. Verify booking status was NEVER reactivated (remains bStatus)
			bkgCheck, err := database.Queries.GetBookingByID(ctx, bkg.ID)
			if err != nil {
				t.Fatalf("get booking: %v", err)
			}
			if bkgCheck.Status != bStatus {
				t.Errorf("booking was reactivated! expected status '%s', got '%s'", bStatus, bkgCheck.Status)
			}

			// 3. Verify NO tickets were issued
			tickets, err := database.Queries.GetTicketsForBooking(ctx, bkg.ID)
			if err != nil {
				t.Fatalf("get tickets: %v", err)
			}
			if len(tickets) != 0 {
				t.Errorf("tickets were illegally issued for %s booking: count %d", bStatus, len(tickets))
			}

			// 4. Verify refund row queued for admin review
			refunds, err := database.Queries.GetRefundsForBooking(ctx, bkg.ID)
			if err != nil {
				t.Fatalf("get refunds: %v", err)
			}
			foundRefund := false
			for _, r := range refunds {
				if r.Status == "due" && r.AmountKes == 6000 {
					foundRefund = true
					break
				}
			}
			if !foundRefund {
				t.Errorf("expected due refund row with KES 6000 for admin review, found: %+v", refunds)
			}
		})
	}
}

func TestConfirmFlaggedPayment_VerifiedAmount_FullPlan_UnderpaymentRejected(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	adminHandler := admin.NewHandler(database, nil, nil, nil, nil)
	adminUser := createTestAdminUser(ctx, t, database)
	memberUser := createTestMemberUser(ctx, t, database)

	randInt := rand.Intn(1000000)
	startsAt := time.Now().Add(7 * 24 * time.Hour)
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Underpay Event %d", randInt),
		Slug:         fmt.Sprintf("underpay-event-%d", randInt),
		Category:     "social",
		LocationName: "Kisumu Point",
		MeetingPoint: "Gate",
		PriceKes:     5000,
		Capacity:     20,
		StartsAt:     startsAt,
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
		UnitPriceKes:    5000,
		TotalKes:        5000,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg.ID,
		AmountKes: 5000,
		Phone:     *memberUser.Phone,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}
	flagReason := "amount mismatch review"
	wrongAmt := int32(3000)
	_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:                pmt.ID,
		Status:            "flagged",
		CallbackAmountKes: &wrongAmt,
		FlaggedReason:     &flagReason,
	})

	form := url.Values{}
	form.Set("receipt", fmt.Sprintf("UNDRP%05d", randInt%100000))
	form.Set("amount", "3000") // underpayment!

	req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmt.ID), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.ConfirmFlaggedPayment(rec, req)
	if rec.Code == http.StatusSeeOther {
		t.Fatalf("expected underpayment on full plan to fail, got 303 redirect")
	}

	// Verify booking was NOT confirmed
	bkgCheck, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
	if bkgCheck.Status != "pending_payment" {
		t.Errorf("expected booking to remain pending_payment, got %s", bkgCheck.Status)
	}
}

func TestConfirmFlaggedPayment_VerifiedAmount_Overpayment_QueuesRefund(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	adminHandler := admin.NewHandler(database, nil, nil, nil, nil)
	adminUser := createTestAdminUser(ctx, t, database)
	memberUser := createTestMemberUser(ctx, t, database)

	randInt := rand.Intn(1000000)
	startsAt := time.Now().Add(7 * 24 * time.Hour)
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Overpay Event %d", randInt),
		Slug:         fmt.Sprintf("overpay-event-%d", randInt),
		Category:     "social",
		LocationName: "Kisumu Point",
		MeetingPoint: "Gate",
		PriceKes:     4000,
		Capacity:     20,
		StartsAt:     startsAt,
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
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg.ID,
		AmountKes: 4000,
		Phone:     *memberUser.Phone,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}
	flagReason := "amount mismatch"
	_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:            pmt.ID,
		Status:        "flagged",
		FlaggedReason: &flagReason,
	})

	form := url.Values{}
	form.Set("receipt", fmt.Sprintf("OVRP%06d", randInt%1000000))
	form.Set("amount", "5000") // overpayment of 1000 KES!

	req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmt.ID), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.ConfirmFlaggedPayment(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect on overpayment confirm, got %d: %s", rec.Code, rec.Body.String())
	}

	// 1. Booking paid_kes capped at total (4000) and status confirmed
	bkgCheck, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
	if bkgCheck.Status != "confirmed" {
		t.Errorf("expected booking confirmed, got %s", bkgCheck.Status)
	}
	if bkgCheck.PaidKes != 4000 {
		t.Errorf("expected paid_kes 4000, got %d", bkgCheck.PaidKes)
	}

	// 2. Refund row created for the excess 1000 KES
	refunds, err := database.Queries.GetRefundsForBooking(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get refunds: %v", err)
	}
	foundExcess := false
	for _, r := range refunds {
		if r.Status == "due" && r.AmountKes == 1000 {
			foundExcess = true
			break
		}
	}
	if !foundExcess {
		t.Errorf("expected overpayment refund row for 1000 KES, found: %+v", refunds)
	}

	// 3. Payment marked succeeded with callback_amount_kes 5000
	pmtCheck, _ := database.Queries.GetPaymentByID(ctx, pmt.ID)
	if pmtCheck.Status != "succeeded" {
		t.Errorf("expected payment succeeded, got %s", pmtCheck.Status)
	}
	if pmtCheck.CallbackAmountKes == nil || *pmtCheck.CallbackAmountKes != 5000 {
		t.Errorf("expected callback_amount_kes 5000, got %v", pmtCheck.CallbackAmountKes)
	}
}

func TestConfirmFlaggedPayment_Instalment_DepositAndMinimumRules(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	adminHandler := admin.NewHandler(database, nil, nil, nil, nil)
	adminUser := createTestAdminUser(ctx, t, database)
	memberUser := createTestMemberUser(ctx, t, database)

	randInt := rand.Intn(1000000)
	startsAt := time.Now().Add(7 * 24 * time.Hour)
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:            fmt.Sprintf("Instalment Deposit Event %d", randInt),
		Slug:             fmt.Sprintf("instalment-deposit-%d", randInt),
		Category:         "social",
		LocationName:     "Kisumu Point",
		MeetingPoint:     "Gate",
		PriceKes:         6000,
		Capacity:         20,
		StartsAt:         startsAt,
		Status:           "published",
		CreatedBy:        pgtype.UUID{Bytes: adminUser.ID, Valid: true},
		AllowInstalments: true,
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
		UnitPriceKes:    6000,
		TotalKes:        6000,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:            "instalment",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	// 1. Initial instalment: min deposit is 50% = 3000 KES. Try confirming with 2000 KES (underpayment).
	pmt1, _ := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg.ID,
		AmountKes: 3000,
		Phone:     *memberUser.Phone,
	})
	flagReason := "review"
	_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:            pmt1.ID,
		Status:        "flagged",
		FlaggedReason: &flagReason,
	})

	form1 := url.Values{}
	form1.Set("receipt", fmt.Sprintf("INST1%05d", randInt%100000))
	form1.Set("amount", "2000") // under 50% deposit!

	req1 := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmt1.ID), strings.NewReader(form1.Encode()))
	req1.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req1.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req1 = req1.WithContext(ctxWithUser)
	rec1 := httptest.NewRecorder()

	adminHandler.ConfirmFlaggedPayment(rec1, req1)
	if rec1.Code == http.StatusSeeOther {
		t.Fatalf("expected under-deposit payment to fail, got 303 redirect")
	}

	// Now confirm with valid deposit of 3000 KES
	form1.Set("amount", "3000")
	req1Ok := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmt1.ID), strings.NewReader(form1.Encode()))
	req1Ok.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req1Ok = req1Ok.WithContext(ctxWithUser)
	rec1Ok := httptest.NewRecorder()

	adminHandler.ConfirmFlaggedPayment(rec1Ok, req1Ok)
	if rec1Ok.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect on valid deposit, got %d: %s", rec1Ok.Code, rec1Ok.Body.String())
	}

	bkgCheck1, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
	if bkgCheck1.Status != "reserved" {
		t.Errorf("expected booking to transition to 'reserved', got %s", bkgCheck1.Status)
	}
	if bkgCheck1.PaidKes != 3000 {
		t.Errorf("expected paid_kes 3000, got %d", bkgCheck1.PaidKes)
	}

	// Verify no tickets yet
	tickets1, _ := database.Queries.GetTicketsForBooking(ctx, bkg.ID)
	if len(tickets1) != 0 {
		t.Errorf("expected 0 tickets for reserved instalment booking, got %d", len(tickets1))
	}

	// 2. Second instalment: remaining balance is 3000 KES, min instalment is 500 KES.
	pmt2, _ := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg.ID,
		AmountKes: 3000,
		Phone:     *memberUser.Phone,
	})
	_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:            pmt2.ID,
		Status:        "flagged",
		FlaggedReason: &flagReason,
	})

	// Try paying 300 KES (< min instalment of 500 KES)
	form2 := url.Values{}
	form2.Set("receipt", fmt.Sprintf("INST2%05d", randInt%100000))
	form2.Set("amount", "300")

	req2 := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmt2.ID), strings.NewReader(form2.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req2 = req2.WithContext(ctxWithUser)
	rec2 := httptest.NewRecorder()

	adminHandler.ConfirmFlaggedPayment(rec2, req2)
	if rec2.Code == http.StatusSeeOther {
		t.Fatalf("expected under-minimum instalment to fail, got 303 redirect")
	}

	// Pay remaining 3000 KES: completes the booking and issues tickets
	form2.Set("amount", "3000")
	req2Ok := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmt2.ID), strings.NewReader(form2.Encode()))
	req2Ok.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req2Ok = req2Ok.WithContext(ctxWithUser)
	rec2Ok := httptest.NewRecorder()

	adminHandler.ConfirmFlaggedPayment(rec2Ok, req2Ok)
	if rec2Ok.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect on final instalment, got %d: %s", rec2Ok.Code, rec2Ok.Body.String())
	}

	bkgCheck2, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
	if bkgCheck2.Status != "confirmed" {
		t.Errorf("expected booking confirmed after final instalment, got %s", bkgCheck2.Status)
	}
	if bkgCheck2.PaidKes != 6000 {
		t.Errorf("expected paid_kes 6000, got %d", bkgCheck2.PaidKes)
	}

	// Verify tickets issued now
	tickets2, _ := database.Queries.GetTicketsForBooking(ctx, bkg.ID)
	if len(tickets2) != 1 {
		t.Errorf("expected 1 ticket issued once confirmed, got %d", len(tickets2))
	}
}

func TestConfirmFlaggedPayment_ExpiredHold_ReleasesSeatsAndDoesNotLeak(t *testing.T) {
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
	startsAt := time.Now().Add(7 * 24 * time.Hour)
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Expired Hold Seat Release Event %d", randInt),
		Slug:         fmt.Sprintf("expired-hold-seat-release-%d", randInt),
		Category:     "social",
		LocationName: "Kisumu Shores",
		MeetingPoint: "Gate",
		PriceKes:     2500,
		Capacity:     10,
		StartsAt:     startsAt,
		Status:       "published",
		CreatedBy:    pgtype.UUID{Bytes: adminUser.ID, Valid: true},
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	// Hold 3 seats for the booking
	_, err = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{
		ID:        event.ID,
		SeatsHeld: 3,
	})
	if err != nil {
		t.Fatalf("hold seats: %v", err)
	}

	evBefore, err := database.Queries.GetEventByID(ctx, event.ID)
	if err != nil {
		t.Fatalf("get event: %v", err)
	}
	if evBefore.SeatsHeld != 3 {
		t.Fatalf("expected seats_held 3 before expiry, got %d", evBefore.SeatsHeld)
	}

	// Create booking with expired hold (expires_at is 15 minutes in the past)
	ref, _ := booking.GenerateReference()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          memberUser.ID,
		EventID:         event.ID,
		Seats:           3,
		UnitPriceKes:    2500,
		TotalKes:        7500,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(-15 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	// Create a flagged payment for this booking
	pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg.ID,
		AmountKes: 7500,
		Phone:     *memberUser.Phone,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}
	flagReason := "unconfirmed payment with expired hold"
	_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:            pmt.ID,
		Status:        "flagged",
		FlaggedReason: &flagReason,
	})
	if err != nil {
		t.Fatalf("flag payment: %v", err)
	}

	// Confirm the flagged payment
	receipt := fmt.Sprintf("EXPREL%04d", randInt%10000)
	form := url.Values{}
	form.Set("receipt", receipt)
	form.Set("amount", "7500")

	req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmt.ID), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.ConfirmFlaggedPayment(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect, got %d: %s", rec.Code, rec.Body.String())
	}

	// 1. Verify booking status became 'expired'
	bkgAfter, err := database.Queries.GetBookingByID(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get booking: %v", err)
	}
	if bkgAfter.Status != "expired" {
		t.Errorf("expected booking status 'expired', got '%s'", bkgAfter.Status)
	}
	if bkgAfter.RefundDueKes != 7500 {
		t.Errorf("expected booking refund_due_kes 7500, got %d", bkgAfter.RefundDueKes)
	}

	// 2. CRITICAL: Verify seats_held went down from 3 to 0 (seats were NOT leaked)
	evAfter, err := database.Queries.GetEventByID(ctx, event.ID)
	if err != nil {
		t.Fatalf("get event: %v", err)
	}
	if evAfter.SeatsHeld != 0 {
		t.Errorf("SEAT LEAK DETECTED: expected seats_held to decrease to 0, but got %d", evAfter.SeatsHeld)
	}

	// 3. Verify payment is succeeded with receipt
	pmtAfter, err := database.Queries.GetPaymentByID(ctx, pmt.ID)
	if err != nil {
		t.Fatalf("get payment: %v", err)
	}
	if pmtAfter.Status != "succeeded" {
		t.Errorf("expected payment status 'succeeded', got '%s'", pmtAfter.Status)
	}
	if pmtAfter.MpesaReceipt == nil || *pmtAfter.MpesaReceipt != receipt {
		t.Errorf("expected receipt %s, got %v", receipt, pmtAfter.MpesaReceipt)
	}

	// 4. Verify refund row queued for verified received amount (7500 KES)
	refunds, err := database.Queries.GetRefundsForBooking(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get refunds: %v", err)
	}
	if len(refunds) != 1 {
		t.Fatalf("expected 1 refund row, got %d", len(refunds))
	}
	if refunds[0].AmountKes != 7500 || refunds[0].Status != "due" {
		t.Errorf("expected refund amount 7500 due, got amount %d status %s", refunds[0].AmountKes, refunds[0].Status)
	}

	// 5. Verify NO tickets were issued
	tickets, err := database.Queries.GetTicketsForBooking(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get tickets: %v", err)
	}
	if len(tickets) != 0 {
		t.Errorf("expected 0 tickets issued for expired hold booking, got %d", len(tickets))
	}
}

func TestConfirmFlaggedPayment_DoubleSubmit_SafeAndIdempotent(t *testing.T) {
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
	startsAt := time.Now().Add(7 * 24 * time.Hour)
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Double Submit Event %d", randInt),
		Slug:         fmt.Sprintf("double-submit-%d", randInt),
		Category:     "social",
		LocationName: "Kisumu Point",
		MeetingPoint: "Gate",
		PriceKes:     2000,
		Capacity:     10,
		StartsAt:     startsAt,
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
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(-5 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg.ID,
		AmountKes: 2000,
		Phone:     *memberUser.Phone,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}
	flagReason := "duplicate check payment"
	_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:            pmt.ID,
		Status:        "flagged",
		FlaggedReason: &flagReason,
	})
	if err != nil {
		t.Fatalf("flag payment: %v", err)
	}

	receipt := fmt.Sprintf("DBLCLK%04d", randInt%10000)
	form := url.Values{}
	form.Set("receipt", receipt)
	form.Set("amount", "2000")

	makeReq := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmt.ID), strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
			ID:    adminUser.ID,
			Role:  "admin",
			Email: adminUser.Email,
		})
		req = req.WithContext(ctxWithUser)
		rec := httptest.NewRecorder()
		adminHandler.ConfirmFlaggedPayment(rec, req)
		return rec
	}

	// First submission succeeds
	rec1 := makeReq()
	if rec1.Code != http.StatusSeeOther {
		t.Fatalf("expected first submit to redirect (303), got %d: %s", rec1.Code, rec1.Body.String())
	}

	// Second submission (double click) fails cleanly with domain error (400 Bad Request)
	rec2 := makeReq()
	if rec2.Code == http.StatusSeeOther {
		t.Fatalf("expected second submit to fail, but it redirected (303)")
	}
	if rec2.Code != http.StatusBadRequest {
		t.Errorf("expected second submit to return 400 Bad Request, got %d: %s", rec2.Code, rec2.Body.String())
	}
	if !strings.Contains(rec2.Body.String(), "already processed") && !strings.Contains(rec2.Body.String(), "no longer flagged") {
		t.Errorf("expected friendly already processed error, got: %s", rec2.Body.String())
	}

	// Verify only 1 refund row exists and amount was NOT doubled
	refunds, err := database.Queries.GetRefundsForBooking(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get refunds: %v", err)
	}
	if len(refunds) != 1 {
		t.Errorf("expected exactly 1 refund row after double submit, got %d", len(refunds))
	}
	if refunds[0].AmountKes != 2000 {
		t.Errorf("expected refund amount 2000, got %d", refunds[0].AmountKes)
	}
}

func TestConfirmFlaggedPayment_TransactionAtHandling(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	auditSvc := audit.NewService(database.Queries)
	adminHandler := admin.NewHandler(database, nil, auditSvc, nil, nil)
	adminUser := createTestAdminUser(ctx, t, database)

	t.Run("WithoutProvidedTime_LeavesNull", func(t *testing.T) {
		memberUser := createTestMemberUser(ctx, t, database)
		randInt := rand.Intn(1000000)
		event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
			Title:        fmt.Sprintf("TxnAt Null Event %d", randInt),
			Slug:         fmt.Sprintf("txnat-null-%d", randInt),
			Category:     "social",
			LocationName: "Kisumu Point",
			MeetingPoint: "Gate",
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
			ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(-5 * time.Minute), Valid: true},
			Plan:            "full",
			TermsVersion:    memberUser.TermsVersion,
			TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		})
		if err != nil {
			t.Fatalf("create booking: %v", err)
		}

		pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
			BookingID: bkg.ID,
			AmountKes: 2000,
			Phone:     *memberUser.Phone,
		})
		if err != nil {
			t.Fatalf("create payment: %v", err)
		}
		flagReason := "txn at test"
		_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
			ID:            pmt.ID,
			Status:        "flagged",
			FlaggedReason: &flagReason,
		})
		if err != nil {
			t.Fatalf("flag payment: %v", err)
		}

		// Confirm WITHOUT transaction_at
		receipt := fmt.Sprintf("NOTIME%04d", randInt%10000)
		form := url.Values{}
		form.Set("receipt", receipt)
		form.Set("amount", "2000")

		req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmt.ID), strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
			ID:    adminUser.ID,
			Role:  "admin",
			Email: adminUser.Email,
		})
		req = req.WithContext(ctxWithUser)
		rec := httptest.NewRecorder()

		adminHandler.ConfirmFlaggedPayment(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("expected 303 redirect, got %d: %s", rec.Code, rec.Body.String())
		}

		pmtCheck, err := database.Queries.GetPaymentByID(ctx, pmt.ID)
		if err != nil {
			t.Fatalf("get payment: %v", err)
		}
		// Must NOT be set to nowTime; must remain NULL
		if pmtCheck.TransactionAt.Valid {
			t.Errorf("expected TransactionAt to be NULL when not provided by admin, but got: %v", pmtCheck.TransactionAt.Time)
		}
	})

	t.Run("WithEnteredTime_RecordsAccurateTimestamp", func(t *testing.T) {
		memberUser := createTestMemberUser(ctx, t, database)
		randInt := rand.Intn(1000000)
		event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
			Title:        fmt.Sprintf("TxnAt Set Event %d", randInt),
			Slug:         fmt.Sprintf("txnat-set-%d", randInt),
			Category:     "social",
			LocationName: "Kisumu Point",
			MeetingPoint: "Gate",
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
			ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(-5 * time.Minute), Valid: true},
			Plan:            "full",
			TermsVersion:    memberUser.TermsVersion,
			TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		})
		if err != nil {
			t.Fatalf("create booking: %v", err)
		}

		pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
			BookingID: bkg.ID,
			AmountKes: 2000,
			Phone:     *memberUser.Phone,
		})
		if err != nil {
			t.Fatalf("create payment: %v", err)
		}
		flagReason := "txn at test"
		_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
			ID:            pmt.ID,
			Status:        "flagged",
			FlaggedReason: &flagReason,
		})
		if err != nil {
			t.Fatalf("flag payment: %v", err)
		}

		receipt := fmt.Sprintf("SETTIM%04d", randInt%10000)
		statementTimeStr := "2026-11-20T14:30:00Z"
		expectedTime, _ := time.Parse(time.RFC3339, statementTimeStr)

		form := url.Values{}
		form.Set("receipt", receipt)
		form.Set("amount", "2000")
		form.Set("transaction_at", statementTimeStr)

		req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmt.ID), strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
			ID:    adminUser.ID,
			Role:  "admin",
			Email: adminUser.Email,
		})
		req = req.WithContext(ctxWithUser)
		rec := httptest.NewRecorder()

		adminHandler.ConfirmFlaggedPayment(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("expected 303 redirect, got %d: %s", rec.Code, rec.Body.String())
		}

		pmtCheck, err := database.Queries.GetPaymentByID(ctx, pmt.ID)
		if err != nil {
			t.Fatalf("get payment: %v", err)
		}
		if !pmtCheck.TransactionAt.Valid {
			t.Fatalf("expected TransactionAt to be valid")
		}
		if !pmtCheck.TransactionAt.Time.Equal(expectedTime) {
			t.Errorf("expected TransactionAt %v, got %v", expectedTime, pmtCheck.TransactionAt.Time)
		}
	})

	t.Run("NairobiStatementTime_StoredAsCorrectUTC", func(t *testing.T) {
		memberUser := createTestMemberUser(ctx, t, database)
		randInt := rand.Intn(1000000)
		event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
			Title:        fmt.Sprintf("TxnAt Nairobi Event %d", randInt),
			Slug:         fmt.Sprintf("txnat-nairobi-%d", randInt),
			Category:     "social",
			LocationName: "Kisumu Point",
			MeetingPoint: "Gate",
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
		bkg, _ := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
			Reference:       ref,
			UserID:          memberUser.ID,
			EventID:         event.ID,
			Seats:           1,
			UnitPriceKes:    2000,
			TotalKes:        2000,
			ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(-5 * time.Minute), Valid: true},
			Plan:            "full",
			TermsVersion:    memberUser.TermsVersion,
			TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		})

		pmt, _ := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
			BookingID: bkg.ID,
			AmountKes: 2000,
			Phone:     *memberUser.Phone,
		})
		flagReason := "nairobi tz test"
		_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
			ID:            pmt.ID,
			Status:        "flagged",
			FlaggedReason: &flagReason,
		})

		// Statement shows Nairobi local time 13:57 -> must be stored as 10:57 UTC
		receipt := fmt.Sprintf("NBO%07d", randInt%10000000)
		form := url.Values{}
		form.Set("receipt", receipt)
		form.Set("amount", "2000")
		form.Set("transaction_at", "2026-11-30 13:57")

		req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmt.ID), strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
			ID:    adminUser.ID,
			Role:  "admin",
			Email: adminUser.Email,
		})
		req = req.WithContext(ctxWithUser)
		rec := httptest.NewRecorder()

		adminHandler.ConfirmFlaggedPayment(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("expected 303 redirect, got %d: %s", rec.Code, rec.Body.String())
		}

		pmtCheck, err := database.Queries.GetPaymentByID(ctx, pmt.ID)
		if err != nil {
			t.Fatalf("get payment: %v", err)
		}
		if !pmtCheck.TransactionAt.Valid {
			t.Fatalf("expected TransactionAt to be valid")
		}
		expectedUTC := time.Date(2026, 11, 30, 10, 57, 0, 0, time.UTC)
		if !pmtCheck.TransactionAt.Time.UTC().Equal(expectedUTC) {
			t.Errorf("expected stored UTC %v, got %v", expectedUTC, pmtCheck.TransactionAt.Time.UTC())
		}
	})

	t.Run("PreservesExistingCallbackTime", func(t *testing.T) {
		memberUser := createTestMemberUser(ctx, t, database)
		randInt := rand.Intn(1000000)
		event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
			Title:        fmt.Sprintf("TxnAt Pres Event %d", randInt),
			Slug:         fmt.Sprintf("txnat-pres-%d", randInt),
			Category:     "social",
			LocationName: "Kisumu Point",
			MeetingPoint: "Gate",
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
			ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(-5 * time.Minute), Valid: true},
			Plan:            "full",
			TermsVersion:    memberUser.TermsVersion,
			TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		})
		if err != nil {
			t.Fatalf("create booking: %v", err)
		}

		callbackTime := time.Date(2026, 11, 25, 10, 15, 30, 0, time.UTC)
		pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
			BookingID: bkg.ID,
			AmountKes: 2000,
			Phone:     *memberUser.Phone,
		})
		if err != nil {
			t.Fatalf("create payment: %v", err)
		}
		flagReason := "phone mismatch flagged"
		_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
			ID:            pmt.ID,
			Status:        "flagged",
			FlaggedReason: &flagReason,
			TransactionAt: pgtype.Timestamptz{Time: callbackTime, Valid: true},
		})
		if err != nil {
			t.Fatalf("flag payment: %v", err)
		}

		receipt := fmt.Sprintf("PREST%05d", randInt%100000)
		form := url.Values{}
		form.Set("receipt", receipt)
		form.Set("amount", "2000")
		// transaction_at is left blank

		req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmt.ID), strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
			ID:    adminUser.ID,
			Role:  "admin",
			Email: adminUser.Email,
		})
		req = req.WithContext(ctxWithUser)
		rec := httptest.NewRecorder()

		adminHandler.ConfirmFlaggedPayment(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("expected 303 redirect, got %d: %s", rec.Code, rec.Body.String())
		}

		pmtCheck, err := database.Queries.GetPaymentByID(ctx, pmt.ID)
		if err != nil {
			t.Fatalf("get payment: %v", err)
		}
		if !pmtCheck.TransactionAt.Valid {
			t.Fatalf("expected TransactionAt to remain valid from callback")
		}
		if !pmtCheck.TransactionAt.Time.Equal(callbackTime) {
			t.Errorf("expected preserved callback time %v, got %v", callbackTime, pmtCheck.TransactionAt.Time)
		}
	})
}

func TestConfirmFlaggedPayment_BadOrDuplicateReceipt_FriendlyError(t *testing.T) {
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
		Title:        fmt.Sprintf("Receipt Err Event %d", randInt),
		Slug:         fmt.Sprintf("receipt-err-%d", randInt),
		Category:     "social",
		LocationName: "Kisumu Point",
		MeetingPoint: "Gate",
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
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg.ID,
		AmountKes: 2000,
		Phone:     *memberUser.Phone,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}
	flagReason := "bad receipt test"
	_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:            pmt.ID,
		Status:        "flagged",
		FlaggedReason: &flagReason,
	})
	if err != nil {
		t.Fatalf("flag payment: %v", err)
	}

	t.Run("BadReceiptFormat_Friendly400", func(t *testing.T) {
		form := url.Values{}
		form.Set("receipt", "bad!receipt#")
		form.Set("amount", "2000")

		req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmt.ID), strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
			ID:    adminUser.ID,
			Role:  "admin",
			Email: adminUser.Email,
		})
		req = req.WithContext(ctxWithUser)
		rec := httptest.NewRecorder()

		adminHandler.ConfirmFlaggedPayment(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("expected 400 Bad Request on invalid receipt format, got %d: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "Invalid receipt format") && !strings.Contains(rec.Body.String(), "invalid M-Pesa receipt") {
			t.Errorf("expected friendly error message about receipt format, got: %s", rec.Body.String())
		}
	})

	t.Run("DuplicateReceipt_Friendly400", func(t *testing.T) {
		// Existing payment with 10-char receipt
		usedReceipt := fmt.Sprintf("USEDRE%04d", randInt%10000)
		pmtExist, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
			BookingID: bkg.ID,
			AmountKes: 2000,
			Phone:     *memberUser.Phone,
		})
		if err != nil {
			t.Fatalf("create pmtExist: %v", err)
		}
		_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
			ID:           pmtExist.ID,
			Status:       "succeeded",
			MpesaReceipt: &usedReceipt,
		})
		if err != nil {
			t.Fatalf("set pmtExist succeeded: %v", err)
		}

		// Try confirming pmt with usedReceipt
		form := url.Values{}
		form.Set("receipt", usedReceipt)
		form.Set("amount", "2000")

		req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmt.ID), strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
			ID:    adminUser.ID,
			Role:  "admin",
			Email: adminUser.Email,
		})
		req = req.WithContext(ctxWithUser)
		rec := httptest.NewRecorder()

		adminHandler.ConfirmFlaggedPayment(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("expected 400 Bad Request on duplicate receipt, got %d: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "already been used") {
			t.Errorf("expected friendly duplicate receipt error message, got: %s", rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "internal database error") {
			t.Errorf("expected friendly domain error, not internal database error: %s", rec.Body.String())
		}
	})

	t.Run("Rejects9And11CharReceipts", func(t *testing.T) {
		for _, badLenReceipt := range []string{"ABCDEFGHI", "ABCDEFGHIJK"} {
			form := url.Values{}
			form.Set("receipt", badLenReceipt)
			form.Set("amount", "2000")

			req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmt.ID), strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
				ID:    adminUser.ID,
				Role:  "admin",
				Email: adminUser.Email,
			})
			req = req.WithContext(ctxWithUser)
			rec := httptest.NewRecorder()

			adminHandler.ConfirmFlaggedPayment(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("ConfirmFlaggedPayment(%q len=%d): expected 400 Bad Request, got %d: %s", badLenReceipt, len(badLenReceipt), rec.Code, rec.Body.String())
			}

			// Also verify RecordRefundPayout rejects 9 and 11 char mpesa_code values
			rf, err := database.Queries.InsertRefundForBooking(ctx, gen.InsertRefundForBookingParams{
				BookingID: bkg.ID, AmountKes: 1000, Reason: "test 10-char code",
			})
			if err == nil {
				pForm := url.Values{}
				pForm.Set("mpesa_code", badLenReceipt)
				pForm.Set("method", "mpesa_manual")
				pReq := httptest.NewRequest("POST", fmt.Sprintf("/admin/refunds/%s/payout", rf.ID), strings.NewReader(pForm.Encode()))
				pReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				pReq = pReq.WithContext(ctxWithUser)
				pRec := httptest.NewRecorder()
				adminHandler.RecordRefundPayout(pRec, pReq)
				if pRec.Code != http.StatusBadRequest {
					t.Errorf("RecordRefundPayout(%q len=%d): expected 400 Bad Request, got %d: %s", badLenReceipt, len(badLenReceipt), pRec.Code, pRec.Body.String())
				}
				_ = database.Queries.DeleteDueRefundForBooking(ctx, bkg.ID)
			}
		}
	})
}

func TestConfirmFlaggedPayment_InactiveWithPriorCarryForwardCredit_NeverDuplicates(t *testing.T) {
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
	startsAt := time.Now().Add(7 * 24 * time.Hour)
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Credit Duplicate Check Event %d", randInt),
		Slug:         fmt.Sprintf("credit-dup-check-%d", randInt),
		Category:     "social",
		LocationName: "Kisumu Point",
		MeetingPoint: "Gate",
		PriceKes:     3000,
		Capacity:     10,
		StartsAt:     startsAt,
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
		Seats:           2,
		UnitPriceKes:    3000,
		TotalKes:        6000,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:            "instalment",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	// Booking had earlier payment of 3000 KES that succeeded
	oldReceipt := fmt.Sprintf("EARLY%04d", randInt%10000)
	pmtOld, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg.ID,
		AmountKes: 3000,
		Phone:     *memberUser.Phone,
	})
	if err != nil {
		t.Fatalf("create pmtOld: %v", err)
	}
	_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:           pmtOld.ID,
		Status:       "succeeded",
		MpesaReceipt: &oldReceipt,
	})
	if err != nil {
		t.Fatalf("set pmtOld succeeded: %v", err)
	}

	// Booking was cancelled with 48h+ notice; carry-forward credit of 3000 KES was created
	credit, err := database.Queries.CreateCredit(ctx, gen.CreateCreditParams{
		UserID:          memberUser.ID,
		SourceBookingID: pgtype.UUID{Bytes: bkg.ID, Valid: true},
		AmountKes:       3000,
		RemainingKes:    3000,
		ExpiresAt:       time.Now().AddDate(0, 0, 90),
	})
	if err != nil {
		t.Fatalf("create carry-forward credit: %v", err)
	}

	cancelReason := "Cancelled with 48h notice: credit created"
	tier := "tier_transfer_carryforward"
	_, err = database.Queries.UpdateBookingStatus(ctx, gen.UpdateBookingStatusParams{
		ID:           bkg.ID,
		Status:       "cancelled",
		CancelReason: &cancelReason,
		RefundTier:   &tier,
		RefundDueKes: 0,
	})
	if err != nil {
		t.Fatalf("update booking cancelled: %v", err)
	}

	// Later, a new payment of 2000 KES was flagged (e.g. customer paid again)
	pmtNew, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg.ID,
		AmountKes: 2000,
		Phone:     *memberUser.Phone,
	})
	if err != nil {
		t.Fatalf("create pmtNew: %v", err)
	}
	flagReason := "late payment on cancelled booking"
	_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:            pmtNew.ID,
		Status:        "flagged",
		FlaggedReason: &flagReason,
	})
	if err != nil {
		t.Fatalf("flag pmtNew: %v", err)
	}

	// Admin confirms pmtNew
	receipt := fmt.Sprintf("SEPNEW%04d", randInt%10000)
	form := url.Values{}
	form.Set("receipt", receipt)
	form.Set("amount", "2000")

	req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmtNew.ID), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.ConfirmFlaggedPayment(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify refund queued is ONLY for 2000 KES (not 5000 KES - does NOT duplicate the 3000 KES credit)
	refunds, err := database.Queries.GetRefundsForBooking(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get refunds: %v", err)
	}
	if len(refunds) != 1 {
		t.Fatalf("expected 1 refund row, got %d", len(refunds))
	}
	if refunds[0].AmountKes != 2000 {
		t.Errorf("CREDIT DUPLICATED: expected refund amount 2000 KES, got %d", refunds[0].AmountKes)
	}
	if !strings.Contains(refunds[0].Reason, "separate from prior carry-forward credit") {
		t.Errorf("expected refund reason to note separation from credit, got: %s", refunds[0].Reason)
	}

	// Verify booking refund_due_kes is 2000 KES (not 5000 KES)
	bkgCheck, err := database.Queries.GetBookingByID(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get booking: %v", err)
	}
	if bkgCheck.RefundDueKes != 2000 {
		t.Errorf("expected booking refund_due_kes 2000, got %d", bkgCheck.RefundDueKes)
	}

	// Verify original credit remains intact (3000 KES remaining)
	creditCheck, err := database.Queries.GetCreditByID(ctx, credit.ID)
	if err != nil {
		t.Fatalf("get credit: %v", err)
	}
	if creditCheck.RemainingKes != 3000 {
		t.Errorf("expected carry-forward credit remaining 3000, got %d", creditCheck.RemainingKes)
	}
}

func TestConfirmFlaggedPayment_BlankAmountRejected(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	adminHandler := admin.NewHandler(database, nil, nil, nil, nil)
	adminUser := createTestAdminUser(ctx, t, database)
	memberUser := createTestMemberUser(ctx, t, database)

	randInt := rand.Intn(1000000)
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Blank Amt Event %d", randInt),
		Slug:         fmt.Sprintf("blank-amt-%d", randInt),
		Category:     "social",
		LocationName: "Kisumu Point",
		MeetingPoint: "Gate",
		PriceKes:     3000,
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
		UnitPriceKes:    3000,
		TotalKes:        3000,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg.ID,
		AmountKes: 3000,
		Phone:     *memberUser.Phone,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}
	cbAmt := int32(3000)
	flagReason := "verify in the M-Pesa statement"
	_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:                pmt.ID,
		Status:            "flagged",
		CallbackAmountKes: &cbAmt,
		FlaggedReason:     &flagReason,
	})
	if err != nil {
		t.Fatalf("flag payment: %v", err)
	}

	// Submit with blank amount (must NOT fall back to callback amount or AmountKes)
	form := url.Values{}
	form.Set("receipt", fmt.Sprintf("BLANK%05d", randInt%100000))
	form.Set("amount", "   ")

	req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmt.ID), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.ConfirmFlaggedPayment(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request for blank amount, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(strings.ToLower(rec.Body.String()), "required") {
		t.Errorf("expected friendly required amount message, got: %s", rec.Body.String())
	}

	// Verify nothing changed
	pmtCheck, _ := database.Queries.GetPaymentByID(ctx, pmt.ID)
	if pmtCheck.Status != "flagged" || pmtCheck.MpesaReceipt != nil {
		t.Errorf("expected payment to remain flagged with nil receipt, got status=%s receipt=%v", pmtCheck.Status, pmtCheck.MpesaReceipt)
	}
	bkgCheck, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
	if bkgCheck.Status != "pending_payment" || bkgCheck.PaidKes != 0 {
		t.Errorf("expected booking unchanged (pending_payment, paid=0), got status=%s paid=%d", bkgCheck.Status, bkgCheck.PaidKes)
	}
	tickets, _ := database.Queries.GetTicketsForBooking(ctx, bkg.ID)
	if len(tickets) != 0 {
		t.Errorf("expected 0 tickets created, got %d", len(tickets))
	}
}

func TestConfirmFlaggedPayment_ExpiredHoldWithOtherBookingsHoldingSeats_DoesNotIssueTickets(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	auditSvc := audit.NewService(database.Queries)
	adminHandler := admin.NewHandler(database, nil, auditSvc, nil, nil)
	adminUser := createTestAdminUser(ctx, t, database)
	member1 := createTestMemberUser(ctx, t, database)
	member2 := createTestMemberUser(ctx, t, database)

	randInt := rand.Intn(1000000)
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Other Seats Event %d", randInt),
		Slug:         fmt.Sprintf("other-seats-%d", randInt),
		Category:     "social",
		LocationName: "Kisumu Point",
		MeetingPoint: "Gate",
		PriceKes:     3000,
		Capacity:     10,
		StartsAt:     time.Now().Add(7 * 24 * time.Hour),
		Status:       "published",
		CreatedBy:    pgtype.UUID{Bytes: adminUser.ID, Valid: true},
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	// Other member (member2) holds 4 seats on this event cleanly
	_, err = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: event.ID, SeatsHeld: 4})
	if err != nil {
		t.Fatalf("hold seats member2: %v", err)
	}
	ref2, _ := booking.GenerateReference()
	bkg2, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref2,
		UserID:          member2.ID,
		EventID:         event.ID,
		Seats:           4,
		UnitPriceKes:    3000,
		TotalKes:        12000,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(30 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    member2.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking 2: %v", err)
	}
	_, _ = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID: bkg2.ID, Status: "confirmed", PaidKes: 12000,
	})
	pmt2, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg2.ID,
		AmountKes: 12000,
		Phone:     *member2.Phone,
	})
	if err != nil {
		t.Fatalf("create payment for bkg2: %v", err)
	}
	rcpt2 := fmt.Sprintf("BKG2%06d", randInt%1000000)
	_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID: pmt2.ID, Status: "succeeded", MpesaReceipt: &rcpt2,
	})
	if err != nil {
		t.Fatalf("mark bkg2 payment succeeded: %v", err)
	}

	// member1's booking had its hold expired and released (status = 'expired'),
	// while member2 still holds 4 seats on the event (event.SeatsHeld == 4 >= member1's 2 seats!)
	ref1, _ := booking.GenerateReference()
	bkg1, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref1,
		UserID:          member1.ID,
		EventID:         event.ID,
		Seats:           2,
		UnitPriceKes:    3000,
		TotalKes:        6000,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(-15 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    member1.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking 1: %v", err)
	}
	expReason := "Hold expired"
	_, err = database.Queries.UpdateBookingStatus(ctx, gen.UpdateBookingStatusParams{
		ID: bkg1.ID, Status: "expired", CancelReason: &expReason,
	})
	if err != nil {
		t.Fatalf("mark booking 1 expired: %v", err)
	}

	pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg1.ID,
		AmountKes: 6000,
		Phone:     *member1.Phone,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}
	flagReason := "verify in the M-Pesa statement"
	_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID: pmt.ID, Status: "flagged", FlaggedReason: &flagReason,
	})
	if err != nil {
		t.Fatalf("flag payment: %v", err)
	}

	form := url.Values{}
	form.Set("receipt", fmt.Sprintf("OTHS%06d", randInt%1000000))
	form.Set("amount", "6000")

	req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", pmt.ID), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID: adminUser.ID, Role: "admin", Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.ConfirmFlaggedPayment(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect, got %d: %s", rec.Code, rec.Body.String())
	}

	// Must NOT confirm bkg1 and must NOT issue tickets despite member2 holding 4 seats
	bkg1After, _ := database.Queries.GetBookingByID(ctx, bkg1.ID)
	if bkg1After.Status != "expired" {
		t.Errorf("expected bkg1 to remain 'expired', got %s", bkg1After.Status)
	}
	tickets1, _ := database.Queries.GetTicketsForBooking(ctx, bkg1.ID)
	if len(tickets1) != 0 {
		t.Errorf("expected 0 tickets issued for bkg1, got %d", len(tickets1))
	}

	// Must preserve member2's 4 held seats on event (no drift!)
	evAfter, _ := database.Queries.GetEventByID(ctx, event.ID)
	if evAfter.SeatsHeld != 4 {
		t.Errorf("expected member2's 4 seats_held to remain intact (4), got %d", evAfter.SeatsHeld)
	}

	// Must record money & queue refund for member1
	pmtAfter, _ := database.Queries.GetPaymentByID(ctx, pmt.ID)
	if pmtAfter.Status != "succeeded" {
		t.Errorf("expected payment succeeded, got %s", pmtAfter.Status)
	}
	refunds, _ := database.Queries.GetRefundsForBooking(ctx, bkg1.ID)
	if len(refunds) != 1 || refunds[0].AmountKes != 6000 || refunds[0].Status != "due" {
		t.Errorf("expected 1 due refund of 6000 for bkg1, got %+v", refunds)
	}
}

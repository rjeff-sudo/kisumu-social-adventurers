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

			// Admin confirms the flagged payment with real receipt
			receipt := fmt.Sprintf("REAL%s%04d", strings.ToUpper(bStatus[:3]), randInt%10000)
			form := url.Values{}
			form.Set("receipt", receipt)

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
	form.Set("receipt", fmt.Sprintf("UNDRP%d", randInt%100000))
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
	form.Set("receipt", fmt.Sprintf("OVRP%d", randInt%100000))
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
	form1.Set("receipt", fmt.Sprintf("INST1%d", randInt%100000))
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
	form2.Set("receipt", fmt.Sprintf("INST2%d", randInt%100000))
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

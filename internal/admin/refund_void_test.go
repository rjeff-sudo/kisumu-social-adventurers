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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/admin"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/booking"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
)

func TestRefundAndVoidBooking_Success(t *testing.T) {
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
		Title:        fmt.Sprintf("Refund Void Event %d", randInt),
		Slug:         fmt.Sprintf("refund-void-event-%d", randInt),
		Category:     "social",
		LocationName: "Dunga Hill Camp",
		MeetingPoint: "Camp Gate",
		PriceKes:     3500,
		Capacity:     30,
		StartsAt:     startsAt,
		Status:       "published",
		CreatedBy:    pgtype.UUID{Bytes: adminUser.ID, Valid: true},
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	// Hold seats for event
	seatsToHold := int32(2)
	heldRow, err := database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{
		ID:        event.ID,
		SeatsHeld: seatsToHold,
	})
	if err != nil {
		t.Fatalf("hold seats: %v", err)
	}
	if heldRow.SeatsHeld != seatsToHold {
		t.Fatalf("expected seats_held %d, got %d", seatsToHold, heldRow.SeatsHeld)
	}

	ref, _ := booking.GenerateReference()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          memberUser.ID,
		EventID:         event.ID,
		Seats:           int16(seatsToHold),
		UnitPriceKes:    3500,
		TotalKes:        7000,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	// Create matching succeeded payment BEFORE updating booking to confirmed+paid
	rcptMain := fmt.Sprintf("RVMAIN%d", time.Now().UnixNano()%1000000000)
	pmtMain, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg.ID,
		AmountKes: 7000,
		Phone:     *memberUser.Phone,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}
	_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:           pmtMain.ID,
		Status:       "succeeded",
		MpesaReceipt: &rcptMain,
	})
	if err != nil {
		t.Fatalf("mark payment succeeded: %v", err)
	}
	_, err = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID:      bkg.ID,
		Status:  "confirmed",
		PaidKes: 7000,
	})
	if err != nil {
		t.Fatalf("update booking confirmed: %v", err)
	}

	// Issue tickets for seats 1 and 2
	tCode1, _ := payments.GenerateTicketCode()
	t1, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{
		BookingID: bkg.ID,
		SeatNo:    1,
		Code:      tCode1,
	})
	if err != nil {
		t.Fatalf("create ticket 1: %v", err)
	}

	tCode2, _ := payments.GenerateTicketCode()
	t2, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{
		BookingID: bkg.ID,
		SeatNo:    2,
		Code:      tCode2,
	})
	if err != nil {
		t.Fatalf("create ticket 2: %v", err)
	}

	// Verify CheckInTicket works prior to voiding
	checkInRow, err := database.Queries.CheckInTicket(ctx, gen.CheckInTicketParams{
		Code:        t1.Code,
		CheckedInBy: pgtype.UUID{Bytes: adminUser.ID, Valid: true},
		Column3:     true, // admin override
	})
	if err != nil {
		t.Fatalf("expected initial check-in to succeed, got: %v", err)
	}
	if checkInRow.SeatNo != 1 {
		t.Errorf("expected seat 1, got %d", checkInRow.SeatNo)
	}

	// Undo check-in for t1 so it's fresh
	_, err = database.Queries.UndoCheckIn(ctx, t1.ID)
	if err != nil {
		t.Fatalf("undo check-in: %v", err)
	}

	// Now Admin triggers Refund and Void
	form := url.Values{}
	form.Set("reason", "Customer requested cancellation via call")

	req := httptest.NewRequest("POST", fmt.Sprintf("/admin/bookings/%s/refund-void", bkg.ID), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.RefundAndVoidBooking(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected redirect (303), got %d: %s", rec.Code, rec.Body.String())
	}

	// 1. Verify booking status is 'refunded'
	updatedBkg, err := database.Queries.GetBookingByID(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get booking: %v", err)
	}
	if updatedBkg.Status != "refunded" {
		t.Errorf("expected booking status 'refunded', got '%s'", updatedBkg.Status)
	}
	if updatedBkg.CancelReason == nil || *updatedBkg.CancelReason != "Customer requested cancellation via call" {
		t.Errorf("expected cancel reason, got %v", updatedBkg.CancelReason)
	}

	// 2. Verify all tickets are voided
	tickets, err := database.Queries.GetTicketsForBooking(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get tickets: %v", err)
	}
	if len(tickets) != 2 {
		t.Fatalf("expected 2 tickets, got %d", len(tickets))
	}
	for _, tk := range tickets {
		if !tk.VoidedAt.Valid {
			t.Errorf("expected ticket %s (seat %d) to have voided_at set", tk.Code, tk.SeatNo)
		}
	}

	// 3. Verify QR scan check-in REJECTS the voided ticket
	_, err = database.Queries.CheckInTicket(ctx, gen.CheckInTicketParams{
		Code:        t2.Code,
		CheckedInBy: pgtype.UUID{Bytes: adminUser.ID, Valid: true},
		Column3:     true,
	})
	if err == nil {
		t.Fatalf("expected CheckInTicket to fail for voided ticket, but it succeeded")
	}
	if err != pgx.ErrNoRows {
		t.Logf("CheckInTicket failed as expected with error: %v", err)
	}

	// 4. Verify seats released on event (seats_held should now be 0)
	eventAfter, err := database.Queries.GetEventByID(ctx, event.ID)
	if err != nil {
		t.Fatalf("get event after: %v", err)
	}
	if eventAfter.SeatsHeld != 0 {
		t.Errorf("expected seats_held to be 0 after refund and void, got %d", eventAfter.SeatsHeld)
	}

	// 5. Verify audit log recorded
	logs, err := database.Queries.ListAuditLogs(ctx, gen.ListAuditLogsParams{
		Limit:  10,
		Offset: 0,
	})
	if err != nil {
		t.Fatalf("list audit log: %v", err)
	}
	foundAudit := false
	for _, l := range logs {
		if l.Action == "booking_refund_and_void" && l.EntityID == bkg.Reference {
			foundAudit = true
			break
		}
	}
	if !foundAudit {
		t.Errorf("audit log entry for booking_refund_and_void not found")
	}

	// 5b. Verify refund row was created in refunds table with accurate amount
	refunds, err := database.Queries.GetRefundsForBooking(ctx, bkg.ID)
	if err != nil || len(refunds) == 0 {
		t.Fatalf("expected refund row in refunds table, got err: %v", err)
	}
	if refunds[0].AmountKes != 7000 {
		t.Errorf("expected refund amount 7000, got %d", refunds[0].AmountKes)
	}
	if refunds[0].Status != "due" {
		t.Errorf("expected refund status 'due', got '%s'", refunds[0].Status)
	}
	if updatedBkg.RefundDueKes != 7000 {
		t.Errorf("expected booking refund_due_kes 7000, got %d", updatedBkg.RefundDueKes)
	}

	// 6. Verify calling refund-void on an already refunded booking fails
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest("POST", fmt.Sprintf("/admin/bookings/%s/refund-void", bkg.ID), strings.NewReader(form.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req2 = req2.WithContext(ctxWithUser)

	adminHandler.RefundAndVoidBooking(rec2, req2)
	if rec2.Code == http.StatusSeeOther {
		t.Fatalf("expected error when refunding an already refunded booking, got 303 redirect")
	}
}

func TestRefundAndVoidBooking_DisallowedStatuses(t *testing.T) {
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
		Title:        fmt.Sprintf("Disallowed Status Event %d", randInt),
		Slug:         fmt.Sprintf("disallowed-status-event-%d", randInt),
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

	disallowed := []string{"cancelled", "expired", "forfeited", "refunded"}

	for _, st := range disallowed {
		t.Run("Status_"+st, func(t *testing.T) {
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

			// Force update status
			tier := "test"
			reason := "test setup"
			_, err = database.Queries.UpdateBookingStatus(ctx, gen.UpdateBookingStatusParams{
				ID:           bkg.ID,
				Status:       st,
				RefundTier:   &tier,
				CancelReason: &reason,
			})
			if err != nil {
				t.Fatalf("update booking status: %v", err)
			}

			req := httptest.NewRequest("POST", fmt.Sprintf("/admin/bookings/%s/refund-void", bkg.ID), strings.NewReader("reason=Refund+attempt"))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
				ID:    adminUser.ID,
				Role:  "admin",
				Email: adminUser.Email,
			})
			req = req.WithContext(ctxWithUser)
			rec := httptest.NewRecorder()

			adminHandler.RefundAndVoidBooking(rec, req)
			if rec.Code == http.StatusSeeOther {
				t.Fatalf("expected status %s to be rejected by RefundAndVoidBooking, got 303 redirect", st)
			}
		})
	}
}

func TestRefundAndVoidBooking_PreventsDoubleRefundAndRefundPlusCredit(t *testing.T) {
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
		Title:        fmt.Sprintf("Credit Double Event %d", randInt),
		Slug:         fmt.Sprintf("credit-double-event-%d", randInt),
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

	// 1. Test carry-forward credit check: Booking has a credit issued from it
	ref1, _ := booking.GenerateReference()
	bkg1, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref1,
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
		t.Fatalf("create booking 1: %v", err)
	}
	// Succeeded payment to satisfy CheckBookingPaidInvariant
	rcpt1 := fmt.Sprintf("RCPTBKG1_%d", randInt%100000)
	pmt1, _ := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg1.ID,
		AmountKes: 5000,
		Phone:     *memberUser.Phone,
	})
	_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:           pmt1.ID,
		Status:       "succeeded",
		MpesaReceipt: &rcpt1,
	})

	_, _ = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID:      bkg1.ID,
		Status:  "confirmed",
		PaidKes: 5000,
	})

	// Issue a carry-forward credit from bkg1
	_, err = database.Queries.CreateCredit(ctx, gen.CreateCreditParams{
		UserID:          memberUser.ID,
		SourceBookingID: pgtype.UUID{Bytes: bkg1.ID, Valid: true},
		AmountKes:       5000,
		RemainingKes:    5000,
		ExpiresAt:       time.Now().Add(90 * 24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("create credit: %v", err)
	}

	ctxWithUser := context.WithValue(context.Background(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})

	// Attempting refund on bkg1 must be rejected
	req1 := httptest.NewRequest("POST", fmt.Sprintf("/admin/bookings/%s/refund-void", bkg1.ID), strings.NewReader("reason=Double+refund+test"))
	req1.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req1 = req1.WithContext(ctxWithUser)
	rec1 := httptest.NewRecorder()

	adminHandler.RefundAndVoidBooking(rec1, req1)
	if rec1.Code == http.StatusSeeOther {
		t.Fatalf("expected refund on booking with issued credit to fail, got 303 redirect")
	}

	// 2. Test already paid refund: Booking had a refund row that was marked 'paid'
	ref2, _ := booking.GenerateReference()
	bkg2, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref2,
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
		t.Fatalf("create booking 2: %v", err)
	}
	_, _ = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID:      bkg2.ID,
		Status:  "needs_refund",
		PaidKes: 5000,
	})

	// Insert and pay refund
	rf, err := database.Queries.InsertRefundForBooking(ctx, gen.InsertRefundForBookingParams{
		BookingID: bkg2.ID,
		AmountKes: 5000,
		Reason:    "Initial refund",
	})
	if err != nil {
		t.Fatalf("insert refund: %v", err)
	}
	mpesaMethod := "mpesa_manual"
	mpesaCode := fmt.Sprintf("REFPAID%d", randInt%100000)
	note := "Manual payout sent"
	_, err = database.Queries.MarkRefundPaid(ctx, gen.MarkRefundPaidParams{
		ID:         rf.ID,
		RecordedBy: pgtype.UUID{Bytes: adminUser.ID, Valid: true},
		Method:     &mpesaMethod,
		MpesaCode:  &mpesaCode,
		Note:       &note,
	})
	if err != nil {
		t.Fatalf("mark refund paid: %v", err)
	}

	// Attempting refund on bkg2 must be rejected because 5000 was already paid
	req2 := httptest.NewRequest("POST", fmt.Sprintf("/admin/bookings/%s/refund-void", bkg2.ID), strings.NewReader("reason=Double+refund+test"))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req2 = req2.WithContext(ctxWithUser)
	rec2 := httptest.NewRecorder()

	adminHandler.RefundAndVoidBooking(rec2, req2)
	if rec2.Code == http.StatusSeeOther {
		t.Fatalf("expected refund on already paid refund booking to fail, got 303 redirect")
	}
}

func TestRefundAndVoidBooking_RestoresCreditUsesAndRefundsCashOnly(t *testing.T) {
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
		Title:        fmt.Sprintf("Credit Restore Event %d", randInt),
		Slug:         fmt.Sprintf("credit-restore-event-%d", randInt),
		Category:     "social",
		LocationName: "Kisumu Port",
		MeetingPoint: "Pier",
		PriceKes:     6000,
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
		UnitPriceKes:    6000,
		DiscountKes:     2000,
		TotalKes:        4000, // net of 2000 credit
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	// Create user store credit of 2000 KES, and apply it to this booking
	userCredit, err := database.Queries.CreateCredit(ctx, gen.CreateCreditParams{
		UserID:       memberUser.ID,
		AmountKes:    2000,
		RemainingKes: 0, // fully used
		ExpiresAt:    time.Now().Add(90 * 24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("create credit: %v", err)
	}

	_, err = database.Queries.CreateCreditUse(ctx, gen.CreateCreditUseParams{
		CreditID:  userCredit.ID,
		BookingID: bkg.ID,
		AmountKes: 2000,
	})
	if err != nil {
		t.Fatalf("create credit use: %v", err)
	}

	// Booking total net is 4000 and paid_kes counts the 4000 cash paid via M-Pesa
	rcptCr := fmt.Sprintf("RVCR%d", time.Now().UnixNano()%1000000000)
	pmtCr, _ := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg.ID, AmountKes: 4000, Phone: *memberUser.Phone,
	})
	_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID: pmtCr.ID, Status: "succeeded", MpesaReceipt: &rcptCr,
	})
	_, _ = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID:      bkg.ID,
		Status:  "confirmed",
		PaidKes: 4000,
	})

	ctxWithUser := context.WithValue(context.Background(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})

	// Refund and void
	req := httptest.NewRequest("POST", fmt.Sprintf("/admin/bookings/%s/refund-void", bkg.ID), strings.NewReader("reason=Customer+cancelled"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.RefundAndVoidBooking(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect, got %d: %s", rec.Code, rec.Body.String())
	}

	// 1. Verify store credit was restored to 2000 KES
	creditCheck, err := database.Queries.GetCreditByID(ctx, userCredit.ID)
	if err != nil {
		t.Fatalf("get credit: %v", err)
	}
	if creditCheck.RemainingKes != 2000 {
		t.Errorf("expected remaining credit 2000, got %d", creditCheck.RemainingKes)
	}
	if creditCheck.Status != "active" {
		t.Errorf("expected credit status 'active', got '%s'", creditCheck.Status)
	}

	// 2. Verify cash refund due is ONLY 4000 KES (not 6000 KES)
	bkgCheck, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
	if bkgCheck.RefundDueKes != 4000 {
		t.Errorf("expected booking refund_due_kes 4000, got %d", bkgCheck.RefundDueKes)
	}

	refunds, err := database.Queries.GetRefundsForBooking(ctx, bkg.ID)
	if err != nil || len(refunds) == 0 {
		t.Fatalf("expected refund record in refunds table")
	}
	if refunds[0].AmountKes != 4000 {
		t.Errorf("expected cash refund amount 4000, got %d", refunds[0].AmountKes)
	}
	if refunds[0].Status != "due" {
		t.Errorf("expected refund status 'due', got '%s'", refunds[0].Status)
	}
}

func TestRefundAndVoidBooking_CreditAndCashScenarios(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	auditSvc := audit.NewService(database.Queries)
	adminHandler := admin.NewHandler(database, nil, auditSvc, nil, nil)
	adminUser := createTestAdminUser(ctx, t, database)

	ctxWithUser := context.WithValue(context.Background(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})

	invokeRefundVoid := func(t *testing.T, bookingID interface{ String() string }) {
		t.Helper()
		req := httptest.NewRequest("POST", fmt.Sprintf("/admin/bookings/%s/refund-void", bookingID.String()), strings.NewReader("reason=Refund+scenario+test"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req = req.WithContext(ctxWithUser)
		rec := httptest.NewRecorder()
		adminHandler.RefundAndVoidBooking(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("expected 303 redirect, got %d: %s", rec.Code, rec.Body.String())
		}
	}

	t.Run("5000_ticket_2000_credit_3000_cash", func(t *testing.T) {
		member := createTestMemberUser(ctx, t, database)
		randInt := rand.Intn(1000000)
		ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
			Title: fmt.Sprintf("Mixed Credit Event %d", randInt), Slug: fmt.Sprintf("mixed-credit-%d", randInt),
			Category: "social", LocationName: "Kisumu", MeetingPoint: "Pier", PriceKes: 5000, Capacity: 10,
			StartsAt: time.Now().Add(7 * 24 * time.Hour), Status: "published", CreatedBy: pgtype.UUID{Bytes: adminUser.ID, Valid: true},
		})
		if err != nil {
			t.Fatalf("create event: %v", err)
		}
		_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: ev.ID, SeatsHeld: 1})

		ref, _ := booking.GenerateReference()
		bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
			Reference: ref, UserID: member.ID, EventID: ev.ID, Seats: 1,
			UnitPriceKes: 5000, DiscountKes: 2000, TotalKes: 3000,
			ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
			Plan: "full", TermsVersion: member.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		})
		if err != nil {
			t.Fatalf("create booking: %v", err)
		}

		cr, _ := database.Queries.CreateCredit(ctx, gen.CreateCreditParams{
			UserID: member.ID, AmountKes: 2000, RemainingKes: 0, ExpiresAt: time.Now().Add(90 * 24 * time.Hour),
		})
		_, _ = database.Queries.CreateCreditUse(ctx, gen.CreateCreditUseParams{CreditID: cr.ID, BookingID: bkg.ID, AmountKes: 2000})
		rcptS1 := fmt.Sprintf("RVS1%d", time.Now().UnixNano()%1000000000)
		pmtS1, _ := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{BookingID: bkg.ID, AmountKes: 3000, Phone: *member.Phone})
		_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{ID: pmtS1.ID, Status: "succeeded", MpesaReceipt: &rcptS1})
		_, _ = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{ID: bkg.ID, Status: "confirmed", PaidKes: 3000})

		invokeRefundVoid(t, bkg.ID)

		bkgCheck, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
		if bkgCheck.RefundDueKes != 3000 {
			t.Errorf("expected cash refund_due_kes 3000, got %d", bkgCheck.RefundDueKes)
		}
		crCheck, _ := database.Queries.GetCreditByID(ctx, cr.ID)
		if crCheck.RemainingKes != 2000 || crCheck.Status != "active" {
			t.Errorf("expected credit restored to 2000 active, got %d (%s)", crCheck.RemainingKes, crCheck.Status)
		}
	})

	t.Run("paid_fully_in_cash", func(t *testing.T) {
		member := createTestMemberUser(ctx, t, database)
		randInt := rand.Intn(1000000)
		ev, _ := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
			Title: fmt.Sprintf("Full Cash Event %d", randInt), Slug: fmt.Sprintf("full-cash-%d", randInt),
			Category: "social", LocationName: "Kisumu", MeetingPoint: "Pier", PriceKes: 5000, Capacity: 10,
			StartsAt: time.Now().Add(7 * 24 * time.Hour), Status: "published", CreatedBy: pgtype.UUID{Bytes: adminUser.ID, Valid: true},
		})
		_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: ev.ID, SeatsHeld: 1})

		ref, _ := booking.GenerateReference()
		bkg, _ := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
			Reference: ref, UserID: member.ID, EventID: ev.ID, Seats: 1,
			UnitPriceKes: 5000, DiscountKes: 0, TotalKes: 5000,
			ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
			Plan: "full", TermsVersion: member.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		})
		rcptS2 := fmt.Sprintf("RVS2%d", time.Now().UnixNano()%1000000000)
		pmtS2, _ := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{BookingID: bkg.ID, AmountKes: 5000, Phone: *member.Phone})
		_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{ID: pmtS2.ID, Status: "succeeded", MpesaReceipt: &rcptS2})
		_, _ = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{ID: bkg.ID, Status: "confirmed", PaidKes: 5000})

		invokeRefundVoid(t, bkg.ID)

		bkgCheck, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
		if bkgCheck.RefundDueKes != 5000 {
			t.Errorf("expected cash refund_due_kes 5000, got %d", bkgCheck.RefundDueKes)
		}
		refunds, _ := database.Queries.GetRefundsForBooking(ctx, bkg.ID)
		if len(refunds) != 1 || refunds[0].AmountKes != 5000 || refunds[0].Status != "due" {
			t.Errorf("expected 1 due refund of 5000, got %+v", refunds)
		}
	})

	t.Run("paid_fully_by_credit_no_cash_refund", func(t *testing.T) {
		member := createTestMemberUser(ctx, t, database)
		randInt := rand.Intn(1000000)
		ev, _ := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
			Title: fmt.Sprintf("Full Credit Event %d", randInt), Slug: fmt.Sprintf("full-credit-%d", randInt),
			Category: "social", LocationName: "Kisumu", MeetingPoint: "Pier", PriceKes: 5000, Capacity: 10,
			StartsAt: time.Now().Add(7 * 24 * time.Hour), Status: "published", CreatedBy: pgtype.UUID{Bytes: adminUser.ID, Valid: true},
		})
		_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: ev.ID, SeatsHeld: 1})

		ref, _ := booking.GenerateReference()
		bkg, _ := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
			Reference: ref, UserID: member.ID, EventID: ev.ID, Seats: 1,
			UnitPriceKes: 5000, DiscountKes: 5000, TotalKes: 0,
			ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
			Plan: "full", TermsVersion: member.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		})
		cr, _ := database.Queries.CreateCredit(ctx, gen.CreateCreditParams{
			UserID: member.ID, AmountKes: 5000, RemainingKes: 0, ExpiresAt: time.Now().Add(90 * 24 * time.Hour),
		})
		_, _ = database.Queries.CreateCreditUse(ctx, gen.CreateCreditUseParams{CreditID: cr.ID, BookingID: bkg.ID, AmountKes: 5000})
		_, _ = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{ID: bkg.ID, Status: "confirmed", PaidKes: 0})

		invokeRefundVoid(t, bkg.ID)

		bkgCheck, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
		if bkgCheck.RefundDueKes != 0 {
			t.Errorf("expected 0 cash refund_due_kes for 100%% credit booking, got %d", bkgCheck.RefundDueKes)
		}
		refunds, _ := database.Queries.GetRefundsForBooking(ctx, bkg.ID)
		if len(refunds) != 0 {
			t.Errorf("expected 0 refund rows for 100%% credit booking, got %d", len(refunds))
		}
		crCheck, _ := database.Queries.GetCreditByID(ctx, cr.ID)
		if crCheck.RemainingKes != 5000 || crCheck.Status != "active" {
			t.Errorf("expected credit restored to 5000 active, got %d (%s)", crCheck.RemainingKes, crCheck.Status)
		}
	})

	t.Run("partial_earlier_refund", func(t *testing.T) {
		member := createTestMemberUser(ctx, t, database)
		randInt := rand.Intn(1000000)
		ev, _ := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
			Title: fmt.Sprintf("Partial Refund Event %d", randInt), Slug: fmt.Sprintf("partial-refund-%d", randInt),
			Category: "social", LocationName: "Kisumu", MeetingPoint: "Pier", PriceKes: 5000, Capacity: 10,
			StartsAt: time.Now().Add(7 * 24 * time.Hour), Status: "published", CreatedBy: pgtype.UUID{Bytes: adminUser.ID, Valid: true},
		})
		_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: ev.ID, SeatsHeld: 1})

		ref, _ := booking.GenerateReference()
		bkg, _ := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
			Reference: ref, UserID: member.ID, EventID: ev.ID, Seats: 1,
			UnitPriceKes: 5000, DiscountKes: 0, TotalKes: 5000,
			ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
			Plan: "full", TermsVersion: member.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		})
		rcptS4 := fmt.Sprintf("RVS4%d", time.Now().UnixNano()%1000000000)
		pmtS4, _ := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{BookingID: bkg.ID, AmountKes: 5000, Phone: *member.Phone})
		_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{ID: pmtS4.ID, Status: "succeeded", MpesaReceipt: &rcptS4})
		_, _ = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{ID: bkg.ID, Status: "confirmed", PaidKes: 5000})

		// Record partial earlier paid refund of 2000 KES
		rf, _ := database.Queries.InsertRefundForBooking(ctx, gen.InsertRefundForBookingParams{
			BookingID: bkg.ID, AmountKes: 2000, Reason: "Partial price adjustment",
		})
		mpesaMethod := "mpesa_manual"
		mpesaCode := fmt.Sprintf("PARTIAL%03d", randInt%1000)
		note := "Partial refund paid"
		_, err := database.Queries.MarkRefundPaid(ctx, gen.MarkRefundPaidParams{
			ID: rf.ID, RecordedBy: pgtype.UUID{Bytes: adminUser.ID, Valid: true},
			Method: &mpesaMethod, MpesaCode: &mpesaCode, Note: &note,
		})
		if err != nil {
			t.Fatalf("mark partial refund paid: %v", err)
		}

		invokeRefundVoid(t, bkg.ID)

		bkgCheck, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
		if bkgCheck.RefundDueKes != 3000 {
			t.Errorf("expected remaining net cash refund_due_kes 3000 (5000 paid - 2000 already paid), got %d", bkgCheck.RefundDueKes)
		}
		refunds, _ := database.Queries.GetRefundsForBooking(ctx, bkg.ID)
		foundDue3000 := false
		for _, r := range refunds {
			if r.Status == "due" && r.AmountKes == 3000 {
				foundDue3000 = true
			}
		}
		if !foundDue3000 {
			t.Errorf("expected a due refund of 3000, got %+v", refunds)
		}
	})
}


package payments_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/booking"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
)

func TestPaymentCallback_FinalizedBookings_DuplicateOrOverpayment(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	defer database.Close()
	ctx := context.Background()

	cfg := &config.Config{
		AppEnv: "development",
	}
	processor := payments.NewProcessor(cfg, database, nil, nil)

	finalizedStatuses := []string{"confirmed", "cancelled", "refunded", "needs_refund", "forfeited"}

	for _, bStatus := range finalizedStatuses {
		t.Run("BookingStatus_"+bStatus, func(t *testing.T) {
			user := createTestUser(ctx, t, database)
			event := createTestEvent(ctx, t, database, 10, false)

			// Initial event seats held
			eventBefore, err := database.Queries.GetEventByID(ctx, event.ID)
			if err != nil {
				t.Fatalf("get event: %v", err)
			}

			ref, _ := booking.GenerateReference()
			expiresAt := time.Now().Add(10 * time.Minute)
			bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
				Reference:       ref,
				UserID:          user.ID,
				EventID:         event.ID,
				Seats:           2,
				UnitPriceKes:    2500,
				TotalKes:        5000,
				ExpiresAt:       pgtype.Timestamptz{Time: expiresAt, Valid: true},
				Plan:            "full",
				TermsVersion:    user.TermsVersion,
				TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
			})
			if err != nil {
				t.Fatalf("create booking: %v", err)
			}

			// Force booking into the finalized status
			cancelReason := "status setup for test"
			if bStatus == "confirmed" {
				_ = createSucceededPayment(ctx, t, database, bkg.ID, 5000)
				_, err = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
					ID:      bkg.ID,
					Status:  "confirmed",
					PaidKes: 5000,
				})
				if err != nil {
					t.Fatalf("set booking confirmed: %v", err)
				}
			}
			bkgUpdated, err := database.Queries.UpdateBookingStatus(ctx, gen.UpdateBookingStatusParams{
				ID:           bkg.ID,
				Status:       bStatus,
				RefundDueKes: 0,
				CancelReason: &cancelReason,
			})
			if err != nil {
				t.Fatalf("set booking status to %s: %v", bStatus, err)
			}

			// Record booking state before callback
			seatsBefore := bkgUpdated.Seats
			paidBefore := bkgUpdated.PaidKes
			statusBefore := bkgUpdated.Status

			// A new payment arrives (e.g. overpayment or late second payment)
			checkoutID := fmt.Sprintf("ws_CO_OVERPAY_%s_%d", bStatus, rand.Intn(1000000))
			payment, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
				BookingID:         bkg.ID,
				AmountKes:         5000,
				Phone:             "254712345678",
				CheckoutRequestID: &checkoutID,
			})
			if err != nil {
				t.Fatalf("create payment: %v", err)
			}

			// Move payment to pending
			merchantID := "MR-OVERPAY-123"
			_, err = database.Queries.UpdatePaymentPending(ctx, gen.UpdatePaymentPendingParams{
				ID:                payment.ID,
				MerchantRequestID: &merchantID,
				CheckoutRequestID: &checkoutID,
			})
			if err != nil {
				t.Fatalf("update payment pending: %v", err)
			}

			// Send success callback
			receipt := fmt.Sprintf("RCPT%s%d", bStatus[:3], rand.Intn(100000))
			res, err := processor.ProcessPaymentResult(ctx, payments.PaymentInput{
				CheckoutRequestID: checkoutID,
				MerchantRequestID: merchantID,
				ResultCode:        0,
				ResultDesc:        "The service request is processed successfully.",
				MpesaReceipt:      receipt,
				AmountPaid:        5000,
				PhonePaid:         "254712345678",
				TransactionAt:     time.Now(),
				Source:            "callback",
				ClientIP:          "127.0.0.1",
			})
			if err != nil {
				t.Fatalf("ProcessPaymentResult returned unexpected error: %v", err)
			}
			if res != payments.ResultApplied {
				t.Errorf("expected ResultApplied, got %v", res)
			}

			// 1. Verify booking was NOT changed
			bkgAfter, err := database.Queries.GetBookingByID(ctx, bkg.ID)
			if err != nil {
				t.Fatalf("get booking after: %v", err)
			}
			if bkgAfter.Status != statusBefore {
				t.Errorf("booking status changed: expected %s, got %s", statusBefore, bkgAfter.Status)
			}
			if bkgAfter.PaidKes != paidBefore {
				t.Errorf("booking paid_kes changed: expected %d, got %d", paidBefore, bkgAfter.PaidKes)
			}
			if bkgAfter.Seats != seatsBefore {
				t.Errorf("booking seats changed: expected %d, got %d", seatsBefore, bkgAfter.Seats)
			}

			// 2. Verify event seats held was NOT changed (no re-holding)
			eventAfter, err := database.Queries.GetEventByID(ctx, event.ID)
			if err != nil {
				t.Fatalf("get event after: %v", err)
			}
			if eventAfter.SeatsHeld != eventBefore.SeatsHeld {
				t.Errorf("event seats_held was modified: before %d, after %d", eventBefore.SeatsHeld, eventAfter.SeatsHeld)
			}

			// 3. Verify payment recorded as succeeded with its receipt and flagged duplicate_or_overpayment
			pRow, err := database.Queries.GetPaymentByID(ctx, payment.ID)
			if err != nil {
				t.Fatalf("get payment after: %v", err)
			}
			if pRow.Status != "succeeded" {
				t.Errorf("expected payment status 'succeeded', got '%s'", pRow.Status)
			}
			if pRow.MpesaReceipt == nil || *pRow.MpesaReceipt != receipt {
				t.Errorf("expected receipt %s, got %v", receipt, pRow.MpesaReceipt)
			}
			if pRow.FlaggedReason == nil || *pRow.FlaggedReason != "duplicate_or_overpayment" {
				t.Errorf("expected flagged_reason 'duplicate_or_overpayment', got %v", pRow.FlaggedReason)
			}

			// 4. Verify refund-due row created
			refunds, err := database.Queries.GetRefundsForBooking(ctx, bkg.ID)
			if err != nil {
				t.Fatalf("get refunds: %v", err)
			}
			foundRefund := false
			for _, r := range refunds {
				if r.Status == "due" && r.AmountKes == 5000 {
					foundRefund = true
					break
				}
			}
			if !foundRefund {
				t.Errorf("expected refund-due row with KES 5000, found refunds: %+v", refunds)
			}

			// 5. Verify attention queue queries show the item
			dueList, err := database.Queries.ListDueRefundsAdmin(ctx)
			if err != nil {
				t.Fatalf("ListDueRefundsAdmin: %v", err)
			}
			foundInDue := false
			for _, r := range dueList {
				if r.BookingID == bkg.ID {
					foundInDue = true
					break
				}
			}
			if !foundInDue {
				t.Errorf("expected refund to appear in ListDueRefundsAdmin")
			}

			flaggedList, err := database.Queries.ListFlaggedPaymentsAdmin(ctx)
			if err != nil {
				t.Fatalf("ListFlaggedPaymentsAdmin: %v", err)
			}
			foundInFlagged := false
			for _, p := range flaggedList {
				if p.ID == payment.ID {
					foundInFlagged = true
					break
				}
			}
			if !foundInFlagged {
				t.Errorf("expected payment %s to appear in ListFlaggedPaymentsAdmin", payment.ID)
			}
		})
	}
}

func TestIdempotentTicketCreation(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	defer database.Close()
	ctx := context.Background()

	cfg := &config.Config{
		AppEnv: "development",
	}
	processor := payments.NewProcessor(cfg, database, nil, nil)

	user := createTestUser(ctx, t, database)
	event := createTestEvent(ctx, t, database, 10, false)

	ref, _ := booking.GenerateReference()
	expiresAt := time.Now().Add(10 * time.Minute)
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          user.ID,
		EventID:         event.ID,
		Seats:           2,
		UnitPriceKes:    3000,
		TotalKes:        6000,
		ExpiresAt:       pgtype.Timestamptz{Time: expiresAt, Valid: true},
		Plan:            "full",
		TermsVersion:    user.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	checkoutID := fmt.Sprintf("ws_CO_IDEM_%d", rand.Intn(1000000))
	payment, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         bkg.ID,
		AmountKes:         6000,
		Phone:             "254712345678",
		CheckoutRequestID: &checkoutID,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}

	merchantID := "MR-IDEM-123"
	_, err = database.Queries.UpdatePaymentPending(ctx, gen.UpdatePaymentPendingParams{
		ID:                payment.ID,
		MerchantRequestID: &merchantID,
		CheckoutRequestID: &checkoutID,
	})
	if err != nil {
		t.Fatalf("update payment pending: %v", err)
	}

	receipt := fmt.Sprintf("RCPTIDEM%d", rand.Intn(100000))
	res, err := processor.ProcessPaymentResult(ctx, payments.PaymentInput{
		CheckoutRequestID: checkoutID,
		MerchantRequestID: merchantID,
		ResultCode:        0,
		ResultDesc:        "The service request is processed successfully.",
		MpesaReceipt:      receipt,
		AmountPaid:        6000,
		PhonePaid:         "254712345678",
		TransactionAt:     time.Now(),
		Source:            "callback",
		ClientIP:          "127.0.0.1",
	})
	if err != nil || res != payments.ResultApplied {
		t.Fatalf("first payment failed: %v", err)
	}

	// Verify exactly 2 tickets created
	tickets1, err := database.Queries.GetTicketsForBooking(ctx, bkg.ID)
	if err != nil || len(tickets1) != 2 {
		t.Fatalf("expected 2 tickets, got %d (err: %v)", len(tickets1), err)
	}

	// Verify that seat numbers are 1 and 2
	seatMap := make(map[int16]string)
	for _, tk := range tickets1 {
		seatMap[tk.SeatNo] = tk.Code
	}
	if len(seatMap) != 2 || seatMap[1] == "" || seatMap[2] == "" {
		t.Fatalf("unexpected seats map: %+v", seatMap)
	}
}

func TestLateSuccessCallback_ClearAndResolveErrorsRollBackAndQueueUnresolved(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	defer database.Close()
	ctx := context.Background()

	cfg := &config.Config{AppEnv: "development"}
	adminUser := createTestUser(ctx, t, database)

	for _, bStatus := range []string{"expired", "cancelled"} {
		t.Run("PreviouslyResolvedPaymentOn_"+bStatus+"_Booking", func(t *testing.T) {
			user := createTestUser(ctx, t, database)
			event := createTestEvent(ctx, t, database, 10, false)

			ref, _ := booking.GenerateReference()
			bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
				Reference:       ref,
				UserID:          user.ID,
				EventID:         event.ID,
				Seats:           1,
				UnitPriceKes:    3000,
				TotalKes:        3000,
				ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(-15 * time.Minute), Valid: true},
				Plan:            "full",
				TermsVersion:    user.TermsVersion,
				TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
			})
			if err != nil {
				t.Fatalf("create booking: %v", err)
			}

			reason := "setup status " + bStatus
			_, err = database.Queries.UpdateBookingStatus(ctx, gen.UpdateBookingStatusParams{
				ID:           bkg.ID,
				Status:       bStatus,
				CancelReason: &reason,
			})
			if err != nil {
				t.Fatalf("update booking status: %v", err)
			}

			checkoutID := fmt.Sprintf("ws_CO_CLR_%s_%d", bStatus, rand.Intn(1000000))
			pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
				BookingID:         bkg.ID,
				AmountKes:         3000,
				Phone:             "254712345678",
				CheckoutRequestID: &checkoutID,
			})
			if err != nil {
				t.Fatalf("create payment: %v", err)
			}

			// Simulate admin previously rejecting & resolving the flagged payment
			resNote := "Rejected before late callback arrived"
			_, err = database.Queries.ResolvePaymentFlag(ctx, gen.ResolvePaymentFlagParams{
				ID:             pmt.ID,
				Status:         "failed",
				ResolvedBy:     pgtype.UUID{Bytes: adminUser.ID, Valid: true},
				ResolutionNote: &resNote,
			})
			if err != nil {
				t.Fatalf("resolve payment flag: %v", err)
			}

			// 1. Force ClearPaymentResolution failure -> entire transaction MUST roll back
			processor := payments.NewProcessor(cfg, database, nil, nil)
			processor.SetResolutionHooksForTest(
				func(ctx context.Context, q *gen.Queries, arg gen.ClearPaymentResolutionParams) (gen.Payment, error) {
					return gen.Payment{}, errors.New("simulated ClearPaymentResolution DB error")
				},
				nil,
			)

			receipt := fmt.Sprintf("CLR%s%d", strings.ToUpper(bStatus[:3]), time.Now().UnixNano())
			res, err := processor.ProcessPaymentResult(ctx, payments.PaymentInput{
				CheckoutRequestID: checkoutID,
				ResultCode:        0,
				ResultDesc:        "Success",
				MpesaReceipt:      receipt,
				AmountPaid:        3000,
				PhonePaid:         "254712345678",
				TransactionAt:     time.Now(),
				Source:            "callback",
				ClientIP:          "127.0.0.1",
			})
			if err == nil || res != payments.ResultError {
				t.Fatalf("expected ResultError when ClearPaymentResolution fails, got res=%v err=%v", res, err)
			}

			// Verify full rollback: payment stayed 'failed', no refund created
			pmtRolled, _ := database.Queries.GetPaymentByID(ctx, pmt.ID)
			if pmtRolled.Status != "failed" || !pmtRolled.ResolvedAt.Valid {
				t.Errorf("expected full rollback to failed & resolved, got status=%s resolved_at=%v", pmtRolled.Status, pmtRolled.ResolvedAt)
			}
			refundsBefore, _ := database.Queries.GetRefundsForBooking(ctx, bkg.ID)
			if len(refundsBefore) != 0 {
				t.Errorf("expected 0 refunds after rolled-back callback, got %d", len(refundsBefore))
			}

			// 2. Retry cleanly without failure hook -> payment is succeeded, UNRESOLVED (resolved_at NULL), in attention queue with refund row
			processor.SetResolutionHooksForTest(nil, nil)
			res2, err := processor.ProcessPaymentResult(ctx, payments.PaymentInput{
				CheckoutRequestID: checkoutID,
				ResultCode:        0,
				ResultDesc:        "Success",
				MpesaReceipt:      receipt,
				AmountPaid:        3000,
				PhonePaid:         "254712345678",
				TransactionAt:     time.Now(),
				Source:            "callback",
				ClientIP:          "127.0.0.1",
			})
			if err != nil || res2 != payments.ResultApplied {
				t.Fatalf("expected clean retry to succeed, got res=%v err=%v", res2, err)
			}

			pmtAfter, _ := database.Queries.GetPaymentByID(ctx, pmt.ID)
			if pmtAfter.Status != "succeeded" || pmtAfter.ResolvedAt.Valid {
				t.Errorf("expected succeeded payment with resolved_at NULL so it appears in queue, got status=%s resolved_at=%v", pmtAfter.Status, pmtAfter.ResolvedAt)
			}

			flaggedQueue, err := database.Queries.ListFlaggedPaymentsAdmin(ctx)
			if err != nil {
				t.Fatalf("ListFlaggedPaymentsAdmin: %v", err)
			}
			inQueue := false
			for _, item := range flaggedQueue {
				if item.ID == pmt.ID {
					inQueue = true
					break
				}
			}
			if !inQueue {
				t.Errorf("expected late callback payment %s to appear unresolved in attention queue", pmt.ID)
			}

			refundsAfter, _ := database.Queries.GetRefundsForBooking(ctx, bkg.ID)
			if len(refundsAfter) != 1 || refundsAfter[0].Status != "due" || refundsAfter[0].AmountKes != 3000 {
				t.Errorf("expected 1 due refund of 3000 KES, got %+v", refundsAfter)
			}
		})
	}

	t.Run("ResolvePaymentFlagErrorRollsBackConfirmation", func(t *testing.T) {
		user := createTestUser(ctx, t, database)
		event := createTestEvent(ctx, t, database, 10, false)
		_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: event.ID, SeatsHeld: 1})

		ref, _ := booking.GenerateReference()
		bkg, _ := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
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

		checkoutID := fmt.Sprintf("ws_CO_RESFAIL_%d", rand.Intn(1000000))
		pmt, _ := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
			BookingID: bkg.ID, AmountKes: 2500, Phone: "254712345678", CheckoutRequestID: &checkoutID,
		})
		flagReason := "verify in the M-Pesa statement"
		_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
			ID: pmt.ID, Status: "flagged", FlaggedReason: &flagReason,
		})

		processor := payments.NewProcessor(cfg, database, nil, nil)
		processor.SetResolutionHooksForTest(
			nil,
			func(ctx context.Context, q *gen.Queries, arg gen.ResolvePaymentFlagParams) (gen.Payment, error) {
				return gen.Payment{}, errors.New("simulated ResolvePaymentFlag DB error")
			},
		)

		res, err := processor.ProcessPaymentResult(ctx, payments.PaymentInput{
			CheckoutRequestID: checkoutID,
			ResultCode:        0,
			ResultDesc:        "Success",
			MpesaReceipt:      fmt.Sprintf("RFERR%05d", rand.Intn(100000)),
			AmountPaid:        2500,
			PhonePaid:         "254712345678",
			TransactionAt:     time.Now(),
			Source:            "callback",
			ClientIP:          "127.0.0.1",
		})
		if err == nil || res != payments.ResultError {
			t.Fatalf("expected ResultError on ResolvePaymentFlag failure, got res=%v err=%v", res, err)
		}

		pmtAfter, _ := database.Queries.GetPaymentByID(ctx, pmt.ID)
		if pmtAfter.Status != "flagged" {
			t.Errorf("expected payment rolled back to 'flagged', got %s", pmtAfter.Status)
		}
		bkgAfter, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
		if bkgAfter.Status != "pending_payment" || bkgAfter.PaidKes != 0 {
			t.Errorf("expected booking rolled back to pending_payment / paid=0, got status=%s paid=%d", bkgAfter.Status, bkgAfter.PaidKes)
		}
	})
}

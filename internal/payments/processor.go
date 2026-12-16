package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/notify"
)

func jsonDetail(msg string) []byte {
	b, _ := json.Marshal(map[string]string{"detail": msg})
	return b
}

var (
	ErrPaymentNotFound  = errors.New("payment not found")
	ErrDuplicatePayment = errors.New("duplicate payment callback")
	ErrAmountMismatch   = errors.New("amount mismatch")
)

type ProcessResult string

const (
	ResultApplied        ProcessResult = "applied"
	ResultPending        ProcessResult = "pending"
	ResultDuplicate      ProcessResult = "duplicate"
	ResultUnknownPayment ProcessResult = "unknown_payment"
	ResultAmountMismatch ProcessResult = "amount_mismatch"
	ResultPhoneMismatch  ProcessResult = "phone_mismatch"
	ResultError          ProcessResult = "error"
)

type PaymentInput struct {
	CheckoutRequestID string
	MerchantRequestID string
	ResultCode        int
	ResultDesc        string
	MpesaReceipt      string
	AmountPaid        int32
	PhonePaid         string
	TransactionAt     time.Time
	Source            string // "mpesa_callback" or "reconciliation_worker"
	ClientIP          string
}

type Processor struct {
	cfg             *config.Config
	db              *db.DB
	audit           *audit.Service
	notify          *notify.Service
	clearResolution func(ctx context.Context, q *gen.Queries, arg gen.ClearPaymentResolutionParams) (gen.Payment, error)
	resolveFlag     func(ctx context.Context, q *gen.Queries, arg gen.ResolvePaymentFlagParams) (gen.Payment, error)
}

func (p *Processor) SetResolutionHooksForTest(
	clearFn func(ctx context.Context, q *gen.Queries, arg gen.ClearPaymentResolutionParams) (gen.Payment, error),
	resolveFn func(ctx context.Context, q *gen.Queries, arg gen.ResolvePaymentFlagParams) (gen.Payment, error),
) {
	p.clearResolution = clearFn
	p.resolveFlag = resolveFn
}

func NewProcessor(cfg *config.Config, database *db.DB, audit *audit.Service, notify *notify.Service) *Processor {
	return &Processor{
		cfg:    cfg,
		db:     database,
		audit:  audit,
		notify: notify,
	}
}

// FlagReasonVerifyStatement is the flagged_reason assigned when an STK query
// reports success without a real callback, requiring admin M-Pesa statement check.
const FlagReasonVerifyStatement = "verify in the M-Pesa statement"

// FlagReasonPendingUnconfirmed is the flagged_reason assigned when a pending STK payment
// remains unconfirmed (e.g. repeated 4999 / unknown / error query results) past the 10-minute window.
const FlagReasonPendingUnconfirmed = "Payment unconfirmed after 10 minutes — verify in the M-Pesa statement"

// FlagMeansMoneyMayBeTaken reports whether a flagged_reason indicates M-Pesa funds
// may have been deducted (either Daraja query reported success without a callback, or
// pending verification timed out past 10 minutes), requiring an M-Pesa statement check
// and explicit confirmation before rejecting.
func FlagMeansMoneyMayBeTaken(reason *string) bool {
	if reason == nil {
		return false
	}
	return *reason == FlagReasonVerifyStatement || *reason == FlagReasonPendingUnconfirmed
}

// FlagUnconfirmedSuccess flags a payment as unconfirmed when the reconciliation worker
// receives a success response from Daraja STK query without a real callback.
// It only flags a payment that is still pending, sets the flagged reason to
// FlagReasonVerifyStatement, does not touch the booking, and issues no tickets.
// If the real callback arrives later, it completes the payment with the genuine receipt.
func (p *Processor) FlagUnconfirmedSuccess(ctx context.Context, checkoutRequestID string) error {
	return p.db.WithTx(ctx, func(q *gen.Queries, tx pgx.Tx) error {
		payment, err := q.GetPaymentByCheckoutReqIDForUpdate(ctx, &checkoutRequestID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrPaymentNotFound
			}
			return fmt.Errorf("lock payment: %w", err)
		}

		if payment.Status != "pending" {
			return nil
		}

		flagReason := FlagReasonVerifyStatement
		toStatus := "flagged"
		_, err = q.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
			ID:            payment.ID,
			Status:        toStatus,
			FlaggedReason: &flagReason,
		})
		if err != nil {
			return fmt.Errorf("update payment status flagged: %w", err)
		}

		_, err = q.LogPaymentEvent(ctx, gen.LogPaymentEventParams{
			PaymentID:  payment.ID,
			FromStatus: &payment.Status,
			ToStatus:   toStatus,
			Source:     "query",
			Detail:     jsonDetail(flagReason),
		})
		if err != nil {
			return fmt.Errorf("log payment event flagged: %w", err)
		}

		return nil
	})
}

// ProcessPaymentResult is the ONE shared Go function used by both the webhook
// and the reconciliation worker to atomically process payment results.
func (p *Processor) ProcessPaymentResult(ctx context.Context, input PaymentInput) (ProcessResult, error) {
	var finalResult ProcessResult = ResultApplied

	err := p.db.WithTx(ctx, func(q *gen.Queries, tx pgx.Tx) error {
		// 1. Lock payment FOR UPDATE
		payment, err := q.GetPaymentByCheckoutReqIDForUpdate(ctx, &input.CheckoutRequestID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				finalResult = ResultUnknownPayment
				return ErrPaymentNotFound
			}
			finalResult = ResultError
			return fmt.Errorf("lock payment: %w", err)
		}

		// 2. Check if already succeeded
		if payment.Status == "succeeded" {
			finalResult = ResultDuplicate
			return ErrDuplicatePayment
		}

		// A real callback (or prior resolution) always wins over a stale query poll.
		if input.Source == "query" && payment.Status != "pending" && payment.Status != "initiated" {
			finalResult = ResultDuplicate
			return nil
		}

		// Non-final STK query result codes (e.g. 4999 still processing, or unknown codes)
		// must never mark a payment failed.
		if input.Source == "query" && input.ResultCode != 0 && !IsFinalSTKResultCode(input.ResultCode) {
			finalResult = ResultPending
			return nil
		}

		resultDesc := input.ResultDesc
		resultCode := fmt.Sprintf("%d", input.ResultCode)

		// 3. Handle M-Pesa failure / user cancellation (non-zero ResultCode)
		if input.ResultCode != 0 {
			toStatus := "failed"
			if input.ResultCode == 1032 {
				toStatus = "cancelled"
			}
			_, err = q.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
				ID:         payment.ID,
				Status:     toStatus,
				ResultCode: &resultCode,
				ResultDesc: &resultDesc,
			})
			if err != nil {
				finalResult = ResultError
				return fmt.Errorf("update payment %s: %w", toStatus, err)
			}

			if payment.Status == "flagged" {
				resNote := fmt.Sprintf("Resolved by %s failure (ResultCode %s)", input.Source, resultCode)
				resolveArg := gen.ResolvePaymentFlagParams{
					ID:             payment.ID,
					Status:         toStatus,
					ResolvedBy:     pgtype.UUID{Valid: false},
					ResolutionNote: &resNote,
				}
				if p.resolveFlag != nil {
					_, err = p.resolveFlag(ctx, q, resolveArg)
				} else {
					_, err = q.ResolvePaymentFlag(ctx, resolveArg)
				}
				if err != nil {
					finalResult = ResultError
					return fmt.Errorf("resolve payment flag on %s: %w", toStatus, err)
				}
			}

			// Log payment event
			_, err = q.LogPaymentEvent(ctx, gen.LogPaymentEventParams{
				PaymentID:  payment.ID,
				FromStatus: &payment.Status,
				ToStatus:   toStatus,
				Source:     input.Source,
				Detail:     jsonDetail(resultDesc),
			})
			if err != nil {
				finalResult = ResultError
				return fmt.Errorf("log payment event %s: %w", toStatus, err)
			}

			finalResult = ResultApplied
			return nil
		}

		// 4. Verify amount matches the payment record
		if input.AmountPaid != payment.AmountKes {
			flagReason := fmt.Sprintf("Amount mismatch: expected KES %d, received KES %d", payment.AmountKes, input.AmountPaid)
			toStatus := "flagged"
			_, err = q.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
				ID:                payment.ID,
				Status:            toStatus,
				MpesaReceipt:      &input.MpesaReceipt,
				ResultCode:        &resultCode,
				ResultDesc:        &resultDesc,
				CallbackAmountKes: &input.AmountPaid,
				CallbackPhone:     &input.PhonePaid,
				TransactionAt:     pgtype.Timestamptz{Time: input.TransactionAt, Valid: true},
				FlaggedReason:     &flagReason,
			})
			if err != nil {
				finalResult = ResultError
				return fmt.Errorf("update payment flagged: %w", err)
			}

			_, err = q.LogPaymentEvent(ctx, gen.LogPaymentEventParams{
				PaymentID:  payment.ID,
				FromStatus: &payment.Status,
				ToStatus:   toStatus,
				Source:     input.Source,
				Detail:     jsonDetail(flagReason),
			})
			if err != nil {
				finalResult = ResultError
				return fmt.Errorf("log payment event flagged: %w", err)
			}

			finalResult = ResultAmountMismatch
			return nil
		}

		// 5. Verify phone number matches the payment record (flagged, not rejected)
		phoneExpected := strings.TrimSpace(payment.Phone)
		if normExpected, err := auth.NormalizePhone(phoneExpected); err == nil {
			phoneExpected = normExpected
		}
		phoneReceived := strings.TrimSpace(input.PhonePaid)
		if normReceived, err := auth.NormalizePhone(phoneReceived); err == nil {
			phoneReceived = normReceived
		}

		if phoneReceived != "" && phoneExpected != phoneReceived {
			flagReason := fmt.Sprintf("Phone mismatch: expected %s, received %s", payment.Phone, input.PhonePaid)
			toStatus := "flagged"
			_, err = q.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
				ID:                payment.ID,
				Status:            toStatus,
				MpesaReceipt:      &input.MpesaReceipt,
				ResultCode:        &resultCode,
				ResultDesc:        &resultDesc,
				CallbackAmountKes: &input.AmountPaid,
				CallbackPhone:     &input.PhonePaid,
				TransactionAt:     pgtype.Timestamptz{Time: input.TransactionAt, Valid: true},
				FlaggedReason:     &flagReason,
			})
			if err != nil {
				finalResult = ResultError
				return fmt.Errorf("update payment flagged (phone mismatch): %w", err)
			}

			_, err = q.LogPaymentEvent(ctx, gen.LogPaymentEventParams{
				PaymentID:  payment.ID,
				FromStatus: &payment.Status,
				ToStatus:   toStatus,
				Source:     input.Source,
				Detail:     jsonDetail(flagReason),
			})
			if err != nil {
				finalResult = ResultError
				return fmt.Errorf("log payment event flagged: %w", err)
			}

			if p.audit != nil {
				_ = p.audit.Log(ctx, nil, "system", "payment_flagged_phone_mismatch", "payment", payment.ID.String(), nil, map[string]any{
					"booking_id":     payment.BookingID,
					"expected_phone": payment.Phone,
					"received_phone": input.PhonePaid,
					"amount_kes":     input.AmountPaid,
					"receipt":        input.MpesaReceipt,
					"reason":         flagReason,
				}, input.ClientIP)
			}

			finalResult = ResultPhoneMismatch
			return nil
		}

		// 6. Lock booking FOR UPDATE
		booking, err := q.GetBookingForUpdate(ctx, payment.BookingID)
		if err != nil {
			finalResult = ResultError
			return fmt.Errorf("lock booking: %w", err)
		}

		// 7. Check if payment arrived for an already finalized / non-held booking:
		// confirmed, cancelled, refunded, needs_refund, forfeited, or expired.
		// A success callback for these must not re-hold seats or change the booking.
		if booking.Status == "confirmed" || booking.Status == "cancelled" || booking.Status == "refunded" || booking.Status == "needs_refund" || booking.Status == "forfeited" || booking.Status == "expired" {
			flagReason := "duplicate_or_overpayment"
			toStatus := "succeeded"
			_, err = q.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
				ID:                payment.ID,
				Status:            toStatus,
				MpesaReceipt:      &input.MpesaReceipt,
				ResultCode:        &resultCode,
				ResultDesc:        &resultDesc,
				CallbackAmountKes: &input.AmountPaid,
				CallbackPhone:     &input.PhonePaid,
				TransactionAt:     pgtype.Timestamptz{Time: input.TransactionAt, Valid: true},
				FlaggedReason:     &flagReason,
			})
			if err != nil {
				finalResult = ResultError
				return fmt.Errorf("update payment succeeded (duplicate_or_overpayment): %w", err)
			}

			if payment.ResolvedAt.Valid {
				clearNote := fmt.Sprintf("Late payment received for %s booking %s; queued for refund review", booking.Status, booking.Reference)
				clearArg := gen.ClearPaymentResolutionParams{
					ID:             payment.ID,
					ResolutionNote: &clearNote,
				}
				if p.clearResolution != nil {
					_, err = p.clearResolution(ctx, q, clearArg)
				} else {
					_, err = q.ClearPaymentResolution(ctx, clearArg)
				}
				if err != nil {
					finalResult = ResultError
					return fmt.Errorf("clear payment resolution: %w", err)
				}
			}

			// Create a refund-due row
			refundReason := fmt.Sprintf("Payment received for %s booking %s: duplicate_or_overpayment", booking.Status, booking.Reference)
			_, err = q.InsertRefundForBooking(ctx, gen.InsertRefundForBookingParams{
				BookingID: booking.ID,
				PaymentID: pgtype.UUID{Bytes: payment.ID, Valid: true},
				AmountKes: input.AmountPaid,
				Reason:    refundReason,
			})
			if err != nil {
				finalResult = ResultError
				return fmt.Errorf("create refund-due for duplicate_or_overpayment: %w", err)
			}

			// Log payment event & raise attention-queue item
			detailMsg := fmt.Sprintf("Payment recorded as succeeded for %s booking %s; flagged duplicate_or_overpayment, refund-due queued", booking.Status, booking.Reference)
			_, err = q.LogPaymentEvent(ctx, gen.LogPaymentEventParams{
				PaymentID:  payment.ID,
				FromStatus: &payment.Status,
				ToStatus:   toStatus,
				Source:     input.Source,
				Detail:     jsonDetail(detailMsg),
			})
			if err != nil {
				finalResult = ResultError
				return fmt.Errorf("log payment event: %w", err)
			}

			if p.audit != nil {
				_ = p.audit.Log(ctx, &booking.UserID, "system", "payment_flagged_duplicate_or_overpayment", "payment", payment.ID.String(), nil, map[string]any{
					"booking_id":     booking.ID,
					"booking_ref":    booking.Reference,
					"booking_status": booking.Status,
					"amount_kes":     input.AmountPaid,
					"receipt":        input.MpesaReceipt,
					"reason":         flagReason,
				}, input.ClientIP)
			}

			finalResult = ResultApplied
			return nil
		}

		// 7. Check if booking is in a payable state
		// Payable states:
		// - 'reserved' (seats are already held!)
		// - 'pending_payment' AND unexpired (expires_at > now())
		now := time.Now()
		isPayable := booking.Status == "reserved" || (booking.Status == "pending_payment" && booking.ExpiresAt.Valid && booking.ExpiresAt.Time.After(now))

		if !isPayable {
			// Seat hold expired or booking is not in a normal payable state.
			// Try to re-hold seats atomically via HoldSeats UPDATE (seats_held + n <= capacity)
			_, errHold := q.HoldSeats(ctx, gen.HoldSeatsParams{
				ID:        booking.EventID,
				SeatsHeld: int32(booking.Seats),
			})

			if errHold != nil {
				// Event is sold out / capacity reached! Cannot re-hold seats.
				// Set booking to needs_refund and insert a refund row for the amount paid.
				refundReason := fmt.Sprintf("Late payment KES %d received after hold expired; event capacity full", input.AmountPaid)

				_, err = q.UpdateBookingStatus(ctx, gen.UpdateBookingStatusParams{
					ID:           booking.ID,
					Status:       "needs_refund",
					RefundDueKes: booking.RefundDueKes + input.AmountPaid,
					CancelReason: &refundReason,
				})
				if err != nil {
					finalResult = ResultError
					return fmt.Errorf("update booking needs_refund: %w", err)
				}

				// Insert refund row
				_, err = q.InsertRefundForBooking(ctx, gen.InsertRefundForBookingParams{
					BookingID: booking.ID,
					PaymentID: pgtype.UUID{Bytes: payment.ID, Valid: true},
					AmountKes: input.AmountPaid,
					Reason:    refundReason,
				})
				if err != nil {
					finalResult = ResultError
					return fmt.Errorf("insert refund: %w", err)
				}

				// Payment itself succeeded from M-Pesa perspective
				_, err = q.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
					ID:                payment.ID,
					Status:            "succeeded",
					MpesaReceipt:      &input.MpesaReceipt,
					ResultCode:        &resultCode,
					ResultDesc:        &resultDesc,
					CallbackAmountKes: &input.AmountPaid,
					CallbackPhone:     &input.PhonePaid,
					TransactionAt:     pgtype.Timestamptz{Time: input.TransactionAt, Valid: true},
				})
				if err != nil {
					finalResult = ResultError
					return fmt.Errorf("update payment succeeded: %w", err)
				}

				detailMsg := "Payment succeeded but slots were sold out; refund queued"
				_, err = q.LogPaymentEvent(ctx, gen.LogPaymentEventParams{
					PaymentID:  payment.ID,
					FromStatus: &payment.Status,
					ToStatus:   "succeeded",
					Source:     input.Source,
					Detail:     jsonDetail(detailMsg),
				})
				if err != nil {
					finalResult = ResultError
					return fmt.Errorf("log payment event refund: %w", err)
				}

				finalResult = ResultApplied
				return nil
			}

			// Re-holding succeeded! Log audit trail and proceed.
			if p.audit != nil {
				_ = p.audit.Log(ctx, &booking.UserID, "system", "seats_reheld_on_late_payment", "booking", booking.Reference, nil, map[string]any{
					"seats":      booking.Seats,
					"event_id":   booking.EventID,
					"amount_kes": input.AmountPaid,
				}, input.ClientIP)
			}
		}

		// 8. Normal Success Path:
		// Mark payment succeeded
		_, err = q.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
			ID:                payment.ID,
			Status:            "succeeded",
			MpesaReceipt:      &input.MpesaReceipt,
			ResultCode:        &resultCode,
			ResultDesc:        &resultDesc,
			CallbackAmountKes: &input.AmountPaid,
			CallbackPhone:     &input.PhonePaid,
			TransactionAt:     pgtype.Timestamptz{Time: input.TransactionAt, Valid: true},
		})
		if err != nil {
			finalResult = ResultError
			return fmt.Errorf("update payment succeeded: %w", err)
		}

		if payment.Status == "failed" || payment.Status == "flagged" || payment.Status == "cancelled" || payment.Status == "timeout" {
			resNote := fmt.Sprintf("M-Pesa callback confirmed payment (Receipt: %s)", input.MpesaReceipt)
			resolveArg := gen.ResolvePaymentFlagParams{
				ID:             payment.ID,
				Status:         "succeeded",
				ResolvedBy:     pgtype.UUID{Valid: false},
				ResolutionNote: &resNote,
			}
			if p.resolveFlag != nil {
				_, err = p.resolveFlag(ctx, q, resolveArg)
			} else {
				_, err = q.ResolvePaymentFlag(ctx, resolveArg)
			}
			if err != nil {
				finalResult = ResultError
				return fmt.Errorf("resolve payment flag: %w", err)
			}
		}

		// Log payment status event
		detailMsg := fmt.Sprintf("M-Pesa payment confirmed (Receipt: %s)", input.MpesaReceipt)
		_, err = q.LogPaymentEvent(ctx, gen.LogPaymentEventParams{
			PaymentID:  payment.ID,
			FromStatus: &payment.Status,
			ToStatus:   "succeeded",
			Source:     input.Source,
			Detail:     jsonDetail(detailMsg),
		})
		if err != nil {
			finalResult = ResultError
			return fmt.Errorf("log payment event succeeded: %w", err)
		}

		// 9. Update paid_kes on booking inside the SAME transaction
		newPaidKes := booking.PaidKes + input.AmountPaid

		var newBookingStatus string
		if newPaidKes >= booking.TotalKes {
			// Paid in full!
			newBookingStatus = "confirmed"
			_, err = q.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
				ID:      booking.ID,
				Status:  newBookingStatus,
				PaidKes: newPaidKes,
			})
			if err != nil {
				finalResult = ResultError
				return fmt.Errorf("update booking confirmed: %w", err)
			}

			user, _ := q.GetUserByID(ctx, booking.UserID)
			event, _ := q.GetEventByID(ctx, booking.EventID)

			// Issue tickets (1 per seat) only if not already issued (idempotent)
			existingTickets, err := q.GetTicketsForBooking(ctx, booking.ID)
			if err != nil {
				finalResult = ResultError
				return fmt.Errorf("check existing tickets: %w", err)
			}
			issuedSeats := make(map[int16]bool)
			for _, t := range existingTickets {
				issuedSeats[t.SeatNo] = true
			}

			for seatNo := int16(1); seatNo <= booking.Seats; seatNo++ {
				if issuedSeats[seatNo] {
					continue
				}
				code, err := GenerateTicketCode()
				if err != nil {
					finalResult = ResultError
					return fmt.Errorf("generate ticket code: %w", err)
				}
				_, err = q.CreateTicket(ctx, gen.CreateTicketParams{
					BookingID:  booking.ID,
					SeatNo:     seatNo,
					Code:       code,
					HolderName: db.ResolveSlotHolderName(booking.SlotHolderNames, seatNo, user.FullName),
				})
				if err != nil {
					finalResult = ResultError
					return fmt.Errorf("create ticket seat %d: %w", seatNo, err)
				}
			}

			if p.notify != nil {
				finalTickets, _ := q.GetTicketsForBooking(ctx, booking.ID)
				qrTickets := make([]notify.TicketQRInfo, 0, len(finalTickets))
				for _, t := range finalTickets {
					qrTickets = append(qrTickets, notify.TicketQRInfo{SeatNo: t.SeatNo, Code: t.Code})
				}
				p.notify.SendBookingConfirmed(ctx, booking.UserID, user.Email, input.PhonePaid, booking.Reference, event.Title, event.StartsAt, event.MeetingPoint, int(booking.Seats), newPaidKes, qrTickets)
			}

			if p.audit != nil {
				_ = p.audit.Log(ctx, &booking.UserID, "system", "booking_confirmed", "booking", booking.Reference, nil, map[string]any{
					"total_kes":     booking.TotalKes,
					"paid_kes":      newPaidKes,
					"mpesa_receipt": input.MpesaReceipt,
					"seats":         booking.Seats,
				}, input.ClientIP)
			}
		} else {
			// Partial instalment payment: booking transitions to 'reserved' (NO tickets issued yet)
			newBookingStatus = "reserved"
			_, err = q.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
				ID:      booking.ID,
				Status:  newBookingStatus,
				PaidKes: newPaidKes,
			})
			if err != nil {
				finalResult = ResultError
				return fmt.Errorf("update booking reserved: %w", err)
			}

			if p.notify != nil {
				user, _ := q.GetUserByID(ctx, booking.UserID)
				event, _ := q.GetEventByID(ctx, booking.EventID)
				remainingBalance := booking.TotalKes - newPaidKes
				var dueTime *time.Time
				if booking.BalanceDueAt.Valid {
					dueTime = &booking.BalanceDueAt.Time
				}
				p.notify.SendInstalmentReceived(ctx, booking.UserID, user.Email, input.PhonePaid, booking.Reference, event.Title, input.AmountPaid, remainingBalance, dueTime)
			}

			if p.audit != nil {
				_ = p.audit.Log(ctx, &booking.UserID, "system", "instalment_received", "booking", booking.Reference, nil, map[string]any{
					"total_kes":     booking.TotalKes,
					"paid_kes":      newPaidKes,
					"amount_paid":   input.AmountPaid,
					"balance_due":   booking.TotalKes - newPaidKes,
					"mpesa_receipt": input.MpesaReceipt,
				}, input.ClientIP)
			}
		}

		finalResult = ResultApplied
		return nil
	})

	if err != nil {
		return finalResult, err
	}
	if finalResult == ResultAmountMismatch {
		return finalResult, ErrAmountMismatch
	}
	return finalResult, nil
}

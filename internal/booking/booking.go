package booking

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
)

const refAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

// DomainError marks a safe, user-facing validation or business-rule error whose
// message can be shown directly to a member. Internal errors must not wrap as DomainError.
type DomainError struct {
	Msg string
}

func (e *DomainError) Error() string { return e.Msg }

func domainErr(format string, args ...any) error {
	return &DomainError{Msg: fmt.Sprintf(format, args...)}
}

// PendingBookingError signals that the member already has a live pending_payment
// booking for the requested event so the handler can redirect to /pay/<Reference>.
type PendingBookingError struct {
	Reference string
}

func (e *PendingBookingError) Error() string {
	return fmt.Sprintf("member already has pending booking %s", e.Reference)
}

// InsufficientSlotsError signals that at least one slot remains, but fewer than requested.
type InsufficientSlotsError struct {
	Remaining int32
}

func (e *InsufficientSlotsError) Error() string {
	return fmt.Sprintf("Only %d slots are left for this event. Please choose fewer.", e.Remaining)
}

var (
	ErrEventSoldOut              error = &DomainError{Msg: "Sorry, there are not enough slots left for this event."}
	ErrInvalidSeats              error = &DomainError{Msg: "You can book between 1 and 5 slots per booking."}
	ErrEventPast                 error = &DomainError{Msg: "This event has already started or is closed for booking."}
	ErrBookingExpired            error = &DomainError{Msg: "Your slot reservation hold has expired. Please select slots again."}
	ErrTermsRequired             error = &DomainError{Msg: "You must agree to the Membership Terms & Conditions (confirming you are at least 20 years old) to proceed."}
	ErrAdultConfirmationRequired error = &DomainError{Msg: "You must confirm that you are at least 20 years old to book."}
	ErrInvalidPromo              error = &DomainError{Msg: "That promo code is invalid, inactive, or has expired."}
	ErrPromoWrongEvent           error = &DomainError{Msg: "That promo code is not valid for this event."}
)

func GenerateReference() (string, error) {
	bytes := make([]byte, 6)
	for i := range bytes {
		num, err := rand.Int(rand.Reader, big.NewInt(int64(len(refAlphabet))))
		if err != nil {
			return "", err
		}
		bytes[i] = refAlphabet[num.Int64()]
	}
	return "KSA-" + string(bytes), nil
}

type Service struct {
	db *db.DB
}

func NewService(database *db.DB) *Service {
	return &Service{db: database}
}

// ReadHoldMinutes reads the admin-configurable "hold_minutes" setting from Postgres,
// supporting both JSON integer and JSON string encodings, defaulting to 5 minutes.
func ReadHoldMinutes(ctx context.Context, q *gen.Queries) int {
	const defaultHoldMinutes = 5
	sVal, err := q.GetSetting(ctx, "hold_minutes")
	if err != nil {
		return defaultHoldMinutes
	}
	var asInt int
	if err := json.Unmarshal(sVal, &asInt); err == nil && asInt > 0 {
		return asInt
	}
	var asStr string
	if err := json.Unmarshal(sVal, &asStr); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(asStr)); err == nil && n > 0 {
			return n
		}
	}
	return defaultHoldMinutes
}

type CreateBookingParams struct {
	UserID         uuid.UUID
	EventSlug      string
	Seats          int32
	PromoCodeStr   string
	AdultConfirmed bool
	HoldMinutes    int
	Plan           string // "full" or "instalment"
	ApplyCredits   bool
	TermsVersion   string
	TermsAgreed    bool
}

type BookingResult struct {
	Booking        *gen.Booking
	Event          *gen.Event
	CreditsApplied int32
}

func (s *Service) CreateHold(ctx context.Context, params CreateBookingParams) (*BookingResult, error) {
	if params.Seats < 1 || params.Seats > 5 {
		return nil, ErrInvalidSeats
	}

	if !params.TermsAgreed {
		return nil, ErrTermsRequired
	}
	if !params.AdultConfirmed {
		return nil, ErrAdultConfirmationRequired
	}

	var res BookingResult

	err := s.db.WithTx(ctx, func(q *gen.Queries, tx pgx.Tx) error {
		// 1. Get Event
		event, err := q.GetEventBySlug(ctx, params.EventSlug)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domainErr("Event not found.")
			}
			return fmt.Errorf("lookup event: %w", err)
		}
		if event.Capacity-event.SeatsHeld < params.Seats {
			// Reap any expired unblocked holds so they never make an event appear sold out.
			if _, expErr := db.ExpireAndReleaseHeldBookings(ctx, q, nil); expErr != nil {
				return fmt.Errorf("expire held bookings before hold: %w", expErr)
			}
			event, err = q.GetEventBySlug(ctx, params.EventSlug)
			if err != nil {
				return fmt.Errorf("re-lookup event: %w", err)
			}
		}
		if closed, reason := db.EventClosedStatus(event, time.Now()); closed {
			if reason == "sold_out" {
				return ErrEventSoldOut
			}
			return ErrEventPast
		}
		if remaining := event.Capacity - event.SeatsHeld; remaining > 0 && remaining < params.Seats {
			return &InsufficientSlotsError{Remaining: remaining}
		}

		// 1b. Check if member already has a pending booking for this event.
		if existing, pendErr := q.GetPendingBookingForUserEvent(ctx, gen.GetPendingBookingForUserEventParams{
			UserID:  params.UserID,
			EventID: event.ID,
		}); pendErr == nil {
			isUnexpired := !existing.ExpiresAt.Valid || existing.ExpiresAt.Time.After(time.Now())
			_, blockErr := q.GetBlockingPaymentForBooking(ctx, existing.ID)
			hasBlockingPayment := blockErr == nil
			if isUnexpired || hasBlockingPayment {
				return &PendingBookingError{Reference: existing.Reference}
			}
			// Stale expired hold with no live/flagged payment: expire and release its seats before rebooking.
			cancelReason := "Hold expired before re-booking"
			if _, expErr := q.UpdateBookingStatus(ctx, gen.UpdateBookingStatusParams{
				ID:           existing.ID,
				Status:       "expired",
				CancelReason: &cancelReason,
				RefundDueKes: existing.RefundDueKes,
			}); expErr != nil {
				return fmt.Errorf("expire stale pending booking: %w", expErr)
			}
			if _, relErr := q.ReleaseSeats(ctx, gen.ReleaseSeatsParams{
				ID:        existing.EventID,
				SeatsHeld: int32(existing.Seats),
			}); relErr != nil {
				return fmt.Errorf("release stale pending seats: %w", relErr)
			}
			if existing.PromoCodeID.Valid {
				if _, relErr := q.ReleasePromo(ctx, existing.PromoCodeID.Bytes); relErr != nil {
					return fmt.Errorf("release stale pending promo: %w", relErr)
				}
			}
			if _, relErr := q.ReleaseCreditUsesForBooking(ctx, existing.ID); relErr != nil {
				return fmt.Errorf("release stale pending credits: %w", relErr)
			}
		} else if !errors.Is(pendErr, pgx.ErrNoRows) {
			return fmt.Errorf("check pending booking: %w", pendErr)
		}

		// 2. Determine Plan
		bookingPlan := "full"
		if event.AllowInstalments && params.Plan == "instalment" {
			bookingPlan = "instalment"
		}

		// 3. Determine balance due deadline
		var balanceDueAt pgtype.Timestamptz
		if event.BalanceDueAt.Valid {
			balanceDueAt = event.BalanceDueAt
		} else {
			hoursBefore := 72
			if sVal, err := q.GetSetting(ctx, "balance_due_hours_before_event"); err == nil {
				var sStr string
				_ = json.Unmarshal(sVal, &sStr)
				if h, err := strconv.Atoi(sStr); err == nil && h > 0 {
					hoursBefore = h
				}
			}
			due := event.StartsAt.Add(-time.Duration(hoursBefore) * time.Hour)
			balanceDueAt = pgtype.Timestamptz{Time: due, Valid: true}
		}

		// 4. Terms version
		termsVer := params.TermsVersion
		if termsVer == "" {
			latestTerms, err := q.GetLatestTermsVersion(ctx)
			if err == nil {
				termsVer = latestTerms.Version
			} else {
				termsVer = "v1.0"
			}
		}

		// 5. Validate promo code before holding seats so invalid codes return a clean DomainError
		var promoRow *gen.PromoCode
		if params.PromoCodeStr != "" {
			promo, err := q.GetPromoByCode(ctx, params.PromoCodeStr)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return ErrInvalidPromo
				}
				return fmt.Errorf("lookup promo code: %w", err)
			}
			if promo.EventID.Valid && promo.EventID.Bytes != event.ID {
				return ErrPromoWrongEvent
			}
			promoRow = &promo
		}

		// 6. Atomically hold seats in DB
		held, err := q.HoldSeats(ctx, gen.HoldSeatsParams{
			ID:        event.ID,
			SeatsHeld: params.Seats,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				if curEv, curErr := q.GetEventByID(ctx, event.ID); curErr == nil {
					if remaining := curEv.Capacity - curEv.SeatsHeld; remaining > 0 && remaining < params.Seats {
						return &InsufficientSlotsError{Remaining: remaining}
					}
				}
				return ErrEventSoldOut
			}
			return fmt.Errorf("hold seats: %w", err)
		}

		// 7. Calculate pricing & promo discounts
		unitPrice := held.PriceKes
		baseTotal := unitPrice * params.Seats

		var promoDiscount int32 = 0
		var promoID *uuid.UUID

		if promoRow != nil {
			if promoRow.Kind == "percent" {
				promoDiscount = (baseTotal * promoRow.Value) / 100
			} else {
				promoDiscount = promoRow.Value
			}
			if promoDiscount > baseTotal {
				promoDiscount = baseTotal
			}
			// Increment used count
			if _, err := q.UsePromo(ctx, promoRow.ID); err != nil {
				return fmt.Errorf("use promo: %w", err)
			}
			promoID = &promoRow.ID
		}

		priceAfterPromo := baseTotal - promoDiscount
		var creditsApplied int32 = 0
		var pendingCreditUses []gen.CreateCreditUseParams

		// 7. Apply active carry-forward credits if requested and enabled
		if params.ApplyCredits && priceAfterPromo > 0 && db.IsCarryForwardEnabled(ctx, q) {
			activeCredits, err := q.GetActiveCreditsForUser(ctx, params.UserID)
			if err == nil {
				needed := priceAfterPromo
				for _, c := range activeCredits {
					if needed <= 0 {
						break
					}
					take := c.RemainingKes
					if take > needed {
						take = needed
					}
					if take > 0 {
						_, err := q.DeductCreditRemaining(ctx, gen.DeductCreditRemainingParams{
							ID:           c.ID,
							RemainingKes: take,
						})
						if err != nil {
							return fmt.Errorf("deduct credit: %w", err)
						}

						pendingCreditUses = append(pendingCreditUses, gen.CreateCreditUseParams{
							CreditID:  c.ID,
							AmountKes: take,
						})

						creditsApplied += take
						needed -= take
					}
				}
			}
		}

		totalDiscount := promoDiscount + creditsApplied
		if totalDiscount > baseTotal {
			totalDiscount = baseTotal
		}
		finalTotal := baseTotal - totalDiscount

		// 8. Generate unique reference
		ref, err := GenerateReference()
		if err != nil {
			return fmt.Errorf("generate reference: %w", err)
		}

		holdMinutes := params.HoldMinutes
		if holdMinutes <= 0 {
			holdMinutes = ReadHoldMinutes(ctx, q)
		}
		holdDuration := time.Duration(holdMinutes) * time.Minute
		expiresAt := time.Now().Add(holdDuration)

		var promoUUID pgtype.UUID
		if promoID != nil {
			promoUUID = pgtype.UUID{Bytes: *promoID, Valid: true}
		}

		now := time.Now()

		var initialPaidKes int32 = 0

		// 10. Insert booking
		booking, err := q.CreateBooking(ctx, gen.CreateBookingParams{
			Reference:       ref,
			UserID:          params.UserID,
			EventID:         event.ID,
			Seats:           int16(params.Seats),
			UnitPriceKes:    unitPrice,
			DiscountKes:     totalDiscount,
			TotalKes:        finalTotal,
			PromoCodeID:     promoUUID,
			AdultConfirmed:  params.AdultConfirmed,
			ExpiresAt:       pgtype.Timestamptz{Time: expiresAt, Valid: true},
			Plan:            bookingPlan,
			PaidKes:         initialPaidKes,
			BalanceDueAt:    balanceDueAt,
			TermsVersion:    &termsVer,
			TermsAcceptedAt: pgtype.Timestamptz{Time: now, Valid: true},
		})
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" && strings.Contains(pgErr.ConstraintName, "bookings_one_pending_per_user_event") {
				if existing, pErr := q.GetPendingBookingForUserEvent(ctx, gen.GetPendingBookingForUserEventParams{
					UserID:  params.UserID,
					EventID: event.ID,
				}); pErr == nil {
					return &PendingBookingError{Reference: existing.Reference}
				}
			}
			return fmt.Errorf("create booking: %w", err)
		}

		// Record credit uses now that the booking row exists.
		for _, cu := range pendingCreditUses {
			cu.BookingID = booking.ID
			if _, err := q.CreateCreditUse(ctx, cu); err != nil {
				return fmt.Errorf("create credit use: %w", err)
			}
		}

		// If final total is 0 because credit covered all, confirm immediately and generate tickets
		if finalTotal == 0 {
			_, err = q.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
				ID:      booking.ID,
				Status:  "confirmed",
				PaidKes: 0,
			})
			if err != nil {
				return err
			}
			booking.Status = "confirmed"

			// Issue tickets
			bookingOwner, _ := q.GetUserByID(ctx, booking.UserID)
			for seatNo := int16(1); seatNo <= booking.Seats; seatNo++ {
				code, err := GenerateTicketCode()
				if err != nil {
					return err
				}
				_, err = q.CreateTicket(ctx, gen.CreateTicketParams{
					BookingID:  booking.ID,
					SeatNo:     seatNo,
					Code:       code,
					HolderName: db.ResolveSlotHolderName(booking.SlotHolderNames, seatNo, bookingOwner.FullName),
				})
				if err != nil {
					return err
				}
			}
		}

		res.Booking = &booking
		res.Event = &event
		res.CreditsApplied = creditsApplied
		return nil
	})

	if err != nil {
		return nil, err
	}
	return &res, nil
}

func GenerateTicketCode() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "KSA1:" + fmt.Sprintf("%x", b), nil
}

package booking

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
)

const refAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

var (
	ErrEventSoldOut   = errors.New("not enough seats left for this event")
	ErrInvalidSeats   = errors.New("must choose between 1 and 5 seats")
	ErrEventPast      = errors.New("this event has already started")
	ErrBookingExpired = errors.New("booking hold has expired")
	ErrTermsRequired  = errors.New("you must agree to the Membership Terms & Conditions (age 20+) to proceed")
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

	var res BookingResult

	err := s.db.WithTx(ctx, func(q *gen.Queries, tx pgx.Tx) error {
		// 1. Get Event
		event, err := q.GetEventBySlug(ctx, params.EventSlug)
		if err != nil {
			return err
		}
		if event.Status != "published" || event.StartsAt.Before(time.Now()) {
			return ErrEventPast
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

		// 5. Atomically hold seats in DB
		held, err := q.HoldSeats(ctx, gen.HoldSeatsParams{
			ID:        event.ID,
			SeatsHeld: params.Seats,
		})
		if err != nil {
			return ErrEventSoldOut
		}

		// 6. Calculate pricing & promo discounts
		unitPrice := held.PriceKes
		baseTotal := unitPrice * params.Seats

		var promoDiscount int32 = 0
		var promoID *uuid.UUID

		if params.PromoCodeStr != "" {
			promo, err := q.GetPromoByCode(ctx, params.PromoCodeStr)
			if err == nil {
				if !promo.EventID.Valid || promo.EventID.Bytes == event.ID {
					if promo.Kind == "percent" {
						promoDiscount = (baseTotal * promo.Value) / 100
					} else {
						promoDiscount = promo.Value
					}
					if promoDiscount > baseTotal {
						promoDiscount = baseTotal
					}
					// Increment used count
					if _, err := q.UsePromo(ctx, promo.ID); err != nil {
						return fmt.Errorf("use promo: %w", err)
					}
					promoID = &promo.ID
				}
			}
		}

		priceAfterPromo := baseTotal - promoDiscount
		var creditsApplied int32 = 0
		bookingID := uuid.New()

		// 7. Apply active carry-forward credits if requested
		if params.ApplyCredits && priceAfterPromo > 0 {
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

						_, err = q.CreateCreditUse(ctx, gen.CreateCreditUseParams{
							CreditID:   c.ID,
							BookingID:  bookingID,
							AmountKes:  take,
						})
						if err != nil {
							return fmt.Errorf("create credit use: %w", err)
						}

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

		holdDuration := 10 * time.Minute
		if params.HoldMinutes > 0 {
			holdDuration = time.Duration(params.HoldMinutes) * time.Minute
		}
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
			return fmt.Errorf("create booking: %w", err)
		}

		// Update booking ID to generated UUID
		_, err = tx.Exec(ctx, "UPDATE bookings SET id = $1 WHERE reference = $2", bookingID, ref)
		if err != nil {
			return fmt.Errorf("set booking id: %w", err)
		}
		booking.ID = bookingID

		// If final total is 0 because credit covered all, confirm immediately and generate tickets
		if finalTotal == 0 {
			_, err = q.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
				ID:      bookingID,
				Status:  "confirmed",
				PaidKes: 0,
			})
			if err != nil {
				return err
			}
			booking.Status = "confirmed"

			// Issue tickets
			for seatNo := int16(1); seatNo <= booking.Seats; seatNo++ {
				code, err := GenerateTicketCode()
				if err != nil {
					return err
				}
				_, err = q.CreateTicket(ctx, gen.CreateTicketParams{
					BookingID: booking.ID,
					SeatNo:    seatNo,
					Code:      code,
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

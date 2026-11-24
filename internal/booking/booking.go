package booking

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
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
}

type BookingResult struct {
	Booking *gen.Booking
	Event   *gen.Event
}

func (s *Service) CreateHold(ctx context.Context, params CreateBookingParams) (*BookingResult, error) {
	if params.Seats < 1 || params.Seats > 5 {
		return nil, ErrInvalidSeats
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

		// 2. Check & reuse existing pending booking for this user/event if exists
		existing, err := q.GetPendingBookingForUserEvent(ctx, gen.GetPendingBookingForUserEventParams{
			UserID:  params.UserID,
			EventID: event.ID,
		})
		if err == nil && existing.ExpiresAt.Valid && existing.ExpiresAt.Time.After(time.Now()) {
			res.Booking = &existing
			res.Event = &event
			return nil
		}

		// 3. Atomically hold seats in DB
		held, err := q.HoldSeats(ctx, gen.HoldSeatsParams{
			ID:        event.ID,
			SeatsHeld: params.Seats,
		})
		if err != nil {
			return ErrEventSoldOut
		}

		// 4. Calculate pricing & discounts
		unitPrice := held.PriceKes
		totalPrice := unitPrice * params.Seats
		var discountKes int32 = 0
		var promoID *uuid.UUID

		if params.PromoCodeStr != "" {
			promo, err := q.GetPromoByCode(ctx, params.PromoCodeStr)
			if err == nil {
				if !promo.EventID.Valid || promo.EventID.Bytes == event.ID {
					if promo.Kind == "percent" {
						discountKes = (totalPrice * promo.Value) / 100
					} else {
						discountKes = promo.Value
					}
					if discountKes > totalPrice {
						discountKes = totalPrice
					}
					// Increment used count
					_, _ = q.UsePromo(ctx, promo.ID)
					promoID = &promo.ID
				}
			}
		}

		finalTotal := totalPrice - discountKes

		// 5. Generate reference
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

		// 6. Insert booking
		booking, err := q.CreateBooking(ctx, gen.CreateBookingParams{
			Reference:       ref,
			UserID:          params.UserID,
			EventID:         event.ID,
			Seats:           int16(params.Seats),
			UnitPriceKes:    unitPrice,
			DiscountKes:     discountKes,
			TotalKes:        finalTotal,
			PromoCodeID:     promoUUID,
			AdultConfirmed:  params.AdultConfirmed,
			ExpiresAt:       pgtype.Timestamptz{Time: expiresAt, Valid: true},
		})
		if err != nil {
			return fmt.Errorf("create booking: %w", err)
		}

		res.Booking = &booking
		res.Event = &event
		return nil
	})

	if err != nil {
		return nil, err
	}
	return &res, nil
}

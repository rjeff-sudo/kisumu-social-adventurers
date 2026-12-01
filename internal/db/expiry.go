package db

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
)

// ExpiryReleaseHooks allows tests to inject failures during seat/promo/credit release.
type ExpiryReleaseHooks struct {
	ReleaseSeats   func(ctx context.Context, q *gen.Queries, eventID uuid.UUID, seats int32) error
	ReleasePromo   func(ctx context.Context, q *gen.Queries, promoID uuid.UUID) error
	ReleaseCredits func(ctx context.Context, q *gen.Queries, bookingID uuid.UUID) error
}

// ExpireAndReleaseHeldBookings expires due pending_payment bookings (excluding those with active/flagged payments)
// and atomically releases their held seats, promo code uses, and credit uses. Any error aborts and rolls back.
func ExpireAndReleaseHeldBookings(ctx context.Context, q *gen.Queries, logger *slog.Logger, hooks ...ExpiryReleaseHooks) ([]gen.ExpireHeldBookingsRow, error) {
	expired, err := q.ExpireHeldBookings(ctx)
	if err != nil {
		return nil, fmt.Errorf("expire held bookings: %w", err)
	}

	var h ExpiryReleaseHooks
	if len(hooks) > 0 {
		h = hooks[0]
	}

	for _, b := range expired {
		if h.ReleaseSeats != nil {
			err = h.ReleaseSeats(ctx, q, b.EventID, int32(b.Seats))
		} else {
			_, err = q.ReleaseSeats(ctx, gen.ReleaseSeatsParams{
				ID:        b.EventID,
				SeatsHeld: int32(b.Seats),
			})
		}
		if err != nil {
			return nil, fmt.Errorf("release seats for expired booking %s: %w", b.ID, err)
		}

		if b.PromoCodeID.Valid {
			if h.ReleasePromo != nil {
				err = h.ReleasePromo(ctx, q, b.PromoCodeID.Bytes)
			} else {
				_, err = q.ReleasePromo(ctx, b.PromoCodeID.Bytes)
			}
			if err != nil {
				return nil, fmt.Errorf("release promo for expired booking %s: %w", b.ID, err)
			}
		}

		if h.ReleaseCredits != nil {
			err = h.ReleaseCredits(ctx, q, b.ID)
		} else {
			_, err = q.ReleaseCreditUsesForBooking(ctx, b.ID)
		}
		if err != nil {
			return nil, fmt.Errorf("release credit uses for expired booking %s: %w", b.ID, err)
		}

		if logger != nil {
			logger.Info("released expired booking hold",
				slog.String("booking_id", b.ID.String()),
				slog.Int("seats", int(b.Seats)),
			)
		}
	}

	return expired, nil
}

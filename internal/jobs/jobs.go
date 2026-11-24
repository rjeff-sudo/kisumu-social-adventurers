package jobs

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
)

type WorkerManager struct {
	db     *db.DB
	logger *slog.Logger
	stop   chan struct{}
}

func NewWorkerManager(database *db.DB, logger *slog.Logger) *WorkerManager {
	return &WorkerManager{
		db:     database,
		logger: logger,
		stop:   make(chan struct{}),
	}
}

func (m *WorkerManager) Start(ctx context.Context) {
	go m.runHoldExpiryWorker(ctx)
	go m.runCleanupWorker(ctx)
}

func (m *WorkerManager) Stop() {
	close(m.stop)
}

func (m *WorkerManager) runHoldExpiryWorker(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stop:
			return
		case <-ticker.C:
			m.expirePendingBookings(ctx)
		}
	}
}

func (m *WorkerManager) expirePendingBookings(ctx context.Context) {
	err := m.db.WithTx(ctx, func(q *gen.Queries, tx pgx.Tx) error {
		expired, err := q.ExpireHeldBookings(ctx)
		if err != nil {
			return err
		}

		for _, b := range expired {
			// Restore held seats
			_, _ = q.ReleaseSeats(ctx, gen.ReleaseSeatsParams{
				ID:        b.EventID,
				SeatsHeld: int32(b.Seats),
			})

			// Release promo code use if applied
			if b.PromoCodeID.Valid {
				_, _ = q.ReleasePromo(ctx, b.PromoCodeID.Bytes)
			}

			m.logger.Info("released expired booking hold",
				slog.String("booking_id", b.ID.String()),
				slog.Int("seats", int(b.Seats)),
			)
		}
		return nil
	})

	if err != nil {
		m.logger.Error("hold expiry job error", slog.Any("error", err))
	}
}

func (m *WorkerManager) runCleanupWorker(ctx context.Context) {
	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stop:
			return
		case <-ticker.C:
			_ = m.db.Queries.CleanupRateLimits(ctx)
			_ = m.db.Queries.CleanupSessions(ctx)
			m.logger.Info("hourly cleanup job executed")
		}
	}
}

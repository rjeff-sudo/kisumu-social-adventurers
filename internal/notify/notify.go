package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
)

type Service struct {
	q   *gen.Queries
	cfg *config.Config
}

func NewService(q *gen.Queries, cfg *config.Config) *Service {
	return &Service{
		q:   q,
		cfg: cfg,
	}
}

// Queue adds an email or SMS notification to the database queue.
func (s *Service) Queue(ctx context.Context, kind, channel string, userID *uuid.UUID, toAddress string, payload any, dedupeKey string) error {
	var userUUID pgtype.UUID
	if userID != nil {
		userUUID = pgtype.UUID{Bytes: *userID, Valid: true}
	}

	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal notification payload: %w", err)
	}

	var dedupePtr *string
	if dedupeKey != "" {
		dedupePtr = &dedupeKey
	}

	_, err = s.q.QueueNotification(ctx, gen.QueueNotificationParams{
		Kind:      kind,
		Channel:   channel,
		UserID:    userUUID,
		ToAddress: toAddress,
		Payload:   payloadBytes,
		DedupeKey: dedupePtr,
	})
	if err != nil {
		slog.Error("failed to queue notification", "error", err, "kind", kind, "to", toAddress)
		return err
	}

	slog.Info("notification queued", "kind", kind, "channel", channel, "to", toAddress)
	return nil
}

// SendBookingConfirmed queues confirmation notifications via Email and SMS.
func (s *Service) SendBookingConfirmed(ctx context.Context, userID uuid.UUID, email, phone, reference, eventTitle string, seats int, totalKes int32) {
	payload := map[string]any{
		"reference":   reference,
		"event_title": eventTitle,
		"seats":       seats,
		"total_kes":   totalKes,
		"tickets_url": fmt.Sprintf("%s/tickets/%s", s.cfg.AppBaseURL, reference),
	}

	// Queue Email
	if email != "" {
		emailDedupe := fmt.Sprintf("email:booking_confirmed:%s", reference)
		_ = s.Queue(ctx, "booking_confirmed", "email", &userID, email, payload, emailDedupe)
	}

	// Queue SMS
	if phone != "" {
		smsDedupe := fmt.Sprintf("sms:booking_confirmed:%s", reference)
		_ = s.Queue(ctx, "booking_confirmed", "sms", &userID, phone, payload, smsDedupe)
	}
}

// SendBookingCancelled queues cancellation notifications.
func (s *Service) SendBookingCancelled(ctx context.Context, userID uuid.UUID, email, phone, reference, eventTitle string, refundKes int32) {
	payload := map[string]any{
		"reference":   reference,
		"event_title": eventTitle,
		"refund_kes":  refundKes,
	}

	if email != "" {
		emailDedupe := fmt.Sprintf("email:booking_cancelled:%s", reference)
		_ = s.Queue(ctx, "booking_cancelled", "email", &userID, email, payload, emailDedupe)
	}

	if phone != "" {
		smsDedupe := fmt.Sprintf("sms:booking_cancelled:%s", reference)
		_ = s.Queue(ctx, "booking_cancelled", "sms", &userID, phone, payload, smsDedupe)
	}
}

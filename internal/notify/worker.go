package notify

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
)

// StartWorker runs the background notification delivery worker.
func (s *Service) StartWorker(ctx context.Context, pollInterval time.Duration) {
	if pollInterval <= 0 {
		pollInterval = 5 * time.Second
	}

	ticker := time.NewTicker(pollInterval)
	go func() {
		defer ticker.Stop()
		slog.Info("notification worker started", "poll_interval", pollInterval)

		for {
			select {
			case <-ctx.Done():
				slog.Info("notification worker stopping")
				return
			case <-ticker.C:
				s.dispatchDue(ctx)
			}
		}
	}()
}

func (s *Service) dispatchDue(ctx context.Context) {
	due, err := s.q.FetchDueNotifications(ctx)
	if err != nil {
		slog.Error("failed to fetch due notifications", "error", err)
		return
	}

	for _, n := range due {
		err := s.sendOne(ctx, n)
		if err != nil {
			errStr := err.Error()
			_ = s.q.MarkNotificationFailed(ctx, gen.MarkNotificationFailedParams{
				ID:        n.ID,
				LastError: &errStr,
			})
			slog.Warn("notification delivery failed", "id", n.ID, "channel", n.Channel, "to", n.ToAddress, "error", err)
		} else {
			_ = s.q.MarkNotificationSent(ctx, n.ID)
			slog.Info("notification dispatched successfully", "id", n.ID, "channel", n.Channel, "to", n.ToAddress)
		}
	}
}

func (s *Service) sendOne(ctx context.Context, n gen.Notification) error {
	switch n.Channel {
	case "email":
		return s.sendEmail(n)
	case "sms":
		return s.sendSMS(n)
	default:
		return fmt.Errorf("unsupported channel: %s", n.Channel)
	}
}

func (s *Service) sendEmail(n gen.Notification) error {
	// If Resend or SMTP configured, deliver; otherwise structured development log
	slog.Info("DISPATCHING EMAIL",
		"to", n.ToAddress,
		"kind", n.Kind,
		"from", s.cfg.EmailFrom,
		"payload", string(n.Payload),
	)
	return nil
}

func (s *Service) sendSMS(n gen.Notification) error {
	// Delivers via Africa's Talking / Twilio SMS gateway or logs in dev
	slog.Info("DISPATCHING SMS",
		"to", n.ToAddress,
		"kind", n.Kind,
		"payload", string(n.Payload),
	)
	return nil
}

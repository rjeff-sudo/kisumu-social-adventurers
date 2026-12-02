package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
)

func sanitizePayloadForLog(raw []byte) string {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Sprint(httpx.SanitizeValue(string(raw)))
	}
	for _, k := range []string{"tickets", "qr_codes", "tickets_url", "reset_url", "verify_url"} {
		if _, ok := m[k]; ok {
			m[k] = "[redacted]"
		}
	}
	cleaned, err := json.Marshal(m)
	if err != nil {
		return "[redacted]"
	}
	return fmt.Sprint(httpx.SanitizeValue(string(cleaned)))
}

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
			if markErr := s.q.MarkNotificationFailed(ctx, gen.MarkNotificationFailedParams{
				MaxAttempts: int32(s.maxAttempts),
				LastError:   &errStr,
				ID:          n.ID,
			}); markErr != nil {
				slog.Error("failed to mark notification failed", "id", n.ID, "error", markErr)
			}
			if s.isDevLogging() {
				slog.Warn("notification delivery failed", "id", n.ID, "kind", n.Kind, "channel", n.Channel, "to", n.ToAddress, "error", err)
			} else {
				slog.Warn("notification delivery failed", "id", n.ID, "kind", n.Kind, "channel", n.Channel, "result", "failed")
			}
		} else {
			if markErr := s.q.MarkNotificationSent(ctx, n.ID); markErr != nil {
				slog.Error("failed to mark notification sent", "id", n.ID, "error", markErr)
			}
			if s.isDevLogging() {
				slog.Info("notification dispatched successfully", "id", n.ID, "kind", n.Kind, "channel", n.Channel, "to", n.ToAddress)
			} else {
				slog.Info("notification dispatched successfully", "id", n.ID, "kind", n.Kind, "channel", n.Channel, "result", "sent")
			}
		}
	}
}

func (s *Service) sendOne(ctx context.Context, n gen.Notification) error {
	switch n.Channel {
	case "email":
		return s.sendEmail(ctx, n)
	case "sms":
		return s.sendSMS(ctx, n)
	default:
		return fmt.Errorf("unsupported channel: %s", n.Channel)
	}
}

func (s *Service) sendEmail(ctx context.Context, n gen.Notification) error {
	if s.cfg != nil && s.cfg.EmailProvider == "resend" {
		if s.emailSender == nil {
			return errors.New("resend email sender not configured")
		}
		return s.emailSender.SendEmail(ctx, n)
	}

	if s.cfg != nil && s.cfg.AppEnv == "production" {
		return fmt.Errorf("unsupported email provider in production: %s", s.cfg.EmailProvider)
	}

	// In development with EMAIL_PROVIDER=log (dev log allowed)
	if s.isDevLogging() {
		slog.Info("DISPATCHING EMAIL (DEV LOG)",
			"id", n.ID,
			"to", n.ToAddress,
			"kind", n.Kind,
			"from", s.cfg.EmailFrom,
			"payload", sanitizePayloadForLog(n.Payload),
		)
		return nil
	}

	if s.emailSender != nil {
		return s.emailSender.SendEmail(ctx, n)
	}

	return errors.New("email sender not configured")
}

func (s *Service) sendSMS(ctx context.Context, n gen.Notification) error {
	// In production, sendSMS must never return nil when no gateway is configured
	if s.cfg != nil && s.cfg.AppEnv == "production" {
		return errors.New("sms not configured")
	}

	// In development with EMAIL_PROVIDER=log
	if s.isDevLogging() {
		slog.Info("DISPATCHING SMS (DEV LOG)",
			"id", n.ID,
			"to", n.ToAddress,
			"kind", n.Kind,
			"payload", string(n.Payload),
		)
		return nil
	}

	return errors.New("sms not configured")
}

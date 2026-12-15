package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
)

type Service struct {
	q           *gen.Queries
	cfg         *config.Config
	emailSender EmailSender
	maxAttempts int
}

func NewService(q *gen.Queries, cfg *config.Config) *Service {
	s := &Service{
		q:           q,
		cfg:         cfg,
		maxAttempts: 5,
	}
	if cfg != nil && cfg.EmailProvider == "resend" {
		s.emailSender = NewResendClient(cfg.EmailAPIKey, cfg.EmailFrom)
	}
	return s
}

func (s *Service) SetEmailSender(sender EmailSender) {
	s.emailSender = sender
}

func (s *Service) SetMaxAttempts(n int) {
	if n > 0 {
		s.maxAttempts = n
	}
}

func (s *Service) isDevLogging() bool {
	return s.cfg != nil && s.cfg.AppEnv != "production" && s.cfg.EmailProvider == "log"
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
		if s.isDevLogging() {
			slog.Error("failed to queue notification", "error", err, "kind", kind, "to", toAddress)
		} else {
			slog.Error("failed to queue notification", "error", err, "kind", kind, "result", "failed")
		}
		return err
	}

	if s.isDevLogging() {
		slog.Info("notification queued", "kind", kind, "channel", channel, "to", toAddress)
	} else {
		slog.Info("notification queued", "kind", kind, "channel", channel, "result", "queued")
	}
	return nil
}

// TicketQRInfo carries a single seat number and its unguessable ticket code for email QR embedding.
type TicketQRInfo struct {
	SeatNo int16  `json:"seat_no"`
	Code   string `json:"code"`
}

// SendBookingConfirmed queues confirmation notifications via Email (with per-seat QR info) and SMS.
func (s *Service) SendBookingConfirmed(ctx context.Context, userID uuid.UUID, email, phone, reference, eventTitle string, eventStartsAt time.Time, meetingPoint string, seats int, totalKes int32, tickets []TicketQRInfo) {
	loc, err := time.LoadLocation("Africa/Nairobi")
	if err != nil {
		loc = time.FixedZone("EAT", 3*3600)
	}
	eventDateStr := ""
	if !eventStartsAt.IsZero() {
		sN := eventStartsAt.In(loc)
		eventDateStr = sN.Format("Mon 02 Jan 2006") + " at " + sN.Format("3:04 PM") + " (Nairobi time)"
	}

	holderName := ""
	venue := ""
	supportPhone := ""
	if s.q != nil {
		if u, err := s.q.GetUserByID(ctx, userID); err == nil {
			holderName = strings.TrimSpace(u.FullName)
		}
		if bkg, err := s.q.GetBookingByRef(ctx, reference); err == nil {
			venue = strings.TrimSpace(bkg.EventLocation)
			if holderName == "" {
				holderName = strings.TrimSpace(bkg.UserName)
			}
		}
		supportPhone = db.FormatSupportPhone(db.ReadSupportPhone(ctx, s.q))
	}

	ticketsURL := ""
	if s.cfg != nil && s.cfg.AppBaseURL != "" {
		ticketsURL = fmt.Sprintf("%s/tickets/%s", strings.TrimRight(s.cfg.AppBaseURL, "/"), reference)
	}

	smsPayload := map[string]any{
		"reference":     reference,
		"event_title":   eventTitle,
		"event_date":    eventDateStr,
		"meeting_point": meetingPoint,
		"seats":         seats,
		"total_kes":     totalKes,
		"tickets_url":   ticketsURL,
	}

	emailPayload := map[string]any{
		"reference":     reference,
		"event_title":   eventTitle,
		"event_date":    eventDateStr,
		"venue":         venue,
		"meeting_point": meetingPoint,
		"holder_name":   holderName,
		"support_phone": supportPhone,
		"seats":         seats,
		"total_kes":     totalKes,
		"tickets_url":   ticketsURL,
		"tickets":       tickets,
	}

	// Queue Email
	if email != "" {
		emailDedupe := fmt.Sprintf("email:booking_confirmed:%s", reference)
		_ = s.Queue(ctx, "booking_confirmed", "email", &userID, email, emailPayload, emailDedupe)
	}

	// Queue SMS
	if phone != "" {
		smsDedupe := fmt.Sprintf("sms:booking_confirmed:%s", reference)
		_ = s.Queue(ctx, "booking_confirmed", "sms", &userID, phone, smsPayload, smsDedupe)
	}
}

// SendBookingCancelled queues cancellation notifications.
func (s *Service) SendBookingCancelled(ctx context.Context, userID uuid.UUID, email, phone, reference, eventTitle string, refundKes int32) {
	supportPhone := db.FormatSupportPhone(db.ReadSupportPhone(ctx, s.q))
	payload := map[string]any{
		"reference":     reference,
		"event_title":   eventTitle,
		"refund_kes":    refundKes,
		"support_phone": supportPhone,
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

// SendEventPostponed queues notifications to members when an event is rescheduled.
func (s *Service) SendEventPostponed(ctx context.Context, userID uuid.UUID, email, phone, reference, eventTitle string, oldDate, newDate time.Time, newBalanceDueAt *time.Time) {
	deadlineStr := ""
	if newBalanceDueAt != nil {
		deadlineStr = newBalanceDueAt.Format("Monday, 02 Jan 2006 at 15:04 MST")
	}

	payload := map[string]any{
		"reference":          reference,
		"event_title":        eventTitle,
		"old_date":           oldDate.Format("Monday, 02 Jan 2006"),
		"new_date":           newDate.Format("Monday, 02 Jan 2006 at 15:04 MST"),
		"new_balance_due_at": deadlineStr,
		"note":               "Your booking remains completely valid for the rescheduled date. Your balance deadline has been adjusted accordingly.",
	}

	if email != "" {
		emailDedupe := fmt.Sprintf("email:event_postponed:%s:%d", reference, newDate.Unix())
		_ = s.Queue(ctx, "event_postponed", "email", &userID, email, payload, emailDedupe)
	}

	if phone != "" {
		smsDedupe := fmt.Sprintf("sms:event_postponed:%s:%d", reference, newDate.Unix())
		_ = s.Queue(ctx, "event_postponed", "sms", &userID, phone, payload, smsDedupe)
	}
}


// SendInstalmentReceived queues instalment receipt notifications with remaining balance and deadline.
func (s *Service) SendInstalmentReceived(ctx context.Context, userID uuid.UUID, email, phone, reference, eventTitle string, paidKes, remainingKes int32, balanceDueAt *time.Time) {
	deadlineStr := "the designated deadline"
	if balanceDueAt != nil {
		deadlineStr = balanceDueAt.Format("Monday, 02 Jan 2006 at 15:04 MST")
	}

	supportPhone := db.FormatSupportPhone(db.ReadSupportPhone(ctx, s.q))
	forfeitWarning := "Questions? Contact KSA admin."
	if supportPhone != "" {
		forfeitWarning = fmt.Sprintf("Questions? Contact KSA admin on %s.", supportPhone)
	}

	payload := map[string]any{
		"reference":       reference,
		"event_title":     eventTitle,
		"paid_kes":        paidKes,
		"remaining_kes":   remainingKes,
		"balance_due_at":  deadlineStr,
		"forfeit_warning": forfeitWarning,
	}

	if email != "" {
		emailDedupe := fmt.Sprintf("email:instalment_received:%s:%d", reference, paidKes)
		_ = s.Queue(ctx, "instalment_received", "email", &userID, email, payload, emailDedupe)
	}
	if phone != "" {
		smsDedupe := fmt.Sprintf("sms:instalment_received:%s:%d", reference, paidKes)
		_ = s.Queue(ctx, "instalment_received", "sms", &userID, phone, payload, smsDedupe)
	}
}

// SendInstalmentReminder queues reminders at 7 days, 3 days, or 24 hours before balance deadline.
func (s *Service) SendInstalmentReminder(ctx context.Context, userID uuid.UUID, email, phone, reference, eventTitle string, remainingKes int32, balanceDueAt *time.Time, reminderInterval string) {
	deadlineStr := ""
	if balanceDueAt != nil {
		deadlineStr = balanceDueAt.Format("Monday, 02 Jan 2006 at 15:04 MST")
	}

	supportPhone := db.FormatSupportPhone(db.ReadSupportPhone(ctx, s.q))
	forfeitWarning := "Questions? Contact KSA admin."
	if supportPhone != "" {
		forfeitWarning = fmt.Sprintf("Questions? Contact KSA admin on %s.", supportPhone)
	}

	payload := map[string]any{
		"reference":         reference,
		"event_title":       eventTitle,
		"remaining_kes":     remainingKes,
		"balance_due_at":    deadlineStr,
		"reminder_interval": reminderInterval,
		"forfeit_warning":   forfeitWarning,
	}

	if email != "" {
		emailDedupe := fmt.Sprintf("email:instalment_reminder:%s:%s", reference, reminderInterval)
		_ = s.Queue(ctx, "instalment_reminder", "email", &userID, email, payload, emailDedupe)
	}
	if phone != "" {
		smsDedupe := fmt.Sprintf("sms:instalment_reminder:%s:%s", reference, reminderInterval)
		_ = s.Queue(ctx, "instalment_reminder", "sms", &userID, phone, payload, smsDedupe)
	}
}

// SendEventReminder queues an email-only 24-hour reminder for a confirmed booking.
func (s *Service) SendEventReminder(ctx context.Context, userID uuid.UUID, email, fullName, reference, eventTitle string, startsAt time.Time, venue, meetingPoint string, ticketNos []string) error {
	if email == "" {
		return nil
	}
	loc, err := time.LoadLocation("Africa/Nairobi")
	if err != nil {
		loc = time.FixedZone("EAT", 3*3600)
	}
	eventDate := startsAt.In(loc).Format("Mon 02 Jan 2006 at 3:04 PM") + " (Nairobi time)"

	firstName := "there"
	if fields := strings.Fields(strings.TrimSpace(fullName)); len(fields) > 0 {
		firstName = fields[0]
	}

	baseURL := "https://kisumusocialadventures.co.ke"
	if s.cfg != nil && strings.TrimSpace(s.cfg.AppBaseURL) != "" {
		baseURL = strings.TrimRight(strings.TrimSpace(s.cfg.AppBaseURL), "/")
	}
	ticketsURL := baseURL + "/tickets/" + reference
	supportPhone := db.FormatSupportPhone(db.ReadSupportPhone(ctx, s.q))

	payload := map[string]any{
		"reference":     reference,
		"first_name":    firstName,
		"event_title":   eventTitle,
		"event_date":    eventDate,
		"venue":         venue,
		"meeting_point": meetingPoint,
		"ticket_nos":    ticketNos,
		"tickets_url":   ticketsURL,
		"support_phone": supportPhone,
	}
	dedupeKey := fmt.Sprintf("email:event_reminder:%s", reference)
	return s.Queue(ctx, "event_reminder", "email", &userID, email, payload, dedupeKey)
}

// SendBookingForfeited queues notifications when a reserved booking is forfeited.
func (s *Service) SendBookingForfeited(ctx context.Context, userID uuid.UUID, email, phone, reference, eventTitle string, creditAmount int32, creditExpiryDays int) {
	msg := fmt.Sprintf("Your reservation for %s has passed its balance deadline. Your paid deposit of KES %d has been credited to your account as a carry-forward credit valid for %d days.", eventTitle, creditAmount, creditExpiryDays)
	if creditAmount <= 0 {
		supportPhone := db.FormatSupportPhone(db.ReadSupportPhone(ctx, s.q))
		contact := "KSA admin"
		if supportPhone != "" {
			contact += " on " + supportPhone
		}
		msg = fmt.Sprintf("Your reservation for %s (Ref: %s) has passed its balance deadline and has been forfeited. All payments are non-refundable; please contact %s quoting your booking reference.", eventTitle, reference, contact)
	}
	payload := map[string]any{
		"reference":         reference,
		"event_title":       eventTitle,
		"credit_amount_kes": creditAmount,
		"validity_days":     creditExpiryDays,
		"message":           msg,
	}

	if email != "" {
		emailDedupe := fmt.Sprintf("email:booking_forfeited:%s", reference)
		_ = s.Queue(ctx, "booking_forfeited", "email", &userID, email, payload, emailDedupe)
	}
	if phone != "" {
		smsDedupe := fmt.Sprintf("sms:booking_forfeited:%s", reference)
		_ = s.Queue(ctx, "booking_forfeited", "sms", &userID, phone, payload, smsDedupe)
	}
}

// SendCreditExpiringSoon queues 14-day expiry notifications for carry-forward credits.
func (s *Service) SendCreditExpiringSoon(ctx context.Context, userID uuid.UUID, email, phone string, remainingKes int32, expiresAt time.Time) {
	payload := map[string]any{
		"remaining_kes": remainingKes,
		"expires_at":    expiresAt.Format("02 Jan 2006"),
		"message":       fmt.Sprintf("You have KES %d in carry-forward credit expiring on %s. Book an upcoming adventure before it expires!", remainingKes, expiresAt.Format("02 Jan 2006")),
	}

	dedupeKey := fmt.Sprintf("credit_expiring:%s:%s", userID.String(), expiresAt.Format("2006-01-02"))
	if email != "" {
		_ = s.Queue(ctx, "credit_expiring_soon", "email", &userID, email, payload, "email:"+dedupeKey)
	}
	if phone != "" {
		_ = s.Queue(ctx, "credit_expiring_soon", "sms", &userID, phone, payload, "sms:"+dedupeKey)
	}
}

// SendPasswordReset queues a password reset email notification with the reset link.
func (s *Service) SendPasswordReset(ctx context.Context, userID uuid.UUID, email, resetURL string) error {
	payload := map[string]any{
		"reset_url":          resetURL,
		"expires_in_minutes": 60,
	}

	dedupeKey := fmt.Sprintf("email:password_reset:%s:%s", userID.String(), uuid.NewString())
	return s.Queue(ctx, "password_reset", "email", &userID, email, payload, dedupeKey)
}

// SendPasswordChanged queues a confirmation email notification after a password change.
func (s *Service) SendPasswordChanged(ctx context.Context, userID uuid.UUID, email string) error {
	payload := map[string]any{
		"message": "Your Kisumu Social Adventures account password was recently changed. If you did not make this change, please contact support immediately.",
	}

	dedupeKey := fmt.Sprintf("email:password_changed:%s:%s", userID.String(), uuid.NewString())
	return s.Queue(ctx, "password_changed", "email", &userID, email, payload, dedupeKey)
}

// SendVerifyEmail queues an email-only verification link for a user.
func (s *Service) SendVerifyEmail(ctx context.Context, userID uuid.UUID, email, fullName, verifyURL, dedupeKey string) error {
	if email == "" || verifyURL == "" {
		return nil
	}
	firstName := ""
	if fields := strings.Fields(strings.TrimSpace(fullName)); len(fields) > 0 {
		firstName = fields[0]
	}
	supportPhone := db.FormatSupportPhone(db.ReadSupportPhone(ctx, s.q))
	payload := map[string]any{
		"first_name":    firstName,
		"verify_url":    verifyURL,
		"support_phone": supportPhone,
	}
	return s.Queue(ctx, "verify_email", "email", &userID, email, payload, dedupeKey)
}

// SendRoleChangedTarget queues an email-only notification to the user whose role was changed.
func (s *Service) SendRoleChangedTarget(ctx context.Context, userID uuid.UUID, email, fullName, newRole string) error {
	if email == "" {
		return nil
	}
	payload := map[string]any{
		"full_name": fullName,
		"new_role":  newRole,
	}
	dedupeKey := fmt.Sprintf("email:role_changed_target:%s:%s:%s", userID.String(), newRole, uuid.NewString())
	return s.Queue(ctx, "role_changed_target", "email", &userID, email, payload, dedupeKey)
}

// SendRoleChangedAdminNotice queues an email-only notification to another active admin about a role change.
func (s *Service) SendRoleChangedAdminNotice(ctx context.Context, adminID uuid.UUID, adminEmail, targetName, newRole, changedByName string) error {
	if adminEmail == "" {
		return nil
	}
	payload := map[string]any{
		"target_name":     targetName,
		"new_role":        newRole,
		"changed_by_name": changedByName,
	}
	dedupeKey := fmt.Sprintf("email:role_changed_admin:%s:%s:%s", adminID.String(), newRole, uuid.NewString())
	return s.Queue(ctx, "role_changed_admin", "email", &adminID, adminEmail, payload, dedupeKey)
}

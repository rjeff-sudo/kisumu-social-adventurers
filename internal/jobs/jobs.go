package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/notify"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
)

func jsonDetail(msg string) []byte {
	b, _ := json.Marshal(map[string]string{"detail": msg})
	return b
}

const (
	LockHoldExpiry           int64 = 1001
	LockPaymentReconcile     int64 = 1002
	LockReservedForfeit      int64 = 1003
	LockInvariantCheck       int64 = 1004
	LockCreditExpiry         int64 = 1005
	LockInstalmentReminder   int64 = 1006
	LockStaleInitiated       int64 = 1007
	LockEventReminder        int64 = 1008
)

const (
	// MinQueryAge is how long the reconciler waits after push creation before polling Daraja.
	MinQueryAge = 60 * time.Second
	// MinNonFinalFailureAge is the minimum age before any non-callback, non-final payment could fail.
	MinNonFinalFailureAge = 3 * time.Minute
	// MaxPendingReconcileAge is the maximum age after which non-final pending payments are flagged for admin verification.
	MaxPendingReconcileAge = 10 * time.Minute
)

type WorkerManager struct {
	db                   *db.DB
	daraja               *payments.DarajaClient
	processor            *payments.Processor
	audit                *audit.Service
	notify               *notify.Service
	logger               *slog.Logger
	stop                 chan struct{}
	expireHooks          db.ExpiryReleaseHooks
	nowFn                func() time.Time
	updateQueryAttemptFn func(ctx context.Context, arg gen.UpdatePaymentQueryAttemptParams) error
}

func (m *WorkerManager) SetExpiryReleaseHooksForTest(hooks db.ExpiryReleaseHooks) {
	m.expireHooks = hooks
}

// SetNowFuncForTest overrides the worker clock in tests.
func (m *WorkerManager) SetNowFuncForTest(fn func() time.Time) {
	m.nowFn = fn
}

// SetUpdateQueryAttemptHookForTest overrides UpdatePaymentQueryAttempt in tests.
func (m *WorkerManager) SetUpdateQueryAttemptHookForTest(fn func(ctx context.Context, arg gen.UpdatePaymentQueryAttemptParams) error) {
	m.updateQueryAttemptFn = fn
}

func (m *WorkerManager) nowTime() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func NewWorkerManager(
	database *db.DB,
	daraja *payments.DarajaClient,
	processor *payments.Processor,
	audit *audit.Service,
	notify *notify.Service,
	logger *slog.Logger,
) *WorkerManager {
	return &WorkerManager{
		db:        database,
		daraja:    daraja,
		processor: processor,
		audit:     audit,
		notify:    notify,
		logger:    logger,
		stop:      make(chan struct{}),
	}
}

func (m *WorkerManager) Start(ctx context.Context) {
	go m.runHoldExpiryWorker(ctx)
	go m.runPaymentReconciliationWorker(ctx)
	go m.runReservedForfeitWorker(ctx)
	go m.runPaidInvariantWorker(ctx)
	go m.runCreditExpiryWorker(ctx)
	go m.runInstalmentReminderWorker(ctx)
	go m.runEventReminderWorker(ctx)
	go m.runStaleInitiatedPaymentsWorker(ctx)
	go m.runCleanupWorker(ctx)
}

func (m *WorkerManager) Stop() {
	close(m.stop)
}

func tryAdvisoryLock(ctx context.Context, pool *pgxpool.Pool, lockID int64) (bool, error) {
	var locked bool
	err := pool.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", lockID).Scan(&locked)
	return locked, err
}

func advisoryUnlock(ctx context.Context, pool *pgxpool.Pool, lockID int64) error {
	var unlocked bool
	return pool.QueryRow(ctx, "SELECT pg_advisory_unlock($1)", lockID).Scan(&unlocked)
}

// 1. Hold Expiry Worker (every 30s)
// Skips bookings that have a live (initiated or pending) payment.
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
			locked, err := tryAdvisoryLock(ctx, m.db.Pool, LockHoldExpiry)
			if err != nil || !locked {
				continue
			}
			m.expirePendingBookings(ctx)
			_ = advisoryUnlock(ctx, m.db.Pool, LockHoldExpiry)
		}
	}
}

func (m *WorkerManager) expirePendingBookings(ctx context.Context) {
	if err := m.ExpirePendingBookings(ctx); err != nil && m.logger != nil {
		m.logger.Error("hold expiry job error", slog.Any("error", err))
	}
}

func (m *WorkerManager) ExpirePendingBookings(ctx context.Context) error {
	return m.db.WithTx(ctx, func(q *gen.Queries, tx pgx.Tx) error {
		_, err := db.ExpireAndReleaseHeldBookings(ctx, q, m.logger, m.expireHooks)
		return err
	})
}

// 2. Payment Reconciliation Worker (every 30s)
// Finds payments still pending for over 60s, calls Daraja STK Query, passes definite answer to shared function.
func (m *WorkerManager) runPaymentReconciliationWorker(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stop:
			return
		case <-ticker.C:
			locked, err := tryAdvisoryLock(ctx, m.db.Pool, LockPaymentReconcile)
			if err != nil || !locked {
				continue
			}
			m.reconcilePendingPayments(ctx)
			_ = advisoryUnlock(ctx, m.db.Pool, LockPaymentReconcile)
		}
	}
}

// ReconcilePendingPayments polls eligible pending STK payments with exponential backoff,
// keeps non-final responses (such as 4999 or unknown/malformed codes) pending, marks documented
// final failure codes via the shared processor, and flags any payment remaining non-final past
// MaxPendingReconcileAge (10 minutes) for admin verification rather than marking it failed.
func (m *WorkerManager) ReconcilePendingPayments(ctx context.Context) {
	m.reconcilePendingPayments(ctx)
}

func (m *WorkerManager) reconcilePendingPayments(ctx context.Context) {
	now := m.nowTime()
	minCreatedAt := now.Add(-MinQueryAge)

	// Fetch pending payments older than 60s whose retry backoff has elapsed
	paymentsToQuery, err := m.db.Queries.PaymentsToQuery(ctx, gen.PaymentsToQueryParams{
		MinCreatedAt: minCreatedAt,
		Now:          now,
	})
	if err != nil {
		if m.logger != nil {
			m.logger.Error("failed to query pending payments", slog.Any("error", err))
		}
		return
	}

	for _, item := range paymentsToQuery {
		if item.CheckoutRequestID == nil || *item.CheckoutRequestID == "" {
			continue
		}
		checkoutID := *item.CheckoutRequestID

		if m.daraja == nil || m.processor == nil {
			continue
		}

		res, err := m.daraja.QuerySTKStatus(ctx, checkoutID)

		var codePtr, descPtr *string
		if err == nil && res != nil && (!res.IsPending || res.ResultCode != 0 || res.ResultDesc != "") {
			if res.ResultCode != 0 || !res.IsPending {
				c := fmt.Sprintf("%d", res.ResultCode)
				codePtr = &c
			}
			if res.ResultDesc != "" {
				d := res.ResultDesc
				descPtr = &d
			}
		}
		attemptArg := gen.UpdatePaymentQueryAttemptParams{
			ID:            item.ID,
			LastQueriedAt: pgtype.Timestamptz{Time: now, Valid: true},
			ResultCode:    codePtr,
			ResultDesc:    descPtr,
		}
		var attemptErr error
		if m.updateQueryAttemptFn != nil {
			attemptErr = m.updateQueryAttemptFn(ctx, attemptArg)
		} else {
			attemptErr = m.db.Queries.UpdatePaymentQueryAttempt(ctx, attemptArg)
		}
		if attemptErr != nil && m.logger != nil {
			m.logger.Warn("failed to update payment query attempt",
				slog.String("payment_id", item.ID.String()),
				slog.Any("error", attemptErr),
			)
		}

		age := now.Sub(item.CreatedAt)

		if err != nil {
			if m.logger != nil {
				m.logger.Warn("daraja query error", slog.String("checkout_id", checkoutID), slog.Any("error", err))
			}
			if age >= MaxPendingReconcileAge {
				m.flagPendingPaymentUnconfirmed(ctx, item.ID, checkoutID, nil, nil)
			}
			continue
		}

		if res.IsPending || (res.ResultCode != 0 && !payments.IsFinalSTKResultCode(res.ResultCode)) {
			// Non-final response (e.g. 4999 "still under processing" or unknown code):
			// never mark failed before minimum age or before max age; keep pending with backoff,
			// and flag for admin verification once past 10 minutes.
			if age >= MaxPendingReconcileAge {
				m.flagPendingPaymentUnconfirmed(ctx, item.ID, checkoutID, codePtr, descPtr)
			}
			continue
		}

		// Definite final answer received!
		if res.ResultCode == 0 {
			if err := m.processor.FlagUnconfirmedSuccess(ctx, checkoutID); err != nil {
				if m.logger != nil {
					m.logger.Warn("reconciliation flag unconfirmed success notice", slog.Any("error", err), slog.String("checkout_id", checkoutID))
				}
			} else if m.logger != nil {
				m.logger.Info("reconciliation flagged unconfirmed success", slog.String("checkout_id", checkoutID))
			}
			continue
		}

		// Documented final failure / cancellation goes to the shared processor
		_, procErr := m.processor.ProcessPaymentResult(ctx, payments.PaymentInput{
			CheckoutRequestID: checkoutID,
			MerchantRequestID: res.MerchantRequestID,
			ResultCode:        res.ResultCode,
			ResultDesc:        res.ResultDesc,
			Source:            "query",
			ClientIP:          "127.0.0.1",
		})
		if procErr != nil {
			if m.logger != nil {
				m.logger.Warn("reconciliation processor notice", slog.Any("error", procErr), slog.String("checkout_id", checkoutID))
			}
		} else if m.logger != nil {
			m.logger.Info("reconciliation resolved payment", slog.String("checkout_id", checkoutID), slog.Int("result_code", res.ResultCode))
		}
	}

	// Flag any remaining pending payments that exceeded the 10-minute reconciliation window
	// (for example if backoff skipped the final poll or Daraja was unconfigured).
	m.flagTimedOutPendingPayments(ctx, now.Add(-MaxPendingReconcileAge))
}

func (m *WorkerManager) flagPendingPaymentUnconfirmed(ctx context.Context, paymentID uuid.UUID, checkoutID string, resultCode, resultDesc *string) {
	reason := payments.FlagReasonPendingUnconfirmed
	err := m.db.WithTx(ctx, func(q *gen.Queries, tx pgx.Tx) error {
		p, err := q.FlagPendingPaymentByID(ctx, gen.FlagPendingPaymentByIDParams{
			ID:            paymentID,
			FlaggedReason: &reason,
			ResultCode:    resultCode,
			ResultDesc:    resultDesc,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}

		fromStatus := "pending"
		if _, err := q.LogPaymentEvent(ctx, gen.LogPaymentEventParams{
			PaymentID:  p.ID,
			FromStatus: &fromStatus,
			ToStatus:   "flagged",
			Source:     "worker",
			Detail:     jsonDetail(reason),
		}); err != nil {
			return fmt.Errorf("log flagged pending payment event: %w", err)
		}

		if m.audit != nil {
			if err := m.audit.Log(ctx, nil, "system", "payment_flagged_unconfirmed_timeout", "payment", p.ID.String(), map[string]any{
				"status": "pending",
			}, map[string]any{
				"status":         "flagged",
				"flagged_reason": reason,
				"result_code":    resultCode,
			}, "127.0.0.1"); err != nil {
				return fmt.Errorf("audit flagged pending payment: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		if m.logger != nil {
			m.logger.Error("failed to flag unconfirmed pending payment", slog.String("checkout_id", checkoutID), slog.Any("error", err))
		}
	} else if m.logger != nil {
		m.logger.Warn("flagged unconfirmed pending payment past 10m", slog.String("checkout_id", checkoutID))
	}
}

func (m *WorkerManager) flagTimedOutPendingPayments(ctx context.Context, cutoff time.Time) {
	reason := payments.FlagReasonPendingUnconfirmed
	err := m.db.WithTx(ctx, func(q *gen.Queries, tx pgx.Tx) error {
		items, err := q.FlagTimedOutPendingPayments(ctx, gen.FlagTimedOutPendingPaymentsParams{
			CreatedAt:     cutoff,
			FlaggedReason: &reason,
		})
		if err != nil || len(items) == 0 {
			return err
		}
		fromStatus := "pending"
		for _, p := range items {
			if _, err := q.LogPaymentEvent(ctx, gen.LogPaymentEventParams{
				PaymentID:  p.ID,
				FromStatus: &fromStatus,
				ToStatus:   "flagged",
				Source:     "worker",
				Detail:     jsonDetail(reason),
			}); err != nil {
				return fmt.Errorf("log timed-out pending payment event %s: %w", p.ID, err)
			}
			if m.audit != nil {
				if err := m.audit.Log(ctx, nil, "system", "payment_flagged_unconfirmed_timeout", "payment", p.ID.String(), map[string]any{
					"status": "pending",
				}, map[string]any{
					"status":         "flagged",
					"flagged_reason": reason,
				}, "127.0.0.1"); err != nil {
					return fmt.Errorf("audit timed-out pending payment %s: %w", p.ID, err)
				}
			}
		}
		if m.logger != nil {
			m.logger.Warn("flagged unconfirmed pending payments past 10m", slog.Int("count", len(items)))
		}
		return nil
	})
	if err != nil && m.logger != nil {
		m.logger.Error("failed to sweep timed-out pending payments", slog.Any("error", err))
	}
}

// 3. Reserved Forfeit Worker (every 5 min)
// Forfeits reserved bookings whose deadline + grace has passed, releases seats, creates carry-forward credit.
func (m *WorkerManager) runReservedForfeitWorker(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stop:
			return
		case <-ticker.C:
			locked, err := tryAdvisoryLock(ctx, m.db.Pool, LockReservedForfeit)
			if err != nil || !locked {
				continue
			}
			m.forfeitOverdueReservedBookings(ctx)
			_ = advisoryUnlock(ctx, m.db.Pool, LockReservedForfeit)
		}
	}
}

func (m *WorkerManager) ForfeitOverdueReservedBookings(ctx context.Context) {
	m.forfeitOverdueReservedBookings(ctx)
}

func (m *WorkerManager) forfeitOverdueReservedBookings(ctx context.Context) {
	graceHours := "0"
	if setting, err := m.db.Queries.GetSetting(ctx, "grace_hours"); err == nil {
		var s string
		_ = jsonUnmarshalString(setting, &s)
		if s != "" {
			graceHours = s
		}
	}

	validityDays := 90
	if setting, err := m.db.Queries.GetSetting(ctx, "credit_validity_days"); err == nil {
		var s string
		_ = jsonUnmarshalString(setting, &s)
		if n, err := strconv.Atoi(s); err == nil && n > 0 {
			validityDays = n
		}
	}

	dueBookings, err := m.db.Queries.GetReservedBookingsDueForForfeit(ctx, graceHours)
	if err != nil {
		m.logger.Error("failed to get overdue reserved bookings", slog.Any("error", err))
		return
	}

	carryForwardEnabled := db.IsCarryForwardEnabled(ctx, m.db.Queries)

	for _, b := range dueBookings {
		err := m.db.WithTx(ctx, func(q *gen.Queries, tx pgx.Tx) error {
			// 1. Mark forfeited
			forfeited, err := q.ForfeitBooking(ctx, b.ID)
			if err != nil {
				return err
			}

			// 2. Release held seats
			_, err = q.ReleaseSeats(ctx, gen.ReleaseSeatsParams{
				ID:        b.EventID,
				SeatsHeld: int32(b.Seats),
			})
			if err != nil {
				return err
			}

			// 3. Release promo use if applied
			if b.PromoCodeID.Valid {
				if _, err := q.ReleasePromo(ctx, b.PromoCodeID.Bytes); err != nil {
					return fmt.Errorf("release promo on forfeit: %w", err)
				}
			}

			// 4. Create carry-forward credit for amount paid so far (only when enabled)
			now := time.Now()
			expiryDate := now.AddDate(0, 0, validityDays)
			var creditCreatedKes int32 = 0

			if carryForwardEnabled && b.PaidKes > 0 {
				_, err = q.CreateCredit(ctx, gen.CreateCreditParams{
					UserID:          b.UserID,
					SourceBookingID: pgtype.UUID{Bytes: b.ID, Valid: true},
					AmountKes:       b.PaidKes,
					RemainingKes:    b.PaidKes,
					ExpiresAt:       expiryDate,
				})
				if err != nil {
					return fmt.Errorf("create credit on forfeit: %w", err)
				}
				creditCreatedKes = b.PaidKes
			}

			// 5. Write audit log
			if m.audit != nil {
				auditAction := "booking_forfeited_no_credit"
				auditAfter := map[string]any{
					"paid_kes":              b.PaidKes,
					"carry_forward_enabled": carryForwardEnabled,
				}
				if creditCreatedKes > 0 {
					auditAction = "booking_forfeited_to_credit"
					auditAfter["credit_expires"] = expiryDate
					auditAfter["validity_days"] = validityDays
				}
				_ = m.audit.Log(ctx, &b.UserID, "system", auditAction, "booking", forfeited.Reference, nil, auditAfter, "127.0.0.1")
			}

			// 6. Notify member
			if m.notify != nil {
				user, _ := q.GetUserByID(ctx, b.UserID)
				event, _ := q.GetEventByID(ctx, b.EventID)
				phone := ""
				if user.Phone != nil {
					phone = *user.Phone
				}
				m.notify.SendBookingForfeited(ctx, b.UserID, user.Email, phone, forfeited.Reference, event.Title, creditCreatedKes, validityDays)
			}

			return nil
		})

		if err != nil {
			m.logger.Error("failed to forfeit overdue booking", slog.String("booking_id", b.ID.String()), slog.Any("error", err))
		} else {
			m.logger.Info("forfeited overdue reserved booking", slog.String("booking_id", b.ID.String()), slog.Int("paid_kes", int(b.PaidKes)), slog.Bool("carry_forward_enabled", carryForwardEnabled))
		}
	}
}

// 4. Invariant Worker (Hourly)
// Invariant: paid_kes = SUM(succeeded payments amount). Records alert on difference.
func (m *WorkerManager) runPaidInvariantWorker(ctx context.Context) {
	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stop:
			return
		case <-ticker.C:
			locked, err := tryAdvisoryLock(ctx, m.db.Pool, LockInvariantCheck)
			if err != nil || !locked {
				continue
			}
			m.checkPaidInvariant(ctx)
			_ = advisoryUnlock(ctx, m.db.Pool, LockInvariantCheck)
		}
	}
}

func (m *WorkerManager) checkPaidInvariant(ctx context.Context) {
	diffs, err := m.db.Queries.CheckBookingPaidInvariant(ctx)
	if err != nil {
		m.logger.Error("invariant check failed", slog.Any("error", err))
		return
	}

	for _, d := range diffs {
		m.logger.Error("CRITICAL INVARIANT VIOLATION: booking paid_kes mismatch",
			slog.String("booking_id", d.ID.String()),
			slog.String("reference", d.Reference),
			slog.Int("paid_kes", int(d.PaidKes)),
			slog.Int("expected_paid_kes", int(d.ExpectedPaidKes)),
		)
		// Insert audit alert
		if m.audit != nil {
			_ = m.audit.Log(ctx, nil, "system", "invariant_violation", "booking", d.Reference, map[string]any{"paid_kes": d.PaidKes}, map[string]any{"expected": d.ExpectedPaidKes}, "127.0.0.1")
		}
	}
}

// 5. Credit Expiry Worker (Daily)
// Marks overdue credits expired and sends 14-day expiry notifications.
func (m *WorkerManager) runCreditExpiryWorker(ctx context.Context) {
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stop:
			return
		case <-ticker.C:
			locked, err := tryAdvisoryLock(ctx, m.db.Pool, LockCreditExpiry)
			if err != nil || !locked {
				continue
			}
			m.expireCredits(ctx)
			_ = advisoryUnlock(ctx, m.db.Pool, LockCreditExpiry)
		}
	}
}

func (m *WorkerManager) expireCredits(ctx context.Context) {
	expired, err := m.db.Queries.ExpireOverdueCredits(ctx)
	if err == nil && len(expired) > 0 {
		m.logger.Info("expired overdue carry-forward credits", slog.Int("count", len(expired)))
	}

	if m.notify != nil {
		expiringSoon, err := m.db.Queries.GetCreditsExpiringSoon(ctx)
		if err == nil {
			for _, c := range expiringSoon {
				phone := ""
				if c.UserPhone != nil {
					phone = *c.UserPhone
				}
				m.notify.SendCreditExpiringSoon(ctx, c.UserID, c.UserEmail, phone, c.RemainingKes, c.ExpiresAt)
			}
		}
	}
}

// 6. Instalment Reminder Worker (every 6 hours)
// Reminders at 7 days, 3 days, and 24 hours before deadline.
func (m *WorkerManager) runInstalmentReminderWorker(ctx context.Context) {
	ticker := time.NewTicker(6 * time.Hour)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stop:
			return
		case <-ticker.C:
			locked, err := tryAdvisoryLock(ctx, m.db.Pool, LockInstalmentReminder)
			if err != nil || !locked {
				continue
			}
			m.sendInstalmentReminders(ctx)
			_ = advisoryUnlock(ctx, m.db.Pool, LockInstalmentReminder)
		}
	}
}

func (m *WorkerManager) sendInstalmentReminders(ctx context.Context) {
	if m.notify == nil {
		return
	}

	reservedBookings, err := m.db.Queries.ListReservedBookingsAdmin(ctx)
	if err != nil {
		return
	}

	for _, b := range reservedBookings {
		if !b.BalanceDueAt.Valid {
			continue
		}
		remaining := time.Until(b.BalanceDueAt.Time)
		if remaining <= 0 {
			continue
		}

		phone := ""
		if b.UserPhone != nil {
			phone = *b.UserPhone
		}
		remBalance := b.TotalKes - b.PaidKes
		dueTime := b.BalanceDueAt.Time

		// 7 days window (6.5 to 7.5 days)
		if remaining > 6*24*time.Hour && remaining <= 7*24*time.Hour {
			m.notify.SendInstalmentReminder(ctx, b.UserID, b.UserEmail, phone, b.Reference, b.EventTitle, remBalance, &dueTime, "7_days")
		}
		// 3 days window (2.5 to 3.5 days)
		if remaining > 2*24*time.Hour && remaining <= 3*24*time.Hour {
			m.notify.SendInstalmentReminder(ctx, b.UserID, b.UserEmail, phone, b.Reference, b.EventTitle, remBalance, &dueTime, "3_days")
		}
		// 24 hours window (20 to 28 hours)
		if remaining > 0 && remaining <= 24*time.Hour {
			m.notify.SendInstalmentReminder(ctx, b.UserID, b.UserEmail, phone, b.Reference, b.EventTitle, remBalance, &dueTime, "24_hours")
		}
	}
}

// 6b. Event Reminder Worker (every 15 minutes)
// Sends 1-day-before email reminders for confirmed bookings in the [starts_at-24h, starts_at-2h] window.
func (m *WorkerManager) runEventReminderWorker(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stop:
			return
		case <-ticker.C:
			locked, err := tryAdvisoryLock(ctx, m.db.Pool, LockEventReminder)
			if err != nil || !locked {
				continue
			}
			m.RunEventReminders(ctx)
			_ = advisoryUnlock(ctx, m.db.Pool, LockEventReminder)
		}
	}
}

// RunEventReminders queues email-only 24h event reminders for eligible confirmed bookings.
func (m *WorkerManager) RunEventReminders(ctx context.Context) {
	if m.notify == nil {
		return
	}
	now := m.nowTime()
	rows, err := m.db.Queries.ListConfirmedBookingsForEventReminder(ctx, gen.ListConfirmedBookingsForEventReminderParams{
		NowTs:           now,
		ConfirmedBefore: now.Add(-12 * time.Hour),
	})
	if err != nil {
		if m.logger != nil {
			m.logger.Error("list confirmed bookings for event reminder failed", slog.Any("error", err))
		}
		return
	}
	for _, b := range rows {
		tickets, tkErr := m.db.Queries.GetTicketsForBooking(ctx, b.ID)
		var ticketNos []string
		if tkErr == nil {
			for _, tk := range tickets {
				if !tk.VoidedAt.Valid {
					ticketNos = append(ticketNos, fmt.Sprintf("%s-%d", b.Reference, tk.SeatNo))
				}
			}
		}
		if err := m.notify.SendEventReminder(
			ctx,
			b.UserID,
			b.UserEmail,
			b.UserName,
			b.Reference,
			b.EventTitle,
			b.EventStartsAt,
			b.EventLocation,
			b.EventMeetingPoint,
			ticketNos,
		); err != nil && m.logger != nil {
			m.logger.Error("queue event reminder failed", slog.String("reference", b.Reference), slog.Any("error", err))
		}
	}
}

// 7. Hourly cleanup worker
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
			m.RunCleanup(ctx)
		}
	}
}

// RunCleanup purges expired rate-limit events, sessions, and stk_push_attempts older than 7 days.
func (m *WorkerManager) RunCleanup(ctx context.Context) {
	if err := m.db.Queries.CleanupRateLimits(ctx); err != nil && m.logger != nil {
		m.logger.Error("cleanup rate limits failed", slog.Any("error", err))
	}
	if err := m.db.Queries.CleanupSessions(ctx); err != nil && m.logger != nil {
		m.logger.Error("cleanup sessions failed", slog.Any("error", err))
	}
	cutoff := m.nowTime().Add(-7 * 24 * time.Hour)
	if err := m.db.Queries.PurgeOldSTKPushAttempts(ctx, cutoff); err != nil && m.logger != nil {
		m.logger.Error("purge old stk_push_attempts failed", slog.Any("error", err))
	}
	if m.logger != nil {
		m.logger.Info("hourly cleanup job executed")
	}
}

// 8. Stale Initiated Payments Worker (every 30s)
// Flags payments stuck in 'initiated' older than about 3 minutes.
func (m *WorkerManager) runStaleInitiatedPaymentsWorker(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stop:
			return
		case <-ticker.C:
			locked, err := tryAdvisoryLock(ctx, m.db.Pool, LockStaleInitiated)
			if err != nil || !locked {
				continue
			}
			_, _ = m.FlagStaleInitiatedPayments(ctx)
			_ = advisoryUnlock(ctx, m.db.Pool, LockStaleInitiated)
		}
	}
}

func (m *WorkerManager) FlagStaleInitiatedPayments(ctx context.Context) ([]gen.Payment, error) {
	var flagged []gen.Payment
	err := m.db.WithTx(ctx, func(q *gen.Queries, tx pgx.Tx) error {
		items, err := q.FlagStaleInitiatedPayments(ctx)
		if err != nil {
			return err
		}
		flagged = items

		fromStatus := "initiated"
		toStatus := "flagged"
		for _, p := range items {
			detailMsg := "Stale initiated payment: dispatch unconfirmed after 3 minutes"
			if _, err := q.LogPaymentEvent(ctx, gen.LogPaymentEventParams{
				PaymentID:  p.ID,
				FromStatus: &fromStatus,
				ToStatus:   toStatus,
				Source:     "worker",
				Detail:     jsonDetail(detailMsg),
			}); err != nil {
				return fmt.Errorf("log payment event for stale payment %s: %w", p.ID, err)
			}

			if m.audit != nil {
				if err := m.audit.Log(ctx, nil, "system", "payment_flagged_stale_initiated", "payment", p.ID.String(), map[string]any{
					"status": "initiated",
				}, map[string]any{
					"status":         "flagged",
					"flagged_reason": detailMsg,
				}, "127.0.0.1"); err != nil {
					return fmt.Errorf("audit stale payment %s: %w", p.ID, err)
				}
			}

			if m.logger != nil {
				m.logger.Warn("flagged stale initiated payment",
					slog.String("payment_id", p.ID.String()),
					slog.String("booking_id", p.BookingID.String()),
				)
			}
		}
		return nil
	})
	return flagged, err
}

func jsonUnmarshalString(raw []byte, target *string) error {
	str := string(raw)
	if len(str) >= 2 && str[0] == '"' && str[len(str)-1] == '"' {
		*target = str[1 : len(str)-1]
		return nil
	}
	*target = str
	return nil
}

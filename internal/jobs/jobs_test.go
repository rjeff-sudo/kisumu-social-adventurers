package jobs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/jobs"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
)

func TestMain(m *testing.M) {
	os.Exit(testutil.RunTestMain(m, "jobs"))
}

func getTestDB(t *testing.T) *db.DB {
	return testutil.ConnectTestDB(t)
}

func TestFlagStaleInitiatedPaymentsWorker(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	defer database.Close()
	ctx := context.Background()

	workerMgr := jobs.NewWorkerManager(database, nil, nil, nil, nil, slog.Default())

	seq := testutil.NextSeq()
	email := testutil.NextEmail("staleuser")
	phone := testutil.NextPhone()
	user, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email:           email,
		PasswordHash:    "dummy_hash",
		FullName:        "Stale Test User",
		Phone:           &phone,
		Role:            "member",
		TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	startsAt := time.Now().Add(7 * 24 * time.Hour)
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Stale Payment Event %d", seq),
		Slug:         testutil.NextSlug("stale-payment-event"),
		Category:     "social",
		LocationName: "Kisumu Yacht Club",
		MeetingPoint: "Club House",
		PriceKes:     2000,
		Capacity:     20,
		StartsAt:     startsAt,
		Status:       "published",
		CreatedBy:    pgtype.UUID{Bytes: user.ID, Valid: true},
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	// 1. Create a booking and an initiated payment that is older than 3 minutes (simulated 5 minutes old)
	ref1 := testutil.NextBookingRef()
	bkg1, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref1,
		UserID:          user.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    2000,
		TotalKes:        2000,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    user.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking 1: %v", err)
	}

	pmtStale, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg1.ID,
		AmountKes: 2000,
		Phone:     phone,
	})
	if err != nil {
		t.Fatalf("create stale payment: %v", err)
	}

	// Backdate created_at to 5 minutes ago
	_, err = database.Pool.Exec(ctx, "UPDATE payments SET created_at = now() - interval '5 minutes' WHERE id = $1", pmtStale.ID)
	if err != nil {
		t.Fatalf("backdate payment created_at: %v", err)
	}

	// 2. Create another user, booking and fresh initiated payment (created just now, < 3 minutes)
	phone2 := testutil.NextPhone()
	user2, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email:           testutil.NextEmail("freshuser"),
		PasswordHash:    "dummy_hash",
		FullName:        "Fresh Test User",
		Phone:           &phone2,
		Role:            "member",
		TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create user 2: %v", err)
	}

	ref2 := testutil.NextBookingRef()
	bkg2, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref2,
		UserID:          user2.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    2000,
		TotalKes:        2000,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    user2.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking 2: %v", err)
	}

	pmtFresh, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkg2.ID,
		AmountKes: 2000,
		Phone:     phone2,
	})
	if err != nil {
		t.Fatalf("create fresh payment: %v", err)
	}

	// 3. Run the worker
	flaggedPayments, err := workerMgr.FlagStaleInitiatedPayments(ctx)
	if err != nil {
		t.Fatalf("FlagStaleInitiatedPayments failed: %v", err)
	}

	// Verify pmtStale is among the returned flagged payments
	foundStale := false
	for _, fp := range flaggedPayments {
		if fp.ID == pmtStale.ID {
			foundStale = true
			break
		}
	}
	if !foundStale {
		t.Errorf("expected stale payment %s to be flagged by worker", pmtStale.ID)
	}

	// 4. Verify in DB that pmtStale status is 'flagged' and reason is set
	pmtStaleAfter, err := database.Queries.GetPaymentByID(ctx, pmtStale.ID)
	if err != nil {
		t.Fatalf("get stale payment after: %v", err)
	}
	if pmtStaleAfter.Status != "flagged" {
		t.Errorf("expected stale payment status 'flagged', got '%s'", pmtStaleAfter.Status)
	}
	if pmtStaleAfter.FlaggedReason == nil || *pmtStaleAfter.FlaggedReason == "" {
		t.Errorf("expected flagged reason to be set on stale payment")
	}

	// 5. Verify fresh payment is NOT touched (still 'initiated')
	pmtFreshAfter, err := database.Queries.GetPaymentByID(ctx, pmtFresh.ID)
	if err != nil {
		t.Fatalf("get fresh payment after: %v", err)
	}
	if pmtFreshAfter.Status != "initiated" {
		t.Errorf("expected fresh payment status to remain 'initiated', got '%s'", pmtFreshAfter.Status)
	}
	if pmtFreshAfter.FlaggedReason != nil {
		t.Errorf("expected nil flagged reason on fresh payment, got %v", pmtFreshAfter.FlaggedReason)
	}
}

func TestExpirePendingBookings_ReleaseFailureRollsBackCompletely(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	defer database.Close()
	ctx := context.Background()

	seq := testutil.NextSeq()
	email := testutil.NextEmail("expfail")
	phone := testutil.NextPhone()
	user, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: email, PasswordHash: "dummy_hash", FullName: "Expire Rollback User",
		Phone: &phone, Role: "member", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: fmt.Sprintf("Expire Rollback Event %d", seq), Slug: testutil.NextSlug("expire-rollback"),
		Category: "social", LocationName: "Kisumu", MeetingPoint: "Gate", PriceKes: 2000, Capacity: 10,
		StartsAt: time.Now().Add(7 * 24 * time.Hour), Status: "published",
		CreatedBy: pgtype.UUID{Bytes: user.ID, Valid: true},
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}
	_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: event.ID, SeatsHeld: 3})

	ref := testutil.NextBookingRef()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: ref, UserID: user.ID, EventID: event.ID, Seats: 3,
		UnitPriceKes: 2000, TotalKes: 6000,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(-10 * time.Minute), Valid: true},
		Plan: "full", TermsVersion: user.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	workerMgr := jobs.NewWorkerManager(database, nil, nil, nil, nil, slog.Default())
	workerMgr.SetExpiryReleaseHooksForTest(db.ExpiryReleaseHooks{
		ReleaseSeats: func(ctx context.Context, q *gen.Queries, eventID uuid.UUID, seats int32) error {
			return errors.New("simulated release failure in hold expiry worker")
		},
	})

	if err := workerMgr.ExpirePendingBookings(ctx); err == nil {
		t.Fatalf("expected ExpirePendingBookings to return error when release fails")
	}

	// Booking must NOT be left half-expired; seats must remain intact until clean expiry
	bkgAfter, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
	if bkgAfter.Status != "pending_payment" {
		t.Errorf("expected booking rolled back to 'pending_payment', got '%s'", bkgAfter.Status)
	}
	evAfter, _ := database.Queries.GetEventByID(ctx, event.ID)
	if evAfter.SeatsHeld != 3 {
		t.Errorf("expected seats_held 3 preserved on rollback, got %d", evAfter.SeatsHeld)
	}

	// Clear hook and run cleanly: now it expires and releases seats without leak
	workerMgr.SetExpiryReleaseHooksForTest(db.ExpiryReleaseHooks{})
	if err := workerMgr.ExpirePendingBookings(ctx); err != nil {
		t.Fatalf("expected clean ExpirePendingBookings to succeed, got: %v", err)
	}

	bkgClean, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
	if bkgClean.Status != "expired" {
		t.Errorf("expected booking 'expired' after clean run, got '%s'", bkgClean.Status)
	}
	evClean, _ := database.Queries.GetEventByID(ctx, event.ID)
	if evClean.SeatsHeld != 0 {
		t.Errorf("expected seats_held 0 after clean run, got %d", evClean.SeatsHeld)
	}
}

type jobRoundTripFunc func(*http.Request) (*http.Response, error)

func (f jobRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestReconcilePendingPayments_4999BackoffFlagAndCallbacks(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()

	var queryCode atomic.Int32
	var queryDesc atomic.Value
	var queryCalls atomic.Int32
	queryCode.Store(4999)
	queryDesc.Store("The transaction is still under processing")

	cfg := &config.Config{
		AppEnv:         "development",
		MpesaEnv:       "sandbox",
		MpesaKey:       "test_key",
		MpesaSecret:    "test_secret",
		MpesaShortcode: "174379",
		MpesaPasskey:   "test_passkey",
		AppBaseURL:     "https://test.example.com",
	}
	daraja := payments.NewDarajaClient(cfg)
	daraja.SetHTTPClient(&http.Client{
		Transport: jobRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			wHdr := make(http.Header)
			wHdr.Set("Content-Type", "application/json")
			if strings.Contains(r.URL.Path, "oauth") {
				b := []byte(`{"access_token":"tok123","expires_in":"3600"}`)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(b))), Header: wHdr}, nil
			}
			queryCalls.Add(1)
			payload, _ := json.Marshal(map[string]any{
				"ResponseCode":        "0",
				"ResponseDescription": "The service request has been accepted successfully",
				"ResultCode":          fmt.Sprintf("%d", queryCode.Load()),
				"ResultDesc":          queryDesc.Load().(string),
			})
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(payload))), Header: wHdr}, nil
		}),
	})
	_ = httptest.NewRecorder()

	processor := payments.NewProcessor(cfg, database, nil, nil)
	workerMgr := jobs.NewWorkerManager(database, daraja, processor, nil, nil, nil)

	// Helper to seed user/event/booking/pending payment with controlled created_at
	seedPending := func(createdAt time.Time) (gen.User, gen.Event, gen.Booking, gen.Payment, string) {
		phone := testutil.NextPhone()
		u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
			Email: testutil.NextEmail("rec4999"), PasswordHash: "hash", FullName: "Reconcile User",
			Phone: &phone, Role: "member", TermsAcceptedAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("create user: %v", err)
		}
		ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
			Title: fmt.Sprintf("Reconcile Event %d", testutil.NextSeq()), Slug: testutil.NextSlug("rec4999"),
			Category: "social", LocationName: "Kisumu", MeetingPoint: "Pier", PriceKes: 2500, Capacity: 20,
			StartsAt: time.Now().Add(7 * 24 * time.Hour), Status: "published",
			CreatedBy: pgtype.UUID{Bytes: u.ID, Valid: true},
		})
		if err != nil {
			t.Fatalf("create event: %v", err)
		}
		_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: ev.ID, SeatsHeld: 1})
		bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
			Reference: testutil.NextBookingRef(), UserID: u.ID, EventID: ev.ID, Seats: 1,
			UnitPriceKes: 2500, TotalKes: 2500,
			ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(20 * time.Minute), Valid: true},
			Plan: "full", TermsVersion: u.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		})
		if err != nil {
			t.Fatalf("create booking: %v", err)
		}
		coID := testutil.NextCheckoutID("REC")
		pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
			BookingID: bkg.ID, AmountKes: 2500, Phone: phone, CheckoutRequestID: &coID,
		})
		if err != nil {
			t.Fatalf("create payment: %v", err)
		}
		_, err = database.Queries.UpdatePaymentPending(ctx, gen.UpdatePaymentPendingParams{ID: pmt.ID, CheckoutRequestID: &coID})
		if err != nil {
			t.Fatalf("update payment pending: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, "UPDATE payments SET created_at = $1 WHERE id = $2", createdAt, pmt.ID); err != nil {
			t.Fatalf("set created_at: %v", err)
		}
		return u, ev, bkg, pmt, coID
	}

	baseNow := time.Now().UTC().Truncate(time.Second)

	t.Run("4999_StaysPending_IncrementsAttempts_RespectsBackoff_CallbackCompletesOnce", func(t *testing.T) {
		u, _, bkg, pmt, coID := seedPending(baseNow.Add(-87 * time.Second))
		curNow := baseNow
		workerMgr.SetNowFuncForTest(func() time.Time { return curNow })
		queryCalls.Store(0)
		queryCode.Store(4999)
		queryDesc.Store("The transaction is still under processing")

		// Attempt 1 at +87s
		workerMgr.ReconcilePendingPayments(ctx)
		p1, _ := database.Queries.GetPaymentByID(ctx, pmt.ID)
		if p1.Status != "pending" || p1.QueryAttempts != 1 {
			t.Fatalf("expected status=pending query_attempts=1 after first 4999, got status=%s attempts=%d", p1.Status, p1.QueryAttempts)
		}
		if p1.ResultCode == nil || *p1.ResultCode != "4999" {
			t.Errorf("expected result_code '4999', got %v", p1.ResultCode)
		}

		// Immediate retry at +5s: backoff (30s) skips polling
		curNow = baseNow.Add(5 * time.Second)
		callsBefore := queryCalls.Load()
		workerMgr.ReconcilePendingPayments(ctx)
		p1Skip, _ := database.Queries.GetPaymentByID(ctx, pmt.ID)
		if p1Skip.QueryAttempts != 1 || queryCalls.Load() != callsBefore {
			t.Fatalf("expected backoff to skip query at +5s, got attempts=%d calls_delta=%d", p1Skip.QueryAttempts, queryCalls.Load()-callsBefore)
		}

		// Advance +35s (attempt 2 still < 3m total age)
		curNow = baseNow.Add(35 * time.Second)
		workerMgr.ReconcilePendingPayments(ctx)
		p2, _ := database.Queries.GetPaymentByID(ctx, pmt.ID)
		if p2.Status != "pending" || p2.QueryAttempts != 2 {
			t.Fatalf("expected status=pending query_attempts=2 after second 4999, got status=%s attempts=%d", p2.Status, p2.QueryAttempts)
		}

		// Real success callback arrives after 4999 poll -> succeeds exactly once
		rcpt := testutil.NextReceipt10()
		res1, err := processor.ProcessPaymentResult(ctx, payments.PaymentInput{
			CheckoutRequestID: coID, ResultCode: 0, ResultDesc: "Success",
			MpesaReceipt: rcpt, AmountPaid: 2500, PhonePaid: *u.Phone,
			TransactionAt: curNow, Source: "callback", ClientIP: "127.0.0.1",
		})
		if err != nil || res1 != payments.ResultApplied {
			t.Fatalf("expected callback ResultApplied, got %s err=%v", res1, err)
		}
		bkgAfter, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
		if bkgAfter.Status != "confirmed" || bkgAfter.PaidKes != 2500 {
			t.Fatalf("expected confirmed PaidKes=2500, got status=%s paid=%d", bkgAfter.Status, bkgAfter.PaidKes)
		}

		// Duplicate callback does not double-count
		res2, err := processor.ProcessPaymentResult(ctx, payments.PaymentInput{
			CheckoutRequestID: coID, ResultCode: 0, ResultDesc: "Success",
			MpesaReceipt: rcpt, AmountPaid: 2500, PhonePaid: *u.Phone,
			TransactionAt: curNow, Source: "callback", ClientIP: "127.0.0.1",
		})
		if res2 != payments.ResultDuplicate || !errors.Is(err, payments.ErrDuplicatePayment) {
			t.Fatalf("expected ResultDuplicate on replay, got %s err=%v", res2, err)
		}
		bkgReplay, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
		if bkgReplay.PaidKes != 2500 {
			t.Errorf("expected no double counting PaidKes=2500, got %d", bkgReplay.PaidKes)
		}

		// Even if a stale query ResultCode=1037 calls ProcessPaymentResult later, callback already won
		resStaleQ, errStaleQ := processor.ProcessPaymentResult(ctx, payments.PaymentInput{
			CheckoutRequestID: coID, ResultCode: 1037, ResultDesc: "DS timeout",
			Source: "query", ClientIP: "127.0.0.1",
		})
		if resStaleQ != payments.ResultDuplicate || (errStaleQ != nil && !errors.Is(errStaleQ, payments.ErrDuplicatePayment)) {
			t.Errorf("expected stale query after callback to be ignored, got res=%s err=%v", resStaleQ, errStaleQ)
		}
		pmtStillOK, _ := database.Queries.GetPaymentByID(ctx, pmt.ID)
		if pmtStillOK.Status != "succeeded" {
			t.Errorf("expected payment to remain succeeded after stale query, got %s", pmtStillOK.Status)
		}
	})

	t.Run("4999_PastMaxAge_IsFlagged_And_CallbackCompletesOnce", func(t *testing.T) {
		u, _, bkg, pmt, coID := seedPending(baseNow.Add(-11 * time.Minute))
		workerMgr.SetNowFuncForTest(func() time.Time { return baseNow })
		queryCode.Store(4999)
		queryDesc.Store("The transaction is still under processing")

		workerMgr.ReconcilePendingPayments(ctx)

		pFlagged, _ := database.Queries.GetPaymentByID(ctx, pmt.ID)
		if pFlagged.Status != "flagged" {
			t.Fatalf("expected payment aged 11m after 4999 to be 'flagged', got '%s'", pFlagged.Status)
		}
		if pFlagged.FlaggedReason == nil || *pFlagged.FlaggedReason != payments.FlagReasonPendingUnconfirmed {
			t.Errorf("expected FlagReasonPendingUnconfirmed, got %v", pFlagged.FlaggedReason)
		}
		if pFlagged.ResolvedAt.Valid {
			t.Errorf("expected resolved_at NULL on newly flagged payment")
		}

		// Genuine success callback still completes the flagged payment cleanly without double counting
		rcpt := testutil.NextReceipt10()
		resCB, err := processor.ProcessPaymentResult(ctx, payments.PaymentInput{
			CheckoutRequestID: coID, ResultCode: 0, ResultDesc: "Success",
			MpesaReceipt: rcpt, AmountPaid: 2500, PhonePaid: *u.Phone,
			TransactionAt: baseNow, Source: "callback", ClientIP: "127.0.0.1",
		})
		if err != nil || resCB != payments.ResultApplied {
			t.Fatalf("expected callback on flagged payment to succeed, got %s err=%v", resCB, err)
		}
		bkgFinal, _ := database.Queries.GetBookingByID(ctx, bkg.ID)
		if bkgFinal.Status != "confirmed" || bkgFinal.PaidKes != 2500 {
			t.Errorf("expected booking confirmed PaidKes=2500, got %s paid=%d", bkgFinal.Status, bkgFinal.PaidKes)
		}
	})

	t.Run("1037_Timeout_IsFinalFailure", func(t *testing.T) {
		_, _, _, pmt, _ := seedPending(baseNow.Add(-90 * time.Second))
		workerMgr.SetNowFuncForTest(func() time.Time { return baseNow })
		queryCode.Store(1037)
		queryDesc.Store("DS timeout user cannot be reached")

		workerMgr.ReconcilePendingPayments(ctx)

		pFailed, _ := database.Queries.GetPaymentByID(ctx, pmt.ID)
		if pFailed.Status != "failed" {
			t.Fatalf("expected 1037 query to mark payment 'failed', got '%s'", pFailed.Status)
		}
		if pFailed.ResultCode == nil || *pFailed.ResultCode != "1037" {
			t.Errorf("expected result_code '1037', got %v", pFailed.ResultCode)
		}
	})

	t.Run("UpdatePaymentQueryAttempt_ErrorIsLoggedWithPaymentID", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, nil))
		mgrWithLog := jobs.NewWorkerManager(database, daraja, processor, nil, nil, logger)
		mgrWithLog.SetNowFuncForTest(func() time.Time { return baseNow })
		mgrWithLog.SetUpdateQueryAttemptHookForTest(func(ctx context.Context, arg gen.UpdatePaymentQueryAttemptParams) error {
			return errors.New("simulated update query attempt failure")
		})
		queryCode.Store(4999)
		queryDesc.Store("The transaction is still under processing")

		_, _, _, pmt, _ := seedPending(baseNow.Add(-90 * time.Second))
		mgrWithLog.ReconcilePendingPayments(ctx)

		logOut := logBuf.String()
		if !strings.Contains(logOut, "failed to update payment query attempt") || !strings.Contains(logOut, pmt.ID.String()) {
			t.Errorf("expected warning log with payment_id %s, got: %s", pmt.ID, logOut)
		}
	})
}

func TestRunCleanup_PurgesOldSTKPushAttemptsOlderThan7Days(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()

	phone := testutil.NextPhone()
	user, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: testutil.NextEmail("purge"), PasswordHash: "hash", FullName: "Purge User",
		Phone: &phone, Role: "member", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: fmt.Sprintf("Purge Event %d", testutil.NextSeq()), Slug: testutil.NextSlug("purge"),
		Category: "social", LocationName: "Kisumu", MeetingPoint: "Pier", PriceKes: 1500, Capacity: 10,
		StartsAt: time.Now().Add(7 * 24 * time.Hour), Status: "published",
		CreatedBy: pgtype.UUID{Bytes: user.ID, Valid: true},
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: testutil.NextBookingRef(), UserID: user.ID, EventID: ev.ID, Seats: 1,
		UnitPriceKes: 1500, TotalKes: 1500,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		Plan: "full", TermsVersion: user.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	now := time.Now().UTC()
	oldRow, err := database.Queries.RecordSTKPushAttempt(ctx, gen.RecordSTKPushAttemptParams{
		Phone: phone, BookingID: bkg.ID, UserID: user.ID, CreatedAt: now.Add(-8 * 24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("record old stk attempt: %v", err)
	}
	recentRow, err := database.Queries.RecordSTKPushAttempt(ctx, gen.RecordSTKPushAttemptParams{
		Phone: phone, BookingID: bkg.ID, UserID: user.ID, CreatedAt: now.Add(-2 * 24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("record recent stk attempt: %v", err)
	}

	workerMgr := jobs.NewWorkerManager(database, nil, nil, nil, nil, slog.Default())
	workerMgr.SetNowFuncForTest(func() time.Time { return now })
	workerMgr.RunCleanup(ctx)

	var oldExists, recentExists bool
	_ = database.Pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM stk_push_attempts WHERE id = $1)", oldRow.ID).Scan(&oldExists)
	_ = database.Pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM stk_push_attempts WHERE id = $1)", recentRow.ID).Scan(&recentExists)

	if oldExists {
		t.Errorf("expected stk_push_attempts row older than 7 days to be purged")
	}
	if !recentExists {
		t.Errorf("expected stk_push_attempts row newer than 7 days to be retained")
	}
}

func TestForfeitOverdueReservedBookings_CarryForwardDisabledVsEnabled(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()

	setCarryForward := func(val string) {
		if _, err := database.Pool.Exec(ctx, "UPDATE settings SET value = $1::jsonb WHERE key = 'carry_forward_enabled'", val); err != nil {
			t.Fatalf("update carry_forward_enabled=%s: %v", val, err)
		}
	}
	t.Cleanup(func() { setCarryForward("false") })

	createOverdueReserved := func(paidKes int32) (gen.User, gen.Booking) {
		phone := testutil.NextPhone()
		u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
			Email: testutil.NextEmail("forfeit"), PasswordHash: "hash", FullName: "Forfeit Member",
			Phone: &phone, Role: "member", TermsAcceptedAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("create user: %v", err)
		}
		ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
			Title: "Forfeit Test Event", Slug: testutil.NextSlug("forfeit-ev"), Category: "social",
			StartsAt: time.Now().Add(48 * time.Hour), PriceKes: 4000, Capacity: 20, Status: "published",
			AllowInstalments: true,
		})
		if err != nil {
			t.Fatalf("create event: %v", err)
		}
		_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: ev.ID, SeatsHeld: 1})
		b, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
			Reference: testutil.NextBookingRef(), UserID: u.ID, EventID: ev.ID, Seats: 1,
			UnitPriceKes: 4000, TotalKes: 4000,
			ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
			Plan:      "instalment", TermsVersion: u.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		})
		if err != nil {
			t.Fatalf("create booking: %v", err)
		}
		if _, err := database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
			ID: b.ID, Status: "reserved", PaidKes: paidKes,
		}); err != nil {
			t.Fatalf("set reserved: %v", err)
		}
		// Set balance_due_at in the past so it's due for forfeit
		if _, err := database.Pool.Exec(ctx, "UPDATE bookings SET balance_due_at = $1 WHERE id = $2", time.Now().Add(-2*time.Hour), b.ID); err != nil {
			t.Fatalf("set past balance_due_at: %v", err)
		}
		return u, b
	}

	workerMgr := jobs.NewWorkerManager(database, nil, nil, nil, nil, slog.Default())

	// 1. With carry_forward_enabled = false: booking becomes forfeited, money kept, 0 credit rows created
	setCarryForward("false")
	_, bkgOff := createOverdueReserved(2000)
	workerMgr.ForfeitOverdueReservedBookings(ctx)

	gotOff, err := database.Queries.GetBookingByID(ctx, bkgOff.ID)
	if err != nil {
		t.Fatalf("get booking off: %v", err)
	}
	if gotOff.Status != "forfeited" {
		t.Errorf("expected status 'forfeited' when carry_forward_enabled=false, got %q", gotOff.Status)
	}
	if gotOff.PaidKes != 2000 {
		t.Errorf("expected paid_kes=2000 preserved, got %d", gotOff.PaidKes)
	}
	var creditsOff int
	if err := database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM credits WHERE source_booking_id = $1", bkgOff.ID).Scan(&creditsOff); err != nil {
		t.Fatalf("count credits off: %v", err)
	}
	if creditsOff != 0 {
		t.Errorf("expected 0 credits created when carry_forward_enabled=false, got %d", creditsOff)
	}

	// 2. With carry_forward_enabled = true: booking becomes forfeited AND credit IS created
	setCarryForward("true")
	_, bkgOn := createOverdueReserved(2000)
	workerMgr.ForfeitOverdueReservedBookings(ctx)

	gotOn, err := database.Queries.GetBookingByID(ctx, bkgOn.ID)
	if err != nil {
		t.Fatalf("get booking on: %v", err)
	}
	if gotOn.Status != "forfeited" {
		t.Errorf("expected status 'forfeited' when carry_forward_enabled=true, got %q", gotOn.Status)
	}
	var creditsOn int
	if err := database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM credits WHERE source_booking_id = $1 AND amount_kes = 2000", bkgOn.ID).Scan(&creditsOn); err != nil {
		t.Fatalf("count credits on: %v", err)
	}
	if creditsOn != 1 {
		t.Errorf("expected 1 credit of 2000 created when carry_forward_enabled=true, got %d", creditsOn)
	}
}

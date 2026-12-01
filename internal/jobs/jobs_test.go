package jobs_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/jobs"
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

	workerMgr := jobs.NewWorkerManager(database, nil, nil, nil, nil, nil)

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

	workerMgr := jobs.NewWorkerManager(database, nil, nil, nil, nil, nil)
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

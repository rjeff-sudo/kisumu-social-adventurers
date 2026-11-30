package admin_test

import (
	"context"
	"fmt"
	"math/rand"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/booking"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
)

func TestListFlaggedPaymentsAdmin_ShowsOnlyUnresolved(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	adminUser := createTestAdminUser(ctx, t, database)

	randInt := rand.Intn(1000000)
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Attention Queue Event %d", randInt),
		Slug:         fmt.Sprintf("attention-queue-event-%d", randInt),
		Category:     "social",
		LocationName: "Kisumu Port",
		MeetingPoint: "Pier",
		PriceKes:     2500,
		Capacity:     20,
		StartsAt:     time.Now().Add(7 * 24 * time.Hour),
		Status:       "published",
		CreatedBy:    pgtype.UUID{Bytes: adminUser.ID, Valid: true},
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	createBkg := func() (gen.Booking, gen.User) {
		user := createTestMemberUser(ctx, t, database)
		ref, _ := booking.GenerateReference()
		b, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
			Reference:       ref,
			UserID:          user.ID,
			EventID:         event.ID,
			Seats:           1,
			UnitPriceKes:    2500,
			TotalKes:        2500,
			ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
			Plan:            "full",
			TermsVersion:    user.TermsVersion,
			TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		})
		if err != nil {
			t.Fatalf("create booking: %v", err)
		}
		return b, user
	}

	bkg1, u1 := createBkg()
	bkg2, u2 := createBkg()
	bkg3, u3 := createBkg()
	bkg4, u4 := createBkg()

	// P1: Unresolved flagged payment (status = 'flagged', resolved_at IS NULL)
	flagReason1 := "phone mismatch"
	co1 := fmt.Sprintf("ws_CO_ATT1_%d", randInt)
	p1, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         bkg1.ID,
		AmountKes:         2500,
		Phone:             *u1.Phone,
		CheckoutRequestID: &co1,
	})
	if err != nil {
		t.Fatalf("create p1: %v", err)
	}
	_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:            p1.ID,
		Status:        "flagged",
		FlaggedReason: &flagReason1,
	})

	// P2: Unresolved duplicate payment (status = 'succeeded', flagged_reason = 'duplicate_or_overpayment', resolved_at IS NULL)
	flagReason2 := "duplicate_or_overpayment"
	co2 := fmt.Sprintf("ws_CO_ATT2_%d", randInt)
	rcpt2 := fmt.Sprintf("RCPTATT2_%d", randInt)
	p2, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         bkg2.ID,
		AmountKes:         2500,
		Phone:             *u2.Phone,
		CheckoutRequestID: &co2,
	})
	if err != nil {
		t.Fatalf("create p2: %v", err)
	}
	_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:            p2.ID,
		Status:        "succeeded",
		MpesaReceipt:  &rcpt2,
		FlaggedReason: &flagReason2,
	})

	// P3: Resolved payment with flagged_reason (status = 'succeeded', flagged_reason = 'Amount mismatch', resolved_at = now())
	flagReason3 := "Amount mismatch: expected 2500, received 2000"
	co3 := fmt.Sprintf("ws_CO_ATT3_%d", randInt)
	rcpt3 := fmt.Sprintf("RCPTATT3_%d", randInt)
	p3, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         bkg3.ID,
		AmountKes:         2500,
		Phone:             *u3.Phone,
		CheckoutRequestID: &co3,
	})
	if err != nil {
		t.Fatalf("create p3: %v", err)
	}
	_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:            p3.ID,
		Status:        "succeeded",
		MpesaReceipt:  &rcpt3,
		FlaggedReason: &flagReason3,
	})
	resNote3 := "Verified manually by admin"
	_, _ = database.Queries.ResolvePaymentFlag(ctx, gen.ResolvePaymentFlagParams{
		ID:             p3.ID,
		Status:         "succeeded",
		ResolvedBy:     pgtype.UUID{Bytes: adminUser.ID, Valid: true},
		ResolutionNote: &resNote3,
	})

	// P4: Resolved rejected payment (status = 'failed', flagged_reason = 'verify in statement', resolved_at = now())
	flagReason4 := "verify in the M-Pesa statement"
	co4 := fmt.Sprintf("ws_CO_ATT4_%d", randInt)
	p4, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         bkg4.ID,
		AmountKes:         2500,
		Phone:             *u4.Phone,
		CheckoutRequestID: &co4,
	})
	if err != nil {
		t.Fatalf("create p4: %v", err)
	}
	_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:            p4.ID,
		Status:        "failed",
		FlaggedReason: &flagReason4,
	})
	resNote4 := "Rejected by admin"
	_, _ = database.Queries.ResolvePaymentFlag(ctx, gen.ResolvePaymentFlagParams{
		ID:             p4.ID,
		Status:         "failed",
		ResolvedBy:     pgtype.UUID{Bytes: adminUser.ID, Valid: true},
		ResolutionNote: &resNote4,
	})

	// 1. Query ListFlaggedPaymentsAdmin
	list, err := database.Queries.ListFlaggedPaymentsAdmin(ctx)
	if err != nil {
		t.Fatalf("ListFlaggedPaymentsAdmin: %v", err)
	}

	foundMap := make(map[string]bool)
	for _, row := range list {
		foundMap[row.ID.String()] = true
	}

	// P1 and P2 MUST appear (unresolved)
	if !foundMap[p1.ID.String()] {
		t.Errorf("expected unresolved flagged payment P1 (%s) to appear in attention queue", p1.ID)
	}
	if !foundMap[p2.ID.String()] {
		t.Errorf("expected unresolved duplicate payment P2 (%s) to appear in attention queue", p2.ID)
	}

	// P3 and P4 MUST NOT appear (resolved)
	if foundMap[p3.ID.String()] {
		t.Errorf("expected resolved payment P3 (%s) to NOT appear in attention queue", p3.ID)
	}
	if foundMap[p4.ID.String()] {
		t.Errorf("expected resolved payment P4 (%s) to NOT appear in attention queue", p4.ID)
	}

	// 2. Resolve P1 and verify it disappears from the queue
	resNote1 := "Resolved P1"
	rcpt1 := fmt.Sprintf("RCPTATT1_%d", randInt)
	_, _ = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:           p1.ID,
		Status:       "succeeded",
		MpesaReceipt: &rcpt1,
	})
	_, _ = database.Queries.ResolvePaymentFlag(ctx, gen.ResolvePaymentFlagParams{
		ID:             p1.ID,
		Status:         "succeeded",
		ResolvedBy:     pgtype.UUID{Bytes: adminUser.ID, Valid: true},
		ResolutionNote: &resNote1,
	})

	listAfter, err := database.Queries.ListFlaggedPaymentsAdmin(ctx)
	if err != nil {
		t.Fatalf("ListFlaggedPaymentsAdmin after: %v", err)
	}
	for _, row := range listAfter {
		if row.ID == p1.ID {
			t.Errorf("expected P1 to disappear from attention queue once resolved, but still found")
		}
	}
}

package admin_test

import (
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/admin"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/booking"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
)

func TestRefundAndVoidBooking_Success(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	auditSvc := audit.NewService(database.Queries)
	adminHandler := admin.NewHandler(database, nil, auditSvc, nil, nil)
	adminUser := createTestAdminUser(ctx, t, database)
	memberUser := createTestMemberUser(ctx, t, database)

	randInt := rand.Intn(1000000)
	startsAt := time.Now().Add(7 * 24 * time.Hour)
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Refund Void Event %d", randInt),
		Slug:         fmt.Sprintf("refund-void-event-%d", randInt),
		Category:     "social",
		LocationName: "Dunga Hill Camp",
		MeetingPoint: "Camp Gate",
		PriceKes:     3500,
		Capacity:     30,
		StartsAt:     startsAt,
		Status:       "published",
		CreatedBy:    pgtype.UUID{Bytes: adminUser.ID, Valid: true},
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	// Hold seats for event
	seatsToHold := int32(2)
	heldRow, err := database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{
		ID:        event.ID,
		SeatsHeld: seatsToHold,
	})
	if err != nil {
		t.Fatalf("hold seats: %v", err)
	}
	if heldRow.SeatsHeld != seatsToHold {
		t.Fatalf("expected seats_held %d, got %d", seatsToHold, heldRow.SeatsHeld)
	}

	ref, _ := booking.GenerateReference()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          memberUser.ID,
		EventID:         event.ID,
		Seats:           int16(seatsToHold),
		UnitPriceKes:    3500,
		TotalKes:        7000,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	// Update booking to confirmed and paid
	_, err = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID:      bkg.ID,
		Status:  "confirmed",
		PaidKes: 7000,
	})
	if err != nil {
		t.Fatalf("update booking confirmed: %v", err)
	}

	// Issue tickets for seats 1 and 2
	tCode1, _ := payments.GenerateTicketCode()
	t1, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{
		BookingID: bkg.ID,
		SeatNo:    1,
		Code:      tCode1,
	})
	if err != nil {
		t.Fatalf("create ticket 1: %v", err)
	}

	tCode2, _ := payments.GenerateTicketCode()
	t2, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{
		BookingID: bkg.ID,
		SeatNo:    2,
		Code:      tCode2,
	})
	if err != nil {
		t.Fatalf("create ticket 2: %v", err)
	}

	// Verify CheckInTicket works prior to voiding
	checkInRow, err := database.Queries.CheckInTicket(ctx, gen.CheckInTicketParams{
		Code:        t1.Code,
		CheckedInBy: pgtype.UUID{Bytes: adminUser.ID, Valid: true},
		Column3:     true, // admin override
	})
	if err != nil {
		t.Fatalf("expected initial check-in to succeed, got: %v", err)
	}
	if checkInRow.SeatNo != 1 {
		t.Errorf("expected seat 1, got %d", checkInRow.SeatNo)
	}

	// Undo check-in for t1 so it's fresh
	_, err = database.Queries.UndoCheckIn(ctx, t1.ID)
	if err != nil {
		t.Fatalf("undo check-in: %v", err)
	}

	// Now Admin triggers Refund and Void
	form := url.Values{}
	form.Set("reason", "Customer requested cancellation via call")

	req := httptest.NewRequest("POST", fmt.Sprintf("/admin/bookings/%s/refund-void", bkg.ID), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.RefundAndVoidBooking(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected redirect (303), got %d: %s", rec.Code, rec.Body.String())
	}

	// 1. Verify booking status is 'refunded'
	updatedBkg, err := database.Queries.GetBookingByID(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get booking: %v", err)
	}
	if updatedBkg.Status != "refunded" {
		t.Errorf("expected booking status 'refunded', got '%s'", updatedBkg.Status)
	}
	if updatedBkg.CancelReason == nil || *updatedBkg.CancelReason != "Customer requested cancellation via call" {
		t.Errorf("expected cancel reason, got %v", updatedBkg.CancelReason)
	}

	// 2. Verify all tickets are voided
	tickets, err := database.Queries.GetTicketsForBooking(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get tickets: %v", err)
	}
	if len(tickets) != 2 {
		t.Fatalf("expected 2 tickets, got %d", len(tickets))
	}
	for _, tk := range tickets {
		if !tk.VoidedAt.Valid {
			t.Errorf("expected ticket %s (seat %d) to have voided_at set", tk.Code, tk.SeatNo)
		}
	}

	// 3. Verify QR scan check-in REJECTS the voided ticket
	_, err = database.Queries.CheckInTicket(ctx, gen.CheckInTicketParams{
		Code:        t2.Code,
		CheckedInBy: pgtype.UUID{Bytes: adminUser.ID, Valid: true},
		Column3:     true,
	})
	if err == nil {
		t.Fatalf("expected CheckInTicket to fail for voided ticket, but it succeeded")
	}
	if err != pgx.ErrNoRows {
		t.Logf("CheckInTicket failed as expected with error: %v", err)
	}

	// 4. Verify seats released on event (seats_held should now be 0)
	eventAfter, err := database.Queries.GetEventByID(ctx, event.ID)
	if err != nil {
		t.Fatalf("get event after: %v", err)
	}
	if eventAfter.SeatsHeld != 0 {
		t.Errorf("expected seats_held to be 0 after refund and void, got %d", eventAfter.SeatsHeld)
	}

	// 5. Verify audit log recorded
	logs, err := database.Queries.ListAuditLogs(ctx, gen.ListAuditLogsParams{
		Limit:  10,
		Offset: 0,
	})
	if err != nil {
		t.Fatalf("list audit log: %v", err)
	}
	foundAudit := false
	for _, l := range logs {
		if l.Action == "booking_refund_and_void" && l.EntityID == bkg.Reference {
			foundAudit = true
			break
		}
	}
	if !foundAudit {
		t.Errorf("audit log entry for booking_refund_and_void not found")
	}

	// 6. Verify calling refund-void on an already refunded booking fails
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest("POST", fmt.Sprintf("/admin/bookings/%s/refund-void", bkg.ID), strings.NewReader(form.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req2 = req2.WithContext(ctxWithUser)

	adminHandler.RefundAndVoidBooking(rec2, req2)
	if rec2.Code == http.StatusSeeOther {
		t.Fatalf("expected error when refunding an already refunded booking, got 303 redirect")
	}
}

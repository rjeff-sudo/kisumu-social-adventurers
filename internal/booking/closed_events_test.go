package booking_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/booking"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/events"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
)

func TestEventClosedStatus_BoundaryAndReasons(t *testing.T) {
	loc, _ := time.LoadLocation("Africa/Nairobi")
	start := time.Date(2026, 12, 10, 14, 0, 0, 0, loc)
	base := gen.Event{
		Status:    "published",
		StartsAt:  start,
		Capacity:  10,
		SeatsHeld: 2,
	}

	if closed, _ := db.EventClosedStatus(base, start.Add(-time.Second)); closed {
		t.Errorf("1s before start should be open")
	}
	if closed, reason := db.EventClosedStatus(base, start); !closed || reason != "started" {
		t.Errorf("exact start time should be closed ('started'), got closed=%v reason=%q", closed, reason)
	}
	if closed, reason := db.EventClosedStatus(base, start.Add(time.Minute)); !closed || reason != "started" {
		t.Errorf("after start time should be closed ('started'), got closed=%v reason=%q", closed, reason)
	}

	cancelled := base
	cancelled.Status = "cancelled"
	if closed, reason := db.EventClosedStatus(cancelled, start.Add(-time.Hour)); !closed || reason != "cancelled" {
		t.Errorf("cancelled event should be closed ('cancelled'), got closed=%v reason=%q", closed, reason)
	}

	soldOut := base
	soldOut.SeatsHeld = 10
	if closed, reason := db.EventClosedStatus(soldOut, start.Add(-time.Hour)); !closed || reason != "sold_out" {
		t.Errorf("sold-out event should be closed ('sold_out'), got closed=%v reason=%q", closed, reason)
	}
}

func TestClosedEvents_ServerSideAndRender(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()
	engine := newPolicyEngine(t, database)

	auditSvc := audit.NewService(database.Queries)
	svc := booking.NewService(database)
	bookingHandler := booking.NewHandler(svc, database, engine, nil, auditSvc, nil)
	eventsHandler := events.NewHandler(database.Queries, engine)

	phone := testutil.NextPhone()
	user, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: testutil.NextEmail("closed"), PasswordHash: "hash", FullName: "Closed Tester",
		Phone: &phone, Role: "member", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	// 1. Past/started event (with available slots & existing confirmed booking)
	pastEv, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Past Started Event", Slug: testutil.NextSlug("past-started"), Category: "social",
		StartsAt: time.Now().Add(-3 * time.Hour),
		EndsAt:   pgtype.Timestamptz{Time: time.Now().Add(-1 * time.Hour), Valid: true},
		PriceKes: 1500, Capacity: 20, Status: "published", ShowCountdown: true,
	})
	if err != nil {
		t.Fatalf("create past event: %v", err)
	}
	existingBkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: testutil.NextBookingRef(), UserID: user.ID, EventID: pastEv.ID, Seats: 1,
		UnitPriceKes: 1500, TotalKes: 1500,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(-2 * time.Hour), Valid: true},
		Plan:      "full", TermsVersion: user.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now().Add(-3 * time.Hour), Valid: true},
	})
	if err != nil {
		t.Fatalf("create existing booking: %v", err)
	}
	if _, err := database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID: existingBkg.ID, Status: "confirmed", PaidKes: 1500,
	}); err != nil {
		t.Fatalf("confirm existing booking: %v", err)
	}

	// GET /book/{slug} refused for started event
	recGetPast := httptest.NewRecorder()
	bookingHandler.ShowBookingForm(recGetPast, withMemberCtx(httptest.NewRequest("GET", "/book/"+pastEv.Slug, nil), user))
	if recGetPast.Code != http.StatusBadRequest {
		t.Errorf("expected 400 on GET /book for started event, got %d", recGetPast.Code)
	}

	// POST /book/{slug} refused for started event
	form := url.Values{"seats": {"1"}, "plan": {"full"}, "terms_agreed": {"on"}, "terms_version": {"v2.0"}}
	reqPostPast := withMemberCtx(httptest.NewRequest("POST", "/book/"+pastEv.Slug, strings.NewReader(form.Encode())), user)
	reqPostPast.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recPostPast := httptest.NewRecorder()
	bookingHandler.SubmitBooking(recPostPast, reqPostPast)
	if recPostPast.Code != http.StatusBadRequest {
		t.Errorf("expected 400 on POST /book for started event, got %d", recPostPast.Code)
	}

	// Existing booking on past event remains confirmed
	gotExisting, _ := database.Queries.GetBookingByID(ctx, existingBkg.ID)
	if gotExisting.Status != "confirmed" {
		t.Errorf("expected existing booking unchanged ('confirmed'), got %q", gotExisting.Status)
	}

	// Past event detail UI assertions
	recPastDetail := httptest.NewRecorder()
	eventsHandler.EventDetail(recPastDetail, httptest.NewRequest("GET", "/events/"+pastEv.Slug, nil))
	assertNoTemplateError(t, "past event detail", recPastDetail)
	pastBody := recPastDetail.Body.String()
	for _, want := range []string{"Booking closed", "Closed", "Event ended"} {
		if !strings.Contains(pastBody, want) {
			t.Errorf("past event detail missing %q", want)
		}
	}
	for _, forbid := range []string{"Book Slots Now", "Instant QR tickets issued", "Happening now!", "Departing In:"} {
		if strings.Contains(pastBody, forbid) {
			t.Errorf("past event detail must NOT contain %q", forbid)
		}
	}

	// 2. Upcoming sold-out and cancelled event detail assertions
	soldEv, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Sold Out Future", Slug: testutil.NextSlug("sold-fut"), Category: "social",
		StartsAt: time.Now().Add(48 * time.Hour), PriceKes: 1500, Capacity: 5, Status: "published",
	})
	if err != nil {
		t.Fatalf("create soldEv: %v", err)
	}
	_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: soldEv.ID, SeatsHeld: 5})
	recSold := httptest.NewRecorder()
	eventsHandler.EventDetail(recSold, httptest.NewRequest("GET", "/events/"+soldEv.Slug, nil))
	if !strings.Contains(recSold.Body.String(), "Sold out") || strings.Contains(recSold.Body.String(), "Book Slots Now") {
		t.Errorf("sold-out upcoming event should show 'Sold out' and not 'Book Slots Now'")
	}

	cancEv, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Cancelled Future", Slug: testutil.NextSlug("canc-fut"), Category: "social",
		StartsAt: time.Now().Add(48 * time.Hour), PriceKes: 1500, Capacity: 10, Status: "published",
	})
	if err != nil {
		t.Fatalf("create cancEv: %v", err)
	}
	cancReason := "Weather"
	if _, err := database.Queries.UpdateEventStatus(ctx, gen.UpdateEventStatusParams{
		ID: cancEv.ID, Status: "cancelled", CancelReason: &cancReason,
	}); err != nil {
		t.Fatalf("cancel cancEv: %v", err)
	}
	recCanc := httptest.NewRecorder()
	eventsHandler.EventDetail(recCanc, httptest.NewRequest("GET", "/events/"+cancEv.Slug, nil))
	if !strings.Contains(recCanc.Body.String(), "Cancelled") || strings.Contains(recCanc.Body.String(), "Book Slots Now") {
		t.Errorf("cancelled event should show 'Cancelled' and not 'Book Slots Now'")
	}

	// 3. Upcoming open event still books
	_, openEv := createBookingTestMemberAndEvent(ctx, t, database, 1500, false)
	reqPostOpen := withMemberCtx(httptest.NewRequest("POST", "/book/"+openEv.Slug, strings.NewReader(form.Encode())), user)
	reqPostOpen.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recPostOpen := httptest.NewRecorder()
	bookingHandler.SubmitBooking(recPostOpen, reqPostOpen)
	if recPostOpen.Code != http.StatusSeeOther {
		t.Errorf("expected 303 redirect to /pay for upcoming open event, got %d: %s", recPostOpen.Code, recPostOpen.Body.String())
	}
}

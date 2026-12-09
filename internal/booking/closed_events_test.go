package booking_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/booking"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/events"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/gallery"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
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

func TestPastEvents_ViewPhotosButtonAndGalleryEventLabel(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()
	engine := newPolicyEngine(t, database)

	eventsHandler := events.NewHandler(database.Queries, engine)
	galleryHandler := gallery.NewHandler(database.Queries, engine)

	pastWithPhotos, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Dunga Photo Outing", Slug: testutil.NextSlug("dunga-photo"), Category: "social",
		StartsAt: time.Now().Add(-72 * time.Hour), PriceKes: 1500, Capacity: 20, Status: "published",
	})
	if err != nil {
		t.Fatalf("create pastWithPhotos: %v", err)
	}
	pastEmptyAlbum, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Empty Album Outing", Slug: testutil.NextSlug("empty-album"), Category: "social",
		StartsAt: time.Now().Add(-48 * time.Hour), PriceKes: 1500, Capacity: 20, Status: "published",
	})
	if err != nil {
		t.Fatalf("create pastEmptyAlbum: %v", err)
	}

	albumSlug := testutil.NextSlug("dunga-album")
	album, err := database.Queries.CreateAlbum(ctx, gen.CreateAlbumParams{
		Slug: albumSlug, Title: "Dunga Memories",
		AlbumDate:   pgtype.Date{Time: time.Now().Add(-72 * time.Hour), Valid: true},
		EventID:     pgtype.UUID{Bytes: pastWithPhotos.ID, Valid: true},
		IsPublished: true,
	})
	if err != nil {
		t.Fatalf("create album: %v", err)
	}
	if _, err := database.Queries.CreatePhoto(ctx, gen.CreatePhotoParams{
		AlbumID: album.ID, FileKey: "test/" + albumSlug + ".jpg", Width: 800, Height: 600,
	}); err != nil {
		t.Fatalf("create photo: %v", err)
	}

	emptySlug := testutil.NextSlug("empty-alb")
	if _, err := database.Queries.CreateAlbum(ctx, gen.CreateAlbumParams{
		Slug: emptySlug, Title: "Empty Album",
		AlbumDate:   pgtype.Date{Time: time.Now().Add(-48 * time.Hour), Valid: true},
		EventID:     pgtype.UUID{Bytes: pastEmptyAlbum.ID, Valid: true},
		IsPublished: true,
	}); err != nil {
		t.Fatalf("create empty album: %v", err)
	}

	// 1. /events?show=past shows View photos for pastWithPhotos and NOT for pastEmptyAlbum
	recList := httptest.NewRecorder()
	eventsHandler.ListEvents(recList, httptest.NewRequest("GET", "/events?show=past", nil))
	assertNoTemplateError(t, "past events list", recList)
	listBody := recList.Body.String()
	if !strings.Contains(listBody, `href="/gallery/`+albumSlug+`"`) {
		t.Errorf("expected View photos link to /gallery/%s on past events list", albumSlug)
	}
	if strings.Contains(listBody, `href="/gallery/`+emptySlug+`"`) {
		t.Errorf("must NOT show View photos link for album with 0 photos")
	}

	// 2. /events/{slug} shows View photos when photos exist, hides when empty
	recDetailWith := httptest.NewRecorder()
	eventsHandler.EventDetail(recDetailWith, httptest.NewRequest("GET", "/events/"+pastWithPhotos.Slug, nil))
	if !strings.Contains(recDetailWith.Body.String(), `href="/gallery/`+albumSlug+`"`) {
		t.Errorf("expected View photos link on past event detail")
	}
	recDetailEmpty := httptest.NewRecorder()
	eventsHandler.EventDetail(recDetailEmpty, httptest.NewRequest("GET", "/events/"+pastEmptyAlbum.Slug, nil))
	if strings.Contains(recDetailEmpty.Body.String(), "View photos") {
		t.Errorf("must NOT show View photos on event with empty album")
	}

	// 3. /gallery labels albums by event name
	recGal := httptest.NewRecorder()
	galleryHandler.ListAlbums(recGal, httptest.NewRequest("GET", "/gallery", nil))
	assertNoTemplateError(t, "gallery", recGal)
	if !strings.Contains(recGal.Body.String(), "Dunga Photo Outing") {
		t.Errorf("expected gallery page to label album with event name 'Dunga Photo Outing'")
	}
}

func TestClosedEvents_ExpiredHoldDoesNotMakeEventSoldOut(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()
	engine := newPolicyEngine(t, database)

	auditSvc := audit.NewService(database.Queries)
	svc := booking.NewService(database)
	bookingHandler := booking.NewHandler(svc, database, engine, nil, auditSvc, nil)
	eventsHandler := events.NewHandler(database.Queries, engine)

	phone1 := testutil.NextPhone()
	user1, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: testutil.NextEmail("exp1"), PasswordHash: "hash", FullName: "Expired Holder",
		Phone: &phone1, Role: "member", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create user1: %v", err)
	}
	phone2 := testutil.NextPhone()
	user2, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: testutil.NextEmail("exp2"), PasswordHash: "hash", FullName: "New Booker",
		Phone: &phone2, Role: "member", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create user2: %v", err)
	}

	ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Limited Capacity Hike", Slug: testutil.NextSlug("cap-hike"), Category: "social",
		StartsAt: time.Now().Add(48 * time.Hour),
		PriceKes: 1200, Capacity: 2, Status: "published", ShowCountdown: true,
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	// User 1 holds all 2 seats, then the hold expires (before the background job runs).
	if _, err := database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: ev.ID, SeatsHeld: 2}); err != nil {
		t.Fatalf("hold seats: %v", err)
	}
	if _, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: testutil.NextBookingRef(), UserID: user1.ID, EventID: ev.ID, Seats: 2,
		UnitPriceKes: 1200, TotalKes: 2400,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(-10 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: user1.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	}); err != nil {
		t.Fatalf("create expired hold booking: %v", err)
	}

	// Event detail must NOT show Sold out when the only hold is expired and unblocked.
	recDetail := httptest.NewRecorder()
	eventsHandler.EventDetail(recDetail, httptest.NewRequest("GET", "/events/"+ev.Slug, nil))
	assertNoTemplateError(t, "event detail expired hold", recDetail)
	if strings.Contains(recDetail.Body.String(), "Sold out") {
		t.Fatalf("event with expired unblocked hold must NOT appear Sold out")
	}

	// GET /book/{slug} must render the booking form, not sold_out.
	recGetBook := httptest.NewRecorder()
	bookingHandler.ShowBookingForm(recGetBook, withMemberCtx(httptest.NewRequest("GET", "/book/"+ev.Slug, nil), user2))
	if recGetBook.Code != http.StatusOK || strings.Contains(recGetBook.Body.String(), "Event Sold Out") {
		t.Fatalf("GET /book should not be sold out when hold expired, got status %d", recGetBook.Code)
	}

	// POST /book/{slug} by user2 must succeed and reap user1's expired hold.
	form := url.Values{"seats": {"1"}, "plan": {"full"}, "terms_agreed": {"on"}, "terms_version": {"v2.0"}, "adult_confirmed": {"on"}}
	reqPost := withMemberCtx(httptest.NewRequest("POST", "/book/"+ev.Slug, strings.NewReader(form.Encode())), user2)
	reqPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recPost := httptest.NewRecorder()
	bookingHandler.SubmitBooking(recPost, reqPost)
	if recPost.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect on booking after expired hold, got %d (%s)", recPost.Code, recPost.Body.String())
	}

	// Now user2 has an ACTIVE hold of 1 slot; if another 1 slot is held, the event IS sold out.
	if _, err := database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: ev.ID, SeatsHeld: 1}); err != nil {
		t.Fatalf("hold remaining seat: %v", err)
	}
	recSold := httptest.NewRecorder()
	eventsHandler.EventDetail(recSold, httptest.NewRequest("GET", "/events/"+ev.Slug, nil))
	assertNoTemplateError(t, "event detail active holds", recSold)
	if !strings.Contains(recSold.Body.String(), "Sold out") {
		t.Errorf("expected event to show Sold out when active holds fill capacity")
	}
}


func TestPublicPagesHideRemainingSlotCounts(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()
	engine := newPolicyEngine(t, database)

	auditSvc := audit.NewService(database.Queries)
	svc := booking.NewService(database)
	bookingHandler := booking.NewHandler(svc, database, engine, nil, auditSvc, nil)
	eventsHandler := events.NewHandler(database.Queries, engine)

	phone := testutil.NextPhone()
	u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: testutil.NextEmail("hidecnt"), PasswordHash: "hash", FullName: "Hide Tester",
		Phone: &phone, Role: "member", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Hidden Count Cruise", Slug: testutil.NextSlug("hide-cnt"), Category: "social",
		StartsAt: time.Now().Add(48 * time.Hour), PriceKes: 1500, Capacity: 47, Status: "published",
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	recList := httptest.NewRecorder()
	eventsHandler.ListEvents(recList, httptest.NewRequest("GET", "/events", nil))
	assertNoTemplateError(t, "events", recList)
	if strings.Contains(recList.Body.String(), "slots left") || strings.Contains(recList.Body.String(), "47 left") {
		t.Errorf("events list must hide remaining slot counts from public")
	}

	recDetail := httptest.NewRecorder()
	eventsHandler.EventDetail(recDetail, httptest.NewRequest("GET", "/events/"+ev.Slug, nil))
	assertNoTemplateError(t, "event_detail", recDetail)
	if strings.Contains(recDetail.Body.String(), "of 47 slots left") || !strings.Contains(recDetail.Body.String(), "Available") {
		t.Errorf("event detail must show Available instead of remaining slot count")
	}

	recBook := httptest.NewRecorder()
	bookingHandler.ShowBookingForm(recBook, withMemberCtx(httptest.NewRequest("GET", "/book/"+ev.Slug, nil), u))
	assertNoTemplateError(t, "book", recBook)
	if strings.Contains(recBook.Body.String(), "slots available") {
		t.Errorf("book page must hide remaining slot count from public")
	}
}

func TestEventTiming_HappeningNowAndEnded(t *testing.T) {
	database := testutil.ConnectTestDB(t)
	ctx := context.Background()
	engine := getTestEngine(t)
	eventsHandler := events.NewHandler(database.Queries, engine)

	nowEv, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Happening Now Cruise", Slug: testutil.NextSlug("hap-now"), Category: "social",
		StartsAt: time.Now().Add(-1 * time.Hour),
		EndsAt:   pgtype.Timestamptz{Time: time.Now().Add(23 * time.Hour), Valid: true},
		PriceKes: 1500, Capacity: 20, Status: "published",
	})
	if err != nil {
		t.Fatalf("create happening-now event: %v", err)
	}
	endedEv, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Ended Cruise", Slug: testutil.NextSlug("ended-cr"), Category: "social",
		StartsAt: time.Now().Add(-30 * time.Hour),
		PriceKes: 1500, Capacity: 20, Status: "published",
	})
	if err != nil {
		t.Fatalf("create ended event: %v", err)
	}

	// Upcoming tab includes happening-now, excludes ended (24h default)
	recUp := httptest.NewRecorder()
	eventsHandler.ListEvents(recUp, httptest.NewRequest("GET", "/events", nil))
	assertNoTemplateError(t, "events upcoming", recUp)
	if !strings.Contains(recUp.Body.String(), nowEv.Title) {
		t.Errorf("upcoming tab must include happening-now event")
	}
	if strings.Contains(recUp.Body.String(), endedEv.Title) {
		t.Errorf("upcoming tab must exclude ended event")
	}
	if !strings.Contains(recUp.Body.String(), "Happening now") {
		t.Errorf("upcoming card must show Happening now badge")
	}

	// Past tab excludes happening-now, includes ended
	recPast := httptest.NewRecorder()
	eventsHandler.ListEvents(recPast, httptest.NewRequest("GET", "/events?show=past", nil))
	assertNoTemplateError(t, "events past", recPast)
	if strings.Contains(recPast.Body.String(), nowEv.Title) {
		t.Errorf("past tab must exclude happening-now event")
	}
	if !strings.Contains(recPast.Body.String(), endedEv.Title) {
		t.Errorf("past tab must include ended event")
	}

	// Happening-now detail shows Happening now + Booking closed, no Departing In:
	recDet := httptest.NewRecorder()
	eventsHandler.EventDetail(recDet, httptest.NewRequest("GET", "/events/"+nowEv.Slug, nil))
	assertNoTemplateError(t, "happening-now detail", recDet)
	detBody := recDet.Body.String()
	if !strings.Contains(detBody, "Happening now") || !strings.Contains(detBody, "Booking closed") {
		t.Errorf("happening-now detail must show Happening now and Booking closed")
	}
	if strings.Contains(detBody, "Departing In:") {
		t.Errorf("happening-now detail must not show Departing In:")
	}
}

func TestSlotDisplay_OnlyNLeft_InsufficientSlots_And_SoldOutPayments(t *testing.T) {
	database := testutil.ConnectTestDB(t)
	ctx := context.Background()
	engine := getTestEngine(t)
	auditSvc := audit.NewService(database.Queries)
	svc := booking.NewService(database)
	eventsHandler := events.NewHandler(database.Queries, engine)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/oauth/") {
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":"3600"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ResponseCode":"0","MerchantRequestID":"M1","CheckoutRequestID":"` + testutil.NextCheckoutID("soldout") + `","CustomerMessage":"ok"}`))
	}))
	defer srv.Close()

	daraja := payments.NewDarajaClient(&config.Config{
		AppEnv:          "development",
		AppBaseURL:      "https://example.test",
		MpesaEnv:        "sandbox",
		MpesaKey:        "test-key",
		MpesaSecret:     "test-secret",
		MpesaShortcode:  "174379",
		MpesaPasskey:    "test-passkey",
		MpesaTxnType:    "CustomerPayBillOnline",
		MpesaSecretHook: "test-hook",
	})
	daraja.SetBaseURL(srv.URL)
	daraja.SetHTTPClient(srv.Client())
	h := booking.NewHandler(svc, database, engine, daraja, auditSvc, nil)

	mkMember := func(prefix string) gen.User {
		p := testutil.NextPhone()
		u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
			Email: testutil.NextEmail(prefix), PasswordHash: "hash", FullName: "Slot Member",
			Phone: &p, Role: "member", TermsAcceptedAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("create member: %v", err)
		}
		return u
	}
	u1 := mkMember("sltu1")
	u2 := mkMember("sltu2")
	u3 := mkMember("sltu3")

	ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Low Slot Cruise", Slug: testutil.NextSlug("low-slot"), Category: "social",
		StartsAt: time.Now().Add(72 * time.Hour), PriceKes: 2000, Capacity: 10, Status: "published",
		AllowInstalments: true,
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}
	// Hold 7 slots so 3 remain (1..5 -> "Only 3 left")
	if _, err := database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: ev.ID, SeatsHeld: 7}); err != nil {
		t.Fatalf("hold 7: %v", err)
	}

	// Public pages show "Only 3 left"
	recList := httptest.NewRecorder()
	eventsHandler.ListEvents(recList, httptest.NewRequest("GET", "/events", nil))
	if !strings.Contains(recList.Body.String(), "Only 3 left") {
		t.Errorf("events card should show 'Only 3 left'")
	}
	recDet := httptest.NewRecorder()
	eventsHandler.EventDetail(recDet, httptest.NewRequest("GET", "/events/"+ev.Slug, nil))
	if !strings.Contains(recDet.Body.String(), "Only 3 left") {
		t.Errorf("event detail should show 'Only 3 left'")
	}
	recBook := httptest.NewRecorder()
	h.ShowBookingForm(recBook, withMemberCtx(httptest.NewRequest("GET", "/book/"+ev.Slug, nil), u1))
	if !strings.Contains(recBook.Body.String(), "Only 3 left") {
		t.Errorf("book page should show 'Only 3 left'")
	}

	// Requesting 4 slots when 3 remain returns InsufficientSlotsError ("Only 3 slots are left...")
	_, err = svc.CreateHold(ctx, booking.CreateBookingParams{
		UserID: u1.ID, EventSlug: ev.Slug, Seats: 4, AdultConfirmed: true, Plan: "full",
		TermsVersion: "v2.0", TermsAgreed: true,
	})
	var insErr *booking.InsufficientSlotsError
	if !errors.As(err, &insErr) || insErr.Remaining != 3 {
		t.Fatalf("expected InsufficientSlotsError(3), got %v", err)
	}
	if !strings.Contains(err.Error(), "Only 3 slots are left for this event. Please choose fewer.") {
		t.Errorf("unexpected error message: %q", err.Error())
	}

	// SubmitBooking form also renders the message
	form := url.Values{"seats": {"4"}, "plan": {"full"}, "adult_confirmed": {"on"}, "terms_agreed": {"on"}}
	reqSub := httptest.NewRequest("POST", "/book/"+ev.Slug, strings.NewReader(form.Encode()))
	reqSub.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recSub := httptest.NewRecorder()
	h.SubmitBooking(recSub, withMemberCtx(reqSub, u1))
	if !strings.Contains(recSub.Body.String(), "Only 3 slots are left for this event. Please choose fewer.") {
		t.Errorf("SubmitBooking should render insufficient slots message")
	}

	// u1 holds remaining 3 slots -> event is now sold out (10/10 held)
	holdRes, err := svc.CreateHold(ctx, booking.CreateBookingParams{
		UserID: u1.ID, EventSlug: ev.Slug, Seats: 3, AdultConfirmed: true, Plan: "full",
		TermsVersion: "v2.0", TermsAgreed: true,
	})
	if err != nil {
		t.Fatalf("u1 hold 3 failed: %v", err)
	}

	// New booking by u2 is blocked with ErrEventSoldOut
	if _, err := svc.CreateHold(ctx, booking.CreateBookingParams{
		UserID: u2.ID, EventSlug: ev.Slug, Seats: 1, AdultConfirmed: true, Plan: "full",
		TermsVersion: "v2.0", TermsAgreed: true,
	}); !errors.Is(err, booking.ErrEventSoldOut) {
		t.Fatalf("expected ErrEventSoldOut for u2, got %v", err)
	}

	// (a) u1 who already holds slots CAN still pay within their hold even though event is sold out
	payBody := `{"phone":"` + *u1.Phone + `"}`
	reqPay1 := httptest.NewRequest("POST", "/pay/"+holdRes.Booking.Reference+"/start", strings.NewReader(payBody))
	reqPay1.Header.Set("Content-Type", "application/json")
	recPay1 := httptest.NewRecorder()
	h.StartPayment(recPay1, withMemberCtx(reqPay1, u1))
	if recPay1.Code != http.StatusOK {
		t.Fatalf("existing hold member must be allowed to pay when event is sold out, got %d: %s", recPay1.Code, recPay1.Body.String())
	}

	// (b) u3 with a reserved instalment booking on the sold-out event CAN still pay balance
	resRef := testutil.NextBookingRef()
	resBkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: resRef, UserID: u3.ID, EventID: ev.ID, Seats: 1,
		UnitPriceKes: 2000, TotalKes: 2000,
		ExpiresAt:    pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:         "instalment", BalanceDueAt: pgtype.Timestamptz{Time: time.Now().Add(24 * time.Hour), Valid: true},
		TermsVersion: u3.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create reserved booking: %v", err)
	}
	if _, err := database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID: resBkg.ID, Status: "reserved", PaidKes: 1000,
	}); err != nil {
		t.Fatalf("reserve booking: %v", err)
	}
	payBody3 := `{"phone":"` + *u3.Phone + `","amount_kes":1000}`
	reqPay3 := httptest.NewRequest("POST", "/pay/"+resRef+"/start", strings.NewReader(payBody3))
	reqPay3.Header.Set("Content-Type", "application/json")
	recPay3 := httptest.NewRecorder()
	h.StartPayment(recPay3, withMemberCtx(reqPay3, u3))
	if recPay3.Code != http.StatusOK {
		t.Fatalf("reserved booking balance payment must succeed when event is sold out, got %d: %s", recPay3.Code, recPay3.Body.String())
	}
}

func TestAccountBookings_AttendedAndEventEnded(t *testing.T) {
	database := testutil.ConnectTestDB(t)
	ctx := context.Background()
	engine := getTestEngine(t)
	auditSvc := audit.NewService(database.Queries)
	svc := booking.NewService(database)
	h := booking.NewHandler(svc, database, engine, nil, auditSvc, nil)

	p := testutil.NextPhone()
	u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: testutil.NextEmail("acctpast"), PasswordHash: "hash", FullName: "Account Member",
		Phone: &p, Role: "member", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	hapEv, _ := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Active Happening Event", Slug: testutil.NextSlug("acct-hap"), Category: "social",
		StartsAt: time.Now().Add(-2 * time.Hour), PriceKes: 1500, Capacity: 20, Status: "published",
	})
	endedEv, _ := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Ended Past Event", Slug: testutil.NextSlug("acct-end"), Category: "social",
		StartsAt: time.Now().Add(-30 * time.Hour), PriceKes: 1500, Capacity: 20, Status: "published",
	})
	attendedEv, _ := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Attended Event", Slug: testutil.NextSlug("acct-att"), Category: "social",
		StartsAt: time.Now().Add(24 * time.Hour), PriceKes: 1500, Capacity: 20, Status: "published",
	})

	seedConfirmed := func(ev gen.Event, checkIn bool) string {
		ref := testutil.NextBookingRef()
		bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
			Reference: ref, UserID: u.ID, EventID: ev.ID, Seats: 1,
			UnitPriceKes: 1500, TotalKes: 1500,
			ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
			Plan:      "full", TermsVersion: u.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		})
		if err != nil {
			t.Fatalf("create booking: %v", err)
		}
		if _, err := database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
			ID: bkg.ID, Status: "confirmed", PaidKes: 1500,
		}); err != nil {
			t.Fatalf("confirm booking: %v", err)
		}
		tk, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{
			BookingID: bkg.ID, SeatNo: 1, Code: "KSA1:ACCT" + ref + testutil.NextReceipt10() + "000000",
		})
		if err != nil {
			t.Fatalf("create ticket: %v", err)
		}
		if checkIn {
			if _, err := database.Pool.Exec(ctx, "UPDATE tickets SET checked_in_at = NOW(), checked_in_by = $1 WHERE id = $2", u.ID, tk.ID); err != nil {
				t.Fatalf("check in ticket: %v", err)
			}
		}
		return ref
	}

	hapRef := seedConfirmed(hapEv, false)
	endRef := seedConfirmed(endedEv, false)
	attRef := seedConfirmed(attendedEv, true)

	rec := httptest.NewRecorder()
	h.AccountBookings(rec, withMemberCtx(httptest.NewRequest("GET", "/account", nil), u))
	assertNoTemplateError(t, "account bookings", rec)
	body := rec.Body.String()

	// Happening-now booking stays active with View Tickets
	if !strings.Contains(body, "/tickets/"+hapRef) {
		t.Errorf("happening-now booking %s should stay active with View Tickets link", hapRef)
	}
	// Ended and Attended move to Past & Expired Bookings with their labels
	if !strings.Contains(body, "Event ended") || !strings.Contains(body, endRef) {
		t.Errorf("ended booking %s should be labelled 'Event ended'", endRef)
	}
	if !strings.Contains(body, "Attended") || !strings.Contains(body, attRef) {
		t.Errorf("attended booking %s should be labelled 'Attended'", attRef)
	}
	// DB status unchanged
	for _, ref := range []string{hapRef, endRef, attRef} {
		got, _ := database.Queries.GetBookingByRef(ctx, ref)
		if got.Status != "confirmed" {
			t.Errorf("booking %s DB status must remain confirmed, got %q", ref, got.Status)
		}
	}
}

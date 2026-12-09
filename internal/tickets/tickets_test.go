package tickets_test

import (
	"bytes"
	"context"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/tickets"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

func TestMain(m *testing.M) {
	os.Exit(testutil.RunTestMain(m, "tickets"))
}

func getTestEngine(t *testing.T) *web.Engine {
	t.Helper()
	tmplDir := filepath.Join("..", "web", "templates")
	if _, err := os.Stat(tmplDir); os.IsNotExist(err) {
		tmplDir = filepath.Join("internal", "web", "templates")
	}
	engine, err := web.NewEngine(tmplDir, false)
	if err != nil {
		t.Fatalf("failed to load templates: %v", err)
	}
	return engine
}

func TestShowTickets_UnauthenticatedRedirectsToLogin_And_Styled404(t *testing.T) {
	database := testutil.ConnectTestDB(t)
	ctx := context.Background()
	engine := getTestEngine(t)
	h := tickets.NewHandler(database, engine, audit.NewService(database.Queries))

	// 1. Unauthenticated ticket request redirects to /login with encoded return path
	req := httptest.NewRequest("GET", "/tickets/KSA-ABC123", nil)
	rec := httptest.NewRecorder()
	h.ShowTickets(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect to /login for unauthenticated /tickets request, got %d", rec.Code)
	}
	loc := rec.Header().Get("Location")
	if loc != "/login?next=%2Ftickets%2FKSA-ABC123" {
		t.Fatalf("expected Location '/login?next=%%2Ftickets%%2FKSA-ABC123', got %q", loc)
	}

	// 2. Authenticated request for unknown booking renders 404 inside site layout (never blank black page)
	phone := testutil.NextPhone()
	user, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: testutil.NextEmail("tkt404"), PasswordHash: "hash", FullName: "Ticket Viewer",
		Phone: &phone, Role: "member", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	authReq := httptest.NewRequest("GET", "/tickets/KSA-NOPE99", nil)
	authReq = authReq.WithContext(context.WithValue(authReq.Context(), httpx.UserKey, &httpx.UserContext{
		ID: user.ID, FullName: user.FullName, Email: user.Email, Role: user.Role,
	}))
	authRec := httptest.NewRecorder()
	h.ShowTickets(authRec, authReq)

	if authRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 Not Found, got %d", authRec.Code)
	}
	if !strings.Contains(authRec.Body.String(), "Kisumu Social Adventures") || !strings.Contains(authRec.Body.String(), "Tickets Not Found") {
		t.Errorf("expected styled site layout on 404 page, got: %s", authRec.Body.String())
	}
	_ = db.DB{}
}

func TestShowTickets_ReceiptRedesign(t *testing.T) {
	database := testutil.ConnectTestDB(t)
	ctx := context.Background()
	engine := getTestEngine(t)
	engine.SetSupportPhoneLoader(func(c context.Context) string {
		return db.ReadSupportPhone(c, database.Queries)
	})
	h := tickets.NewHandler(database, engine, audit.NewService(database.Queries))

	// Verify logo-ticket.png exists and is under 40 KB.
	logoPath := filepath.Join("..", "web", "static", "media", "logo-ticket.png")
	if _, err := os.Stat(logoPath); os.IsNotExist(err) {
		logoPath = filepath.Join("internal", "web", "static", "media", "logo-ticket.png")
	}
	info, err := os.Stat(logoPath)
	if err != nil {
		t.Fatalf("stat logo-ticket.png: %v", err)
	}
	if info.Size() >= 40*1024 {
		t.Errorf("expected logo-ticket.png under 40 KB, got %d bytes", info.Size())
	}

	phone := testutil.NextPhone()
	user, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: testutil.NextEmail("ticket"), PasswordHash: "hash", FullName: "Austine Tester",
		Phone: &phone, Role: "member", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	startsAt := time.Date(2026, 9, 26, 16, 0, 0, 0, time.UTC) // 7:00 PM EAT
	endsAt := startsAt.Add(14 * time.Hour)                     // 9:00 AM EAT next day
	ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Kisumu Night Out", Slug: testutil.NextSlug("night-out"), Category: "social",
		StartsAt: startsAt, EndsAt: pgtype.Timestamptz{Time: endsAt, Valid: true},
		LocationName: "Kisumu", MeetingPoint: "Dunga Pier Gate",
		PriceKes: 1999, Capacity: 50, Status: "published",
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	ref := testutil.NextBookingRef()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: ref, UserID: user.ID, EventID: ev.ID, Seats: 2,
		UnitPriceKes: 1999, TotalKes: 3998,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: user.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}
	if _, err := database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID: bkg.ID, Status: "confirmed", PaidKes: 3998,
	}); err != nil {
		t.Fatalf("confirm booking: %v", err)
	}

	code1 := fmt.Sprintf("RAWSECRETTICKET1%016d", time.Now().UnixNano())
	code2 := fmt.Sprintf("RAWSECRETTICKET2%016d", time.Now().UnixNano())
	if _, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{BookingID: bkg.ID, SeatNo: 1, Code: code1}); err != nil {
		t.Fatalf("create ticket 1: %v", err)
	}
	t2, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{BookingID: bkg.ID, SeatNo: 2, Code: code2})
	if err != nil {
		t.Fatalf("create ticket 2: %v", err)
	}
	// Mark slot 2 checked in
	if _, err := database.Pool.Exec(ctx, "UPDATE tickets SET checked_in_at = $1, checked_in_by = $2 WHERE id = $3", startsAt.Add(30*time.Minute), user.ID, t2.ID); err != nil {
		t.Fatalf("check in ticket 2: %v", err)
	}

	req := httptest.NewRequest("GET", "/tickets/"+ref, nil)
	req = req.WithContext(context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID: user.ID, Role: "member", Email: user.Email,
	}))
	rec := httptest.NewRecorder()
	h.ShowTickets(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}

	body := rec.Body.String()
	for _, want := range []string{
		"KISUMU SOCIAL ADVENTURES",
		"EVENT PASS",
		"Austine Tester",
		"1 of 2",
		"2 of 2",
		ref + "-1",
		ref + "-2",
		"/tickets/" + ref + "/1/qr.png",
		"/tickets/" + ref + "/2/qr.png",
		"/tickets/" + ref + "/1/download.png",
		"/tickets/" + ref + "/2/download.png",
		"Download ticket",
		"0714 434 805",
		"BOOKING TOTAL",
		"BOOKING PAID",
		"EXPIRED - event ended",
		"USED - checked in ",
		"EXPIRED",
		"USED",
		"ADMIT ONE",
		"Present this ticket at the gate.",
		"/static/media/logo-ticket.png",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("tickets page missing %q", want)
		}
	}

	for _, forbid := range []string{code1, code2, "Naxian", "Nakuru", "0716", "non-transferable"} {
		if strings.Contains(strings.ToLower(body), strings.ToLower(forbid)) {
			t.Errorf("tickets page must NOT contain %q", forbid)
		}
	}

	noScripts := regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>`).ReplaceAllString(body, " ")
	visible := regexp.MustCompile(`<[^>]+>`).ReplaceAllString(noScripts, " ")
	if m := regexp.MustCompile(`(?i)\bseats?\b`).FindString(visible); m != "" {
		t.Errorf("tickets page visible text must not contain %q", m)
	}

	// Future event ticket shows PAID - VALID
	futEv, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Future Valid Pass", Slug: testutil.NextSlug("fut-pass"), Category: "social",
		StartsAt: time.Now().Add(48 * time.Hour),
		LocationName: "Kisumu", MeetingPoint: "Dunga Pier",
		PriceKes: 1999, Capacity: 50, Status: "published",
	})
	if err != nil {
		t.Fatalf("create future event: %v", err)
	}
	futRef := testutil.NextBookingRef()
	futBkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: futRef, UserID: user.ID, EventID: futEv.ID, Seats: 1,
		UnitPriceKes: 1999, TotalKes: 1999,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: user.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create future booking: %v", err)
	}
	if _, err := database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID: futBkg.ID, Status: "confirmed", PaidKes: 1999,
	}); err != nil {
		t.Fatalf("confirm future booking: %v", err)
	}
	if _, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{
		BookingID: futBkg.ID, SeatNo: 1, Code: fmt.Sprintf("RAWSECRETFUTURE1%016d", time.Now().UnixNano()),
	}); err != nil {
		t.Fatalf("create future ticket: %v", err)
	}
	futReq := httptest.NewRequest("GET", "/tickets/"+futRef, nil)
	futReq = futReq.WithContext(context.WithValue(futReq.Context(), httpx.UserKey, &httpx.UserContext{
		ID: user.ID, Role: "member", Email: user.Email,
	}))
	futRec := httptest.NewRecorder()
	h.ShowTickets(futRec, futReq)
	if futRec.Code != http.StatusOK || !strings.Contains(futRec.Body.String(), "PAID - VALID") {
		t.Errorf("future event ticket should render PAID - VALID")
	}

	// PNG rendering with USED / EXPIRED overlays succeeds
	for _, overlay := range []string{"USED", "EXPIRED"} {
		pngBytes, pngErr := tickets.RenderTicketPNG(tickets.TicketPNGData{
			Reference:     ref,
			SeatNo:        1,
			TotalSeats:    2,
			EventTitle:    "Kisumu Night Out",
			StartsAt:      startsAt,
			Venue:         "Kisumu",
			MeetingPoint:  "Dunga Pier",
			HolderName:    "Austine Tester",
			UnitPriceKes:  1999,
			TotalKes:      3998,
			PaidKes:       3998,
			StatusLabel:   overlay,
			QROverlay:     overlay,
			QRCodeContent: code1,
			PurchasedAt:   time.Now(),
		})
		if pngErr != nil || len(pngBytes) < 100 {
			t.Errorf("RenderTicketPNG with overlay %s failed: %v", overlay, pngErr)
		}
	}
}

func TestDownloadTicketPNG_Auth_Status_Slot_And_Render(t *testing.T) {
	database := testutil.ConnectTestDB(t)
	ctx := context.Background()
	engine := getTestEngine(t)
	engine.SetSupportPhoneLoader(func(ctx context.Context) string {
		return db.ReadSupportPhone(ctx, database.Queries)
	})
	h := tickets.NewHandler(database, engine, audit.NewService(database.Queries))

	p1 := testutil.NextPhone()
	owner, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: testutil.NextEmail("tktdl1"), PasswordHash: "hash", FullName: "Owner Member",
		Phone: &p1, Role: "member", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create owner: %v", err)
	}
	p2 := testutil.NextPhone()
	otherUser, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: testutil.NextEmail("tktdl2"), PasswordHash: "hash", FullName: "Other Member",
		Phone: &p2, Role: "member", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create otherUser: %v", err)
	}

	ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Dunga Boat Sunset", Slug: testutil.NextSlug("dl-boat"), Category: "social",
		StartsAt: time.Now().Add(24 * time.Hour),
		LocationName: "Dunga Beach, Kisumu", MeetingPoint: "Dunga Pier Gate",
		PriceKes: 1500, Capacity: 30, Status: "published",
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	// Confirmed booking with 1 slot
	confRef := testutil.NextBookingRef()
	confBkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: confRef, UserID: owner.ID, EventID: ev.ID, Seats: 1,
		UnitPriceKes: 1500, TotalKes: 1500,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: owner.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create confirmed booking: %v", err)
	}
	if _, err := database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID: confBkg.ID, Status: "confirmed", PaidKes: 1500,
	}); err != nil {
		t.Fatalf("confirm booking: %v", err)
	}
	if _, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{
		BookingID: confBkg.ID, SeatNo: 1, Code: fmt.Sprintf("DLTESTCODETICKET%016d", time.Now().UnixNano()),
	}); err != nil {
		t.Fatalf("create ticket: %v", err)
	}

	// Pending/unconfirmed booking
	pendRef := testutil.NextBookingRef()
	if _, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: pendRef, UserID: owner.ID, EventID: ev.ID, Seats: 1,
		UnitPriceKes: 1500, TotalKes: 1500,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: owner.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	}); err != nil {
		t.Fatalf("create pending booking: %v", err)
	}

	withUser := func(r *http.Request, u gen.User) *http.Request {
		return r.WithContext(context.WithValue(r.Context(), httpx.UserKey, &httpx.UserContext{
			ID: u.ID, Role: u.Role, Email: u.Email,
		}))
	}

	// 1. Another user refused (404, no PNG)
	recOther := httptest.NewRecorder()
	h.DownloadTicketPNG(recOther, withUser(httptest.NewRequest("GET", "/tickets/"+confRef+"/1/download.png", nil), otherUser))
	if recOther.Code != http.StatusNotFound {
		t.Errorf("expected 404 for another user, got %d", recOther.Code)
	}

	// 2. Unconfirmed booking refused (403, no PNG)
	recPend := httptest.NewRecorder()
	h.DownloadTicketPNG(recPend, withUser(httptest.NewRequest("GET", "/tickets/"+pendRef+"/1/download.png", nil), owner))
	if recPend.Code != http.StatusForbidden {
		t.Errorf("expected 403 for unconfirmed booking, got %d", recPend.Code)
	}

	// 3. Bad slot numbers refused (0, 2 when Seats==1, non-numeric)
	for _, badSlot := range []string{"0", "2", "abc"} {
		recBad := httptest.NewRecorder()
		h.DownloadTicketPNG(recBad, withUser(httptest.NewRequest("GET", "/tickets/"+confRef+"/"+badSlot+"/download.png", nil), owner))
		if recBad.Code != http.StatusNotFound {
			t.Errorf("expected 404 for bad slot %q, got %d", badSlot, recBad.Code)
		}
	}

	// 4. Valid request returns valid PNG with expected headers & dimensions
	recOK := httptest.NewRecorder()
	h.DownloadTicketPNG(recOK, withUser(httptest.NewRequest("GET", "/tickets/"+confRef+"/1/download.png", nil), owner))
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for valid download, got %d (%s)", recOK.Code, recOK.Body.String())
	}
	if ct := recOK.Header().Get("Content-Type"); ct != "image/png" {
		t.Errorf("expected Content-Type image/png, got %q", ct)
	}
	wantDisp := fmt.Sprintf(`attachment; filename="KSA-%s-1.png"`, confRef)
	if disp := recOK.Header().Get("Content-Disposition"); disp != wantDisp {
		t.Errorf("expected Content-Disposition %q, got %q", wantDisp, disp)
	}
	img, err := png.Decode(bytes.NewReader(recOK.Body.Bytes()))
	if err != nil {
		t.Fatalf("response did not decode as valid PNG: %v", err)
	}
	if img.Bounds().Dx() != 800 || img.Bounds().Dy() < 800 {
		t.Errorf("unexpected PNG dimensions: %dx%d (want width=800, height>=800)", img.Bounds().Dx(), img.Bounds().Dy())
	}
}

func TestRenderTicketPNG_LongAndEmptyValues(t *testing.T) {
	loc, _ := time.LoadLocation("Africa/Nairobi")
	longPNG, err := tickets.RenderTicketPNG(tickets.TicketPNGData{
		Reference:     "KSA-LONG99",
		SeatNo:        2,
		TotalSeats:    4,
		EventTitle:    "Kisumu Social Adventures Extended Weekend Expedition Around Lake Victoria & Rusinga Island",
		StartsAt:      time.Date(2026, 12, 20, 7, 30, 0, 0, loc),
		Venue:         "Private Own Compound Near The Lakefront Promenade & Dunga Boardwalk Extension",
		MeetingPoint:  "Kisumu Central Bus Park Opposite Main Entrance Gate Number Four Near The Clocktower",
		HolderName:    "Bartholomew Maximilian Ochieng-Otieno-Superlongunbreakabletoken1234567890",
		UnitPriceKes:  2500,
		TotalKes:      10000,
		PaidKes:       10000,
		StatusLabel:   "PAID - VALID",
		QRCodeContent: "QR-LONG-TEST",
		PurchasedAt:   time.Date(2026, 12, 1, 10, 0, 0, 0, loc),
	})
	if err != nil {
		t.Fatalf("long render failed: %v", err)
	}
	imgLong, err := png.Decode(bytes.NewReader(longPNG))
	if err != nil || imgLong.Bounds().Dx() != 800 {
		t.Fatalf("long PNG decode failed or wrong width: err=%v bounds=%v", err, imgLong)
	}

	emptyPNG, err := tickets.RenderTicketPNG(tickets.TicketPNGData{
		Reference:     "KSA-EMPTY1",
		SeatNo:        1,
		TotalSeats:    1,
		StartsAt:      time.Now(),
		QRCodeContent: "QR-EMPTY-TEST",
		PurchasedAt:   time.Now(),
	})
	if err != nil {
		t.Fatalf("empty render failed: %v", err)
	}
	imgEmpty, err := png.Decode(bytes.NewReader(emptyPNG))
	if err != nil || imgEmpty.Bounds().Dx() != 800 {
		t.Fatalf("empty PNG decode failed or wrong width: err=%v", err)
	}
}


func TestServeTicketQR_Auth_Owner_Confirmed_NotVoided_CacheControl(t *testing.T) {
	database := testutil.ConnectTestDB(t)
	ctx := context.Background()
	engine := getTestEngine(t)
	h := tickets.NewHandler(database, engine, audit.NewService(database.Queries))

	mkUser := func(role, prefix string) gen.User {
		p := testutil.NextPhone()
		u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
			Email: testutil.NextEmail(prefix), PasswordHash: "hash", FullName: prefix,
			Phone: &p, Role: role, TermsAcceptedAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("create %s: %v", role, err)
		}
		return u
	}

	owner := mkUser("member", "qrowner")
	otherMember := mkUser("member", "qrother")
	staffUser := mkUser("staff", "qrstaff")
	adminUser := mkUser("admin", "qradmin")

	ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "QR Auth Event", Slug: testutil.NextSlug("qr-auth"), Category: "social",
		StartsAt: time.Now().Add(24 * time.Hour),
		LocationName: "Kisumu", MeetingPoint: "Pier", PriceKes: 1000, Capacity: 20, Status: "published",
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	confRef := testutil.NextBookingRef()
	confBkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: confRef, UserID: owner.ID, EventID: ev.ID, Seats: 2,
		UnitPriceKes: 1000, TotalKes: 2000,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: owner.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create confirmed booking: %v", err)
	}
	if _, err := database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID: confBkg.ID, Status: "confirmed", PaidKes: 2000,
	}); err != nil {
		t.Fatalf("confirm booking: %v", err)
	}
	if _, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{
		BookingID: confBkg.ID, SeatNo: 1, Code: fmt.Sprintf("QRVALIDTICKET001%016d", time.Now().UnixNano()),
	}); err != nil {
		t.Fatalf("create slot 1: %v", err)
	}
	t2, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{
		BookingID: confBkg.ID, SeatNo: 2, Code: fmt.Sprintf("QRVOIDEDTICKET02%016d", time.Now().UnixNano()),
	})
	if err != nil {
		t.Fatalf("create slot 2: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, "UPDATE tickets SET voided_at = now() WHERE id = $1", t2.ID); err != nil {
		t.Fatalf("void slot 2: %v", err)
	}

	pendRef := testutil.NextBookingRef()
	pendBkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: pendRef, UserID: owner.ID, EventID: ev.ID, Seats: 1,
		UnitPriceKes: 1000, TotalKes: 1000,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: owner.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create pending booking: %v", err)
	}
	if _, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{
		BookingID: pendBkg.ID, SeatNo: 1, Code: fmt.Sprintf("QRPENDTICKET0001%016d", time.Now().UnixNano()),
	}); err != nil {
		t.Fatalf("create pending ticket: %v", err)
	}

	withUser := func(r *http.Request, u *gen.User) *http.Request {
		if u == nil {
			return r
		}
		return r.WithContext(context.WithValue(r.Context(), httpx.UserKey, &httpx.UserContext{
			ID: u.ID, Role: u.Role, Email: u.Email,
		}))
	}

	recAnon := httptest.NewRecorder()
	h.ServeTicketQR(recAnon, httptest.NewRequest("GET", "/tickets/"+confRef+"/1/qr.png", nil))
	if recAnon.Code != http.StatusNotFound {
		t.Errorf("unauthenticated QR expected 404, got %d", recAnon.Code)
	}

	recOther := httptest.NewRecorder()
	h.ServeTicketQR(recOther, withUser(httptest.NewRequest("GET", "/tickets/"+confRef+"/1/qr.png", nil), &otherMember))
	if recOther.Code != http.StatusNotFound {
		t.Errorf("other member QR expected 404, got %d", recOther.Code)
	}

	recPend := httptest.NewRecorder()
	h.ServeTicketQR(recPend, withUser(httptest.NewRequest("GET", "/tickets/"+pendRef+"/1/qr.png", nil), &owner))
	if recPend.Code != http.StatusNotFound {
		t.Errorf("unconfirmed booking QR expected 404, got %d", recPend.Code)
	}

	recVoid := httptest.NewRecorder()
	h.ServeTicketQR(recVoid, withUser(httptest.NewRequest("GET", "/tickets/"+confRef+"/2/qr.png", nil), &owner))
	if recVoid.Code != http.StatusNotFound {
		t.Errorf("voided ticket QR expected 404, got %d", recVoid.Code)
	}

	for _, tc := range []struct {
		name string
		u    *gen.User
	}{
		{"owner", &owner},
		{"staff", &staffUser},
		{"admin", &adminUser},
	} {
		rec := httptest.NewRecorder()
		h.ServeTicketQR(rec, withUser(httptest.NewRequest("GET", "/tickets/"+confRef+"/1/qr.png", nil), tc.u))
		if rec.Code != http.StatusOK {
			t.Errorf("%s QR expected 200, got %d", tc.name, rec.Code)
			continue
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "private, no-store" {
			t.Errorf("%s QR Cache-Control = %q, want %q", tc.name, cc, "private, no-store")
		}
		if _, err := png.Decode(bytes.NewReader(rec.Body.Bytes())); err != nil {
			t.Errorf("%s QR did not decode as PNG: %v", tc.name, err)
		}
	}
}

package tickets_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/tickets"
)

func TestScanner_CSRF_EventWindow_CheckIn_Manual_Search_Undo_CSP(t *testing.T) {
	database := testutil.ConnectTestDB(t)
	ctx := context.Background()
	engine := getTestEngine(t)
	auditSvc := audit.NewService(database.Queries)
	h := tickets.NewHandler(database, engine, auditSvc)

	mkUser := func(role, prefix string) gen.User {
		p := testutil.NextPhone()
		u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
			Email: testutil.NextEmail(prefix), PasswordHash: "hash", FullName: strings.ToUpper(prefix) + " User",
			Phone: &p, Role: role, TermsAcceptedAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("create %s: %v", role, err)
		}
		return u
	}

	adminUser := mkUser("admin", "scanadm")
	staffAssigned := mkUser("staff", "scanstf1")
	staffUnassigned := mkUser("staff", "scanstf2")
	memberUser := mkUser("member", "scanmem")

	// Events:
	// 1. Active event (started 1h ago, ends in 3h) -> in dropdown
	evActive, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Active Lake Cruise", Slug: testutil.NextSlug("scan-active"), Category: "social",
		StartsAt: time.Now().Add(-1 * time.Hour),
		EndsAt:   pgtype.Timestamptz{Time: time.Now().Add(3 * time.Hour), Valid: true},
		LocationName: "Dunga", MeetingPoint: "Pier", PriceKes: 1500, Capacity: 50, Status: "published",
	})
	if err != nil {
		t.Fatalf("create active event: %v", err)
	}
	// 2. Active event without EndsAt (started 2h ago -> valid for 24h) -> in dropdown
	evNoEnd, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Ongoing No-End Event", Slug: testutil.NextSlug("scan-noend"), Category: "social",
		StartsAt: time.Now().Add(-2 * time.Hour),
		LocationName: "Kisumu", MeetingPoint: "CBD", PriceKes: 1000, Capacity: 20, Status: "published",
	})
	if err != nil {
		t.Fatalf("create no-end event: %v", err)
	}
	// 3. Far-future event (starts in 24h, >12h window) -> NOT in dropdown
	evFar, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Far Future Event", Slug: testutil.NextSlug("scan-far"), Category: "social",
		StartsAt: time.Now().Add(24 * time.Hour),
		LocationName: "Kisumu", MeetingPoint: "CBD", PriceKes: 1000, Capacity: 20, Status: "published",
	})
	if err != nil {
		t.Fatalf("create far event: %v", err)
	}
	// 4. Ended event (ended 2h ago) -> NOT in dropdown
	evEnded, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Ended Event", Slug: testutil.NextSlug("scan-ended"), Category: "social",
		StartsAt: time.Now().Add(-5 * time.Hour),
		EndsAt:   pgtype.Timestamptz{Time: time.Now().Add(-2 * time.Hour), Valid: true},
		LocationName: "Kisumu", MeetingPoint: "CBD", PriceKes: 1000, Capacity: 20, Status: "published",
	})
	if err != nil {
		t.Fatalf("create ended event: %v", err)
	}

	// Assign staffAssigned ONLY to evActive.
	if _, err := database.Pool.Exec(ctx, "INSERT INTO event_staff (event_id, user_id) VALUES ($1, $2)", evActive.ID, staffAssigned.ID); err != nil {
		t.Fatalf("assign staff: %v", err)
	}

	// Create confirmed booking & 2 tickets on evActive, plus 1 ticket on evNoEnd.
	refActive := testutil.NextBookingRef()
	bkgActive, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: refActive, UserID: memberUser.ID, EventID: evActive.ID, Seats: 2,
		UnitPriceKes: 1500, TotalKes: 3000,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: memberUser.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}
	if _, err := database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID: bkgActive.ID, Status: "confirmed", PaidKes: 3000,
	}); err != nil {
		t.Fatalf("confirm booking: %v", err)
	}
	code1 := fmt.Sprintf("KSA1:SCAN1%022d", time.Now().UnixNano())
	code2 := fmt.Sprintf("KSA1:SCAN2%022d", time.Now().UnixNano())
	t1, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{BookingID: bkgActive.ID, SeatNo: 1, Code: code1})
	if err != nil {
		t.Fatalf("create t1: %v", err)
	}
	t2, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{BookingID: bkgActive.ID, SeatNo: 2, Code: code2})
	if err != nil {
		t.Fatalf("create t2: %v", err)
	}

	// Ticket on evNoEnd (wrong event relative to evActive)
	bkgOther, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: testutil.NextBookingRef(), UserID: memberUser.ID, EventID: evNoEnd.ID, Seats: 1,
		UnitPriceKes: 1000, TotalKes: 1000,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: memberUser.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create bkgOther: %v", err)
	}
	if _, err := database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID: bkgOther.ID, Status: "confirmed", PaidKes: 1000,
	}); err != nil {
		t.Fatalf("confirm bkgOther: %v", err)
	}
	codeOther := fmt.Sprintf("KSA1:OTHER%022d", time.Now().UnixNano())
	tOther, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{BookingID: bkgOther.ID, SeatNo: 1, Code: codeOther})
	if err != nil {
		t.Fatalf("create tOther: %v", err)
	}

	withUser := func(r *http.Request, u gen.User) *http.Request {
		return r.WithContext(context.WithValue(r.Context(), httpx.UserKey, &httpx.UserContext{
			ID: u.ID, Role: u.Role, Email: u.Email, FullName: u.FullName,
		}))
	}

	// 1. ShowScannerPage for admin: includes evActive & evNoEnd, excludes evFar & evEnded; includes CSP-Report-Only, jsQR, X-CSRF-Token, checkInManual
	mux := http.NewServeMux()
	mux.HandleFunc("GET /staff/scan", h.ShowScannerPage)
	mux.HandleFunc("POST /staff/checkin", h.CheckIn)
	mux.HandleFunc("POST /staff/checkin-ticket", h.CheckInByTicketID)
	mux.HandleFunc("POST /staff/undo-checkin", h.UndoCheckIn)
	mux.HandleFunc("GET /staff/search", h.SearchTickets)
	wrapped := httpx.SecurityHeaders(false)(httpx.CSRF(false)(mux))

	recAdminPage := httptest.NewRecorder()
	wrapped.ServeHTTP(recAdminPage, withUser(httptest.NewRequest("GET", "/staff/scan", nil), adminUser))
	if recAdminPage.Code != http.StatusOK {
		t.Fatalf("admin scan page expected 200, got %d", recAdminPage.Code)
	}
	if csp := recAdminPage.Header().Get("Content-Security-Policy-Report-Only"); csp == "" {
		t.Errorf("expected Content-Security-Policy-Report-Only header")
	}
	pageBody := recAdminPage.Body.String()
	for _, want := range []string{
		evActive.ID.String(), evNoEnd.ID.String(),
		"/static/js/jsQR.min.js", "X-CSRF-Token", "checkInManual", "undoCheckIn",
	} {
		if !strings.Contains(pageBody, want) {
			t.Errorf("scan page missing %q", want)
		}
	}
	for _, forbid := range []string{evFar.ID.String(), evEnded.ID.String(), `innerHTML`, `msg.innerText = data.holder + " &bull;"`} {
		if strings.Contains(pageBody, forbid) {
			t.Errorf("scan page must NOT contain %q", forbid)
		}
	}

	// Grab CSRF cookie & token for POSTs
	var csrfCookie *http.Cookie
	for _, c := range recAdminPage.Result().Cookies() {
		if c.Name == "ksa_csrf" {
			csrfCookie = c
		}
	}
	if csrfCookie == nil || csrfCookie.Value == "" {
		t.Fatalf("expected ksa_csrf cookie on GET /staff/scan")
	}

	// Staff dropdown only sees assigned evActive, NOT evNoEnd
	recStaffPage := httptest.NewRecorder()
	wrapped.ServeHTTP(recStaffPage, withUser(httptest.NewRequest("GET", "/staff/scan", nil), staffAssigned))
	if !strings.Contains(recStaffPage.Body.String(), evActive.ID.String()) || strings.Contains(recStaffPage.Body.String(), evNoEnd.ID.String()) {
		t.Errorf("staff dropdown should only include assigned active events")
	}

	postJSON := func(path string, body any, u gen.User, sendCSRF bool) *httptest.ResponseRecorder {
		b, _ := json.Marshal(body)
		req := withUser(httptest.NewRequest("POST", path, bytes.NewReader(b)), u)
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(csrfCookie)
		if sendCSRF {
			req.Header.Set("X-CSRF-Token", csrfCookie.Value)
		}
		rec := httptest.NewRecorder()
		wrapped.ServeHTTP(rec, req)
		return rec
	}

	// 2. Missing X-CSRF-Token is rejected with 403
	recNoCSRF := postJSON("/staff/checkin", map[string]string{"code": code1, "event_id": evActive.ID.String()}, staffAssigned, false)
	if recNoCSRF.Code != http.StatusForbidden {
		t.Errorf("expected 403 without CSRF header, got %d", recNoCSRF.Code)
	}

	// 3. CheckIn for wrong event returns wrong_event and does NOT check in
	recWrongEv := postJSON("/staff/checkin", map[string]string{"code": codeOther, "event_id": evActive.ID.String()}, adminUser, true)
	if recWrongEv.Code != http.StatusOK || !strings.Contains(recWrongEv.Body.String(), `"wrong_event"`) {
		t.Errorf("expected wrong_event for ticket from another event, got %d: %s", recWrongEv.Code, recWrongEv.Body.String())
	}
	gotOther, _ := database.Queries.GetTicketByID(ctx, tOther.ID)
	if gotOther.CheckedInAt.Valid {
		t.Errorf("wrong-event ticket must NOT be checked in")
	}

	// 4. Valid QR CheckIn succeeds with X-CSRF-Token
	recValidQR := postJSON("/staff/checkin", map[string]string{"code": code1, "event_id": evActive.ID.String()}, staffAssigned, true)
	if recValidQR.Code != http.StatusOK || !strings.Contains(recValidQR.Body.String(), `"valid"`) {
		t.Fatalf("expected valid QR check-in, got %d: %s", recValidQR.Code, recValidQR.Body.String())
	}

	// 5. Duplicate QR CheckIn returns already_used with Nairobi date + time
	recDupQR := postJSON("/staff/checkin", map[string]string{"code": code1, "event_id": evActive.ID.String()}, staffAssigned, true)
	if !strings.Contains(recDupQR.Body.String(), `"already_used"`) || !strings.Contains(recDupQR.Body.String(), time.Now().Format("2006")) {
		t.Errorf("expected already_used with Nairobi date & time, got: %s", recDupQR.Body.String())
	}

	// 6. Manual check-in by ticket ID succeeds for t2 and rejects wrong event
	recManualWrong := postJSON("/staff/checkin-ticket", map[string]string{"ticket_id": tOther.ID.String(), "event_id": evActive.ID.String()}, staffAssigned, true)
	if !strings.Contains(recManualWrong.Body.String(), `"wrong_event"`) {
		t.Errorf("expected manual wrong_event, got: %s", recManualWrong.Body.String())
	}
	recManualOK := postJSON("/staff/checkin-ticket", map[string]string{"ticket_id": t2.ID.String(), "event_id": evActive.ID.String()}, staffAssigned, true)
	if recManualOK.Code != http.StatusOK || !strings.Contains(recManualOK.Body.String(), `"valid"`) {
		t.Fatalf("expected valid manual check-in, got %d: %s", recManualOK.Code, recManualOK.Body.String())
	}

	// 7. GET /staff/search authorization: member 403, unassigned staff 403, assigned staff 200, admin 200
	for _, tc := range []struct {
		name string
		u    gen.User
		code int
	}{
		{"member", memberUser, http.StatusForbidden},
		{"unassigned staff", staffUnassigned, http.StatusForbidden},
		{"assigned staff", staffAssigned, http.StatusOK},
		{"admin", adminUser, http.StatusOK},
	} {
		rec := httptest.NewRecorder()
		wrapped.ServeHTTP(rec, withUser(httptest.NewRequest("GET", "/staff/search?event_id="+evActive.ID.String()+"&q="+refActive, nil), tc.u))
		if rec.Code != tc.code {
			t.Errorf("search as %s: expected %d, got %d", tc.name, tc.code, rec.Code)
		}
	}

	// 8. Admin-only undo check-in: staff refused 403, admin succeeds & clears checked_in_at
	recUndoStaff := postJSON("/staff/undo-checkin", map[string]string{"ticket_id": t1.ID.String(), "event_id": evActive.ID.String()}, staffAssigned, true)
	if recUndoStaff.Code != http.StatusForbidden {
		t.Errorf("expected 403 when staff attempts undo, got %d", recUndoStaff.Code)
	}
	recUndoAdmin := postJSON("/staff/undo-checkin", map[string]string{"ticket_id": t1.ID.String(), "event_id": evActive.ID.String()}, adminUser, true)
	if recUndoAdmin.Code != http.StatusOK || !strings.Contains(recUndoAdmin.Body.String(), `"undone"`) {
		t.Fatalf("expected 200 undone for admin, got %d: %s", recUndoAdmin.Code, recUndoAdmin.Body.String())
	}
	gotT1, _ := database.Queries.GetTicketByID(ctx, t1.ID)
	if gotT1.CheckedInAt.Valid {
		t.Errorf("expected checked_in_at cleared after undo")
	}
}


func TestScanner_Diagnostics_PhotoInput_BackupDecoder_And_StaticJS(t *testing.T) {
	database := testutil.ConnectTestDB(t)
	ctx := context.Background()
	engine := getTestEngine(t)
	h := tickets.NewHandler(database, engine, audit.NewService(database.Queries))

	p := testutil.NextPhone()
	adminUser, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: testutil.NextEmail("scandiag"), PasswordHash: "hash", FullName: "Diag Admin",
		Phone: &p, Role: "admin", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}

	req := httptest.NewRequest("GET", "/staff/scan", nil)
	req = req.WithContext(context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID: adminUser.ID, Role: "admin", Email: adminUser.Email, FullName: adminUser.FullName,
	}))
	rec := httptest.NewRecorder()
	h.ShowScannerPage(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`<details id="scanner-diagnostics"`,
		`Scanner info`,
		`id="qr-photo-input" accept="image/*"`,
		`Using backup decoder`,
		`X-CSRF-Token`,
		`/static/js/jsQR.min.js`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("scan page missing %q", want)
		}
	}
	if strings.Contains(body, `<details id="scanner-diagnostics" open`) {
		t.Errorf("diagnostics <details> must be closed by default")
	}

	// Verify /static/js/jsQR.min.js is served with 200 and a JavaScript Content-Type.
	staticHandler := http.StripPrefix("/static/", http.FileServer(http.Dir("../web/static")))
	recJS := httptest.NewRecorder()
	staticHandler.ServeHTTP(recJS, httptest.NewRequest("GET", "/static/js/jsQR.min.js", nil))
	if recJS.Code != http.StatusOK {
		t.Fatalf("expected 200 serving jsQR.min.js, got %d", recJS.Code)
	}
	if ct := strings.ToLower(recJS.Header().Get("Content-Type")); !strings.Contains(ct, "javascript") {
		t.Errorf("expected JavaScript Content-Type for jsQR.min.js, got %q", ct)
	}
}


func TestSearchTickets_JSONSnakeCaseKeysMatchTemplate(t *testing.T) {
	database := testutil.ConnectTestDB(t)
	ctx := context.Background()
	engine := getTestEngine(t)
	h := tickets.NewHandler(database, engine, audit.NewService(database.Queries))

	mkUser := func(role, prefix string) gen.User {
		p := testutil.NextPhone()
		u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
			Email: testutil.NextEmail(prefix), PasswordHash: "hash", FullName: "Jane Searcher",
			Phone: &p, Role: role, TermsAcceptedAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("create %s: %v", role, err)
		}
		return u
	}

	adminUser := mkUser("admin", "jsnadm")
	memberUser := mkUser("member", "jsnmem")

	ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "JSON Key Event", Slug: testutil.NextSlug("json-key"), Category: "social",
		StartsAt: time.Now().Add(2 * time.Hour), LocationName: "Dunga", MeetingPoint: "Pier",
		PriceKes: 1500, Capacity: 20, Status: "published",
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	ref := testutil.NextBookingRef()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: ref, UserID: memberUser.ID, EventID: ev.ID, Seats: 1,
		UnitPriceKes: 1500, TotalKes: 1500,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: memberUser.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}
	if _, err := database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID: bkg.ID, Status: "confirmed", PaidKes: 1500,
	}); err != nil {
		t.Fatalf("confirm booking: %v", err)
	}
	if _, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{
		BookingID: bkg.ID, SeatNo: 1, Code: fmt.Sprintf("KSA1:JSONKEY%020d", time.Now().UnixNano()),
	}); err != nil {
		t.Fatalf("create ticket: %v", err)
	}

	req := httptest.NewRequest("GET", "/staff/search?event_id="+ev.ID.String()+"&q="+ref, nil)
	req = req.WithContext(context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID: adminUser.ID, Role: "admin", Email: adminUser.Email, FullName: adminUser.FullName,
	}))
	rec := httptest.NewRecorder()
	h.SearchTickets(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var rows []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode json: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected 1 row, got %d (%s)", len(rows), rec.Body.String())
	}
	row := rows[0]
	for _, key := range []string{"id", "holder", "seat_no", "reference", "phone_last3", "checked_in_at"} {
		if _, ok := row[key]; !ok {
			t.Errorf("missing expected snake_case JSON key %q in %v", key, row)
		}
	}
	for _, nonEmpty := range []string{"id", "holder", "reference", "phone_last3"} {
		if s, _ := row[nonEmpty].(string); s == "" {
			t.Errorf("expected non-empty string for key %q, got %v", nonEmpty, row[nonEmpty])
		}
	}
	if sn, ok := row["seat_no"].(float64); !ok || sn != 1 {
		t.Errorf("expected seat_no == 1, got %v", row["seat_no"])
	}
	if row["checked_in_at"] != nil {
		t.Errorf("expected checked_in_at == nil before check-in, got %v", row["checked_in_at"])
	}
}

func TestSearchTickets_MatchingAndFilters(t *testing.T) {
	database := testutil.ConnectTestDB(t)
	ctx := context.Background()
	engine := getTestEngine(t)
	h := tickets.NewHandler(database, engine, audit.NewService(database.Queries))

	mkUser := func(role, name, phone, prefix string) gen.User {
		u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
			Email: testutil.NextEmail(prefix), PasswordHash: "hash", FullName: name,
			Phone: &phone, Role: role, TermsAcceptedAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("create %s: %v", role, err)
		}
		return u
	}

	staffUser := mkUser("staff", "Gate Staff", testutil.NextPhone(), "srmstf")
	alicePhone := testutil.NextPhone()
	alice := mkUser("member", "Alice Ochieng", alicePhone, "srmalc")
	bob := mkUser("member", "Bob Otieno", testutil.NextPhone(), "srmbob")

	ev1, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Search Event 1", Slug: testutil.NextSlug("srch-ev1"), Category: "social",
		StartsAt: time.Now().Add(2 * time.Hour), LocationName: "Dunga", MeetingPoint: "Pier",
		PriceKes: 1500, Capacity: 100, Status: "published",
	})
	if err != nil {
		t.Fatalf("create ev1: %v", err)
	}
	ev2, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Search Event 2", Slug: testutil.NextSlug("srch-ev2"), Category: "social",
		StartsAt: time.Now().Add(2 * time.Hour), LocationName: "Dunga", MeetingPoint: "Pier",
		PriceKes: 1500, Capacity: 50, Status: "published",
	})
	if err != nil {
		t.Fatalf("create ev2: %v", err)
	}
	if err := database.Queries.AssignEventStaff(ctx, gen.AssignEventStaffParams{EventID: ev1.ID, UserID: staffUser.ID}); err != nil {
		t.Fatalf("assign staff: %v", err)
	}

	seedBooking := func(u gen.User, ev gen.Event, seats int16, status string, voidSeat2 bool) string {
		ref := testutil.NextBookingRef()
		bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
			Reference: ref, UserID: u.ID, EventID: ev.ID, Seats: seats,
			UnitPriceKes: 1500, TotalKes: int32(seats) * 1500,
			ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
			Plan:      "full", TermsVersion: u.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		})
		if err != nil {
			t.Fatalf("create booking: %v", err)
		}
		if status == "confirmed" {
			if _, err := database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
				ID: bkg.ID, Status: "confirmed", PaidKes: int32(seats) * 1500,
			}); err != nil {
				t.Fatalf("confirm booking: %v", err)
			}
		}
		for s := int16(1); s <= seats; s++ {
			tk, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{
				BookingID: bkg.ID, SeatNo: s, Code: fmt.Sprintf("KSA1:SRCH%03d%020d", s, time.Now().UnixNano()),
			})
			if err != nil {
				t.Fatalf("create ticket: %v", err)
			}
			if voidSeat2 && s == 2 {
				if _, err := database.Pool.Exec(ctx, "UPDATE tickets SET voided_at = NOW() WHERE id = $1", tk.ID); err != nil {
					t.Fatalf("void ticket: %v", err)
				}
			}
		}
		return ref
	}

	aliceRef := seedBooking(alice, ev1, 2, "confirmed", false)
	bobRef := seedBooking(bob, ev1, 2, "confirmed", true)
	unconfirmedRef := seedBooking(alice, ev1, 1, "pending_payment", false)
	otherEvRef := seedBooking(alice, ev2, 1, "confirmed", false)

	doSearch := func(q string) []map[string]any {
		req := httptest.NewRequest("GET", "/staff/search?event_id="+ev1.ID.String()+"&q="+url.QueryEscape(q), nil)
		req = req.WithContext(context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
			ID: staffUser.ID, Role: "staff", Email: staffUser.Email, FullName: staffUser.FullName,
		}))
		rec := httptest.NewRecorder()
		h.SearchTickets(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("search %q status %d: %s", q, rec.Code, rec.Body.String())
		}
		var rows []map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
			t.Fatalf("decode %q: %v", q, err)
		}
		return rows
	}

	// Minimum 2 chars
	if rows := doSearch("a"); len(rows) != 0 {
		t.Errorf("expected 0 rows for 1-char query, got %d", len(rows))
	}
	if rows := doSearch("   a  "); len(rows) != 0 {
		t.Errorf("expected 0 rows for trimmed 1-char query, got %d", len(rows))
	}

	// Booking ref with and without KSA- prefix, case-insensitive and trimmed
	if rows := doSearch("  " + strings.ToLower(aliceRef) + " "); len(rows) != 2 {
		t.Errorf("expected 2 rows for full ref %s, got %d", aliceRef, len(rows))
	}
	noPrefix := strings.TrimPrefix(aliceRef, "KSA-")
	if rows := doSearch(strings.ToLower(noPrefix)); len(rows) != 2 {
		t.Errorf("expected 2 rows for ref without prefix %s, got %d", noPrefix, len(rows))
	}

	// Ticket number <ref>-<n>
	rows := doSearch(aliceRef + "-2")
	if len(rows) != 1 || rows[0]["ticket_no"] != aliceRef+"-2" || rows[0]["total_seats"] != float64(2) {
		t.Errorf("expected ticket_no %s-2 with total_seats 2, got %v", aliceRef, rows)
	}

	// Partial holder name (case-insensitive)
	if rows := doSearch("ochien"); len(rows) != 2 {
		t.Errorf("expected 2 rows for partial name 'ochien', got %d", len(rows))
	}

	// Phone formats: 07xx, 7xx, 254xx, +254xx, last 4 digits; <4 digits does not match phone
	localNoZero := strings.TrimPrefix(alicePhone, "254")
	last4 := alicePhone[len(alicePhone)-4:]
	last3 := alicePhone[len(alicePhone)-3:]
	for _, pq := range []string{"0" + localNoZero, localNoZero, alicePhone, "+" + alicePhone, last4} {
		if rows := doSearch(pq); len(rows) != 2 {
			t.Errorf("expected 2 rows for phone query %q, got %d", pq, len(rows))
		}
	}
	if rows := doSearch(last3); len(rows) != 0 {
		t.Errorf("expected 0 rows for 3-digit phone query %q, got %d", last3, len(rows))
	}

	// Unconfirmed booking, voided ticket, and other event excluded
	if rows := doSearch(unconfirmedRef); len(rows) != 0 {
		t.Errorf("expected 0 rows for unconfirmed ref %s, got %d", unconfirmedRef, len(rows))
	}
	if rows := doSearch(otherEvRef); len(rows) != 0 {
		t.Errorf("expected 0 rows for other event ref %s, got %d", otherEvRef, len(rows))
	}
	if rows := doSearch(bobRef); len(rows) != 1 {
		t.Errorf("expected 1 non-voided row for bobRef %s, got %d", bobRef, len(rows))
	}

	// LIKE wildcards % and _ escaped
	for _, wq := range []string{"%%", "__", "%_%"} {
		if rows := doSearch(wq); len(rows) != 0 {
			t.Errorf("expected 0 rows for wildcard query %q, got %d", wq, len(rows))
		}
	}

	// Ordering by holder name ASC then slot ASC, and 20-result cap
	carol := mkUser("member", "Carol Achieng", testutil.NextPhone(), "srmcrl")
	seedBooking(carol, ev1, 8, "confirmed", false)
	seedBooking(carol, ev1, 8, "confirmed", false)
	seedBooking(carol, ev1, 6, "confirmed", false)
	capRows := doSearch("Carol Achieng")
	if len(capRows) != 20 {
		t.Fatalf("expected 20-result cap for Carol, got %d", len(capRows))
	}
	for i := 1; i < len(capRows); i++ {
		prev := capRows[i-1]["seat_no"].(float64)
		curr := capRows[i]["seat_no"].(float64)
		if prev > curr {
			t.Fatalf("expected non-decreasing seat_no order, got %v before %v", prev, curr)
		}
	}
}

func TestSearchTickets_ResultRowFieldsAndRender(t *testing.T) {
	database := testutil.ConnectTestDB(t)
	ctx := context.Background()
	engine := getTestEngine(t)
	h := tickets.NewHandler(database, engine, audit.NewService(database.Queries))

	p := testutil.NextPhone()
	adminUser, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: testutil.NextEmail("rowadm"), PasswordHash: "hash", FullName: "Row Admin",
		Phone: &p, Role: "admin", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	memberPhone := testutil.NextPhone()
	memberEmail := testutil.NextEmail("rowmem")
	memberUser, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: memberEmail, PasswordHash: "hash", FullName: "David Omondi",
		Phone: &memberPhone, Role: "member", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create member: %v", err)
	}
	ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Row Field Event", Slug: testutil.NextSlug("row-field"), Category: "social",
		StartsAt: time.Now().Add(2 * time.Hour), LocationName: "Dunga", MeetingPoint: "Pier",
		PriceKes: 1500, Capacity: 20, Status: "published",
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}
	ref := testutil.NextBookingRef()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: ref, UserID: memberUser.ID, EventID: ev.ID, Seats: 3,
		UnitPriceKes: 1500, TotalKes: 4500,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: memberUser.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}
	if _, err := database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID: bkg.ID, Status: "confirmed", PaidKes: 4500,
	}); err != nil {
		t.Fatalf("confirm booking: %v", err)
	}
	tk, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{
		BookingID: bkg.ID, SeatNo: 2, Code: fmt.Sprintf("KSA1:ROWFLDS%020d", time.Now().UnixNano()),
	})
	if err != nil {
		t.Fatalf("create ticket: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, "UPDATE tickets SET checked_in_at = NOW(), checked_in_by = $1 WHERE id = $2", adminUser.ID, tk.ID); err != nil {
		t.Fatalf("check in ticket: %v", err)
	}

	req := httptest.NewRequest("GET", "/staff/search?event_id="+ev.ID.String()+"&q="+ref, nil)
	req = req.WithContext(context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID: adminUser.ID, Role: "admin", Email: adminUser.Email, FullName: adminUser.FullName,
	}))
	rec := httptest.NewRecorder()
	h.SearchTickets(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	body := rec.Body.String()
	if strings.Contains(body, memberPhone) || strings.Contains(body, memberEmail) {
		t.Fatalf("response must not expose full phone or email: %s", body)
	}

	var rows []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode json: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected 1 row, got %d", len(rows))
	}
	r := rows[0]
	if r["total_seats"] != float64(3) || r["seat_no"] != float64(2) {
		t.Errorf("expected seat_no 2 and total_seats 3, got seat=%v total=%v", r["seat_no"], r["total_seats"])
	}
	if r["ticket_no"] != ref+"-2" {
		t.Errorf("expected ticket_no %s-2, got %v", ref, r["ticket_no"])
	}
	if wantLast3 := memberPhone[len(memberPhone)-3:]; r["phone_last3"] != wantLast3 {
		t.Errorf("expected phone_last3 %s, got %v", wantLast3, r["phone_last3"])
	}
	if ci, _ := r["checked_in_at"].(string); ci == "" {
		t.Errorf("expected non-empty checked_in_at, got %v", r["checked_in_at"])
	}

	// Render scanner page and check template JS uses textContent (not innerHTML) and slot/status wording
	pageReq := httptest.NewRequest("GET", "/staff/scan", nil)
	pageReq = pageReq.WithContext(context.WithValue(pageReq.Context(), httpx.UserKey, &httpx.UserContext{
		ID: adminUser.ID, Role: "admin", Email: adminUser.Email, FullName: adminUser.FullName,
	}))
	pageRec := httptest.NewRecorder()
	h.ShowScannerPage(pageRec, pageReq)
	if pageRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for scanner page, got %d", pageRec.Code)
	}
	html := pageRec.Body.String()
	if strings.Contains(html, "innerHTML") {
		t.Errorf("scanner page must not use innerHTML")
	}
	for _, want := range []string{
		"Slot ${t.seat_no} of ${t.total_seats}",
		"Scanned at ${t.checked_in_at}",
		"Not scanned",
		"ALREADY SCANNED",
		"EVENT ENDED",
		"btn-dismiss-hud",
		"navigator.vibrate",
		"let starting = false",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("scanner page missing expected snippet %q", want)
		}
	}
	// Camera status bug fixes (Item 4)
	for _, want := range []string{
		"stream.active",
		"playErr.name === 'AbortError'",
		"!video.paused && !video.ended && video.readyState >= 2",
		`document.getElementById('btn-camera').textContent = "Start Camera"`,
		"NotAllowedError",
		"NotFoundError",
		"NotReadableError",
		"scanner-diagnostics",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("scanner page missing expected camera snippet %q", want)
		}
	}
}

func TestScanner_EventEnded_And_AlreadyUsedDetails(t *testing.T) {
	database := testutil.ConnectTestDB(t)
	ctx := context.Background()
	engine := getTestEngine(t)
	h := tickets.NewHandler(database, engine, audit.NewService(database.Queries))

	mkUser := func(role, name, prefix string) gen.User {
		p := testutil.NextPhone()
		u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
			Email: testutil.NextEmail(prefix), PasswordHash: "hash", FullName: name,
			Phone: &p, Role: role, TermsAcceptedAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("create %s: %v", role, err)
		}
		return u
	}
	staffUser := mkUser("staff", "Grace Wanjiku", "scnstf")
	memberUser := mkUser("member", "Peter Kamau", "scnmem")

	// 1. Ended event -> CheckIn and CheckInByTicketID return event_ended and do NOT check in
	endedEv, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Ended Scanner Event", Slug: testutil.NextSlug("scn-end"), Category: "social",
		StartsAt: time.Now().Add(-30 * time.Hour), LocationName: "Dunga", MeetingPoint: "Pier",
		PriceKes: 1000, Capacity: 10, Status: "published",
	})
	if err != nil {
		t.Fatalf("create ended event: %v", err)
	}
	_ = database.Queries.AssignEventStaff(ctx, gen.AssignEventStaffParams{EventID: endedEv.ID, UserID: staffUser.ID})
	endRef := testutil.NextBookingRef()
	endBkg, _ := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: endRef, UserID: memberUser.ID, EventID: endedEv.ID, Seats: 1,
		UnitPriceKes: 1000, TotalKes: 1000,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: memberUser.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	_, _ = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{ID: endBkg.ID, Status: "confirmed", PaidKes: 1000})
	endCode := fmt.Sprintf("KSA1:SCNENDS%020d", time.Now().UnixNano())
	endTk, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{BookingID: endBkg.ID, SeatNo: 1, Code: endCode})
	if err != nil {
		t.Fatalf("create end ticket: %v", err)
	}

	reqEnd := httptest.NewRequest("POST", "/staff/checkin", strings.NewReader(fmt.Sprintf(`{"code":%q,"event_id":%q}`, endCode, endedEv.ID.String())))
	reqEnd = reqEnd.WithContext(context.WithValue(reqEnd.Context(), httpx.UserKey, &httpx.UserContext{ID: staffUser.ID, Role: "staff"}))
	recEnd := httptest.NewRecorder()
	h.CheckIn(recEnd, reqEnd)
	if recEnd.Code != http.StatusOK || !strings.Contains(recEnd.Body.String(), `"event_ended"`) {
		t.Fatalf("expected 200 event_ended on QR check-in, got %d: %s", recEnd.Code, recEnd.Body.String())
	}

	reqEndManual := httptest.NewRequest("POST", "/staff/checkin-ticket", strings.NewReader(fmt.Sprintf(`{"ticket_id":%q,"event_id":%q}`, endTk.ID.String(), endedEv.ID.String())))
	reqEndManual = reqEndManual.WithContext(context.WithValue(reqEndManual.Context(), httpx.UserKey, &httpx.UserContext{ID: staffUser.ID, Role: "staff"}))
	recEndManual := httptest.NewRecorder()
	h.CheckInByTicketID(recEndManual, reqEndManual)
	if recEndManual.Code != http.StatusOK || !strings.Contains(recEndManual.Body.String(), `"event_ended"`) {
		t.Fatalf("expected 200 event_ended on manual check-in, got %d: %s", recEndManual.Code, recEndManual.Body.String())
	}
	if gotTk, _ := database.Queries.GetTicketByID(ctx, endTk.ID); gotTk.CheckedInAt.Valid {
		t.Fatalf("ended event ticket must not be checked in")
	}

	// 2. Active event -> second scan returns already_used with holder, Slot n of N, event_name, checked_in_at, checked_in_by (first name)
	actEv, _ := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Active Scanner Event", Slug: testutil.NextSlug("scn-act"), Category: "social",
		StartsAt: time.Now().Add(-1 * time.Hour), LocationName: "Dunga", MeetingPoint: "Pier",
		PriceKes: 1000, Capacity: 10, Status: "published",
	})
	_ = database.Queries.AssignEventStaff(ctx, gen.AssignEventStaffParams{EventID: actEv.ID, UserID: staffUser.ID})
	actRef := testutil.NextBookingRef()
	actBkg, _ := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: actRef, UserID: memberUser.ID, EventID: actEv.ID, Seats: 2,
		UnitPriceKes: 1000, TotalKes: 2000,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: memberUser.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	_, _ = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{ID: actBkg.ID, Status: "confirmed", PaidKes: 2000})
	actCode := fmt.Sprintf("KSA1:SCNACTS%020d", time.Now().UnixNano())
	if _, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{BookingID: actBkg.ID, SeatNo: 1, Code: actCode}); err != nil {
		t.Fatalf("create act ticket: %v", err)
	}

	scanBody := fmt.Sprintf(`{"code":%q,"event_id":%q}`, actCode, actEv.ID.String())
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest("POST", "/staff/checkin", strings.NewReader(scanBody))
		req = req.WithContext(context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{ID: staffUser.ID, Role: "staff"}))
		rec := httptest.NewRecorder()
		h.CheckIn(rec, req)
		if i == 1 {
			var resp map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode already_used: %v", err)
			}
			if resp["result"] != "already_used" {
				t.Fatalf("expected already_used, got %v", resp["result"])
			}
			if resp["holder"] != "Peter Kamau" || resp["seat"] != "Slot 1 of 2" || resp["event_name"] != "Active Scanner Event" || resp["checked_in_by"] != "Grace" {
				t.Errorf("unexpected already_used fields: %v", resp)
			}
			if ci, _ := resp["checked_in_at"].(string); ci == "" {
				t.Errorf("expected non-empty checked_in_at, got %v", resp)
			}
		}
	}
}

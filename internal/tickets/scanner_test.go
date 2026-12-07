package tickets_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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

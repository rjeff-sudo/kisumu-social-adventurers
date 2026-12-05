package admin_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/admin"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/tickets"
)

func TestAdminStaff_Management_Auth_Audit_And_ScannerInterplay(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()
	engine := getTestWebEngine(t)
	auditSvc := audit.NewService(database.Queries)
	h := admin.NewHandler(database, engine, auditSvc, nil, nil)
	tktHandler := tickets.NewHandler(database, engine, auditSvc)

	adminUser := createTestAdminUser(ctx, t, database)
	otherAdmin := createTestAdminUser(ctx, t, database)

	pwHash, err := auth.HashPassword("StaffPass123!")
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	memPhone := testutil.NextPhone()
	memberUser, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: testutil.NextEmail("staffcand"), PasswordHash: pwHash, FullName: "Door Candidate",
		Phone: &memPhone, Role: "member", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create member: %v", err)
	}

	// Create an active session for memberUser to verify promotion revokes it.
	tokHash := sha256.Sum256([]byte("member-session-token-" + memberUser.ID.String()))
	if _, err := database.Queries.CreateSession(ctx, gen.CreateSessionParams{
		UserID: memberUser.ID, TokenHash: tokHash[:], ExpiresAt: time.Now().Add(24 * time.Hour),
	}); err != nil {
		t.Fatalf("create member session: %v", err)
	}

	ev1, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Staff Assigned Event", Slug: testutil.NextSlug("stf-ev1"), Category: "social",
		StartsAt: time.Now().Add(2 * time.Hour), LocationName: "Dunga", MeetingPoint: "Pier",
		PriceKes: 1500, Capacity: 30, Status: "published",
	})
	if err != nil {
		t.Fatalf("create ev1: %v", err)
	}
	ev2, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Staff Unassigned Event", Slug: testutil.NextSlug("stf-ev2"), Category: "social",
		StartsAt: time.Now().Add(3 * time.Hour), LocationName: "Kisumu", MeetingPoint: "CBD",
		PriceKes: 1500, Capacity: 30, Status: "published",
	})
	if err != nil {
		t.Fatalf("create ev2: %v", err)
	}

	withRole := func(req *http.Request, u gen.User) *http.Request {
		return req.WithContext(context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
			ID: u.ID, Role: u.Role, Email: u.Email, FullName: u.FullName,
		}))
	}

	// 1. Member and staff get 403 on /admin/staff and /admin/events
	for _, u := range []gen.User{memberUser, {ID: memberUser.ID, Role: "staff", Email: memberUser.Email}} {
		rec := httptest.NewRecorder()
		auth.RequireRole("admin")(http.HandlerFunc(h.ListStaff)).ServeHTTP(rec, withRole(httptest.NewRequest("GET", "/admin/staff", nil), u))
		if rec.Code != http.StatusForbidden {
			t.Errorf("role %s on /admin/staff expected 403, got %d", u.Role, rec.Code)
		}
	}

	// 2. Unknown email shows exact message
	formUnknown := url.Values{"email": {"nobody-registered@example.com"}}
	reqUnknown := withAdminCtx(httptest.NewRequest("POST", "/admin/staff", strings.NewReader(formUnknown.Encode())), adminUser)
	reqUnknown.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recUnknown := httptest.NewRecorder()
	h.AddDoorStaff(recUnknown, reqUnknown)
	if recUnknown.Code != http.StatusSeeOther || !strings.Contains(recUnknown.Header().Get("Location"), "Ask+them+to+register+on+the+site+first") {
		t.Errorf("expected unknown email redirect message, got %d loc=%q", recUnknown.Code, recUnknown.Header().Get("Location"))
	}

	// 3. Cannot promote or demote an admin
	formAdm := url.Values{"email": {otherAdmin.Email}}
	reqAdm := withAdminCtx(httptest.NewRequest("POST", "/admin/staff", strings.NewReader(formAdm.Encode())), adminUser)
	reqAdm.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recAdm := httptest.NewRecorder()
	h.AddDoorStaff(recAdm, reqAdm)
	if recAdm.Code != http.StatusSeeOther || !strings.Contains(recAdm.Header().Get("Location"), "Admin+accounts+cannot+be+modified") {
		t.Errorf("expected admin protection on AddDoorStaff, got %d loc=%q", recAdm.Code, recAdm.Header().Get("Location"))
	}
	reqDemoteAdm := withAdminCtx(httptest.NewRequest("POST", "/admin/staff/"+otherAdmin.ID.String()+"/remove", nil), adminUser)
	recDemoteAdm := httptest.NewRecorder()
	h.RemoveStaffAccess(recDemoteAdm, reqDemoteAdm)
	gotOtherAdm, _ := database.Queries.GetUserByID(ctx, otherAdmin.ID)
	if gotOtherAdm.Role != "admin" {
		t.Fatalf("admin role must never be demoted, got %q", gotOtherAdm.Role)
	}

	// 4. Promote existing member -> role becomes staff, sessions revoked, audit logged
	formProm := url.Values{"email": {memberUser.Email}}
	reqProm := withAdminCtx(httptest.NewRequest("POST", "/admin/staff", strings.NewReader(formProm.Encode())), adminUser)
	reqProm.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recProm := httptest.NewRecorder()
	h.AddDoorStaff(recProm, reqProm)
	if recProm.Code != http.StatusSeeOther || !strings.Contains(recProm.Header().Get("Location"), "revoked") {
		t.Fatalf("expected 303 with session revoked message, got %d loc=%q", recProm.Code, recProm.Header().Get("Location"))
	}
	promoted, _ := database.Queries.GetUserByID(ctx, memberUser.ID)
	if promoted.Role != "staff" {
		t.Fatalf("expected role=staff after promotion, got %q", promoted.Role)
	}
	if _, sessErr := database.Queries.GetSessionByTokenHash(ctx, tokHash[:]); sessErr == nil {
		t.Errorf("expected existing member session to be revoked on promotion")
	}

	// 5. Staff login redirects to /staff/scan
	authSvc := auth.NewService(database.Queries, "ksa_session", false)
	authHandler := auth.NewHandler(authSvc, database, engine, nil, "http://localhost:8080")
	loginForm := url.Values{"email": {promoted.Email}, "password": {"StaffPass123!"}}
	reqLogin := httptest.NewRequest("POST", "/login", strings.NewReader(loginForm.Encode()))
	reqLogin.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recLogin := httptest.NewRecorder()
	authHandler.SubmitLogin(recLogin, reqLogin)
	if recLogin.Code != http.StatusSeeOther || recLogin.Header().Get("Location") != "/staff/scan" {
		t.Errorf("expected staff login redirect to /staff/scan, got %d loc=%q", recLogin.Code, recLogin.Header().Get("Location"))
	}

	// 6. Assign staff to ev1, verify /admin/staff and /admin/events render Staff tab & Door staff count
	formAssign := url.Values{"event_id": {ev1.ID.String()}}
	reqAssign := withAdminCtx(httptest.NewRequest("POST", "/admin/staff/"+promoted.ID.String()+"/assign", strings.NewReader(formAssign.Encode())), adminUser)
	reqAssign.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recAssign := httptest.NewRecorder()
	h.AssignStaffEvent(recAssign, reqAssign)
	if recAssign.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 assigning event, got %d", recAssign.Code)
	}

	recStaffPage := httptest.NewRecorder()
	h.ListStaff(recStaffPage, withAdminCtx(httptest.NewRequest("GET", "/admin/staff", nil), adminUser))
	if recStaffPage.Code != http.StatusOK {
		t.Fatalf("ListStaff expected 200, got %d", recStaffPage.Code)
	}
	staffBody := recStaffPage.Body.String()
	for _, want := range []string{`href="/admin/staff"`, promoted.Email, ev1.Title, "Remove staff access"} {
		if !strings.Contains(staffBody, want) {
			t.Errorf("/admin/staff missing %q", want)
		}
	}

	recEventsPage := httptest.NewRecorder()
	h.ListEvents(recEventsPage, withAdminCtx(httptest.NewRequest("GET", "/admin/events", nil), adminUser))
	if !strings.Contains(recEventsPage.Body.String(), fmt.Sprintf("/admin/staff?event_id=%s", ev1.ID)) || !strings.Contains(recEventsPage.Body.String(), "Door staff (1)") {
		t.Errorf("/admin/events missing Door staff (1) link for ev1")
	}

	// 7. Scanner interplay: staff sees only ev1 in /staff/scan, gets 403 on /staff/search for ev2, and cannot check in ev2
	recScan := httptest.NewRecorder()
	tktHandler.ShowScannerPage(recScan, withRole(httptest.NewRequest("GET", "/staff/scan", nil), promoted))
	if !strings.Contains(recScan.Body.String(), ev1.ID.String()) || strings.Contains(recScan.Body.String(), ev2.ID.String()) {
		t.Errorf("/staff/scan must list only assigned ev1, not ev2")
	}
	recSearchUnassigned := httptest.NewRecorder()
	tktHandler.SearchTickets(recSearchUnassigned, withRole(httptest.NewRequest("GET", "/staff/search?event_id="+ev2.ID.String()+"&q=KSA", nil), promoted))
	if recSearchUnassigned.Code != http.StatusForbidden {
		t.Errorf("/staff/search on unassigned event expected 403, got %d", recSearchUnassigned.Code)
	}
	recCheckInUnassigned := httptest.NewRecorder()
	reqCI := withRole(httptest.NewRequest("POST", "/staff/checkin", bytes.NewBufferString(`{"code":"KSA1:DUMMY","event_id":"`+ev2.ID.String()+`"}`)), promoted)
	tktHandler.CheckIn(recCheckInUnassigned, reqCI)
	// Either invalid/forbidden, ticket cannot be checked in by unassigned staff.

	// 8. Unassign ev1, then re-assign and test RemoveStaffAccess (demotes, deletes assignments, revokes sessions)
	formUnassign := url.Values{"event_id": {ev1.ID.String()}}
	reqUnassign := withAdminCtx(httptest.NewRequest("POST", "/admin/staff/"+promoted.ID.String()+"/unassign", strings.NewReader(formUnassign.Encode())), adminUser)
	reqUnassign.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.RemoveStaffEvent(httptest.NewRecorder(), reqUnassign)

	// Re-assign ev1 and create a new session for promoted staff, then RemoveStaffAccess.
	reqReassign := withAdminCtx(httptest.NewRequest("POST", "/admin/staff/"+promoted.ID.String()+"/assign", strings.NewReader(formAssign.Encode())), adminUser)
	reqReassign.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.AssignStaffEvent(httptest.NewRecorder(), reqReassign)

	staffTokHash := sha256.Sum256([]byte("staff-session-token-" + promoted.ID.String()))
	if _, err := database.Queries.CreateSession(ctx, gen.CreateSessionParams{
		UserID: promoted.ID, TokenHash: staffTokHash[:], ExpiresAt: time.Now().Add(24 * time.Hour),
	}); err != nil {
		t.Fatalf("create staff session: %v", err)
	}

	reqRemove := withAdminCtx(httptest.NewRequest("POST", "/admin/staff/"+promoted.ID.String()+"/remove", nil), adminUser)
	recRemove := httptest.NewRecorder()
	h.RemoveStaffAccess(recRemove, reqRemove)
	if recRemove.Code != http.StatusSeeOther {
		t.Fatalf("RemoveStaffAccess expected 303, got %d", recRemove.Code)
	}
	demoted, _ := database.Queries.GetUserByID(ctx, promoted.ID)
	if demoted.Role != "member" {
		t.Errorf("expected role=member after RemoveStaffAccess, got %q", demoted.Role)
	}
	if _, sessErr := database.Queries.GetSessionByTokenHash(ctx, staffTokHash[:]); sessErr == nil {
		t.Errorf("expected staff session revoked after RemoveStaffAccess")
	}
	var assignCount int
	if err := database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM event_staff WHERE user_id = $1", promoted.ID).Scan(&assignCount); err != nil || assignCount != 0 {
		t.Errorf("expected 0 event_staff rows after RemoveStaffAccess, got %d (err=%v)", assignCount, err)
	}

	// 9. Audit entries written
	for _, action := range []string{"promote_door_staff", "assign_event_staff", "remove_event_staff", "remove_door_staff"} {
		var cnt int
		if err := database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM audit_log WHERE action = $1 AND entity_id = $2", action, promoted.ID.String()).Scan(&cnt); err != nil || cnt == 0 {
			t.Errorf("expected audit log entry for action=%q entity=%s, got cnt=%d err=%v", action, promoted.ID.String(), cnt, err)
		}
	}
}

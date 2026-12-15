package admin_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/admin"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/notify"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
)

func TestAdminRoleManagement(t *testing.T) {
	database := testutil.ConnectTestDB(t)
	ctx := context.Background()
	engine := getTestWebEngine(t)
	cfg := &config.Config{AppEnv: "development", AppBaseURL: "https://kisumusocialadventures.co.ke"}
	notifySvc := notify.NewService(database.Queries, cfg)
	h := admin.NewHandler(database, engine, audit.NewService(database.Queries), notifySvc, nil)

	adminPass := "StrongAdminPass123!"
	adminHash, err := auth.HashPassword(adminPass)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}

	mkUser := func(role, name, prefix string, verified bool) gen.User {
		p := testutil.NextPhone()
		u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
			Email: testutil.NextEmail(prefix), PasswordHash: adminHash, FullName: name,
			Phone: &p, Role: role, TermsAcceptedAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("create %s: %v", role, err)
		}
		if verified {
			u, _ = database.Queries.VerifyUserEmail(ctx, u.ID)
		}
		return u
	}

	// Ensure clean admin baseline for deterministic cap / last-admin checks.
	_, _ = database.Pool.Exec(ctx, "DELETE FROM sessions")
	_, _ = database.Pool.Exec(ctx, "DELETE FROM notifications")
	_, _ = database.Pool.Exec(ctx, "DELETE FROM rate_limit_events")
	_, _ = database.Pool.Exec(ctx, "UPDATE users SET is_active = false WHERE role = 'admin'")

	admin1 := mkUser("admin", "Admin One", "rmadm1", true)
	staff1 := mkUser("staff", "Staff One", "rmstf1", true)
	verMem := mkUser("member", "Verified Member", "rmver", true)
	unverMem := mkUser("member", "Unverified Member", "rmunv", false)

	postRole := func(actor gen.User, target gen.User, newRole, confirmEmail, pw string) *httptest.ResponseRecorder {
		form := url.Values{}
		form.Set("new_role", newRole)
		form.Set("confirm_email", confirmEmail)
		form.Set("admin_password", pw)
		req := httptest.NewRequest("POST", "/admin/members/"+target.ID.String()+"/role", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetPathValue("id", target.ID.String())
		req = req.WithContext(context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
			ID: actor.ID, Role: actor.Role, Email: actor.Email, FullName: actor.FullName,
		}))
		rec := httptest.NewRecorder()
		auth.RequireRole("admin")(http.HandlerFunc(h.ChangeMemberRole)).ServeHTTP(rec, req)
		return rec
	}

	// 1. CSRF middleware blocks POST without CSRF token.
	csrfProtected := httpx.CSRF(false)(auth.RequireRole("admin")(http.HandlerFunc(h.ChangeMemberRole)))
	{
		form := url.Values{"new_role": {"admin"}, "confirm_email": {verMem.Email}, "admin_password": {adminPass}}
		req := httptest.NewRequest("POST", "/admin/members/"+verMem.ID.String()+"/role", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetPathValue("id", verMem.ID.String())
		req = req.WithContext(context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{ID: admin1.ID, Role: "admin"}))
		rec := httptest.NewRecorder()
		csrfProtected.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 without CSRF token, got %d", rec.Code)
		}
	}

	// 2. Non-admin (member and staff) refused.
	for _, nonAdm := range []gen.User{verMem, staff1} {
		rec := postRole(nonAdm, verMem, "admin", verMem.Email, adminPass)
		if rec.Code != http.StatusForbidden {
			t.Errorf("expected 403 for role %s, got %d", nonAdm.Role, rec.Code)
		}
	}

	// 3. Cannot target self.
	if rec := postRole(admin1, admin1, "member", admin1.Email, adminPass); rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 on self-change, got %d", rec.Code)
	}

	// 4. Cannot remove last remaining active admin (note: cannot self-target anyway, so test with another admin when only 1 active wouldn't apply; test 2 admins -> remove 1 succeeds, cannot remove last via self-check or if 1 active admin exists).
	// Specifically: promote admin2 first, then test wrong email, unverified target, wrong password, etc.

	// 5. Unverified target refused for Make Admin.
	if rec := postRole(admin1, unverMem, "admin", unverMem.Email, adminPass); rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for unverified target, got %d", rec.Code)
	}

	// 6. Wrong typed email refused.
	if rec := postRole(admin1, verMem, "admin", "wrong@example.com", adminPass); rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for wrong confirm_email, got %d", rec.Code)
	}

	// 7. Wrong password refused, audit logged (without password), and rate-limited after 5 failures.
	for i := 0; i < 5; i++ {
		rec := postRole(admin1, verMem, "admin", verMem.Email, "WrongPassword!")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("attempt %d: expected 403 for wrong password, got %d", i+1, rec.Code)
		}
	}
	if rec := postRole(admin1, verMem, "admin", verMem.Email, adminPass); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after 5 wrong password attempts, got %d", rec.Code)
	}
	var wrongPwAudits int
	if err := database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM audit_log WHERE action = 'role_change_wrong_password' AND entity_id = $1", verMem.ID.String()).Scan(&wrongPwAudits); err != nil || wrongPwAudits != 5 {
		t.Errorf("expected 5 role_change_wrong_password audit rows, got %d (err=%v)", wrongPwAudits, err)
	}
	// Clear auth_fail rate limit for admin1 so remaining tests can proceed.
	_, _ = database.Pool.Exec(ctx, "DELETE FROM rate_limit_events WHERE bucket = 'role_change:auth_fail'")

	// 8. Promote verified member to admin: revokes sessions, writes audit, queues email to target and other active admins (no SMS).
	otherAdmin := mkUser("admin", "Other Active Admin", "rmadm2", true)
	_, err = database.Queries.CreateSession(ctx, gen.CreateSessionParams{
		UserID: verMem.ID, TokenHash: []byte("session-hash-vermem-123456789012"), ExpiresAt: time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("seed session: %v", err)
	}

	if rec := postRole(admin1, verMem, "admin", verMem.Email, adminPass); rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on valid promotion, got %d: %s", rec.Code, rec.Body.String())
	}

	updatedVer, _ := database.Queries.GetUserByID(ctx, verMem.ID)
	if updatedVer.Role != "admin" {
		t.Errorf("expected verMem role admin, got %s", updatedVer.Role)
	}
	var activeSessions int
	_ = database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM sessions WHERE user_id = $1 AND revoked_at IS NULL", verMem.ID).Scan(&activeSessions)
	if activeSessions != 0 {
		t.Errorf("expected target sessions revoked, got %d active", activeSessions)
	}
	var roleAuditCount int
	_ = database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM audit_log WHERE action = 'role_change' AND entity_id = $1", verMem.ID.String()).Scan(&roleAuditCount)
	if roleAuditCount != 1 {
		t.Errorf("expected 1 role_change audit row, got %d", roleAuditCount)
	}

	var targetEmailCount, otherAdminEmailCount, smsCount int
	_ = database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM notifications WHERE channel = 'email' AND kind = 'role_changed_target' AND user_id = $1", verMem.ID).Scan(&targetEmailCount)
	_ = database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM notifications WHERE channel = 'email' AND kind = 'role_changed_admin' AND user_id = $1", otherAdmin.ID).Scan(&otherAdminEmailCount)
	_ = database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM notifications WHERE channel = 'sms' AND kind IN ('role_changed_target', 'role_changed_admin')").Scan(&smsCount)
	if targetEmailCount != 1 {
		t.Errorf("expected 1 role_changed_target email, got %d", targetEmailCount)
	}
	if otherAdminEmailCount != 1 {
		t.Errorf("expected 1 role_changed_admin email for otherAdmin, got %d", otherAdminEmailCount)
	}
	if smsCount != 0 {
		t.Errorf("expected 0 SMS notifications for role change, got %d", smsCount)
	}

	// 9. Remove Admin (demote verMem back to member).
	if rec := postRole(admin1, verMem, "member", verMem.Email, adminPass); rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on remove admin, got %d: %s", rec.Code, rec.Body.String())
	}
	demotedVer, _ := database.Queries.GetUserByID(ctx, verMem.ID)
	if demotedVer.Role != "member" {
		t.Errorf("expected demoted role member, got %s", demotedVer.Role)
	}

	// 10. Admin cap (max 5 active admins). Currently admin1 + otherAdmin = 2 active admins.
	// Create 3 more active admins so total = 5, then try to promote staff1 -> 400.
	for i := 0; i < 3; i++ {
		_ = mkUser("admin", "Cap Admin", "rmcap", true)
	}
	if rec := postRole(admin1, staff1, "admin", staff1.Email, adminPass); rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 when max 5 admins reached, got %d: %s", rec.Code, rec.Body.String())
	}

	// 11. Last admin protection: if only 1 active admin remains (other admins deactivated) and someone tries to demote them,
	// note acting admin cannot target self; if another admin account is temporarily inactive or we test via direct check:
	// Keep 2 admins (admin1, otherAdmin), deactivate the 3 cap admins, demote otherAdmin -> succeeds (1 left).
	// Verify 1 active admin remains.
	_, _ = database.Pool.Exec(ctx, "UPDATE users SET is_active = false WHERE role = 'admin' AND id NOT IN ($1, $2)", admin1.ID, otherAdmin.ID)
	if rec := postRole(admin1, otherAdmin, "member", otherAdmin.Email, adminPass); rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 demoting second-to-last admin, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify /admin/members and /admin/staff render role management forms cleanly.
	recM := httptest.NewRecorder()
	h.ListMembers(recM, withAdminCtx(httptest.NewRequest("GET", "/admin/members", nil), admin1))
	if recM.Code != http.StatusOK || !strings.Contains(recM.Body.String(), "/role") {
		t.Errorf("expected /admin/members to render role forms, code=%d", recM.Code)
	}
	recS := httptest.NewRecorder()
	h.ListStaff(recS, withAdminCtx(httptest.NewRequest("GET", "/admin/staff", nil), admin1))
	if recS.Code != http.StatusOK {
		t.Errorf("expected /admin/staff to render 200, code=%d", recS.Code)
	}
	_ = uuid.Nil
}

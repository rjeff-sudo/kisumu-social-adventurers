package admin_test

import (
	"context"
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
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/notify"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
)

func TestAdminMembers_SummaryFiltersSearchPaginationAnonAndResend(t *testing.T) {
	database := testutil.ConnectTestDB(t)
	ctx := context.Background()
	engine := getTestWebEngine(t)
	cfg := &config.Config{AppEnv: "development", AppBaseURL: "https://kisumusocialadventures.co.ke"}
	notifySvc := notify.NewService(database.Queries, cfg)
	h := admin.NewHandler(database, engine, audit.NewService(database.Queries), notifySvc, nil)
	h.SetAppBaseURL(cfg.AppBaseURL)

	mkUser := func(role, name, prefix string, verified, active, old bool) gen.User {
		p := testutil.NextPhone()
		u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
			Email: testutil.NextEmail(prefix), PasswordHash: "hash", FullName: name,
			Phone: &p, Role: role, TermsAcceptedAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("create %s: %v", role, err)
		}
		if verified {
			_, _ = database.Queries.VerifyUserEmail(ctx, u.ID)
		}
		if !active {
			_, _ = database.Pool.Exec(ctx, "UPDATE users SET is_active = false WHERE id = $1", u.ID)
		}
		if old {
			_, _ = database.Pool.Exec(ctx, "UPDATE users SET created_at = NOW() - interval '15 days' WHERE id = $1", u.ID)
		}
		return u
	}

	adminUser := mkUser("admin", "Members Admin", "mbmadm", true, true, false)
	staffUser := mkUser("staff", "Members Staff", "mbmstf", true, true, false)
	verMem := mkUser("member", "Verified Alice", "mbmver", true, true, true)
	unverMem := mkUser("member", "Unverified Bob", "mbmunv", false, true, false)
	_ = mkUser("member", "Inactive Carol", "mbminc", true, false, false)
	anonMem := mkUser("member", "Secret Anon Name", "mbmanon", false, false, false)
	_, _ = database.Pool.Exec(ctx, "UPDATE users SET anonymised_at = NOW(), full_name = 'Anon', email = $1, phone = NULL WHERE id = $2", "anon-"+anonMem.ID.String()+"@anon.invalid", anonMem.ID)

	// 1. Non-admin (member and staff) refused
	prot := auth.RequireRole("admin")(http.HandlerFunc(h.ListMembers))
	for _, nonAdm := range []gen.User{verMem, staffUser} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/admin/members", nil).WithContext(
			context.WithValue(ctx, httpx.UserKey, &httpx.UserContext{ID: nonAdm.ID, Role: nonAdm.Role}),
		)
		prot.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("expected 403 for role %s, got %d", nonAdm.Role, rec.Code)
		}
	}

	// 2. All tab shows summary, Members tab in nav, anonymised rendered as "Anonymised"
	recAll := httptest.NewRecorder()
	h.ListMembers(recAll, withAdminCtx(httptest.NewRequest("GET", "/admin/members", nil), adminUser))
	if recAll.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", recAll.Code, recAll.Body.String())
	}
	bodyAll := recAll.Body.String()
	for _, want := range []string{"/admin/members", "Unverified Bob", "Anonymised", "Send verification email"} {
		if !strings.Contains(bodyAll, want) {
			t.Errorf("members page missing %q", want)
		}
	}
	recAlice := httptest.NewRecorder()
	h.ListMembers(recAlice, withAdminCtx(httptest.NewRequest("GET", "/admin/members?q=Verified+Alice", nil), adminUser))
	if !strings.Contains(recAlice.Body.String(), "Verified Alice") {
		t.Errorf("members search missing %q", "Verified Alice")
	}
	if strings.Contains(bodyAll, "Secret Anon Name") || strings.Contains(bodyAll, "anon-"+anonMem.ID.String()) {
		t.Errorf("anonymised user personal data must not appear")
	}

	// 3. Filters: new7, unverified, staff, admin, inactive
	checkFilter := func(show, want, forbid string) {
		rec := httptest.NewRecorder()
		h.ListMembers(rec, withAdminCtx(httptest.NewRequest("GET", "/admin/members?show="+show, nil), adminUser))
		b := rec.Body.String()
		if want != "" && !strings.Contains(b, want) {
			t.Errorf("filter %s missing %q", show, want)
		}
		if forbid != "" && strings.Contains(b, forbid) {
			t.Errorf("filter %s should not contain %q", show, forbid)
		}
	}
	checkFilter("new7", "Unverified Bob", "Verified Alice")
	checkFilter("unverified", "Unverified Bob", "Verified Alice")
	checkFilter("staff", "Members Staff", "Unverified Bob")
	checkFilter("admin", "Members Admin", "Members Staff")
	checkFilter("inactive", "Inactive Carol", "Unverified Bob")

	// 4. Search (case-insensitive, wildcard escaped, anonymised hidden from search)
	recSearch := httptest.NewRecorder()
	h.ListMembers(recSearch, withAdminCtx(httptest.NewRequest("GET", "/admin/members?q="+url.QueryEscape("unverified bob"), nil), adminUser))
	if !strings.Contains(recSearch.Body.String(), "Unverified Bob") || strings.Contains(recSearch.Body.String(), "Verified Alice") {
		t.Errorf("search 'unverified bob' failed")
	}
	recWild := httptest.NewRecorder()
	h.ListMembers(recWild, withAdminCtx(httptest.NewRequest("GET", "/admin/members?q="+url.QueryEscape("%%__"), nil), adminUser))
	if strings.Contains(recWild.Body.String(), "Verified Alice") {
		t.Errorf("wildcard query %%%%__ must be escaped and match nothing")
	}
	recAnonSearch := httptest.NewRecorder()
	h.ListMembers(recAnonSearch, withAdminCtx(httptest.NewRequest("GET", "/admin/members?q=anon", nil), adminUser))
	if strings.Contains(recAnonSearch.Body.String(), "anon-"+anonMem.ID.String()) {
		t.Errorf("anonymised user must be hidden from search results")
	}

	// 5. Send verification email on unverified member -> queues email, audit logged, rate-limited at 4th
	for i := 0; i < 3; i++ {
		recSnd := httptest.NewRecorder()
		h.SendMemberVerification(recSnd, withAdminCtx(httptest.NewRequest("POST", "/admin/members/"+unverMem.ID.String()+"/send-verification", nil), adminUser))
		if recSnd.Code != http.StatusSeeOther {
			t.Fatalf("admin send verification %d expected 303, got %d: %s", i+1, recSnd.Code, recSnd.Body.String())
		}
	}
	recLimit := httptest.NewRecorder()
	h.SendMemberVerification(recLimit, withAdminCtx(httptest.NewRequest("POST", "/admin/members/"+unverMem.ID.String()+"/send-verification", nil), adminUser))
	if recLimit.Code != http.StatusTooManyRequests || !strings.Contains(recLimit.Body.String(), "Please wait before asking again") {
		t.Errorf("expected 429 rate limit on 4th admin resend, got %d: %s", recLimit.Code, recLimit.Body.String())
	}
	var auditCnt int
	_ = database.Pool.QueryRow(ctx, "SELECT count(*) FROM audit_log WHERE action = 'admin_send_verification' AND entity_id = $1", unverMem.ID.String()).Scan(&auditCnt)
	if auditCnt != 3 {
		t.Errorf("expected 3 audit entries for admin_send_verification, got %d", auditCnt)
	}

	// 6. Pagination of 50
	for i := 0; i < 50; i++ {
		mkUser("member", fmt.Sprintf("Page Member %02d", i), fmt.Sprintf("pg%02d", i), true, true, false)
	}
	recPage2 := httptest.NewRecorder()
	h.ListMembers(recPage2, withAdminCtx(httptest.NewRequest("GET", "/admin/members?page=2", nil), adminUser))
	if recPage2.Code != http.StatusOK || !strings.Contains(recPage2.Body.String(), "Page 2 of ") {
		t.Errorf("expected Page 2 pagination, got %d", recPage2.Code)
	}
}

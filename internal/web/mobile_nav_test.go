package web_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

func TestMobileBottomNav_And_AccountMenu_ByRole(t *testing.T) {
	engine, err := web.NewEngine("templates", false)
	if err != nil {
		t.Fatalf("new engine: %v", err)
	}

	renderWithUser := func(page, activeNav string, user *httpx.UserContext) string {
		req := httptest.NewRequest("GET", "/", nil)
		if user != nil {
			req = req.WithContext(context.WithValue(req.Context(), httpx.UserKey, user))
		}
		rec := httptest.NewRecorder()
		engine.Render(rec, req, page, web.PageData{
			Title:     "Test",
			ActiveNav: activeNav,
			Data:      map[string]any{},
		})
		if rec.Code != 200 {
			t.Fatalf("render %s returned %d: %s", page, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	// 1. Logged out on home page: 5 bottom nav links, md:hidden, safe-area, 44px touch targets, no hamburger, Log in button
	anonHTML := renderWithUser("home", "home", nil)
	for _, want := range []string{
		`id="mobile-bottom-nav"`,
		`md:hidden`,
		`env(safe-area-inset-bottom)`,
		`min-h-[44px]`,
		`href="/" aria-label="Home"`,
		`href="/events" aria-label="Events"`,
		`href="/trips-and-lodges" aria-label="Trips & Lodges"`,
		`<span>Trips</span>`,
		`href="/gallery" aria-label="Gallery"`,
		`href="/support" aria-label="Support"`,
		`href="/login"`,
	} {
		if !strings.Contains(anonHTML, want) {
			t.Errorf("anon home HTML missing %q", want)
		}
	}
	for _, forbid := range []string{`Toggle Navigation Menu`, `id="mobile-drawer"`, `id="mobile-account-menu"`} {
		if strings.Contains(anonHTML, forbid) {
			t.Errorf("anon home HTML must NOT contain %q", forbid)
		}
	}

	// 2. Member role: My Account + Log out only
	memberHTML := renderWithUser("home", "home", &httpx.UserContext{ID: uuid.New(), Role: "member", FullName: "Mem"})
	if !strings.Contains(memberHTML, `id="mobile-account-menu"`) {
		t.Fatalf("expected #mobile-account-menu for logged-in member")
	}
	menuStart := strings.Index(memberHTML, `id="mobile-account-menu"`)
	menuEnd := strings.Index(memberHTML[menuStart:], `</header>`)
	memberMenu := memberHTML[menuStart : menuStart+menuEnd]
	if !strings.Contains(memberMenu, `href="/account"`) || !strings.Contains(memberMenu, `action="/logout"`) {
		t.Errorf("member mobile account menu missing My Account or Log out")
	}
	if strings.Contains(memberMenu, `href="/admin"`) || strings.Contains(memberMenu, `href="/staff/scan"`) {
		t.Errorf("member mobile account menu must NOT include Admin Portal or Staff Scanner")
	}

	// 3. Staff role: My Account + Staff Scanner + Log out (no Admin Portal)
	staffHTML := renderWithUser("home", "home", &httpx.UserContext{ID: uuid.New(), Role: "staff", FullName: "Stf"})
	sStart := strings.Index(staffHTML, `id="mobile-account-menu"`)
	sEnd := strings.Index(staffHTML[sStart:], `</header>`)
	staffMenu := staffHTML[sStart : sStart+sEnd]
	if !strings.Contains(staffMenu, `href="/staff/scan"`) || strings.Contains(staffMenu, `href="/admin"`) {
		t.Errorf("staff mobile account menu should have Staff Scanner and NOT Admin Portal")
	}

	// 4. Admin role: My Account + Admin Portal + Staff Scanner + Log out
	adminHTML := renderWithUser("home", "home", &httpx.UserContext{ID: uuid.New(), Role: "admin", FullName: "Adm"})
	aStart := strings.Index(adminHTML, `id="mobile-account-menu"`)
	aEnd := strings.Index(adminHTML[aStart:], `</header>`)
	adminMenu := adminHTML[aStart : aStart+aEnd]
	if !strings.Contains(adminMenu, `href="/admin"`) || !strings.Contains(adminMenu, `href="/staff/scan"`) {
		t.Errorf("admin mobile account menu should have both Admin Portal and Staff Scanner")
	}

	// 5. Staff scanner page (ActiveNav == "staff_scan"): bottom nav bar is hidden/omitted
	scanHTML := renderWithUser("staff/scan", "staff_scan", &httpx.UserContext{ID: uuid.New(), Role: "staff", FullName: "Stf"})
	if strings.Contains(scanHTML, `id="mobile-bottom-nav"`) {
		t.Errorf("staff scanner page must NOT render #mobile-bottom-nav")
	}
}

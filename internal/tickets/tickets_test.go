package tickets_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

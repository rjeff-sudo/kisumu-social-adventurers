package auth_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/booking"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/notify"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

func getAuthWebEngine(t *testing.T) *web.Engine {
	t.Helper()
	tmplDir := filepath.Join("..", "web", "templates")
	if _, err := os.Stat(tmplDir); os.IsNotExist(err) {
		tmplDir = filepath.Join("internal", "web", "templates")
	}
	engine, err := web.NewEngine(tmplDir, false)
	if err != nil {
		t.Fatalf("web engine: %v", err)
	}
	return engine
}

func TestEmailVerification_CoreFlowAndSecurity(t *testing.T) {
	database := testutil.ConnectTestDB(t)
	ctx := context.Background()
	engine := getAuthWebEngine(t)

	var logBuf bytes.Buffer
	oldDefault := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	defer slog.SetDefault(oldDefault)

	cfg := &config.Config{
		AppEnv:     "development",
		AppBaseURL: "https://kisumusocialadventures.co.ke",
	}
	notifySvc := notify.NewService(database.Queries, cfg)
	authSvc := auth.NewService(database.Queries, "ksa_session", false)
	h := auth.NewHandler(authSvc, database, engine, notifySvc, cfg.AppBaseURL)

	email := testutil.NextEmail("verifycore")
	phone := testutil.NextLocalPhone()
	regForm := url.Values{
		"full_name": {"<script>alert(1)</script> Tester"},
		"email":     {email},
		"phone":     {phone},
		"password":  {"StrongPass123!"},
		"terms":     {"on"},
	}
	reqReg := httptest.NewRequest("POST", "/register", strings.NewReader(regForm.Encode()))
	reqReg.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recReg := httptest.NewRecorder()
	h.SubmitRegister(recReg, reqReg)
	if recReg.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect after register, got %d: %s", recReg.Code, recReg.Body.String())
	}

	user, err := database.Queries.GetUserByEmail(ctx, email)
	if err != nil {
		t.Fatalf("load registered user: %v", err)
	}
	if user.EmailVerifiedAt.Valid {
		t.Fatalf("newly registered user must start unverified")
	}

	// Booking works for unverified user
	ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Unverified Bookable Event", Slug: testutil.NextSlug("unver-ev"), Category: "social",
		StartsAt: time.Now().Add(48 * time.Hour), LocationName: "Dunga", MeetingPoint: "Pier",
		PriceKes: 1500, Capacity: 10, Status: "published",
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}
	bkgSvc := booking.NewService(database)
	if _, err := bkgSvc.CreateHold(ctx, booking.CreateBookingParams{
		UserID: user.ID, EventSlug: ev.Slug, Seats: 1, AdultConfirmed: true, Plan: "full",
		TermsVersion: "v2.0", TermsAgreed: true,
	}); err != nil {
		t.Fatalf("booking must succeed for unverified user, got: %v", err)
	}

	// Exactly one verify_email email queued, no SMS
	var notifCount int
	var channel, payloadStr string
	if err := database.Pool.QueryRow(ctx,
		"SELECT count(*) FROM notifications WHERE user_id = $1 AND kind = 'verify_email'", user.ID,
	).Scan(&notifCount); err != nil || notifCount != 1 {
		t.Fatalf("expected 1 verify_email notification, got %d (err=%v)", notifCount, err)
	}
	if err := database.Pool.QueryRow(ctx,
		"SELECT channel, payload::text FROM notifications WHERE user_id = $1 AND kind = 'verify_email'", user.ID,
	).Scan(&channel, &payloadStr); err != nil {
		t.Fatalf("read verify_email notification: %v", err)
	}
	if channel != "email" {
		t.Errorf("expected email channel only, got %q", channel)
	}

	var payloadMap map[string]any
	if err := json.Unmarshal([]byte(payloadStr), &payloadMap); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	verifyURL, _ := payloadMap["verify_url"].(string)
	reTok := regexp.MustCompile(`token=([^&]+)`)
	m := reTok.FindStringSubmatch(verifyURL)
	if len(m) != 2 {
		t.Fatalf("expected verify_url with token, got %q", verifyURL)
	}
	rawToken := m[1]

	// Verify email template HTML escapes <script> and includes required text
	sub, txt, htmlBody, err := notify.RenderVerifyEmailForPreview(payloadMap)
	if err != nil {
		t.Fatalf("RenderVerifyEmailForPreview: %v", err)
	}
	if sub == "" || strings.Contains(htmlBody, "<script>") {
		t.Errorf("verify email HTML must escape script tags: %s", htmlBody)
	}
	for _, want := range []string{"This link expires in 48 hours", "If you did not create this account you can ignore this email"} {
		if !strings.Contains(htmlBody, want) || !strings.Contains(txt, want) {
			t.Errorf("verify email missing %q", want)
		}
	}

	// SanitizePath redacts query token
	san := httpx.SanitizePath("/verify-email?token=" + rawToken)
	if strings.Contains(san, rawToken) {
		t.Errorf("SanitizePath leaked token: %s", san)
	}

	// GET /verify-email?token=... does NOT consume token
	recGet := httptest.NewRecorder()
	h.ShowVerifyEmail(recGet, httptest.NewRequest("GET", "/verify-email?token="+url.QueryEscape(rawToken), nil))
	if recGet.Code != http.StatusOK || !strings.Contains(recGet.Body.String(), "Confirm my email") {
		t.Fatalf("GET /verify-email should render Confirm my email, got %d: %s", recGet.Code, recGet.Body.String())
	}
	uAfterGet, _ := database.Queries.GetUserByID(ctx, user.ID)
	if uAfterGet.EmailVerifiedAt.Valid {
		t.Fatalf("GET /verify-email must NOT verify or consume token")
	}

	// POST /verify-email consumes token and verifies user
	postVerify := func(tok string) string {
		f := url.Values{"token": {tok}}
		req := httptest.NewRequest("POST", "/verify-email", strings.NewReader(f.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.SubmitVerifyEmail(rec, req)
		return rec.Body.String()
	}
	okBody := postVerify(rawToken)
	if !strings.Contains(okBody, "Your email is verified") {
		t.Fatalf("expected 'Your email is verified', got: %s", okBody)
	}
	uVerified, _ := database.Queries.GetUserByID(ctx, user.ID)
	if !uVerified.EmailVerifiedAt.Valid {
		t.Fatalf("expected email_verified_at to be set after POST /verify-email")
	}

	// Reuse, tampered, and expired tokens all return identical generic error
	reuseBody := postVerify(rawToken)
	tamperBody := postVerify(rawToken + "tamper")

	expTok := "expired-test-token-" + testutil.NextBookingRef()
	expHash := sha256.Sum256([]byte(expTok))
	_, _ = database.Queries.CreateAuthToken(ctx, gen.CreateAuthTokenParams{
		UserID: user.ID, Purpose: "email_verify", TokenHash: expHash[:], ExpiresAt: time.Now().Add(-1 * time.Hour),
	})
	expBody := postVerify(expTok)

	for name, b := range map[string]string{"reuse": reuseBody, "tamper": tamperBody, "expired": expBody} {
		if !strings.Contains(b, "This link is invalid or has expired") {
			t.Errorf("%s case missing generic error: %s", name, b)
		}
	}

	// Ensure raw token never appeared in slog output
	if strings.Contains(logBuf.String(), rawToken) || strings.Contains(logBuf.String(), expTok) {
		t.Errorf("verification token leaked in logs!")
	}
	_ = audit.NewService
}

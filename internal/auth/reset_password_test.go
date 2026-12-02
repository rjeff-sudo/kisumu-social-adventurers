package auth_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/notify"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

func TestMain(m *testing.M) {
	os.Exit(testutil.RunTestMain(m, "auth"))
}

func getTestDB(t *testing.T) *db.DB {
	return testutil.ConnectTestDB(t)
}

func getTestEngine(t *testing.T) *web.Engine {
	tmplDir := filepath.Join("..", "web", "templates")
	if _, err := os.Stat(tmplDir); os.IsNotExist(err) {
		tmplDir = filepath.Join("internal", "web", "templates")
	}
	engine, err := web.NewEngine(tmplDir, false)
	if err != nil {
		t.Fatalf("failed to initialize template engine: %v", err)
	}
	return engine
}

func createTestUser(ctx context.Context, t *testing.T, database *db.DB) gen.User {
	t.Helper()
	email := testutil.NextEmail("testuser")
	phone := testutil.NextPhone()
	pwHash, _ := auth.HashPassword("InitialPassword123!")

	user, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email:        email,
		PasswordHash: pwHash,
		FullName:     "Test User",
		Phone:        &phone,
		Role:         "member",
	})
	if err != nil {
		t.Fatalf("create test user: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = database.Pool.Exec(cleanCtx, "DELETE FROM notifications WHERE user_id = $1 OR to_address = $2", user.ID, user.Email)
		_, _ = database.Pool.Exec(cleanCtx, "DELETE FROM users WHERE id = $1", user.ID)
	})
	return user
}

func TestForgotPassword_RateLimiting(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()
	engine := getTestEngine(t)

	cfg := &config.Config{AppBaseURL: "https://test.example.com", AppEnv: "development"}
	notifySvc := notify.NewService(database.Queries, cfg)
	authSvc := auth.NewService(database.Queries, "ksa_session", false)
	handler := auth.NewHandler(authSvc, database, engine, notifySvc, cfg.AppBaseURL)

	user := createTestUser(ctx, t, database)

	// Use unique test IP to avoid interference with other tests
	testIP := testutil.NextIP()

	// Send 5 forgot password requests
	for i := 0; i < 5; i++ {
		form := url.Values{"email": {user.Email}}
		req := httptest.NewRequest("POST", "/forgot-password", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("CF-Connecting-IP", testIP)
		rec := httptest.NewRecorder()

		handler.SubmitForgotPassword(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d expected 200 OK, got %d", i+1, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "Too many password reset requests") {
			t.Fatalf("request %d was unexpectedly rate limited", i+1)
		}
	}

	// 6th request from same IP must be rate limited
	form6 := url.Values{"email": {user.Email}}
	req6 := httptest.NewRequest("POST", "/forgot-password", strings.NewReader(form6.Encode()))
	req6.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req6.Header.Set("CF-Connecting-IP", testIP)
	rec6 := httptest.NewRecorder()

	handler.SubmitForgotPassword(rec6, req6)
	if !strings.Contains(rec6.Body.String(), "Too many password reset requests") {
		t.Errorf("expected 6th request to be rate limited, got body: %s", rec6.Body.String())
	}
}

func TestForgotPassword_GeneratesSingleUseTokenAndQueuesNotification(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()
	engine := getTestEngine(t)

	cfg := &config.Config{AppBaseURL: "https://test.example.com", AppEnv: "development"}
	notifySvc := notify.NewService(database.Queries, cfg)
	authSvc := auth.NewService(database.Queries, "ksa_session", false)
	handler := auth.NewHandler(authSvc, database, engine, notifySvc, cfg.AppBaseURL)

	user := createTestUser(ctx, t, database)

	form := url.Values{"email": {user.Email}}
	req := httptest.NewRequest("POST", "/forgot-password", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("CF-Connecting-IP", testutil.NextIP())
	rec := httptest.NewRecorder()

	handler.SubmitForgotPassword(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rec.Code)
	}

	// 1. Verify notification was queued
	notifications, err := database.Queries.FetchDueNotifications(ctx)
	if err != nil {
		t.Fatalf("get pending notifications: %v", err)
	}
	foundNotification := false
	for _, n := range notifications {
		if n.Kind == "password_reset" && n.ToAddress == user.Email {
			foundNotification = true
			if !strings.Contains(string(n.Payload), "https://test.example.com/reset-password?token=") {
				t.Errorf("expected notification payload to contain reset url, got: %s", string(n.Payload))
			}
			break
		}
	}
	if !foundNotification {
		t.Errorf("expected password_reset notification queued for %s", user.Email)
	}
}

func TestResetPassword_SuccessAndSessionInvalidation(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()
	engine := getTestEngine(t)

	cfg := &config.Config{AppBaseURL: "https://test.example.com", AppEnv: "development"}
	notifySvc := notify.NewService(database.Queries, cfg)
	authSvc := auth.NewService(database.Queries, "ksa_session", false)
	handler := auth.NewHandler(authSvc, database, engine, notifySvc, cfg.AppBaseURL)

	user := createTestUser(ctx, t, database)

	// Create an active session for the user
	sessionToken, _ := httpx.GenerateRandomToken(32)
	sessionHash := sha256.Sum256([]byte(sessionToken))
	_, err := database.Queries.CreateSession(ctx, gen.CreateSessionParams{
		UserID:    user.ID,
		TokenHash: sessionHash[:],
		ExpiresAt: time.Now().Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	// Generate a reset token
	rawToken, _ := httpx.GenerateRandomToken(32)
	tokenHash := sha256.Sum256([]byte(rawToken))
	authToken, err := database.Queries.CreateAuthToken(ctx, gen.CreateAuthTokenParams{
		UserID:    user.ID,
		Purpose:   "password_reset",
		TokenHash: tokenHash[:],
		ExpiresAt: time.Now().Add(60 * time.Minute),
	})
	if err != nil {
		t.Fatalf("create auth token: %v", err)
	}

	// 1. GET /reset-password?token=<rawToken> should show the form
	getReq := httptest.NewRequest("GET", "/reset-password?token="+rawToken, nil)
	getRec := httptest.NewRecorder()
	handler.ShowResetPassword(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on ShowResetPassword, got %d", getRec.Code)
	}
	if rp := getRec.Header().Get("Referrer-Policy"); rp != "no-referrer" {
		t.Errorf("expected Referrer-Policy 'no-referrer' on reset page, got %q", rp)
	}
	if cc := getRec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("expected Cache-Control 'no-store' on reset page, got %q", cc)
	}
	if !strings.Contains(getRec.Body.String(), "Set New Password") {
		t.Errorf("expected page title 'Set New Password', got body: %s", getRec.Body.String())
	}

	// 2. POST /reset-password with new password
	newPassword := "BrandNewSecretPassword999!"
	postForm := url.Values{
		"token":            {rawToken},
		"password":         {newPassword},
		"confirm_password": {newPassword},
	}
	postReq := httptest.NewRequest("POST", "/reset-password", strings.NewReader(postForm.Encode()))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postRec := httptest.NewRecorder()

	handler.SubmitResetPassword(postRec, postReq)
	if postRec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect to /login, got %d", postRec.Code)
	}
	if postRec.Header().Get("Location") != "/login" {
		t.Errorf("expected redirect to /login, got %s", postRec.Header().Get("Location"))
	}

	// 3. Verify user's password in DB was updated and matches new password
	updatedUser, err := database.Queries.GetUserByID(ctx, user.ID)
	if err != nil {
		t.Fatalf("get user: %v", err)
	}
	match, err := auth.CheckPassword(newPassword, updatedUser.PasswordHash)
	if err != nil || !match {
		t.Errorf("expected new password to match updated user password hash")
	}

	// Old password must no longer match
	oldMatch, _ := auth.CheckPassword("InitialPassword123!", updatedUser.PasswordHash)
	if oldMatch {
		t.Errorf("expected old password to be rejected")
	}

	// 4. Verify single-use token: token is marked used and cannot be reused
	_, err = database.Queries.GetAuthTokenByHash(ctx, gen.GetAuthTokenByHashParams{
		TokenHash: tokenHash[:],
		Purpose:   "password_reset",
	})
	if err == nil {
		t.Fatalf("expected token to be marked used and no longer found by GetAuthTokenByHash")
	}

	// Reusing token must fail
	postRecReuse := httptest.NewRecorder()
	handler.SubmitResetPassword(postRecReuse, postReq)
	if strings.Contains(postRecReuse.Header().Get("Location"), "/login") {
		t.Errorf("expected reuse of token to be rejected, got redirect to /login")
	}
	if !strings.Contains(postRecReuse.Body.String(), "invalid or has expired") {
		t.Errorf("expected error 'invalid or has expired' on token reuse, got: %s", postRecReuse.Body.String())
	}

	// 5. Verify all prior user sessions were revoked
	_, err = database.Queries.GetSessionByTokenHash(ctx, sessionHash[:])
	if err == nil {
		t.Errorf("expected existing user session to be revoked, but GetSessionByTokenHash succeeded")
	}
	_ = authToken
}

func TestResetPassword_InvalidOrExpiredToken(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()
	engine := getTestEngine(t)

	cfg := &config.Config{AppBaseURL: "https://test.example.com", AppEnv: "development"}
	notifySvc := notify.NewService(database.Queries, cfg)
	authSvc := auth.NewService(database.Queries, "ksa_session", false)
	handler := auth.NewHandler(authSvc, database, engine, notifySvc, cfg.AppBaseURL)

	user := createTestUser(ctx, t, database)

	// 1. Completely random / nonexistent token
	getReq := httptest.NewRequest("GET", "/reset-password?token=invalidnonexistenttoken123", nil)
	getRec := httptest.NewRecorder()
	handler.ShowResetPassword(getRec, getReq)
	if !strings.Contains(getRec.Body.String(), "invalid or has expired") {
		t.Errorf("expected error for nonexistent token, got: %s", getRec.Body.String())
	}

	// 2. Expired token (created with expired_at in the past)
	expiredRawToken, _ := httpx.GenerateRandomToken(32)
	expiredHash := sha256.Sum256([]byte(expiredRawToken))
	_, err := database.Queries.CreateAuthToken(ctx, gen.CreateAuthTokenParams{
		UserID:    user.ID,
		Purpose:   "password_reset",
		TokenHash: expiredHash[:],
		ExpiresAt: time.Now().Add(-10 * time.Minute),
	})
	if err != nil {
		t.Fatalf("create expired auth token: %v", err)
	}

	getReqExp := httptest.NewRequest("GET", "/reset-password?token="+expiredRawToken, nil)
	getRecExp := httptest.NewRecorder()
	handler.ShowResetPassword(getRecExp, getReqExp)
	if !strings.Contains(getRecExp.Body.String(), "invalid or has expired") {
		t.Errorf("expected error for expired token, got: %s", getRecExp.Body.String())
	}

	// POST with expired token
	postForm := url.Values{
		"token":            {expiredRawToken},
		"password":         {"NewPassword12345!"},
		"confirm_password": {"NewPassword12345!"},
	}
	postReqExp := httptest.NewRequest("POST", "/reset-password", strings.NewReader(postForm.Encode()))
	postReqExp.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postRecExp := httptest.NewRecorder()
	handler.SubmitResetPassword(postRecExp, postReqExp)
	if !strings.Contains(postRecExp.Body.String(), "invalid or has expired") {
		t.Errorf("expected error for expired token on submit, got: %s", postRecExp.Body.String())
	}
}

func TestResetPassword_ConcurrentDoubleSubmit_OnlyOneWins(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()
	engine := getTestEngine(t)

	cfg := &config.Config{AppBaseURL: "https://test.example.com", AppEnv: "development"}
	notifySvc := notify.NewService(database.Queries, cfg)
	authSvc := auth.NewService(database.Queries, "ksa_session", false)
	handler := auth.NewHandler(authSvc, database, engine, notifySvc, cfg.AppBaseURL)

	user := createTestUser(ctx, t, database)

	rawToken, _ := httpx.GenerateRandomToken(32)
	tokenHash := sha256.Sum256([]byte(rawToken))
	_, err := database.Queries.CreateAuthToken(ctx, gen.CreateAuthTokenParams{
		UserID:    user.ID,
		Purpose:   "password_reset",
		TokenHash: tokenHash[:],
		ExpiresAt: time.Now().Add(60 * time.Minute),
	})
	if err != nil {
		t.Fatalf("create auth token: %v", err)
	}

	const n = 2
	var wg sync.WaitGroup
	wg.Add(n)
	start := make(chan struct{})
	codes := make([]int, n)
	bodies := make([]string, n)

	for i := 0; i < n; i++ {
		idx := i
		go func() {
			defer wg.Done()
			<-start
			pw := fmt.Sprintf("ConcurrentPass-%d-999!", idx)
			form := url.Values{
				"token":            {rawToken},
				"password":         {pw},
				"confirm_password": {pw},
			}
			req := httptest.NewRequest("POST", "/reset-password", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rec := httptest.NewRecorder()
			handler.SubmitResetPassword(rec, req)
			codes[idx] = rec.Code
			bodies[idx] = rec.Body.String()
		}()
	}

	close(start)
	wg.Wait()

	wins := 0
	losses := 0
	for i := 0; i < n; i++ {
		if codes[i] == http.StatusSeeOther {
			wins++
		} else if strings.Contains(bodies[i], "invalid or has expired") {
			losses++
		} else {
			t.Errorf("unexpected response %d: code=%d body=%s", i, codes[i], bodies[i])
		}
	}

	if wins != 1 || losses != 1 {
		t.Fatalf("expected exactly 1 win and 1 rejection, got wins=%d losses=%d (codes=%v)", wins, losses, codes)
	}
}

func TestResetPassword_RevokeFailureRollsBackPasswordAndToken(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()
	engine := getTestEngine(t)

	cfg := &config.Config{AppBaseURL: "https://test.example.com", AppEnv: "development"}
	notifySvc := notify.NewService(database.Queries, cfg)
	authSvc := auth.NewService(database.Queries, "ksa_session", false)
	handler := auth.NewHandler(authSvc, database, engine, notifySvc, cfg.AppBaseURL)
	handler.SetSessionRevokerForTest(func(ctx context.Context, q *gen.Queries, userID uuid.UUID) error {
		return errors.New("simulated session store outage")
	})

	user := createTestUser(ctx, t, database)
	originalHash := user.PasswordHash

	sessionToken, _ := httpx.GenerateRandomToken(32)
	sessionHash := sha256.Sum256([]byte(sessionToken))
	_, err := database.Queries.CreateSession(ctx, gen.CreateSessionParams{
		UserID:    user.ID,
		TokenHash: sessionHash[:],
		ExpiresAt: time.Now().Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	rawToken, _ := httpx.GenerateRandomToken(32)
	tokenHash := sha256.Sum256([]byte(rawToken))
	_, err = database.Queries.CreateAuthToken(ctx, gen.CreateAuthTokenParams{
		UserID:    user.ID,
		Purpose:   "password_reset",
		TokenHash: tokenHash[:],
		ExpiresAt: time.Now().Add(60 * time.Minute),
	})
	if err != nil {
		t.Fatalf("create auth token: %v", err)
	}

	form := url.Values{
		"token":            {rawToken},
		"password":         {"RolledBackPassword123!"},
		"confirm_password": {"RolledBackPassword123!"},
	}
	req := httptest.NewRequest("POST", "/reset-password", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()

	handler.SubmitResetPassword(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 Internal Server Error when revoke fails, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "simulated session store outage") {
		t.Errorf("raw error text leaked to browser: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Request ID:") {
		t.Errorf("expected fixed message with Request ID, got: %s", rec.Body.String())
	}

	// Verify password was rolled back
	userAfter, err := database.Queries.GetUserByID(ctx, user.ID)
	if err != nil {
		t.Fatalf("get user after failure: %v", err)
	}
	if userAfter.PasswordHash != originalHash {
		t.Errorf("password hash changed despite revoke failure! expected rollback")
	}

	// Verify token was rolled back (still unused)
	if _, err := database.Queries.GetAuthTokenByHash(ctx, gen.GetAuthTokenByHashParams{
		TokenHash: tokenHash[:],
		Purpose:   "password_reset",
	}); err != nil {
		t.Errorf("expected auth token to remain unused after rollback, got: %v", err)
	}
}

func TestResetPassword_OlderLinkInvalidatedByNewRequestAndByReset(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()
	engine := getTestEngine(t)

	cfg := &config.Config{AppBaseURL: "https://test.example.com", AppEnv: "development"}
	notifySvc := notify.NewService(database.Queries, cfg)
	authSvc := auth.NewService(database.Queries, "ksa_session", false)
	handler := auth.NewHandler(authSvc, database, engine, notifySvc, cfg.AppBaseURL)

	user := createTestUser(ctx, t, database)

	extractTokenFromNotifications := func(sinceCount int) string {
		// Query notifications for this user directly ordered by created_at DESC
		var payload []byte
		err := database.Pool.QueryRow(ctx,
			`SELECT payload FROM notifications WHERE user_id = $1 AND kind = 'password_reset' ORDER BY created_at DESC LIMIT 1`,
			user.ID,
		).Scan(&payload)
		if err != nil {
			t.Fatalf("query notification (%d): %v", sinceCount, err)
		}
		s := string(payload)
		marker := "reset-password?token="
		idx := strings.Index(s, marker)
		if idx == -1 {
			t.Fatalf("token not found in payload: %s", s)
		}
		rest := s[idx+len(marker):]
		end := strings.Index(rest, `"`)
		if end == -1 {
			t.Fatalf("closing quote not found in payload: %s", s)
		}
		return rest[:end]
	}

	// 1. First forgot-password request -> token 1
	ip1 := testutil.NextIP()
	form := url.Values{"email": {user.Email}}
	req1 := httptest.NewRequest("POST", "/forgot-password", strings.NewReader(form.Encode()))
	req1.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req1.Header.Set("CF-Connecting-IP", ip1)
	rec1 := httptest.NewRecorder()
	handler.SubmitForgotPassword(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("first forgot-password failed: %d", rec1.Code)
	}
	token1 := extractTokenFromNotifications(1)

	req2 := httptest.NewRequest("POST", "/forgot-password", strings.NewReader(form.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req2.Header.Set("CF-Connecting-IP", ip1)
	rec2 := httptest.NewRecorder()
	handler.SubmitForgotPassword(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("second forgot-password failed: %d", rec2.Code)
	}
	token2 := extractTokenFromNotifications(2)
	if token2 == token1 {
		t.Fatalf("expected second reset request to generate a fresh token")
	}

	// Older token1 must now be invalidated in auth_tokens
	h1 := sha256.Sum256([]byte(token1))
	if _, err := database.Queries.GetAuthTokenByHash(ctx, gen.GetAuthTokenByHashParams{
		TokenHash: h1[:],
		Purpose:   "password_reset",
	}); err == nil {
		t.Fatalf("expected older reset token1 to be invalidated when a new reset was requested")
	}

	// Trying to submit token1 must fail
	submitOld := url.Values{
		"token":            {token1},
		"password":         {"ShouldFailOldLink123!"},
		"confirm_password": {"ShouldFailOldLink123!"},
	}
	reqOld := httptest.NewRequest("POST", "/reset-password", strings.NewReader(submitOld.Encode()))
	reqOld.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recOld := httptest.NewRecorder()
	handler.SubmitResetPassword(recOld, reqOld)
	if !strings.Contains(recOld.Body.String(), "invalid or has expired") {
		t.Errorf("expected older link submit to fail with invalid or expired, got: %s", recOld.Body.String())
	}

	// Submitting newest token2 succeeds!
	submitNew := url.Values{
		"token":            {token2},
		"password":         {"NewestLinkWorks999!"},
		"confirm_password": {"NewestLinkWorks999!"},
	}
	reqNew := httptest.NewRequest("POST", "/reset-password", strings.NewReader(submitNew.Encode()))
	reqNew.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recNew := httptest.NewRecorder()
	handler.SubmitResetPassword(recNew, reqNew)
	if recNew.Code != http.StatusSeeOther {
		t.Fatalf("expected newest link submit to succeed (303), got %d: %s", recNew.Code, recNew.Body.String())
	}

	// 2. Also test: if a user somehow has another unused token, completing reset invalidates ALL unused tokens for user
	extraRaw, _ := httpx.GenerateRandomToken(32)
	extraHash := sha256.Sum256([]byte(extraRaw))
	_, err := database.Queries.CreateAuthToken(ctx, gen.CreateAuthTokenParams{
		UserID:    user.ID,
		Purpose:   "password_reset",
		TokenHash: extraHash[:],
		ExpiresAt: time.Now().Add(60 * time.Minute),
	})
	if err != nil {
		t.Fatalf("create extra token: %v", err)
	}
	activeRaw, _ := httpx.GenerateRandomToken(32)
	activeHash := sha256.Sum256([]byte(activeRaw))
	_, err = database.Queries.CreateAuthToken(ctx, gen.CreateAuthTokenParams{
		UserID:    user.ID,
		Purpose:   "password_reset",
		TokenHash: activeHash[:],
		ExpiresAt: time.Now().Add(60 * time.Minute),
	})
	if err != nil {
		t.Fatalf("create active token: %v", err)
	}

	submitActive := url.Values{
		"token":            {activeRaw},
		"password":         {"FinalValidResetPass99!"},
		"confirm_password": {"FinalValidResetPass99!"},
	}
	reqActive := httptest.NewRequest("POST", "/reset-password", strings.NewReader(submitActive.Encode()))
	reqActive.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recActive := httptest.NewRecorder()
	handler.SubmitResetPassword(recActive, reqActive)
	if recActive.Code != http.StatusSeeOther {
		t.Fatalf("expected active reset to succeed with 303, got %d: %s", recActive.Code, recActive.Body.String())
	}

	// Extra token must also be invalidated
	if _, err := database.Queries.GetAuthTokenByHash(ctx, gen.GetAuthTokenByHashParams{
		TokenHash: extraHash[:],
		Purpose:   "password_reset",
	}); err == nil {
		t.Errorf("expected all unused password_reset tokens to be invalidated after a successful reset")
	}
}

func TestResetHardening_EmptyBaseURL_NoEmailLog_PasswordBounds_EmailRateLimit_ChangedEmail_FlashCookie(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()
	engine := getTestEngine(t)

	cfg := &config.Config{AppBaseURL: "https://test.example.com", AppEnv: "development"}
	notifySvc := notify.NewService(database.Queries, cfg)
	authSvc := auth.NewService(database.Queries, "ksa_session", false)
	user := createTestUser(ctx, t, database)

	t.Run("empty APP_BASE_URL refuses to send", func(t *testing.T) {
		hNoBase := auth.NewHandler(authSvc, database, engine, notifySvc, "")
		form := url.Values{"email": {user.Email}}
		req := httptest.NewRequest("POST", "/forgot-password", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("CF-Connecting-IP", testutil.NextIP())
		rec := httptest.NewRecorder()
		hNoBase.SubmitForgotPassword(rec, req)

		if rec.Code == http.StatusOK {
			t.Fatalf("expected non-200 error when APP_BASE_URL is empty, got 200")
		}
		var notifCount int
		if err := database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM notifications WHERE user_id = $1 AND kind = 'password_reset'", user.ID).Scan(&notifCount); err != nil {
			t.Fatalf("query notifications: %v", err)
		}
		if notifCount != 0 {
			t.Errorf("expected 0 notifications when APP_BASE_URL is empty, got %d", notifCount)
		}
	})

	t.Run("forgot password log omits member email and logs user_id only", func(t *testing.T) {
		var logBuf bytes.Buffer
		origLogger := slog.Default()
		slog.SetDefault(slog.New(slog.NewJSONHandler(&logBuf, nil)))
		defer slog.SetDefault(origLogger)

		h := auth.NewHandler(authSvc, database, engine, notifySvc, cfg.AppBaseURL)
		logUser := createTestUser(ctx, t, database)
		form := url.Values{"email": {logUser.Email}}
		req := httptest.NewRequest("POST", "/forgot-password", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("CF-Connecting-IP", testutil.NextIP())
		rec := httptest.NewRecorder()
		h.SubmitForgotPassword(rec, req)

		out := logBuf.String()
		if strings.Contains(out, logUser.Email) {
			t.Fatalf("member email leaked to log: %s", out)
		}
		if !strings.Contains(out, logUser.ID.String()) {
			t.Errorf("expected user_id %s in log output: %s", logUser.ID.String(), out)
		}
	})

	t.Run("max 128 and min 8 password enforced on register and reset", func(t *testing.T) {
		h := auth.NewHandler(authSvc, database, engine, notifySvc, cfg.AppBaseURL)
		tooLong := strings.Repeat("A", 129)
		tooShort := "short7!"

		// Register rejects >128 and <8
		for _, badPw := range []string{tooShort, tooLong} {
			form := url.Values{
				"full_name": {"Test Register Bounds"},
				"email":     {testutil.NextEmail("bounds")},
				"phone":     {testutil.NextLocalPhone()},
				"password":  {badPw},
				"terms":     {"true"},
			}
			req := httptest.NewRequest("POST", "/register", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rec := httptest.NewRecorder()
			h.SubmitRegister(rec, req)
			if rec.Code == http.StatusSeeOther {
				t.Errorf("expected register to reject password of len %d", len(badPw))
			}
			if !strings.Contains(rec.Body.String(), "Password must") {
				t.Errorf("expected password length validation message on register for len %d", len(badPw))
			}
		}

		// Reset rejects >128 and <8
		rawToken, _ := httpx.GenerateRandomToken(32)
		tokenHash := sha256.Sum256([]byte(rawToken))
		_, err := database.Queries.CreateAuthToken(ctx, gen.CreateAuthTokenParams{
			UserID:    user.ID,
			Purpose:   "password_reset",
			TokenHash: tokenHash[:],
			ExpiresAt: time.Now().Add(60 * time.Minute),
		})
		if err != nil {
			t.Fatalf("create auth token: %v", err)
		}

		for _, badPw := range []string{tooShort, tooLong} {
			form := url.Values{
				"token":            {rawToken},
				"password":         {badPw},
				"confirm_password": {badPw},
			}
			req := httptest.NewRequest("POST", "/reset-password", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rec := httptest.NewRecorder()
			h.SubmitResetPassword(rec, req)
			if rec.Code == http.StatusSeeOther {
				t.Errorf("expected reset to reject password of len %d", len(badPw))
			}
			if !strings.Contains(rec.Body.String(), "Password must") {
				t.Errorf("expected password length validation message on reset for len %d", len(badPw))
			}
		}
	})

	t.Run("per-email rate limit blocks mail-bombing from many IPs with identical known/unknown response", func(t *testing.T) {
		h := auth.NewHandler(authSvc, database, engine, notifySvc, cfg.AppBaseURL)
		targetUser := createTestUser(ctx, t, database)
		unknownEmail := testutil.NextEmail("unknown")

		// 5 requests from 5 distinct IPs -> 5 notifications queued
		for i := 1; i <= 5; i++ {
			formKnown := url.Values{"email": {targetUser.Email}}
			reqK := httptest.NewRequest("POST", "/forgot-password", strings.NewReader(formKnown.Encode()))
			reqK.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			reqK.Header.Set("CF-Connecting-IP", testutil.NextIP())
			recK := httptest.NewRecorder()
			h.SubmitForgotPassword(recK, reqK)

			formUnk := url.Values{"email": {unknownEmail}}
			reqU := httptest.NewRequest("POST", "/forgot-password", strings.NewReader(formUnk.Encode()))
			reqU.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			reqU.Header.Set("CF-Connecting-IP", testutil.NextIP())
			recU := httptest.NewRecorder()
			h.SubmitForgotPassword(recU, reqU)

			if recK.Code != recU.Code || recK.Body.String() != recU.Body.String() {
				t.Fatalf("attempt %d: response differed between known and unknown email", i)
			}
		}

		// 6th & 7th requests from fresh IPs must NOT queue more notifications
		for i := 6; i <= 7; i++ {
			formKnown := url.Values{"email": {targetUser.Email}}
			reqK := httptest.NewRequest("POST", "/forgot-password", strings.NewReader(formKnown.Encode()))
			reqK.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			reqK.Header.Set("CF-Connecting-IP", testutil.NextIP())
			recK := httptest.NewRecorder()
			h.SubmitForgotPassword(recK, reqK)

			formUnk := url.Values{"email": {unknownEmail}}
			reqU := httptest.NewRequest("POST", "/forgot-password", strings.NewReader(formUnk.Encode()))
			reqU.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			reqU.Header.Set("CF-Connecting-IP", testutil.NextIP())
			recU := httptest.NewRecorder()
			h.SubmitForgotPassword(recU, reqU)

			if recK.Code != recU.Code || recK.Body.String() != recU.Body.String() {
				t.Fatalf("blocked attempt %d: response differed between known and unknown email", i)
			}
		}

		var sentCount int
		if err := database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM notifications WHERE user_id = $1 AND kind = 'password_reset'", targetUser.ID).Scan(&sentCount); err != nil {
			t.Fatalf("count notifications: %v", err)
		}
		if sentCount != 5 {
			t.Errorf("expected exactly 5 password_reset emails queued before per-email limit kicked in, got %d", sentCount)
		}
	})

	t.Run("successful reset queues password_changed email and sets Secure+SameSite=Lax flash cookie", func(t *testing.T) {
		h := auth.NewHandler(authSvc, database, engine, notifySvc, cfg.AppBaseURL)
		resetUser := createTestUser(ctx, t, database)

		rawToken, _ := httpx.GenerateRandomToken(32)
		tokenHash := sha256.Sum256([]byte(rawToken))
		_, err := database.Queries.CreateAuthToken(ctx, gen.CreateAuthTokenParams{
			UserID:    resetUser.ID,
			Purpose:   "password_reset",
			TokenHash: tokenHash[:],
			ExpiresAt: time.Now().Add(60 * time.Minute),
		})
		if err != nil {
			t.Fatalf("create token: %v", err)
		}

		form := url.Values{
			"token":            {rawToken},
			"password":         {"ValidNewPass999!"},
			"confirm_password": {"ValidNewPass999!"},
		}
		req := httptest.NewRequest("POST", "/reset-password", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.SubmitResetPassword(rec, req)

		if rec.Code != http.StatusSeeOther {
			t.Fatalf("expected 303 redirect, got %d: %s", rec.Code, rec.Body.String())
		}

		// Verify flash cookie attributes
		var flashCookie *http.Cookie
		for _, c := range rec.Result().Cookies() {
			if c.Name == "flash" {
				flashCookie = c
				break
			}
		}
		if flashCookie == nil {
			t.Fatalf("expected flash cookie to be set")
		}
		if !flashCookie.Secure {
			t.Errorf("expected flash cookie Secure=true")
		}
		if flashCookie.SameSite != http.SameSiteLaxMode {
			t.Errorf("expected flash cookie SameSite=Lax, got %v", flashCookie.SameSite)
		}

		// Verify password_changed email notification was queued
		var changedCount int
		if err := database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM notifications WHERE user_id = $1 AND kind = 'password_changed'", resetUser.ID).Scan(&changedCount); err != nil {
			t.Fatalf("count password_changed notifications: %v", err)
		}
		if changedCount != 1 {
			t.Errorf("expected 1 password_changed email queued, got %d", changedCount)
		}
	})
}

func TestLoginRedirect_SafePathAccepted_ExternalRejected(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()
	engine := getTestEngine(t)

	cfg := &config.Config{AppBaseURL: "https://test.example.com", AppEnv: "development"}
	notifySvc := notify.NewService(database.Queries, cfg)
	authSvc := auth.NewService(database.Queries, "ksa_session", false)
	handler := auth.NewHandler(authSvc, database, engine, notifySvc, cfg.AppBaseURL)

	user := createTestUser(ctx, t, database)

	// 1. Safe same-site path redirects back to /tickets/KSA-ABC123
	form1 := url.Values{"email": {user.Email}, "password": {"InitialPassword123!"}, "next": {"/tickets/KSA-ABC123"}}
	req1 := httptest.NewRequest("POST", "/login", strings.NewReader(form1.Encode()))
	req1.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec1 := httptest.NewRecorder()
	handler.SubmitLogin(rec1, req1)
	if rec1.Code != http.StatusSeeOther || rec1.Header().Get("Location") != "/tickets/KSA-ABC123" {
		t.Fatalf("expected redirect to /tickets/KSA-ABC123, got %d loc=%q", rec1.Code, rec1.Header().Get("Location"))
	}

	// 2. External open-redirect URL is rejected and falls back to /account
	form2 := url.Values{"email": {user.Email}, "password": {"InitialPassword123!"}, "next": {"https://evil.example.com/phish"}}
	req2 := httptest.NewRequest("POST", "/login", strings.NewReader(form2.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec2 := httptest.NewRecorder()
	handler.SubmitLogin(rec2, req2)
	if rec2.Code != http.StatusSeeOther || rec2.Header().Get("Location") != "/account" {
		t.Fatalf("expected external next URL rejected -> /account, got %d loc=%q", rec2.Code, rec2.Header().Get("Location"))
	}
}

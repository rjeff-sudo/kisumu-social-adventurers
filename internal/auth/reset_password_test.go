package auth_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/notify"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

func getTestDB(t *testing.T) *db.DB {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://ksa_owner:ksa_dev_password@localhost:5435/ksa?sslmode=disable"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	database, err := db.Connect(ctx, dbURL)
	if err != nil {
		t.Skipf("Skipping test: cannot connect to Postgres at %s: %v", dbURL, err)
		return nil
	}
	t.Cleanup(func() {
		database.Close()
	})
	return database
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
	randInt := rand.Intn(1000000)
	email := fmt.Sprintf("testuser%d@example.com", randInt)
	phone := fmt.Sprintf("2547%08d", randInt%100000000)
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
	handler := auth.NewHandler(authSvc, database.Queries, engine, notifySvc, cfg.AppBaseURL)

	user := createTestUser(ctx, t, database)

	// Use unique test IP to avoid interference with other tests
	testIP := fmt.Sprintf("198.51.100.%d", rand.Intn(250)+1)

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
	handler := auth.NewHandler(authSvc, database.Queries, engine, notifySvc, cfg.AppBaseURL)

	user := createTestUser(ctx, t, database)

	form := url.Values{"email": {user.Email}}
	req := httptest.NewRequest("POST", "/forgot-password", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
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
	handler := auth.NewHandler(authSvc, database.Queries, engine, notifySvc, cfg.AppBaseURL)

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
	handler := auth.NewHandler(authSvc, database.Queries, engine, notifySvc, cfg.AppBaseURL)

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

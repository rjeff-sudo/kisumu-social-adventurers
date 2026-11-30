package auth

import (
	"crypto/sha256"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/notify"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

type Handler struct {
	auth       *Service
	q          *gen.Queries
	engine     *web.Engine
	notify     *notify.Service
	appBaseURL string
}

func NewHandler(auth *Service, q *gen.Queries, engine *web.Engine, notify *notify.Service, appBaseURL string) *Handler {
	return &Handler{
		auth:       auth,
		q:          q,
		engine:     engine,
		notify:     notify,
		appBaseURL: appBaseURL,
	}
}

func (h *Handler) ShowRegister(w http.ResponseWriter, r *http.Request) {
	if CurrentUser(r) != nil {
		http.Redirect(w, r, "/account", http.StatusSeeOther)
		return
	}
	h.engine.Render(w, r, "auth/register", web.PageData{
		Title:     "Create an Account | Kisumu Social Adventures",
		ActiveNav: "register",
	})
}

func (h *Handler) SubmitRegister(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	fullName := strings.TrimSpace(r.FormValue("full_name"))
	email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
	rawPhone := strings.TrimSpace(r.FormValue("phone"))
	password := r.FormValue("password")
	terms := r.FormValue("terms")
	newsletter := r.FormValue("newsletter") == "true" || r.FormValue("newsletter") == "on"
	honeypot := r.FormValue("website")

	if honeypot != "" {
		// Silent reject for bot
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	if len(fullName) < 2 || len(fullName) > 80 {
		h.engine.Render(w, r, "auth/register", web.PageData{
			Title: "Create an Account",
			Error: "Please enter your full name (2 to 80 characters).",
		})
		return
	}

	if !strings.Contains(email, "@") || len(email) > 254 {
		h.engine.Render(w, r, "auth/register", web.PageData{
			Title: "Create an Account",
			Error: "Please enter a valid email address.",
		})
		return
	}

	phone, err := NormalizePhone(rawPhone)
	if err != nil {
		h.engine.Render(w, r, "auth/register", web.PageData{
			Title: "Create an Account",
			Error: "Please enter a valid Kenyan phone number (e.g. 0712 345 678).",
		})
		return
	}

	if len(password) < 8 {
		h.engine.Render(w, r, "auth/register", web.PageData{
			Title: "Create an Account",
			Error: "Password must be at least 8 characters.",
		})
		return
	}

	if terms == "" {
		h.engine.Render(w, r, "auth/register", web.PageData{
			Title: "Create an Account",
			Error: "You must accept the Terms and Privacy Policy to register.",
		})
		return
	}

	// Check if email already registered
	if _, err := h.q.GetUserByEmail(r.Context(), email); err == nil {
		h.engine.Render(w, r, "auth/register", web.PageData{
			Title: "Create an Account",
			Error: "That email is already registered. Please log in instead.",
		})
		return
	}

	passwordHash, err := HashPassword(password)
	if err != nil {
		http.Error(w, "Failed to hash password", http.StatusInternalServerError)
		return
	}

	user, err := h.q.CreateUser(r.Context(), gen.CreateUserParams{
		FullName:         fullName,
		Email:            email,
		Phone:            &phone,
		PasswordHash:     passwordHash,
		Role:             "member",
		TermsAcceptedAt:  time.Now(),
		NewsletterOptIn: newsletter,
	})
	if err != nil {
		h.engine.Render(w, r, "auth/register", web.PageData{
			Title: "Create an Account",
			Error: "Registration could not be completed. The email or phone may already be in use.",
		})
		return
	}

	// Create session
	token, _ := httpx.GenerateRandomToken(32)
	hash := sha256.Sum256([]byte(token))
	ipStr := httpx.ClientIP(r)
	ua := r.UserAgent()

	_, err = h.q.CreateSession(r.Context(), gen.CreateSessionParams{
		UserID:     user.ID,
		TokenHash:  hash[:],
		UserAgent:  &ua,
		Ip:         httpx.ParseIP(ipStr),
		ExpiresAt:  time.Now().Add(30 * 24 * time.Hour),
	})
	if err == nil {
		h.auth.SetSessionCookie(w, token, 86400*30)
	}

	next := r.FormValue("next")
	if next != "" && strings.HasPrefix(next, "/") && !strings.HasPrefix(next, "//") {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/account", http.StatusSeeOther)
}

func (h *Handler) ShowLogin(w http.ResponseWriter, r *http.Request) {
	if CurrentUser(r) != nil {
		http.Redirect(w, r, "/account", http.StatusSeeOther)
		return
	}
	h.engine.Render(w, r, "auth/login", web.PageData{
		Title:     "Log In | Kisumu Social Adventures",
		ActiveNav: "login",
		Data:      map[string]string{"Next": r.URL.Query().Get("next")},
	})
}

func (h *Handler) SubmitLogin(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
	password := r.FormValue("password")
	next := r.FormValue("next")

	user, err := h.q.GetUserByEmail(r.Context(), email)
	if err != nil {
		// Dummy Argon2id check to prevent timing analysis
		_, _ = CheckPassword("dummy_password", "$argon2id$v=19$m=65536,t=1,p=4$1234567890123456$12345678901234567890123456789012")
		h.engine.Render(w, r, "auth/login", web.PageData{
			Title: "Log In",
			Error: "Email or password is incorrect.",
			Data:  map[string]string{"Next": next},
		})
		return
	}

	match, err := CheckPassword(password, user.PasswordHash)
	if err != nil || !match {
		h.engine.Render(w, r, "auth/login", web.PageData{
			Title: "Log In",
			Error: "Email or password is incorrect.",
			Data:  map[string]string{"Next": next},
		})
		return
	}

	if !user.IsActive {
		h.engine.Render(w, r, "auth/login", web.PageData{
			Title: "Log In",
			Error: "This account has been deactivated. Please contact support.",
		})
		return
	}

	// Update last login
	_ = h.q.UpdateLastLogin(r.Context(), user.ID)

	// Create session
	token, _ := httpx.GenerateRandomToken(32)
	hash := sha256.Sum256([]byte(token))
	ipStr := httpx.ClientIP(r)

	ttl := 30 * 24 * time.Hour
	if user.Role == "admin" || user.Role == "staff" {
		ttl = 12 * time.Hour
	}

	ua := r.UserAgent()
	_, err = h.q.CreateSession(r.Context(), gen.CreateSessionParams{
		UserID:     user.ID,
		TokenHash:  hash[:],
		UserAgent:  &ua,
		Ip:         httpx.ParseIP(ipStr),
		ExpiresAt:  time.Now().Add(ttl),
	})
	if err != nil {
		http.Error(w, "Failed to create session", http.StatusInternalServerError)
		return
	}

	h.auth.SetSessionCookie(w, token, int(ttl.Seconds()))

	if user.Role == "admin" && (next == "" || next == "/login") {
		http.Redirect(w, r, "/admin", http.StatusSeeOther)
		return
	}

	if next != "" && strings.HasPrefix(next, "/") && !strings.HasPrefix(next, "//") {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/account", http.StatusSeeOther)
}

func (h *Handler) Logout(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(h.auth.cookieName)
	if err == nil && cookie.Value != "" {
		hash := sha256.Sum256([]byte(cookie.Value))
		_ = h.q.RevokeSession(r.Context(), hash[:])
	}
	h.auth.ClearSessionCookie(w)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (h *Handler) ShowForgotPassword(w http.ResponseWriter, r *http.Request) {
	h.engine.Render(w, r, "auth/forgot_password", web.PageData{
		Title: "Forgot Password | Kisumu Social Adventures",
	})
}

func (h *Handler) SubmitForgotPassword(w http.ResponseWriter, r *http.Request) {
	clientIP := httpx.ClientIP(r)
	rateKey := clientIP

	// Rate limit: 5 requests per 15 minutes per IP
	count, err := h.q.CountRateLimit(r.Context(), gen.CountRateLimitParams{
		Bucket:    "forgot_password",
		Key:       rateKey,
		CreatedAt: time.Now().Add(-15 * time.Minute),
	})
	if err == nil && count >= 5 {
		h.engine.Render(w, r, "auth/forgot_password", web.PageData{
			Title: "Forgot Password",
			Error: "Too many password reset requests. Please wait a few minutes before trying again.",
		})
		return
	}
	_ = h.q.RecordRateLimit(r.Context(), gen.RecordRateLimitParams{
		Bucket: "forgot_password",
		Key:    rateKey,
	})

	email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
	user, err := h.q.GetUserByEmail(r.Context(), email)
	if err == nil && user.IsActive {
		token, err := httpx.GenerateRandomToken(32)
		if err == nil {
			hash := sha256.Sum256([]byte(token))
			_, err = h.q.CreateAuthToken(r.Context(), gen.CreateAuthTokenParams{
				UserID:    user.ID,
				Purpose:   "password_reset",
				TokenHash: hash[:],
				ExpiresAt: time.Now().Add(60 * time.Minute),
			})
			if err == nil && h.notify != nil {
				baseURL := h.appBaseURL
				if baseURL == "" {
					baseURL = "https://kisumusocialadventurers.com"
				}
				resetURL := fmt.Sprintf("%s/reset-password?token=%s", baseURL, token)
				h.notify.SendPasswordReset(r.Context(), user.ID, user.Email, resetURL)
			}
		}
		// Do NOT log the token!
		slog.InfoContext(r.Context(), "password reset token created", "user_id", user.ID.String(), "email", email)
	}

	h.engine.Render(w, r, "auth/forgot_password", web.PageData{
		Title:   "Forgot Password",
		Success: "If that email is registered, we have sent a password reset link. It is valid for 60 minutes.",
	})
}

func (h *Handler) ShowResetPassword(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if token == "" {
		h.engine.Render(w, r, "auth/reset_password", web.PageData{
			Title: "Reset Password",
			Error: "Invalid or missing password reset token. Please request a new link.",
		})
		return
	}

	hash := sha256.Sum256([]byte(token))
	_, err := h.q.GetAuthTokenByHash(r.Context(), gen.GetAuthTokenByHashParams{
		TokenHash: hash[:],
		Purpose:   "password_reset",
	})
	if err != nil {
		h.engine.Render(w, r, "auth/reset_password", web.PageData{
			Title: "Reset Password",
			Error: "This password reset link is invalid or has expired. Please request a new one.",
		})
		return
	}

	h.engine.Render(w, r, "auth/reset_password", web.PageData{
		Title: "Reset Password | Kisumu Social Adventures",
		Data: map[string]string{
			"Token": token,
		},
	})
}

func (h *Handler) SubmitResetPassword(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.FormValue("token"))
	if token == "" {
		h.engine.Render(w, r, "auth/reset_password", web.PageData{
			Title: "Reset Password",
			Error: "Missing password reset token. Please request a new link.",
		})
		return
	}

	hash := sha256.Sum256([]byte(token))
	authToken, err := h.q.GetAuthTokenByHash(r.Context(), gen.GetAuthTokenByHashParams{
		TokenHash: hash[:],
		Purpose:   "password_reset",
	})
	if err != nil {
		h.engine.Render(w, r, "auth/reset_password", web.PageData{
			Title: "Reset Password",
			Error: "This password reset link is invalid or has expired. Please request a new one.",
		})
		return
	}

	password := r.FormValue("password")
	confirmPassword := r.FormValue("confirm_password")

	if len(password) < 8 {
		h.engine.Render(w, r, "auth/reset_password", web.PageData{
			Title: "Reset Password",
			Error: "Password must be at least 8 characters long.",
			Data: map[string]string{
				"Token": token,
			},
		})
		return
	}

	if password != confirmPassword {
		h.engine.Render(w, r, "auth/reset_password", web.PageData{
			Title: "Reset Password",
			Error: "Passwords do not match.",
			Data: map[string]string{
				"Token": token,
			},
		})
		return
	}

	newHash, err := HashPassword(password)
	if err != nil {
		h.engine.Render(w, r, "auth/reset_password", web.PageData{
			Title: "Reset Password",
			Error: "Failed to process new password. Please try again.",
			Data: map[string]string{
				"Token": token,
			},
		})
		return
	}

	// 1. Update password
	_, err = h.q.UpdateUserPassword(r.Context(), gen.UpdateUserPasswordParams{
		ID:           authToken.UserID,
		PasswordHash: newHash,
	})
	if err != nil {
		h.engine.Render(w, r, "auth/reset_password", web.PageData{
			Title: "Reset Password",
			Error: "Failed to update password. Please try again.",
			Data: map[string]string{
				"Token": token,
			},
		})
		return
	}

	// 2. Mark token used (single-use)
	_ = h.q.MarkAuthTokenUsed(r.Context(), authToken.ID)

	// 3. Invalidate all existing user sessions
	_ = h.q.RevokeAllUserSessions(r.Context(), authToken.UserID)

	// 4. Clear current session cookie if present
	h.auth.ClearSessionCookie(w)

	// Log completion without logging the token
	slog.InfoContext(r.Context(), "password reset completed successfully", "user_id", authToken.UserID.String())

	// Redirect to login page
	http.SetCookie(w, &http.Cookie{
		Name:     "flash",
		Value:    "Your password has been reset successfully. Please log in with your new password.",
		Path:     "/",
		MaxAge:   10,
		HttpOnly: true,
	})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

package auth

import (
	"crypto/sha256"
	"net/http"
	"strings"
	"time"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

type Handler struct {
	auth   *Service
	q      *gen.Queries
	engine *web.Engine
}

func NewHandler(auth *Service, q *gen.Queries, engine *web.Engine) *Handler {
	return &Handler{
		auth:   auth,
		q:      q,
		engine: engine,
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
	email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
	user, err := h.q.GetUserByEmail(r.Context(), email)
	if err == nil && user.IsActive {
		token, _ := httpx.GenerateRandomToken(32)
		hash := sha256.Sum256([]byte(token))
		_, _ = h.q.CreateAuthToken(r.Context(), gen.CreateAuthTokenParams{
			UserID:    user.ID,
			Purpose:   "password_reset",
			TokenHash: hash[:],
			ExpiresAt: time.Now().Add(60 * time.Minute),
		})
		// Queue email notification in real app
	}

	h.engine.Render(w, r, "auth/forgot_password", web.PageData{
		Title:   "Forgot Password",
		Success: "If that email is registered, we have sent a password reset link. It is valid for 60 minutes.",
	})
}

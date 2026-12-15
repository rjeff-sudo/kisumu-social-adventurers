package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/notify"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

type Handler struct {
	auth           *Service
	db             *db.DB
	q              *gen.Queries
	engine         *web.Engine
	notify         *notify.Service
	appBaseURL     string
	revokeSessions func(ctx context.Context, q *gen.Queries, userID uuid.UUID) error
}

func NewHandler(auth *Service, database *db.DB, engine *web.Engine, notify *notify.Service, appBaseURL string) *Handler {
	var q *gen.Queries
	if database != nil {
		q = database.Queries
	}
	return &Handler{
		auth:       auth,
		db:         database,
		q:          q,
		engine:     engine,
		notify:     notify,
		appBaseURL: appBaseURL,
	}
}

func (h *Handler) SetSessionRevokerForTest(fn func(ctx context.Context, q *gen.Queries, userID uuid.UUID) error) {
	h.revokeSessions = fn
}

// SanitizeReturnPath ensures post-login/register redirects only target same-site relative paths
// and rejects open redirects (external schemes, protocol-relative //, backslashes, or control characters).
func SanitizeReturnPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.ContainsAny(s, "\\\r\n\t") {
		return ""
	}
	if !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return ""
	}
	if !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") {
		return ""
	}
	return u.RequestURI()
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

	if err := ValidatePassword(password); err != nil {
		msg := fmt.Sprintf("Password must be at least %d characters.", MinPasswordLength)
		if errors.Is(err, ErrPasswordTooLong) {
			msg = fmt.Sprintf("Password must not exceed %d characters.", MaxPasswordLength)
		}
		h.engine.Render(w, r, "auth/register", web.PageData{
			Title: "Create an Account",
			Error: msg,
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

	// Best-effort email verification token & outbox email (never blocks registration).
	if h.notify != nil {
		baseURL := strings.TrimRight(strings.TrimSpace(h.appBaseURL), "/")
		if baseURL == "" {
			baseURL = "https://kisumusocialadventures.co.ke"
		}
		if vToken, tokErr := httpx.GenerateRandomToken(32); tokErr != nil {
			slog.ErrorContext(r.Context(), "failed to generate email verification token", "error", tokErr, "user_id", user.ID.String())
		} else {
			vHash := sha256.Sum256([]byte(vToken))
			if _, dbErr := h.q.CreateAuthToken(r.Context(), gen.CreateAuthTokenParams{
				UserID:    user.ID,
				Purpose:   "email_verify",
				TokenHash: vHash[:],
				ExpiresAt: time.Now().Add(48 * time.Hour),
			}); dbErr != nil {
				slog.ErrorContext(r.Context(), "failed to store email verification token", "error", dbErr, "user_id", user.ID.String())
			} else {
				verifyURL := fmt.Sprintf("%s/verify-email?token=%s", baseURL, vToken)
				dedupeKey := fmt.Sprintf("email:verify_email:reg:%s", user.ID.String())
				if qErr := h.notify.SendVerifyEmail(r.Context(), user.ID, user.Email, user.FullName, verifyURL, dedupeKey); qErr != nil {
					slog.ErrorContext(r.Context(), "failed to queue email verification", "error", qErr, "user_id", user.ID.String())
				}
			}
		}
	}

	next := SanitizeReturnPath(r.FormValue("next"))
	if next != "" {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/account", http.StatusSeeOther)
}

func (h *Handler) ShowLogin(w http.ResponseWriter, r *http.Request) {
	safeNext := SanitizeReturnPath(r.URL.Query().Get("next"))
	if CurrentUser(r) != nil {
		if safeNext != "" {
			http.Redirect(w, r, safeNext, http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/account", http.StatusSeeOther)
		return
	}
	h.engine.Render(w, r, "auth/login", web.PageData{
		Title:     "Log In | Kisumu Social Adventures",
		ActiveNav: "login",
		Data:      map[string]string{"Next": safeNext},
	})
}

func (h *Handler) SubmitLogin(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
	password := r.FormValue("password")
	next := SanitizeReturnPath(r.FormValue("next"))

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
	if user.Role == "staff" && (next == "" || next == "/login") {
		http.Redirect(w, r, "/staff/scan", http.StatusSeeOther)
		return
	}

	if next != "" {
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
	const forgotGenericSuccess = "If that email is registered, we have sent a password reset link. It is valid for 60 minutes."

	baseURL := strings.TrimRight(strings.TrimSpace(h.appBaseURL), "/")
	if baseURL == "" {
		reqID := httpx.GetRequestID(r)
		if reqID == "" {
			reqID = uuid.New().String()
		}
		slog.ErrorContext(r.Context(), "APP_BASE_URL is empty; refusing to send password reset", "request_id", reqID)
		http.Error(w, fmt.Sprintf("Password reset service is temporarily unavailable. (Request ID: %s)", reqID), http.StatusServiceUnavailable)
		return
	}

	clientIP := httpx.ClientIP(r)
	rateKey := clientIP

	// Rate limit: 5 requests per 15 minutes per IP
	windowStart := time.Now().Add(-15 * time.Minute)
	count, err := h.q.CountRateLimit(r.Context(), gen.CountRateLimitParams{
		Bucket:    "forgot_password",
		Key:       rateKey,
		CreatedAt: windowStart,
	})
	if err == nil && count >= 5 {
		h.engine.Render(w, r, "auth/forgot_password", web.PageData{
			Title: "Forgot Password",
			Error: "Too many password reset requests. Please wait a few minutes before trying again.",
		})
		return
	}
	if err := h.q.RecordRateLimit(r.Context(), gen.RecordRateLimitParams{
		Bucket: "forgot_password",
		Key:    rateKey,
	}); err != nil {
		slog.ErrorContext(r.Context(), "failed to record forgot_password ip rate limit", "error", err)
	}

	email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
	if email == "" || !strings.Contains(email, "@") || len(email) > 254 {
		h.engine.Render(w, r, "auth/forgot_password", web.PageData{
			Title:   "Forgot Password",
			Success: forgotGenericSuccess,
		})
		return
	}

	// Per-email rate limit (max 5 per 15 minutes regardless of IP) using hashed key to keep PII out of rate_limit_events
	emailDigest := sha256.Sum256([]byte(email))
	emailRateKey := hex.EncodeToString(emailDigest[:])
	emailCount, err := h.q.CountRateLimit(r.Context(), gen.CountRateLimitParams{
		Bucket:    "forgot_password:email",
		Key:       emailRateKey,
		CreatedAt: windowStart,
	})
	if err == nil && emailCount >= 5 {
		// Return identical response whether email exists or not so attackers get no oracle and cannot mail-bomb
		h.engine.Render(w, r, "auth/forgot_password", web.PageData{
			Title:   "Forgot Password",
			Success: forgotGenericSuccess,
		})
		return
	}
	if err := h.q.RecordRateLimit(r.Context(), gen.RecordRateLimitParams{
		Bucket: "forgot_password:email",
		Key:    emailRateKey,
	}); err != nil {
		slog.ErrorContext(r.Context(), "failed to record forgot_password email rate limit", "error", err)
	}

	user, err := h.q.GetUserByEmail(r.Context(), email)
	if err == nil && user.IsActive {
		token, err := httpx.GenerateRandomToken(32)
		if err == nil {
			hash := sha256.Sum256([]byte(token))
			txErr := h.db.WithTx(r.Context(), func(q *gen.Queries, tx pgx.Tx) error {
				// Invalidate older unused password reset tokens so only the newest link works
				if err := q.InvalidateUserAuthTokens(r.Context(), gen.InvalidateUserAuthTokensParams{
					UserID:  user.ID,
					Purpose: "password_reset",
				}); err != nil {
					return fmt.Errorf("invalidate older reset tokens: %w", err)
				}
				if _, err := q.CreateAuthToken(r.Context(), gen.CreateAuthTokenParams{
					UserID:    user.ID,
					Purpose:   "password_reset",
					TokenHash: hash[:],
					ExpiresAt: time.Now().Add(60 * time.Minute),
				}); err != nil {
					return fmt.Errorf("create auth token: %w", err)
				}
				return nil
			})
			if txErr != nil {
				slog.ErrorContext(r.Context(), "failed to create password reset token", "error", txErr, "user_id", user.ID.String())
			} else if h.notify != nil {
				resetURL := fmt.Sprintf("%s/reset-password?token=%s", baseURL, token)
				if err := h.notify.SendPasswordReset(r.Context(), user.ID, user.Email, resetURL); err != nil {
					slog.ErrorContext(r.Context(), "failed to queue password reset notification", "error", err, "user_id", user.ID.String())
				}
				// Log user ID only (never log token or email)
				slog.InfoContext(r.Context(), "password reset token created", "user_id", user.ID.String())
			}
		}
	}

	h.engine.Render(w, r, "auth/forgot_password", web.PageData{
		Title:   "Forgot Password",
		Success: forgotGenericSuccess,
	})
}

func setResetPageHeaders(w http.ResponseWriter) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
}

func (h *Handler) ShowResetPassword(w http.ResponseWriter, r *http.Request) {
	setResetPageHeaders(w)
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
	setResetPageHeaders(w)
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

	if err := ValidatePassword(password); err != nil {
		msg := fmt.Sprintf("Password must be at least %d characters long.", MinPasswordLength)
		if errors.Is(err, ErrPasswordTooLong) {
			msg = fmt.Sprintf("Password must not exceed %d characters.", MaxPasswordLength)
		}
		h.engine.Render(w, r, "auth/reset_password", web.PageData{
			Title: "Reset Password",
			Error: msg,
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

	var errInvalidResetToken = errors.New("invalid or expired password reset token")
	var consumedUserID uuid.UUID
	var updatedUserEmail string

	err = h.db.WithTx(r.Context(), func(q *gen.Queries, tx pgx.Tx) error {
		// 1. Atomically consume token in this transaction (gates concurrent double submits)
		consumed, err := q.ConsumeAuthToken(r.Context(), authToken.ID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errInvalidResetToken
			}
			return fmt.Errorf("consume auth token: %w", err)
		}
		consumedUserID = consumed.UserID

		// 2. Update password
		updatedUser, err := q.UpdateUserPassword(r.Context(), gen.UpdateUserPasswordParams{
			ID:           consumed.UserID,
			PasswordHash: newHash,
		})
		if err != nil {
			return fmt.Errorf("update user password: %w", err)
		}
		updatedUserEmail = updatedUser.Email

		// Completing a password reset via the emailed link proves mailbox ownership.
		if !updatedUser.EmailVerifiedAt.Valid {
			if _, vErr := q.VerifyUserEmail(r.Context(), consumed.UserID); vErr != nil {
				return fmt.Errorf("verify email on password reset: %w", vErr)
			}
		}

		// 3. Invalidate all existing user sessions
		if h.revokeSessions != nil {
			err = h.revokeSessions(r.Context(), q, consumed.UserID)
		} else {
			err = q.RevokeAllUserSessions(r.Context(), consumed.UserID)
		}
		if err != nil {
			return fmt.Errorf("revoke user sessions: %w", err)
		}

		// 4. Invalidate all remaining unused password_reset tokens for this user
		if err := q.InvalidateUserAuthTokens(r.Context(), gen.InvalidateUserAuthTokensParams{
			UserID:  consumed.UserID,
			Purpose: "password_reset",
		}); err != nil {
			return fmt.Errorf("invalidate user reset tokens: %w", err)
		}

		return nil
	})
	if err != nil {
		if errors.Is(err, errInvalidResetToken) {
			h.engine.Render(w, r, "auth/reset_password", web.PageData{
				Title: "Reset Password",
				Error: "This password reset link is invalid or has expired. Please request a new one.",
			})
			return
		}
		reqID := httpx.GetRequestID(r)
		if reqID == "" {
			reqID = uuid.New().String()
		}
		slog.ErrorContext(r.Context(), "password reset transaction failed", "error", err, "request_id", reqID)
		http.Error(w, fmt.Sprintf("Failed to reset password. Please try again. (Request ID: %s)", reqID), http.StatusInternalServerError)
		return
	}

	// Send "your password was changed" notification email
	if h.notify != nil && updatedUserEmail != "" {
		if err := h.notify.SendPasswordChanged(r.Context(), consumedUserID, updatedUserEmail); err != nil {
			slog.ErrorContext(r.Context(), "failed to queue password changed notification", "error", err, "user_id", consumedUserID.String())
		}
	}

	// Clear current session cookie if present
	h.auth.ClearSessionCookie(w)

	// Log completion without logging the token
	slog.InfoContext(r.Context(), "password reset completed successfully", "user_id", consumedUserID.String())

	// Redirect to login page
	http.SetCookie(w, &http.Cookie{
		Name:     "flash",
		Value:    "Your password has been reset successfully. Please log in with your new password.",
		Path:     "/",
		MaxAge:   10,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

const verifyEmailGenericError = "This link is invalid or has expired"

func (h *Handler) ShowVerifyEmail(w http.ResponseWriter, r *http.Request) {
	setResetPageHeaders(w)
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if token == "" {
		h.engine.Render(w, r, "auth/verify_email", web.PageData{
			Title: "Verify Your Email | Kisumu Social Adventures",
			Error: verifyEmailGenericError,
		})
		return
	}

	hash := sha256.Sum256([]byte(token))
	if _, err := h.q.GetAuthTokenByHash(r.Context(), gen.GetAuthTokenByHashParams{
		TokenHash: hash[:],
		Purpose:   "email_verify",
	}); err != nil {
		h.engine.Render(w, r, "auth/verify_email", web.PageData{
			Title: "Verify Your Email | Kisumu Social Adventures",
			Error: verifyEmailGenericError,
		})
		return
	}

	h.engine.Render(w, r, "auth/verify_email", web.PageData{
		Title: "Verify Your Email | Kisumu Social Adventures",
		Data: map[string]any{
			"Token": token,
		},
	})
}

func (h *Handler) SubmitVerifyEmail(w http.ResponseWriter, r *http.Request) {
	setResetPageHeaders(w)
	if err := r.ParseForm(); err != nil {
		h.engine.Render(w, r, "auth/verify_email", web.PageData{
			Title: "Verify Your Email | Kisumu Social Adventures",
			Error: verifyEmailGenericError,
		})
		return
	}

	token := strings.TrimSpace(r.FormValue("token"))
	if token == "" {
		h.engine.Render(w, r, "auth/verify_email", web.PageData{
			Title: "Verify Your Email | Kisumu Social Adventures",
			Error: verifyEmailGenericError,
		})
		return
	}

	hash := sha256.Sum256([]byte(token))
	authToken, err := h.q.GetAuthTokenByHash(r.Context(), gen.GetAuthTokenByHashParams{
		TokenHash: hash[:],
		Purpose:   "email_verify",
	})
	if err != nil {
		h.engine.Render(w, r, "auth/verify_email", web.PageData{
			Title: "Verify Your Email | Kisumu Social Adventures",
			Error: verifyEmailGenericError,
		})
		return
	}

	var errInvalidVerifyToken = errors.New("invalid or expired email verification token")
	var verifiedUserID uuid.UUID
	err = h.db.WithTx(r.Context(), func(q *gen.Queries, tx pgx.Tx) error {
		consumed, cErr := q.ConsumeAuthToken(r.Context(), authToken.ID)
		if cErr != nil {
			if errors.Is(cErr, pgx.ErrNoRows) {
				return errInvalidVerifyToken
			}
			return fmt.Errorf("consume email verify token: %w", cErr)
		}
		verifiedUserID = consumed.UserID
		if _, vErr := q.VerifyUserEmail(r.Context(), consumed.UserID); vErr != nil {
			return fmt.Errorf("verify user email: %w", vErr)
		}
		if iErr := q.InvalidateUserAuthTokens(r.Context(), gen.InvalidateUserAuthTokensParams{
			UserID:  consumed.UserID,
			Purpose: "email_verify",
		}); iErr != nil {
			return fmt.Errorf("invalidate remaining verify tokens: %w", iErr)
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, errInvalidVerifyToken) {
			h.engine.Render(w, r, "auth/verify_email", web.PageData{
				Title: "Verify Your Email | Kisumu Social Adventures",
				Error: verifyEmailGenericError,
			})
			return
		}
		reqID := httpx.GetRequestID(r)
		if reqID == "" {
			reqID = uuid.New().String()
		}
		slog.ErrorContext(r.Context(), "email verification transaction failed", "error", err, "request_id", reqID)
		http.Error(w, fmt.Sprintf("Failed to verify email. Please try again. (Request ID: %s)", reqID), http.StatusInternalServerError)
		return
	}

	slog.InfoContext(r.Context(), "email verified successfully", "user_id", verifiedUserID.String())
	h.engine.Render(w, r, "auth/verify_email", web.PageData{
		Title: "Email Verified | Kisumu Social Adventures",
		Data: map[string]any{
			"Verified": true,
		},
	})
}

func (h *Handler) ResendVerifyEmail(w http.ResponseWriter, r *http.Request) {
	setResetPageHeaders(w)
	user := CurrentUser(r)
	if user == nil {
		http.Redirect(w, r, "/login?next=/account", http.StatusSeeOther)
		return
	}
	if user.EmailVerified {
		h.engine.Render(w, r, "auth/verify_email", web.PageData{
			Title: "Email Verified | Kisumu Social Adventures",
			Data: map[string]any{
				"Verified": true,
			},
		})
		return
	}

	windowStart := time.Now().Add(-1 * time.Hour)
	userCnt, uErr := h.q.CountRateLimit(r.Context(), gen.CountRateLimitParams{
		Bucket:    "verify_email_resend:user",
		Key:       user.ID.String(),
		CreatedAt: windowStart,
	})
	ipCnt, iErr := h.q.CountRateLimit(r.Context(), gen.CountRateLimitParams{
		Bucket:    "verify_email_resend:ip",
		Key:       httpx.ClientIP(r),
		CreatedAt: windowStart,
	})
	if (uErr == nil && userCnt >= 3) || (iErr == nil && ipCnt >= 10) {
		h.engine.RenderStatus(w, r, http.StatusTooManyRequests, "auth/verify_email", web.PageData{
			Title: "Verify Your Email | Kisumu Social Adventures",
			Error: "Please wait before asking again",
		})
		return
	}

	_ = h.q.RecordRateLimit(r.Context(), gen.RecordRateLimitParams{
		Bucket: "verify_email_resend:user",
		Key:    user.ID.String(),
	})
	_ = h.q.RecordRateLimit(r.Context(), gen.RecordRateLimitParams{
		Bucket: "verify_email_resend:ip",
		Key:    httpx.ClientIP(r),
	})

	vToken, err := httpx.GenerateRandomToken(32)
	if err != nil {
		reqID := httpx.GetRequestID(r)
		slog.ErrorContext(r.Context(), "failed to generate verify resend token", "error", err, "request_id", reqID)
		http.Error(w, "Failed to send verification email", http.StatusInternalServerError)
		return
	}
	vHash := sha256.Sum256([]byte(vToken))

	txErr := h.db.WithTx(r.Context(), func(q *gen.Queries, tx pgx.Tx) error {
		if err := q.InvalidateUserAuthTokens(r.Context(), gen.InvalidateUserAuthTokensParams{
			UserID:  user.ID,
			Purpose: "email_verify",
		}); err != nil {
			return fmt.Errorf("invalidate older verify tokens: %w", err)
		}
		if _, err := q.CreateAuthToken(r.Context(), gen.CreateAuthTokenParams{
			UserID:    user.ID,
			Purpose:   "email_verify",
			TokenHash: vHash[:],
			ExpiresAt: time.Now().Add(48 * time.Hour),
		}); err != nil {
			return fmt.Errorf("create verify token: %w", err)
		}
		return nil
	})
	if txErr != nil {
		reqID := httpx.GetRequestID(r)
		slog.ErrorContext(r.Context(), "failed to store verify resend token", "error", txErr, "request_id", reqID)
		http.Error(w, "Failed to send verification email", http.StatusInternalServerError)
		return
	}

	if h.notify != nil {
		baseURL := strings.TrimRight(strings.TrimSpace(h.appBaseURL), "/")
		if baseURL == "" {
			baseURL = "https://kisumusocialadventures.co.ke"
		}
		verifyURL := fmt.Sprintf("%s/verify-email?token=%s", baseURL, vToken)
		dedupeKey := fmt.Sprintf("email:verify_email:resend:%s:%x", user.ID.String(), vHash[:8])
		if qErr := h.notify.SendVerifyEmail(r.Context(), user.ID, user.Email, user.FullName, verifyURL, dedupeKey); qErr != nil {
			slog.ErrorContext(r.Context(), "failed to queue verify resend email", "error", qErr, "user_id", user.ID.String())
		}
	}

	h.engine.Render(w, r, "auth/verify_email", web.PageData{
		Title:   "Verify Your Email | Kisumu Social Adventures",
		Success: "We sent a new verification link to your email.",
	})
}

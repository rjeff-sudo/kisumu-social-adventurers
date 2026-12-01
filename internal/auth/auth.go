package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"golang.org/x/crypto/argon2"
)

const (
	MinPasswordLength = 8
	MaxPasswordLength = 128
)

var (
	ErrInvalidPhone     = errors.New("invalid Kenyan phone number (must be 07... or 01...)")
	ErrPasswordTooShort = errors.New("password must be at least 8 characters")
	ErrPasswordTooLong  = errors.New("password must not exceed 128 characters")
	phoneRegex          = regexp.MustCompile(`^254[17][0-9]{8}$`)
)

func ValidatePassword(password string) error {
	if len(password) < MinPasswordLength {
		return ErrPasswordTooShort
	}
	if len(password) > MaxPasswordLength {
		return ErrPasswordTooLong
	}
	return nil
}

func NormalizePhone(input string) (string, error) {
	cleaned := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, input)

	if strings.HasPrefix(cleaned, "254") && len(cleaned) == 12 {
		if phoneRegex.MatchString(cleaned) {
			return cleaned, nil
		}
	} else if (strings.HasPrefix(cleaned, "07") || strings.HasPrefix(cleaned, "01")) && len(cleaned) == 10 {
		normalized := "254" + cleaned[1:]
		if phoneRegex.MatchString(normalized) {
			return normalized, nil
		}
	} else if (strings.HasPrefix(cleaned, "7") || strings.HasPrefix(cleaned, "1")) && len(cleaned) == 9 {
		normalized := "254" + cleaned
		if phoneRegex.MatchString(normalized) {
			return normalized, nil
		}
	}

	return "", ErrInvalidPhone
}

const (
	argonMemory  = 64 * 1024
	argonTime    = 1
	argonThreads = 4
	argonKeyLen  = 32
)

func HashPassword(password string) (string, error) {
	if err := ValidatePassword(password); err != nil {
		return "", err
	}

	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("read random salt: %w", err)
	}

	hash := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)

	b64Salt := base64.RawStdEncoding.EncodeToString(salt)
	b64Hash := base64.RawStdEncoding.EncodeToString(hash)

	encoded := fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonTime, argonThreads, b64Salt, b64Hash)

	return encoded, nil
}

func CheckPassword(password, encodedHash string) (bool, error) {
	parts := strings.Split(encodedHash, "$")
	if len(parts) != 6 {
		return false, errors.New("invalid hash format")
	}

	var version int
	var memory uint32
	var time uint32
	var threads uint8

	_, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &time, &threads)
	if err != nil {
		return false, fmt.Errorf("parse hash params: %w", err)
	}
	_, _ = fmt.Sscanf(parts[2], "v=%d", &version)

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false, fmt.Errorf("decode salt: %w", err)
	}

	expectedHash, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return false, fmt.Errorf("decode hash: %w", err)
	}

	actualHash := argon2.IDKey([]byte(password), salt, time, memory, threads, uint32(len(expectedHash)))

	if subtle.ConstantTimeCompare(actualHash, expectedHash) == 1 {
		return true, nil
	}
	return false, nil
}

type Service struct {
	q          *gen.Queries
	cookieName string
	isProd     bool
}

func NewService(q *gen.Queries, cookieName string, isProd bool) *Service {
	return &Service{
		q:          q,
		cookieName: cookieName,
		isProd:     isProd,
	}
}

func (s *Service) Authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(s.cookieName)
		if err != nil || cookie.Value == "" {
			next.ServeHTTP(w, r)
			return
		}

		rawToken := cookie.Value
		hash := sha256.Sum256([]byte(rawToken))

		session, err := s.q.GetSessionByTokenHash(r.Context(), hash[:])
		if err != nil {
			// Invalid or expired session cookie -> clear it
			http.SetCookie(w, &http.Cookie{
				Name:     s.cookieName,
				Value:    "",
				Path:     "/",
				MaxAge:   -1,
				HttpOnly: true,
				Secure:   s.isProd,
				SameSite: http.SameSiteLaxMode,
			})
			next.ServeHTTP(w, r)
			return
		}

		if !session.IsActive {
			next.ServeHTTP(w, r)
			return
		}

		userCtx := &httpx.UserContext{
			ID:            session.UserID,
			FullName:      session.FullName,
			Email:         session.Email,
			Phone:         session.Phone,
			Role:          session.Role,
			IsActive:      session.IsActive,
			EmailVerified: session.EmailVerifiedAt.Valid,
		}

		ctx := context.WithValue(r.Context(), httpx.UserKey, userCtx)
		ctx = context.WithValue(ctx, httpx.SessionKey, session)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Service) SetSessionCookie(w http.ResponseWriter, rawToken string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.cookieName,
		Value:    rawToken,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   s.isProd,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Service) ClearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.cookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.isProd,
		SameSite: http.SameSiteLaxMode,
	})
}

func CurrentUser(r *http.Request) *httpx.UserContext {
	return httpx.CurrentUser(r)
}

func RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := CurrentUser(r)
		if u == nil {
			if strings.Contains(r.Header.Get("Accept"), "application/json") {
				httpx.ErrorJSON(w, http.StatusUnauthorized, "unauthorized", "Please log in to continue", httpx.GetRequestID(r))
				return
			}
			http.Redirect(w, r, "/login?next="+r.URL.Path, http.StatusSeeOther)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func RequireRole(roles ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u := CurrentUser(r)
			if u == nil {
				if strings.Contains(r.Header.Get("Accept"), "application/json") {
					httpx.ErrorJSON(w, http.StatusUnauthorized, "unauthorized", "Please log in to continue", httpx.GetRequestID(r))
					return
				}
				http.Redirect(w, r, "/login?next="+r.URL.Path, http.StatusSeeOther)
				return
			}

			allowed := false
			for _, role := range roles {
				if u.Role == role {
					allowed = true
					break
				}
			}

			if !allowed {
				http.Error(w, "Access Denied: You do not have permission to view this resource", http.StatusForbidden)
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

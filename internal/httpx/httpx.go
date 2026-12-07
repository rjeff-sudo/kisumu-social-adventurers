package httpx

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

type contextKey string

const (
	RequestIDKey contextKey = "request_id"
	CSRFTokenKey contextKey = "csrf_token"
	UserKey      contextKey = "auth_user"
	SessionKey   contextKey = "auth_session"
)

type UserContext struct {
	ID            uuid.UUID
	FullName      string
	Email         string
	Phone         *string
	Role          string
	IsActive      bool
	EmailVerified bool
}

func CurrentUser(r *http.Request) *UserContext {
	if u, ok := r.Context().Value(UserKey).(*UserContext); ok {
		return u
	}
	return nil
}

func GenerateRandomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := r.Header.Get("X-Request-ID")
		if reqID == "" {
			token, _ := GenerateRandomToken(12)
			reqID = token
		}
		w.Header().Set("X-Request-ID", reqID)
		ctx := context.WithValue(r.Context(), RequestIDKey, reqID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func GetRequestID(r *http.Request) string {
	if val, ok := r.Context().Value(RequestIDKey).(string); ok {
		return val
	}
	return ""
}

type statusResponseWriter struct {
	http.ResponseWriter
	statusCode int
}

func (s *statusResponseWriter) WriteHeader(code int) {
	s.statusCode = code
	s.ResponseWriter.WriteHeader(code)
}

var (
	redactedSecretsMu sync.RWMutex
	redactedSecrets   []string
	hooksPathRegex    = regexp.MustCompile(`(/hooks/)[^\s/?#]+`)
	queryTokenRegex   = regexp.MustCompile(`(?i)([?&](?:token|secret|passkey|code|api_key)=)[^&\s"'#\\]+`)
)

// RegisterRedactedSecret registers a secret (such as MPESA_CALLBACK_SECRET) that must be redacted from logs.
func RegisterRedactedSecret(secret string) {
	trimmed := strings.TrimSpace(secret)
	if trimmed == "" {
		return
	}
	redactedSecretsMu.Lock()
	defer redactedSecretsMu.Unlock()
	for _, s := range redactedSecrets {
		if s == trimmed {
			return
		}
	}
	redactedSecrets = append(redactedSecrets, trimmed)
}

// SanitizePath sanitizes a URL path or path+query string for safe logging:
// 1. Any path under /hooks/ becomes /hooks/[redacted].
// 2. Any path containing sensitive tokens (/tickets/{ref}, /pay/{ref}, /reset/..., /verify/...) has the token redacted.
// 3. Any occurrence of configured or extra callback secrets is redacted ([redacted]).
func SanitizePath(rawPath string, extraSecrets ...string) string {
	if rawPath == "" {
		return ""
	}

	// Split path and query if present
	pathOnly := rawPath
	queryStr := ""
	if idx := strings.Index(rawPath, "?"); idx != -1 {
		pathOnly = rawPath[:idx]
		queryStr = rawPath[idx:]
	}

	sanitized := pathOnly

	// 1. Any path under /hooks/ must become /hooks/[redacted]
	if sanitized == "/hooks" || sanitized == "/hooks/" || strings.HasPrefix(sanitized, "/hooks/") {
		sanitized = "/hooks/[redacted]"
	} else {
		// 2. Redact private tokens in routes
		if strings.HasPrefix(sanitized, "/tickets/") {
			// /tickets/{ref} or /tickets/{ref}/{seat}/qr.png
			parts := strings.Split(sanitized, "/")
			if len(parts) >= 3 && parts[2] != "" {
				parts[2] = "[redacted]"
				sanitized = strings.Join(parts, "/")
			}
		} else if strings.HasPrefix(sanitized, "/pay/") {
			// /pay/{ref}, /pay/{ref}/start, /pay/{ref}/status
			parts := strings.Split(sanitized, "/")
			if len(parts) >= 3 && parts[2] != "" {
				parts[2] = "[redacted]"
				sanitized = strings.Join(parts, "/")
			}
		} else if strings.HasPrefix(sanitized, "/account/bookings/") {
			// /account/bookings/{ref}/cancel
			parts := strings.Split(sanitized, "/")
			if len(parts) >= 4 && parts[3] != "" {
				parts[3] = "[redacted]"
				sanitized = strings.Join(parts, "/")
			}
		} else if strings.HasPrefix(sanitized, "/reset/") ||
			strings.HasPrefix(sanitized, "/reset-password/") ||
			strings.HasPrefix(sanitized, "/verify/") ||
			strings.HasPrefix(sanitized, "/verify-email/") {
			parts := strings.Split(sanitized, "/")
			if len(parts) >= 3 && parts[2] != "" {
				parts[2] = "[redacted]"
				sanitized = strings.Join(parts, "/")
			}
		}
	}

	// 3. Sanitize query parameters if present
	if queryStr != "" {
		sanitized += sanitizeQuery(queryStr, extraSecrets...)
	}

	// 4. Redact configured callback secrets appearing anywhere (e.g. mistyped URLs)
	sanitized = redactSecrets(sanitized, extraSecrets...)

	return sanitized
}

func sanitizeQuery(queryStr string, extraSecrets ...string) string {
	if queryStr == "" || queryStr == "?" {
		return queryStr
	}
	vals, err := url.ParseQuery(strings.TrimPrefix(queryStr, "?"))
	if err != nil {
		return redactSecrets(queryStr, extraSecrets...)
	}
	sensitiveKeys := map[string]bool{
		"token":    true,
		"secret":   true,
		"key":      true,
		"passkey":  true,
		"code":     true,
		"password": true,
		"api_key":  true,
	}
	for k := range vals {
		lowerK := strings.ToLower(k)
		if sensitiveKeys[lowerK] || strings.Contains(lowerK, "token") || strings.Contains(lowerK, "secret") {
			vals[k] = []string{"[redacted]"}
		} else {
			for i, v := range vals[k] {
				vals[k][i] = SanitizePath(v, extraSecrets...)
			}
		}
	}
	return "?" + vals.Encode()
}

func redactSecrets(s string, extraSecrets ...string) string {
	// First redact any /hooks/<secret> and ?token=<val> patterns that might be embedded in text
	s = hooksPathRegex.ReplaceAllString(s, "${1}[redacted]")
	s = queryTokenRegex.ReplaceAllStringFunc(s, func(match string) string {
		eqIdx := strings.Index(match, "=")
		if eqIdx == -1 {
			return match
		}
		val := match[eqIdx+1:]
		if val == "%5Bredacted%5D" || val == "[redacted]" {
			return match
		}
		return match[:eqIdx+1] + "[redacted]"
	})

	redactedSecretsMu.RLock()
	allSecrets := make([]string, len(redactedSecrets), len(redactedSecrets)+len(extraSecrets))
	copy(allSecrets, redactedSecrets)
	redactedSecretsMu.RUnlock()

	allSecrets = append(allSecrets, extraSecrets...)

	for _, sec := range allSecrets {
		trimmed := strings.TrimSpace(sec)
		if trimmed != "" {
			s = strings.ReplaceAll(s, trimmed, "[redacted]")
		}
	}
	return s
}

// SanitizeValue redacts secrets and tokens from error or string values (useful for panic and error logs).
func SanitizeValue(v any, extraSecrets ...string) any {
	if v == nil {
		return nil
	}
	switch val := v.(type) {
	case string:
		return redactSecrets(val, extraSecrets...)
	case error:
		return errors.New(redactSecrets(val.Error(), extraSecrets...))
	default:
		return v
	}
}

func Logger(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			sw := &statusResponseWriter{ResponseWriter: w, statusCode: http.StatusOK}
			reqID := GetRequestID(r)

			next.ServeHTTP(sw, r)

			duration := time.Since(start)
			logger.Info("http request",
				slog.String("request_id", reqID),
				slog.String("method", r.Method),
				slog.String("path", SanitizePath(r.URL.Path)),
				slog.Int("status", sw.statusCode),
				slog.Duration("duration", duration),
				slog.String("ip", ClientIP(r)),
			)
		})
	}
}

func Recoverer(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if err := recover(); err != nil {
					reqID := GetRequestID(r)
					logger.Error("panic recovered",
						slog.String("request_id", reqID),
						slog.String("method", r.Method),
						slog.String("path", SanitizePath(r.URL.Path)),
						slog.Any("error", SanitizeValue(err)),
					)
					http.Error(w, "Internal Server Error (Ref: "+reqID+")", http.StatusInternalServerError)
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}

func SecurityHeaders(isProd bool) func(http.Handler) http.Handler {
	const cspReportOnly = "default-src 'self'; script-src 'self' 'unsafe-inline' https://static.cloudflareinsights.com; style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; font-src 'self' https://fonts.gstatic.com; img-src 'self' data:; connect-src 'self' https://cloudflareinsights.com; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
			w.Header().Set("X-XSS-Protection", "1; mode=block")
			w.Header().Set("Content-Security-Policy-Report-Only", cspReportOnly)
			if isProd {
				w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
			}
			next.ServeHTTP(w, r)
		})
	}
}

const (
	csrfCookieName    = "ksa_csrf"
	maxNormalBodySize = 1 << 20  // 1 MB for normal state-changing requests
	maxUploadBodySize = 32 << 20 // 32 MB for authenticated admin upload routes
)

func isAdminUploadRoute(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	u := CurrentUser(r)
	if u == nil || u.Role != "admin" {
		return false
	}
	p := r.URL.Path
	if strings.HasPrefix(p, "/admin/events/") && strings.HasSuffix(p, "/photos") {
		return true
	}
	if p == "/admin/lodges" {
		return true
	}
	if strings.HasPrefix(p, "/admin/lodges/") && !strings.HasSuffix(p, "/toggle") && !strings.HasSuffix(p, "/edit") {
		rest := strings.TrimPrefix(p, "/admin/lodges/")
		return rest != "" && !strings.Contains(rest, "/")
	}
	return false
}

func CSRF(isProd bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Exclude Safaricom M-Pesa webhooks (/hooks/...)
			if strings.HasPrefix(r.URL.Path, "/hooks/") {
				next.ServeHTTP(w, r)
				return
			}

			var token string
			cookie, err := r.Cookie(csrfCookieName)
			if err != nil || cookie.Value == "" {
				token, _ = GenerateRandomToken(24)
				http.SetCookie(w, &http.Cookie{
					Name:     csrfCookieName,
					Value:    token,
					Path:     "/",
					HttpOnly: false, // Accessible to client scripts if needed
					Secure:   isProd,
					SameSite: http.SameSiteLaxMode,
					MaxAge:   86400 * 7,
				})
			} else {
				token = cookie.Value
			}

			ctx := context.WithValue(r.Context(), CSRFTokenKey, token)

			// State-changing methods require validation with a body size limit applied BEFORE form parsing.
			if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodDelete {
				limit := int64(maxNormalBodySize)
				if isAdminUploadRoute(r) {
					limit = int64(maxUploadBodySize)
				}
				r.Body = http.MaxBytesReader(w, r.Body, limit)

				formToken := r.Header.Get("X-CSRF-Token")
				if formToken == "" {
					ct := strings.ToLower(r.Header.Get("Content-Type"))
					var parseErr error
					if strings.HasPrefix(ct, "multipart/form-data") {
						parseErr = r.ParseMultipartForm(limit)
					} else {
						parseErr = r.ParseForm()
					}
					if parseErr != nil {
						var maxErr *http.MaxBytesError
						if errors.As(parseErr, &maxErr) {
							http.Error(w, "Request body too large", http.StatusRequestEntityTooLarge)
							return
						}
					}
					formToken = r.FormValue("csrf_token")
				}
				if formToken == "" || subtle.ConstantTimeCompare([]byte(token), []byte(formToken)) != 1 {
					http.Error(w, "Invalid or missing CSRF token", http.StatusForbidden)
					return
				}
			}

			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func GetCSRFToken(r *http.Request) string {
	if val, ok := r.Context().Value(CSRFTokenKey).(string); ok {
		return val
	}
	return ""
}

type MemoryRateLimiter struct {
	mu      sync.Mutex
	entries map[string][]time.Time
}

func NewMemoryRateLimiter() *MemoryRateLimiter {
	return &MemoryRateLimiter{
		entries: make(map[string][]time.Time),
	}
}

func (m *MemoryRateLimiter) Allow(key string, limit int, window time.Duration) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	cutoff := now.Add(-window)

	var valid []time.Time
	for _, t := range m.entries[key] {
		if t.After(cutoff) {
			valid = append(valid, t)
		}
	}

	if len(valid) >= limit {
		m.entries[key] = valid
		return false
	}

	valid = append(valid, now)
	m.entries[key] = valid
	return true
}

func ClientIP(r *http.Request) string {
	if cfIP := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cfIP != "" {
		if ip := net.ParseIP(cfIP); ip != nil {
			return ip.String()
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		if ip := net.ParseIP(host); ip != nil {
			return ip.String()
		}
	}
	if ip := net.ParseIP(strings.TrimSpace(r.RemoteAddr)); ip != nil {
		return ip.String()
	}
	return r.RemoteAddr
}

func ParseIP(s string) *netip.Addr {
	if addr, err := netip.ParseAddr(s); err == nil {
		return &addr
	}
	return nil
}

func JSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func ErrorJSON(w http.ResponseWriter, status int, code, message, reqID string) {
	JSON(w, status, map[string]any{
		"error": map[string]string{
			"code":       code,
			"message":    message,
			"request_id": reqID,
		},
	})
}

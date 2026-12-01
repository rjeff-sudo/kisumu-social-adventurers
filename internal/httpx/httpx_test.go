package httpx

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseIP(t *testing.T) {
	tests := []struct {
		input string
		valid bool
	}{
		{"127.0.0.1", true},
		{"192.168.1.100", true},
		{"::1", true},
		{"2001:db8::1", true},
		{"invalid-ip", false},
		{"", false},
	}

	for _, tc := range tests {
		got := ParseIP(tc.input)
		if tc.valid && got == nil {
			t.Errorf("ParseIP(%q) expected valid netip.Addr, got nil", tc.input)
		}
		if !tc.valid && got != nil {
			t.Errorf("ParseIP(%q) expected nil, got %v", tc.input, got)
		}
	}
}

func TestMemoryRateLimiter(t *testing.T) {
	rl := NewMemoryRateLimiter()
	key := "test_ip"

	// 5 requests allowed in 1 second window
	for i := 0; i < 5; i++ {
		if !rl.Allow(key, 5, time.Second) {
			t.Errorf("request %d should have been allowed", i+1)
		}
	}

	// 6th request should be rejected
	if rl.Allow(key, 5, time.Second) {
		t.Errorf("6th request should have been rejected")
	}
}

func TestSanitizePath(t *testing.T) {
	callbackSecret := "my-confidential-cb-token-2026"
	RegisterRedactedSecret(callbackSecret)

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "valid callback path under /hooks/",
			input:    "/hooks/my-confidential-cb-token-2026/stk",
			expected: "/hooks/[redacted]",
		},
		{
			name:     "wrong/unauthorized secret under /hooks/",
			input:    "/hooks/wrong-unauthorized-secret/stk",
			expected: "/hooks/[redacted]",
		},
		{
			name:     "bare /hooks",
			input:    "/hooks",
			expected: "/hooks/[redacted]",
		},
		{
			name:     "bare /hooks/",
			input:    "/hooks/",
			expected: "/hooks/[redacted]",
		},
		{
			name:     "mistyped URL containing callback secret in path",
			input:    "/stk/my-confidential-cb-token-2026",
			expected: "/stk/[redacted]",
		},
		{
			name:     "mistyped singular hook path",
			input:    "/hook/my-confidential-cb-token-2026/stk",
			expected: "/hook/[redacted]/stk",
		},
		{
			name:     "secret at root path",
			input:    "/my-confidential-cb-token-2026",
			expected: "/[redacted]",
		},
		{
			name:     "ticket view route with ref",
			input:    "/tickets/KSA-ABC123",
			expected: "/tickets/[redacted]",
		},
		{
			name:     "ticket QR code route with ref and seat",
			input:    "/tickets/KSA-ABC123/1/qr.png",
			expected: "/tickets/[redacted]/1/qr.png",
		},
		{
			name:     "pay view route with ref",
			input:    "/pay/KSA-ABC123",
			expected: "/pay/[redacted]",
		},
		{
			name:     "pay start route with ref",
			input:    "/pay/KSA-ABC123/start",
			expected: "/pay/[redacted]/start",
		},
		{
			name:     "pay status route with ref",
			input:    "/pay/KSA-ABC123/status",
			expected: "/pay/[redacted]/status",
		},
		{
			name:     "account booking cancel route with ref",
			input:    "/account/bookings/KSA-ABC123/cancel",
			expected: "/account/bookings/[redacted]/cancel",
		},
		{
			name:     "password reset route with token",
			input:    "/reset/tok_secret_reset_999",
			expected: "/reset/[redacted]",
		},
		{
			name:     "password reset long route with token",
			input:    "/reset-password/tok_secret_reset_999",
			expected: "/reset-password/[redacted]",
		},
		{
			name:     "password reset query route with token",
			input:    "/reset-password?token=tok_secret_reset_query_999",
			expected: "/reset-password?token=%5Bredacted%5D",
		},
		{
			name:     "verify email route with token",
			input:    "/verify/tok_secret_verify_888",
			expected: "/verify/[redacted]",
		},
		{
			name:     "verify email long route with token",
			input:    "/verify-email/tok_secret_verify_888",
			expected: "/verify-email/[redacted]",
		},
		{
			name:     "query parameter with ticket reference",
			input:    "/login?next=/tickets/KSA-ABC123",
			expected: "/login?next=%2Ftickets%2F%5Bredacted%5D",
		},
		{
			name:     "query parameter with token",
			input:    "/auth/callback?token=supersecrettoken",
			expected: "/auth/callback?token=%5Bredacted%5D",
		},
		{
			name:     "public route remains unchanged",
			input:    "/events/lake-victoria-sunset",
			expected: "/events/lake-victoria-sunset",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizePath(tc.input)
			if got != tc.expected {
				t.Errorf("SanitizePath(%q) = %q, expected %q", tc.input, got, tc.expected)
			}
			if strings.Contains(got, callbackSecret) {
				t.Errorf("Security leak! Result %q contains secret %q", got, callbackSecret)
			}
		})
	}
}

func TestLoggerMiddlewareRedaction(t *testing.T) {
	secret := "secret-daraja-hook-token-7777"
	RegisterRedactedSecret(secret)

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))

	handler := Logger(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))

	ticketRef := "KSA-CONFIDENTIAL-TICKET-456"
	payRef := "KSA-CONFIDENTIAL-PAY-789"
	resetTok := "tok-super-confidential-reset-123"

	requests := []*http.Request{
		// 1. Valid webhook callback
		httptest.NewRequest(http.MethodPost, fmt.Sprintf("/hooks/%s/stk", secret), nil),
		// 2. Wrong webhook callback
		httptest.NewRequest(http.MethodPost, "/hooks/unauthorized-attacker-secret/stk", nil),
		// 3. Mistyped URL with secret
		httptest.NewRequest(http.MethodGet, fmt.Sprintf("/stk/%s", secret), nil),
		// 4. Ticket URL
		httptest.NewRequest(http.MethodGet, fmt.Sprintf("/tickets/%s", ticketRef), nil),
		// 5. Pay URL
		httptest.NewRequest(http.MethodGet, fmt.Sprintf("/pay/%s", payRef), nil),
		// 6. Password reset URL
		httptest.NewRequest(http.MethodGet, fmt.Sprintf("/reset/%s", resetTok), nil),
	}

	for _, req := range requests {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
	}

	loggedOutput := logBuf.String()

	// Prohibit all secrets and private tokens from appearing in the log
	prohibited := []string{
		secret,
		"unauthorized-attacker-secret",
		ticketRef,
		payRef,
		resetTok,
	}

	for _, p := range prohibited {
		if strings.Contains(loggedOutput, p) {
			t.Fatalf("Security leak: log output contains sensitive value %q:\n%s", p, loggedOutput)
		}
	}

	// Verify required redacted replacements exist
	expectedRedacted := []string{
		`"path":"/hooks/[redacted]"`,
		`"path":"/stk/[redacted]"`,
		`"path":"/tickets/[redacted]"`,
		`"path":"/pay/[redacted]"`,
		`"path":"/reset/[redacted]"`,
	}

	for _, exp := range expectedRedacted {
		if !strings.Contains(loggedOutput, exp) {
			t.Errorf("Expected log output to contain %q, but was:\n%s", exp, loggedOutput)
		}
	}
}

func TestRecovererPanicLogRedaction(t *testing.T) {
	secret := "secret-panic-token-8888"
	RegisterRedactedSecret(secret)

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))

	panicHandler := Recoverer(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic(fmt.Sprintf("database failure on secret %s", secret))
	}))

	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/hooks/%s/stk", secret), nil)
	rec := httptest.NewRecorder()

	panicHandler.ServeHTTP(rec, req)

	logOutput := logBuf.String()

	if strings.Contains(logOutput, secret) {
		t.Fatalf("Security leak: panic log output contains secret %q:\n%s", secret, logOutput)
	}
	if !strings.Contains(logOutput, "[redacted]") {
		t.Errorf("Expected panic log output to contain [redacted], got:\n%s", logOutput)
	}
	if !strings.Contains(logOutput, `"path":"/hooks/[redacted]"`) {
		t.Errorf("Expected panic log to have sanitized path, got:\n%s", logOutput)
	}
}

func TestClientIP(t *testing.T) {
	t.Run("ignores spoofed X-Forwarded-For and X-Real-IP", func(t *testing.T) {
		reqPlain := httptest.NewRequest(http.MethodGet, "/", nil)
		reqPlain.RemoteAddr = "172.68.10.20:54321"

		reqSpoof := httptest.NewRequest(http.MethodGet, "/", nil)
		reqSpoof.RemoteAddr = "172.68.10.20:54321"
		reqSpoof.Header.Set("X-Forwarded-For", "1.1.1.1, 2.2.2.2")
		reqSpoof.Header.Set("X-Real-IP", "8.8.8.8")

		if gotPlain, gotSpoof := ClientIP(reqPlain), ClientIP(reqSpoof); gotPlain != gotSpoof || gotSpoof != "172.68.10.20" {
			t.Fatalf("expected spoofed headers to be ignored and yield %q; plain=%q spoof=%q", "172.68.10.20", gotPlain, gotSpoof)
		}
	})

	t.Run("uses CF-Connecting-IP when valid", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "172.68.10.20:54321"
		req.Header.Set("CF-Connecting-IP", "41.90.12.34")
		req.Header.Set("X-Forwarded-For", "9.9.9.9")

		if got := ClientIP(req); got != "41.90.12.34" {
			t.Fatalf("expected CF-Connecting-IP 41.90.12.34, got %q", got)
		}

		reqV6 := httptest.NewRequest(http.MethodGet, "/", nil)
		reqV6.RemoteAddr = "172.68.10.20:54321"
		reqV6.Header.Set("CF-Connecting-IP", "2001:db8::1")
		if got := ClientIP(reqV6); got != "2001:db8::1" {
			t.Fatalf("expected IPv6 CF-Connecting-IP 2001:db8::1, got %q", got)
		}
	})

	t.Run("ignores garbage CF-Connecting-IP and falls back to RemoteAddr host", func(t *testing.T) {
		for _, bad := range []string{"not-an-ip", "41.90.12.34, 1.2.3.4", "999.999.999.999", "41.90.12.34:8080"} {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = "198.51.100.77:4321"
			req.Header.Set("CF-Connecting-IP", bad)

			if got := ClientIP(req); got != "198.51.100.77" {
				t.Errorf("CF-Connecting-IP=%q: expected fallback to 198.51.100.77, got %q", bad, got)
			}
		}
	})
}

func TestSanitizeValueRedactsResetPasswordQueryToken(t *testing.T) {
	msg := "link https://kisumu.example/reset-password?token=SUPER_SECRET_RESET_ABC123 failed"
	sanitized := SanitizeValue(msg).(string)
	if strings.Contains(sanitized, "SUPER_SECRET_RESET_ABC123") {
		t.Fatalf("expected reset token to be redacted from log string, got: %s", sanitized)
	}
	if !strings.Contains(sanitized, "/reset-password?token=[redacted]") {
		t.Errorf("expected redacted reset-password token placeholder, got: %s", sanitized)
	}
}

package payments_test

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
)

func TestWebhookUnauthorizedAttemptLogRedaction(t *testing.T) {
	var logBuf bytes.Buffer
	testLogger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	origLogger := slog.Default()
	slog.SetDefault(testLogger)
	defer slog.SetDefault(origLogger)

	realSecret := "top-secret-callback-token-9999"
	cfg := &config.Config{
		MpesaSecretHook: realSecret,
	}

	handler := payments.NewWebhookHandler(cfg, nil, nil, nil)

	// 1. Wrong/unauthorized attempt
	reqWrong := httptest.NewRequest(http.MethodPost, "/hooks/attacker-guessed-secret/stk", nil)
	recWrong := httptest.NewRecorder()
	handler.HandleCallback(recWrong, reqWrong)
	if recWrong.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 Unauthorized, got: %d", recWrong.Code)
	}

	// 2. Mistyped callback path (missing /stk) with real secret
	reqMistyped := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/hooks/%s", realSecret), nil)
	recMistyped := httptest.NewRecorder()
	handler.HandleCallback(recMistyped, reqMistyped)
	if recMistyped.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 Unauthorized, got: %d", recMistyped.Code)
	}

	// 3. Mistyped URL outside /hooks/ containing real secret
	reqMistypedOutside := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/stk/%s", realSecret), nil)
	recMistypedOutside := httptest.NewRecorder()
	handler.HandleCallback(recMistypedOutside, reqMistypedOutside)
	if recMistypedOutside.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 Unauthorized, got: %d", recMistypedOutside.Code)
	}

	logs := logBuf.String()

	// Neither the real secret nor attacker secret should ever appear in logs
	forbidden := []string{
		realSecret,
		"attacker-guessed-secret",
	}

	for _, item := range forbidden {
		if strings.Contains(logs, item) {
			t.Fatalf("Security leak: webhook logs contain secret %q:\n%s", item, logs)
		}
	}

	// Verify path was sanitized to /hooks/[redacted]
	if !strings.Contains(logs, `"/hooks/[redacted]"`) {
		t.Errorf("expected logs to contain sanitized path /hooks/[redacted], got:\n%s", logs)
	}
}

func TestWebhookResultCodeValidation(t *testing.T) {
	secret := "test-callback-secret-12345"
	cfg := &config.Config{
		MpesaSecretHook: secret,
	}
	handler := payments.NewWebhookHandler(cfg, nil, nil, nil)

	tests := []struct {
		name         string
		payload      string
		expectedCode int
	}{
		{
			name:         "MissingResultCode",
			payload:      `{"Body": {"stkCallback": {"CheckoutRequestID": "ws_123"}}}`,
			expectedCode: http.StatusBadRequest,
		},
		{
			name:         "NullResultCode",
			payload:      `{"Body": {"stkCallback": {"CheckoutRequestID": "ws_123", "ResultCode": null}}}`,
			expectedCode: http.StatusBadRequest,
		},
		{
			name:         "NonNumericResultCode",
			payload:      `{"Body": {"stkCallback": {"CheckoutRequestID": "ws_123", "ResultCode": "invalid"}}}`,
			expectedCode: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/hooks/%s/stk", secret), strings.NewReader(tt.payload))
			rec := httptest.NewRecorder()
			handler.HandleCallback(rec, req)
			if rec.Code != tt.expectedCode {
				t.Errorf("expected status %d, got: %d", tt.expectedCode, rec.Code)
			}
		})
	}
}

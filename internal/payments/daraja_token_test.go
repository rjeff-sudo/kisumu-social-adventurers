package payments_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
)

func testDarajaConfig() *config.Config {
	return &config.Config{
		AppEnv:          "development",
		AppBaseURL:      "https://example.test",
		MpesaEnv:        "sandbox",
		MpesaKey:        "test-consumer-key",
		MpesaSecret:     "test-consumer-secret",
		MpesaShortcode:  "174379",
		MpesaPasskey:    "test-passkey",
		MpesaTxnType:    "CustomerPayBillOnline",
		MpesaSecretHook: "test-hook-secret",
	}
}

func TestDaraja_TokenCache_Expiry_401Retry_And_TokenUnavailable(t *testing.T) {
	var tokenCalls atomic.Int32
	var stkCalls atomic.Int32
	var expiresIn atomic.Value
	expiresIn.Store("3600")
	var failFirstSTK atomic.Bool
	var stallToken atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/v1/generate":
			n := tokenCalls.Add(1)
			if stallToken.Load() {
				time.Sleep(150 * time.Millisecond)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"access_token": "tok-" + string(rune('0'+n)),
				"expires_in":   expiresIn.Load().(string),
			})
		case "/mpesa/stkpush/v1/processrequest":
			stkCalls.Add(1)
			if failFirstSTK.Swap(false) {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"errorCode":"401.002.01","errorMessage":"Invalid Access Token"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"MerchantRequestID":   "MR-1",
				"CheckoutRequestID":   "CR-1",
				"ResponseCode":        "0",
				"ResponseDescription": "Success",
				"CustomerMessage":     "Success",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := payments.NewDarajaClient(testDarajaConfig())
	client.SetBaseURL(srv.URL)
	client.SetHTTPClient(&http.Client{Timeout: 50 * time.Millisecond})

	// 1. Two pushes within expiry call token endpoint only ONCE.
	if _, err := client.InitiateSTKPush(context.Background(), "254700000001", 100, "KSA-CACHE1"); err != nil {
		t.Fatalf("push 1 failed: %v", err)
	}
	if _, err := client.InitiateSTKPush(context.Background(), "254700000001", 100, "KSA-CACHE2"); err != nil {
		t.Fatalf("push 2 failed: %v", err)
	}
	if got := tokenCalls.Load(); got != 1 {
		t.Fatalf("expected 1 token call for 2 cached pushes, got %d", got)
	}

	// 2. 401 from STK triggers exactly ONE token refresh and retry.
	failFirstSTK.Store(true)
	if _, err := client.InitiateSTKPush(context.Background(), "254700000001", 100, "KSA-401"); err != nil {
		t.Fatalf("push after 401 retry failed: %v", err)
	}
	if got := tokenCalls.Load(); got != 2 {
		t.Fatalf("expected 2 token calls after 401 refresh, got %d", got)
	}
	if got := stkCalls.Load(); got != 4 {
		t.Fatalf("expected 4 total STK calls (1+1+2), got %d", got)
	}

	// 3. Expired token (expires_in <= 60s -> ttl 0) is NOT cached and refreshes on next call.
	expiresIn.Store("30")
	// Invalidate via a 401 so it fetches a 30s token, then next push must fetch again.
	failFirstSTK.Store(true)
	if _, err := client.InitiateSTKPush(context.Background(), "254700000001", 100, "KSA-EXP1"); err != nil {
		t.Fatalf("push with short ttl failed: %v", err)
	}
	beforeExp := tokenCalls.Load()
	if _, err := client.InitiateSTKPush(context.Background(), "254700000001", 100, "KSA-EXP2"); err != nil {
		t.Fatalf("push after expired token failed: %v", err)
	}
	if got := tokenCalls.Load(); got != beforeExp+1 {
		t.Fatalf("expected expired token to trigger refresh (%d -> %d), got %d", beforeExp, beforeExp+1, got)
	}

	// 4. Token timeout returns ErrTokenUnavailable.
	stallToken.Store(true)
	_, err := client.InitiateSTKPush(context.Background(), "254700000001", 100, "KSA-TOUT")
	if !errors.Is(err, payments.ErrTokenUnavailable) {
		t.Fatalf("expected ErrTokenUnavailable on token timeout, got %v", err)
	}
}

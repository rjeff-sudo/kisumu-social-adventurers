package payments_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
)

func newTestDarajaClient(handler http.HandlerFunc) (*payments.DarajaClient, *httptest.Server) {
	server := httptest.NewServer(handler)
	cfg := &config.Config{
		AppEnv:         "development",
		MpesaEnv:       "sandbox",
		MpesaKey:       "test-key",
		MpesaSecret:    "test-secret",
		MpesaShortcode: "174379",
		MpesaPasskey:   "test-passkey",
		AppBaseURL:     "https://kisumusocialadventures.co.ke",
	}
	client := payments.NewDarajaClient(cfg)
	client.SetBaseURL(server.URL)
	client.SetHTTPClient(server.Client())
	return client, server
}

// 1. {} (Empty JSON) must return error, not count as success
func TestQuerySTKStatus_EmptyJSON(t *testing.T) {
	client, server := newTestDarajaClient(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/oauth/") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"access_token": "token123", "expires_in": "3600"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	})
	defer server.Close()

	res, err := client.QuerySTKStatus(context.Background(), "ws_CO_test123")
	if err == nil {
		t.Fatalf("expected error for empty JSON response, got res: %+v", res)
	}
}

// 2. HTTP 401 must return error
func TestQuerySTKStatus_HTTP401(t *testing.T) {
	client, server := newTestDarajaClient(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/oauth/") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"access_token": "token123", "expires_in": "3600"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"errorMessage": "Invalid Access Token"}`))
	})
	defer server.Close()

	res, err := client.QuerySTKStatus(context.Background(), "ws_CO_test123")
	if err == nil {
		t.Fatalf("expected error for HTTP 401, got res: %+v", res)
	}
	if !strings.Contains(err.Error(), "401") {
		t.Errorf("expected error to mention status 401, got: %v", err)
	}
}

// 3. HTTP 500: pending when 500.001.1001 or "being processed", error otherwise
func TestQuerySTKStatus_HTTP500(t *testing.T) {
	t.Run("PendingProcessing", func(t *testing.T) {
		client, server := newTestDarajaClient(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/oauth/") {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"access_token": "token123", "expires_in": "3600"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"errorCode": "500.001.1001", "errorMessage": "The transaction is being processed"}`))
		})
		defer server.Close()

		res, err := client.QuerySTKStatus(context.Background(), "ws_CO_test123")
		if err != nil {
			t.Fatalf("unexpected error for pending 500: %v", err)
		}
		if res == nil || !res.IsPending {
			t.Fatalf("expected IsPending true, got: %+v", res)
		}
	})

	t.Run("GenericError", func(t *testing.T) {
		client, server := newTestDarajaClient(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/oauth/") {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"access_token": "token123", "expires_in": "3600"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"errorCode": "500.002.9999", "errorMessage": "Internal Database Error"}`))
		})
		defer server.Close()

		res, err := client.QuerySTKStatus(context.Background(), "ws_CO_test123")
		if err == nil {
			t.Fatalf("expected error for generic 500, got res: %+v", res)
		}
		if !strings.Contains(err.Error(), "500") {
			t.Errorf("expected error to mention status 500, got: %v", err)
		}
	})
}

// 4. HTML Page must return error
func TestQuerySTKStatus_HTMLPage(t *testing.T) {
	client, server := newTestDarajaClient(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/oauth/") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"access_token": "token123", "expires_in": "3600"}`))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<html><head><title>502 Bad Gateway</title></head><body>Server Error</body></html>`))
	})
	defer server.Close()

	res, err := client.QuerySTKStatus(context.Background(), "ws_CO_test123")
	if err == nil {
		t.Fatalf("expected error for HTML response, got res: %+v", res)
	}
	if !strings.Contains(err.Error(), "invalid json") {
		t.Errorf("expected error mentioning invalid json, got: %v", err)
	}
}

// 5. Null or Missing ResultCode must return error
func TestQuerySTKStatus_NullOrMissingResultCode(t *testing.T) {
	t.Run("NullResultCode", func(t *testing.T) {
		client, server := newTestDarajaClient(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/oauth/") {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"access_token": "token123", "expires_in": "3600"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ResponseCode": "0", "ResponseDescription": "Success", "ResultCode": null}`))
		})
		defer server.Close()

		res, err := client.QuerySTKStatus(context.Background(), "ws_CO_test123")
		if err == nil {
			t.Fatalf("expected error for null ResultCode, got res: %+v", res)
		}
		if !strings.Contains(err.Error(), "missing or null ResultCode") {
			t.Errorf("expected missing or null ResultCode error, got: %v", err)
		}
	})

	t.Run("MissingResultCode", func(t *testing.T) {
		client, server := newTestDarajaClient(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/oauth/") {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"access_token": "token123", "expires_in": "3600"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ResponseCode": "0", "ResponseDescription": "Success"}`))
		})
		defer server.Close()

		res, err := client.QuerySTKStatus(context.Background(), "ws_CO_test123")
		if err == nil {
			t.Fatalf("expected error for missing ResultCode, got res: %+v", res)
		}
		if !strings.Contains(err.Error(), "missing or null ResultCode") {
			t.Errorf("expected missing or null ResultCode error, got: %v", err)
		}
	})
}

// 6. Success as string or number (and cancellations)
func TestQuerySTKStatus_SuccessStringOrNumber(t *testing.T) {
	tests := []struct {
		name           string
		body           string
		expectedCode   int
		expectedPending bool
	}{
		{
			name:           "NumericZeroSuccess",
			body:           `{"ResponseCode": "0", "ResponseDescription": "Success", "ResultCode": 0, "ResultDesc": "The service request is processed successfully."}`,
			expectedCode:   0,
			expectedPending: false,
		},
		{
			name:           "StringZeroSuccess",
			body:           `{"ResponseCode": "0", "ResponseDescription": "Success", "ResultCode": "0", "ResultDesc": "The service request is processed successfully."}`,
			expectedCode:   0,
			expectedPending: false,
		},
		{
			name:           "NumericCancellation",
			body:           `{"ResponseCode": "0", "ResponseDescription": "Success", "ResultCode": 1032, "ResultDesc": "Request cancelled by user"}`,
			expectedCode:   1032,
			expectedPending: false,
		},
		{
			name:           "StringCancellation",
			body:           `{"ResponseCode": "0", "ResponseDescription": "Success", "ResultCode": "1032", "ResultDesc": "Request cancelled by user"}`,
			expectedCode:   1032,
			expectedPending: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, server := newTestDarajaClient(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "/oauth/") {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`{"access_token": "token123", "expires_in": "3600"}`))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tt.body))
			})
			defer server.Close()

			res, err := client.QuerySTKStatus(context.Background(), "ws_CO_test123")
			if err != nil {
				t.Fatalf("unexpected error for %s: %v", tt.name, err)
			}
			if res.ResultCode != tt.expectedCode {
				t.Errorf("expected ResultCode %d, got %d", tt.expectedCode, res.ResultCode)
			}
			if res.IsPending != tt.expectedPending {
				t.Errorf("expected IsPending %v, got %v", tt.expectedPending, res.IsPending)
			}
		})
	}
}

// 7. Mock guard in production
func TestDarajaClient_ProductionMockGuard(t *testing.T) {
	cfg := &config.Config{
		AppEnv:      "production",
		MpesaKey:    "",
		MpesaSecret: "",
	}
	client := payments.NewDarajaClient(cfg)

	// InitiateSTKPush must fail
	_, err := client.InitiateSTKPush(context.Background(), "254700000000", 100, "REF1")
	if err == nil || !strings.Contains(err.Error(), "credentials not configured in production") {
		t.Errorf("expected InitiateSTKPush to fail in production with empty keys, got: %v", err)
	}

	// QuerySTKStatus must fail
	_, err = client.QuerySTKStatus(context.Background(), "ws_CO_test")
	if err == nil || !strings.Contains(err.Error(), "credentials not configured in production") {
		t.Errorf("expected QuerySTKStatus to fail in production with empty keys, got: %v", err)
	}
}

// 8. Callback URL must use https://
func TestDarajaClient_NonHTTPSCallbackURLFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"access_token": "token123", "expires_in": "3600"}`))
	}))
	defer server.Close()

	cfg := &config.Config{
		AppEnv:          "development",
		MpesaKey:        "real-key",
		MpesaSecret:     "real-secret",
		MpesaShortcode:  "174379",
		MpesaPasskey:    "passkey",
		AppBaseURL:      "http://insecure-domain.com",
		MpesaSecretHook: "hook-secret",
	}
	client := payments.NewDarajaClient(cfg)
	client.SetBaseURL(server.URL)
	client.SetHTTPClient(server.Client())

	_, err := client.InitiateSTKPush(context.Background(), "254700000000", 100, "REF1")
	if err == nil || !strings.Contains(err.Error(), "callback URL must use https://") {
		t.Errorf("expected InitiateSTKPush to fail with non-https callback URL, got: %v", err)
	}
}

func TestQuerySTKStatus_ResultCodesClassification(t *testing.T) {
	t.Run("4999_And_Unknown_ArePending", func(t *testing.T) {
		bodies := []string{
			`{"ResponseCode":"0","ResponseDescription":"Success","ResultCode":"4999","ResultDesc":"The transaction is still under processing"}`,
			`{"ResponseCode":"0","ResponseDescription":"Success","ResultCode":4999,"ResultDesc":"The transaction is still under processing"}`,
			`{"ResponseCode":"0","ResponseDescription":"Success","ResultCode":"7777","ResultDesc":"Unknown transient code"}`,
		}
		for _, body := range bodies {
			client, server := newTestDarajaClient(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if strings.Contains(r.URL.Path, "/oauth/") {
					_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":"3600"}`))
					return
				}
				_, _ = w.Write([]byte(body))
			})
			res, err := client.QuerySTKStatus(context.Background(), "ws_CO_4999")
			server.Close()
			if err != nil {
				t.Fatalf("expected non-error for %s, got: %v", body, err)
			}
			if !res.IsPending {
				t.Errorf("expected IsPending=true for %s, got false (ResultCode=%d)", body, res.ResultCode)
			}
		}
	})

	t.Run("Empty_And_Malformed_ReturnError", func(t *testing.T) {
		bodies := []string{
			`{"ResponseCode":"0","ResultCode":""}`,
			`{"ResponseCode":"0","ResultCode":"not_a_number"}`,
			`{"ResponseCode":"0","ResultCode":12.5}`,
		}
		for _, body := range bodies {
			client, server := newTestDarajaClient(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if strings.Contains(r.URL.Path, "/oauth/") {
					_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":"3600"}`))
					return
				}
				_, _ = w.Write([]byte(body))
			})
			_, err := client.QuerySTKStatus(context.Background(), "ws_CO_bad")
			server.Close()
			if err == nil {
				t.Errorf("expected error for malformed ResultCode %s", body)
			}
		}
	})

	t.Run("DocumentedFinalFailureCodes", func(t *testing.T) {
		for _, code := range []int{1, 1001, 1019, 1025, 1032, 1037, 2001} {
			if !payments.IsFinalSTKResultCode(code) {
				t.Errorf("expected code %d to be classified final", code)
			}
		}
		if payments.IsFinalSTKResultCode(4999) {
			t.Errorf("4999 must not be classified final")
		}
	})
}

func TestInitiateSTKPush_TillAndPaybillPayloads(t *testing.T) {
	t.Run("TillConfig_UsesStoreForBusinessShortCodeAndPassword_TillForPartyB", func(t *testing.T) {
		var got map[string]any
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.Contains(r.URL.Path, "/oauth/") {
				_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":"3600"}`))
				return
			}
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Fatalf("decode stk push payload: %v", err)
			}
			_, _ = w.Write([]byte(`{"ResponseCode":"0","MerchantRequestID":"M1","CheckoutRequestID":"ws_CO_till1","CustomerMessage":"ok"}`))
		}))
		defer server.Close()

		cfg := &config.Config{
			AppEnv:          "production",
			MpesaEnv:        "production",
			MpesaKey:        "fake-test-key",
			MpesaSecret:     "fake-test-secret",
			MpesaShortcode:  "800100",
			MpesaTillNumber: "555123",
			MpesaPasskey:    "fake-test-passkey",
			MpesaTxnType:    "CustomerBuyGoodsOnline",
			AppBaseURL:      "https://example.invalid",
			MpesaSecretHook: "hook-secret-value-12345",
		}
		client := payments.NewDarajaClient(cfg)
		client.SetBaseURL(server.URL)
		client.SetHTTPClient(server.Client())

		if _, err := client.InitiateSTKPush(context.Background(), "254700000000", 500, "KSA-TEST01"); err != nil {
			t.Fatalf("InitiateSTKPush failed: %v", err)
		}
		if got["BusinessShortCode"] != float64(800100) {
			t.Errorf("expected BusinessShortCode 800100, got %v", got["BusinessShortCode"])
		}
		if got["PartyB"] != float64(555123) {
			t.Errorf("expected PartyB 555123, got %v", got["PartyB"])
		}
		if got["TransactionType"] != "CustomerBuyGoodsOnline" {
			t.Errorf("expected TransactionType CustomerBuyGoodsOnline, got %v", got["TransactionType"])
		}
		ts, _ := got["Timestamp"].(string)
		wantPass := base64.StdEncoding.EncodeToString([]byte("800100" + "fake-test-passkey" + ts))
		if got["Password"] != wantPass {
			t.Errorf("expected Password %q, got %v", wantPass, got["Password"])
		}
	})

	t.Run("PaybillConfig_PartyBFallsBackToShortcode", func(t *testing.T) {
		var got map[string]any
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.Contains(r.URL.Path, "/oauth/") {
				_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":"3600"}`))
				return
			}
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Fatalf("decode stk push payload: %v", err)
			}
			_, _ = w.Write([]byte(`{"ResponseCode":"0","MerchantRequestID":"M2","CheckoutRequestID":"ws_CO_pb1","CustomerMessage":"ok"}`))
		}))
		defer server.Close()

		cfg := &config.Config{
			AppEnv:          "development",
			MpesaEnv:        "sandbox",
			MpesaKey:        "fake-test-key",
			MpesaSecret:     "fake-test-secret",
			MpesaShortcode:  "174379",
			MpesaPasskey:    "fake-test-passkey",
			MpesaTxnType:    "CustomerPayBillOnline",
			AppBaseURL:      "https://example.invalid",
			MpesaSecretHook: "hook-secret-value-12345",
		}
		client := payments.NewDarajaClient(cfg)
		client.SetBaseURL(server.URL)
		client.SetHTTPClient(server.Client())

		if _, err := client.InitiateSTKPush(context.Background(), "254700000000", 500, "KSA-TEST02"); err != nil {
			t.Fatalf("InitiateSTKPush failed: %v", err)
		}
		if got["BusinessShortCode"] != float64(174379) {
			t.Errorf("expected BusinessShortCode 174379, got %v", got["BusinessShortCode"])
		}
		if got["PartyB"] != float64(174379) {
			t.Errorf("expected PartyB 174379, got %v", got["PartyB"])
		}
		if got["TransactionType"] != "CustomerPayBillOnline" {
			t.Errorf("expected TransactionType CustomerPayBillOnline, got %v", got["TransactionType"])
		}
	})
}

func TestQuerySTKStatus_UsesStoreShortcodeAndPassword(t *testing.T) {
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/oauth/") {
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":"3600"}`))
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatalf("decode stk query payload: %v", err)
		}
		_, _ = w.Write([]byte(`{"ResponseCode":"0","ResultCode":"0","ResultDesc":"The service request is processed successfully."}`))
	}))
	defer server.Close()

	cfg := &config.Config{
		AppEnv:          "production",
		MpesaEnv:        "production",
		MpesaKey:        "fake-test-key",
		MpesaSecret:     "fake-test-secret",
		MpesaShortcode:  "800100",
		MpesaTillNumber: "555123",
		MpesaPasskey:    "fake-test-passkey",
		MpesaTxnType:    "CustomerBuyGoodsOnline",
		AppBaseURL:      "https://example.invalid",
		MpesaSecretHook: "hook-secret-value-12345",
	}
	client := payments.NewDarajaClient(cfg)
	client.SetBaseURL(server.URL)
	client.SetHTTPClient(server.Client())

	if _, err := client.QuerySTKStatus(context.Background(), "ws_CO_query1"); err != nil {
		t.Fatalf("QuerySTKStatus failed: %v", err)
	}
	if got["BusinessShortCode"] != float64(800100) {
		t.Errorf("expected query BusinessShortCode 800100 (store number), got %v", got["BusinessShortCode"])
	}
	ts, _ := got["Timestamp"].(string)
	wantPass := base64.StdEncoding.EncodeToString([]byte("800100" + "fake-test-passkey" + ts))
	if got["Password"] != wantPass {
		t.Errorf("expected query Password %q, got %v", wantPass, got["Password"])
	}
}

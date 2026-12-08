package payments

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
)

const (
	TokenRequestTimeout = 25 * time.Second
	tokenRefreshBuffer  = 60 * time.Second
	maxTokenCacheTTL    = 55 * time.Minute
)

// ErrTokenUnavailable indicates that fetching a Daraja OAuth access token failed
// before any STK push request was dispatched.
var ErrTokenUnavailable = errors.New("mpesa token unavailable")

type TokenUnavailableError struct {
	Err error
}

func (e *TokenUnavailableError) Error() string {
	return fmt.Sprintf("mpesa token unavailable: %v", e.Err)
}

func (e *TokenUnavailableError) Unwrap() error { return e.Err }

func (e *TokenUnavailableError) Is(target error) bool {
	return target == ErrTokenUnavailable
}

type DarajaClient struct {
	cfg             *config.Config
	httpClient      *http.Client
	tokenHTTPClient *http.Client
	mu              sync.Mutex
	refreshMu       sync.Mutex
	token           string
	tokenExp        time.Time
	overrideURL     string
}

func NewDarajaClient(cfg *config.Config) *DarajaClient {
	return &DarajaClient{
		cfg: cfg,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
		tokenHTTPClient: &http.Client{
			Timeout: TokenRequestTimeout,
		},
	}
}

func (c *DarajaClient) SetBaseURL(u string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.overrideURL = strings.TrimSuffix(u, "/")
}

func (c *DarajaClient) SetHTTPClient(client *http.Client) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.httpClient = client
	c.tokenHTTPClient = client
}

func (c *DarajaClient) baseURL() string {
	if c.overrideURL != "" {
		return c.overrideURL
	}
	if c.cfg.MpesaEnv == "production" {
		return "https://api.safaricom.co.ke"
	}
	return "https://sandbox.safaricom.co.ke"
}

func (c *DarajaClient) invalidateToken() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.token = ""
	c.tokenExp = time.Time{}
}

func computeTokenTTL(expiresInRaw string) time.Duration {
	sec, err := strconv.Atoi(strings.TrimSpace(expiresInRaw))
	if err != nil || sec <= 0 {
		return maxTokenCacheTTL
	}
	ttl := time.Duration(sec)*time.Second - tokenRefreshBuffer
	if ttl <= 0 {
		return 0
	}
	if ttl > maxTokenCacheTTL {
		return maxTokenCacheTTL
	}
	return ttl
}

func (c *DarajaClient) getAccessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	if c.token != "" && time.Now().Before(c.tokenExp) {
		tok := c.token
		c.mu.Unlock()
		return tok, nil
	}
	c.mu.Unlock()

	// Serialize token refresh so only one in-flight OAuth call runs at a time.
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()

	c.mu.Lock()
	if c.token != "" && time.Now().Before(c.tokenExp) {
		tok := c.token
		c.mu.Unlock()
		return tok, nil
	}
	key := c.cfg.MpesaKey
	secret := c.cfg.MpesaSecret
	appEnv := c.cfg.AppEnv
	baseURL := c.baseURL()
	client := c.tokenHTTPClient
	if client == nil {
		client = c.httpClient
	}
	c.mu.Unlock()

	if key == "" || secret == "" {
		if appEnv == "production" {
			return "", errors.New("daraja credentials not configured in production")
		}
		c.mu.Lock()
		c.token = "mock-daraja-token-dev"
		c.tokenExp = time.Now().Add(50 * time.Minute)
		tok := c.token
		c.mu.Unlock()
		return tok, nil
	}

	url := baseURL + "/oauth/v1/generate?grant_type=client_credentials"
	tokenCtx, cancel := context.WithTimeout(ctx, TokenRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(tokenCtx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}

	auth := base64.StdEncoding.EncodeToString([]byte(key + ":" + secret))
	req.Header.Set("Authorization", "Basic "+auth)

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("read oauth body: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("daraja oauth returned status %d", resp.StatusCode)
	}

	var res struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   string `json:"expires_in"`
	}
	if err := json.Unmarshal(bodyBytes, &res); err != nil {
		return "", err
	}
	if res.AccessToken == "" {
		return "", errors.New("daraja oauth returned empty access_token")
	}

	ttl := computeTokenTTL(res.ExpiresIn)
	c.mu.Lock()
	c.token = res.AccessToken
	if ttl > 0 {
		c.tokenExp = time.Now().Add(ttl)
	} else {
		c.tokenExp = time.Time{}
	}
	tok := c.token
	c.mu.Unlock()
	return tok, nil
}

type STKPushResult struct {
	MerchantRequestID string
	CheckoutRequestID string
	CustomerMessage   string
}

func (c *DarajaClient) InitiateSTKPush(ctx context.Context, phone string, amount int32, bookingRef string) (*STKPushResult, error) {
	if c.cfg.MpesaKey == "" || c.cfg.MpesaSecret == "" {
		if c.cfg.AppEnv == "production" {
			return nil, errors.New("daraja credentials not configured in production")
		}
		// Development simulation
		b := make([]byte, 8)
		_, _ = rand.Read(b)
		mockCheckoutID := fmt.Sprintf("ws_CO_%s_%x", time.Now().Format("20060102150405"), b)
		return &STKPushResult{
			MerchantRequestID: "MOCK-MERCHANT-" + time.Now().Format("20060102150405"),
			CheckoutRequestID: mockCheckoutID,
			CustomerMessage:   "Success. Request accepted for processing",
		}, nil
	}

	token, err := c.getAccessToken(ctx)
	if err != nil {
		return nil, &TokenUnavailableError{Err: err}
	}

	timestamp := time.Now().Format("20060102150405")
	passString := c.cfg.MpesaShortcode + c.cfg.MpesaPasskey + timestamp
	password := base64.StdEncoding.EncodeToString([]byte(passString))

	callbackURL := fmt.Sprintf("%s/hooks/%s/stk", c.cfg.AppBaseURL, c.cfg.MpesaSecretHook)
	if !strings.HasPrefix(callbackURL, "https://") {
		return nil, errors.New("daraja callback URL must use https://")
	}

	shortcodeInt, _ := strconv.Atoi(c.cfg.MpesaShortcode)
	if shortcodeInt == 0 {
		shortcodeInt = 174379
	}
	partyBInt := shortcodeInt
	if c.cfg.MpesaTillNumber != "" {
		if tillInt, err := strconv.Atoi(c.cfg.MpesaTillNumber); err == nil && tillInt > 0 {
			partyBInt = tillInt
		}
	}
	phoneInt, _ := strconv.ParseInt(phone, 10, 64)

	payload := map[string]any{
		"BusinessShortCode": shortcodeInt,
		"Password":          password,
		"Timestamp":         timestamp,
		"TransactionType":   c.cfg.MpesaTxnType,
		"Amount":            amount,
		"PartyA":            phoneInt,
		"PartyB":            partyBInt,
		"PhoneNumber":       phoneInt,
		"CallBackURL":       callbackURL,
		"AccountReference":  bookingRef,
		"TransactionDesc":   "KSA ticket",
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	url := c.baseURL() + "/mpesa/stkpush/v1/processrequest"
	doSTK := func(tok string) (int, []byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()

		respBytes, err := io.ReadAll(resp.Body)
		if err != nil {
			return resp.StatusCode, nil, fmt.Errorf("read stk push body: %w", err)
		}
		return resp.StatusCode, respBytes, nil
	}

	statusCode, respBytes, err := doSTK(token)
	if err != nil {
		return nil, err
	}
	if statusCode == http.StatusUnauthorized || strings.Contains(strings.ToLower(string(respBytes)), "invalid access token") {
		c.invalidateToken()
		freshToken, tokErr := c.getAccessToken(ctx)
		if tokErr != nil {
			return nil, &TokenUnavailableError{Err: tokErr}
		}
		statusCode, respBytes, err = doSTK(freshToken)
		if err != nil {
			return nil, err
		}
	}

	if statusCode != http.StatusOK {
		return nil, fmt.Errorf("daraja stk push returned status %d: %s", statusCode, string(respBytes))
	}

	var stkResp struct {
		MerchantRequestID   string `json:"MerchantRequestID"`
		CheckoutRequestID   string `json:"CheckoutRequestID"`
		ResponseCode        string `json:"ResponseCode"`
		ResponseDescription string `json:"ResponseDescription"`
		CustomerMessage     string `json:"CustomerMessage"`
		ErrorCode           string `json:"errorCode"`
		ErrorMessage        string `json:"errorMessage"`
	}

	if err := json.Unmarshal(respBytes, &stkResp); err != nil {
		return nil, fmt.Errorf("decode stk push response: %w", err)
	}

	if stkResp.ResponseCode != "0" {
		errMsg := stkResp.ResponseDescription
		if errMsg == "" {
			errMsg = stkResp.CustomerMessage
		}
		if errMsg == "" {
			errMsg = stkResp.ErrorMessage
		}
		return nil, fmt.Errorf("stk push failed: %s (code %s)", errMsg, stkResp.ResponseCode)
	}

	return &STKPushResult{
		MerchantRequestID: stkResp.MerchantRequestID,
		CheckoutRequestID: stkResp.CheckoutRequestID,
		CustomerMessage:   stkResp.CustomerMessage,
	}, nil
}

type STKQueryResult struct {
	ResponseCode        string
	ResponseDescription string
	MerchantRequestID   string
	CheckoutRequestID   string
	ResultCode          int
	ResultDesc          string
	IsPending           bool
}

// STKResultClass classifies an integer Daraja STK ResultCode.
type STKResultClass string

const (
	STKClassPending   STKResultClass = "pending"
	STKClassSuccess   STKResultClass = "success"
	STKClassCancelled STKResultClass = "cancelled"
	STKClassFailed    STKResultClass = "failed"
)

// ClassifySTKResultCode maps documented Safaricom Daraja STK result codes.
// Code 4999 ("still under processing") and any undocumented/unknown codes stay non-final (STKClassPending).
func ClassifySTKResultCode(code int) STKResultClass {
	switch code {
	case 0:
		return STKClassSuccess
	case 1032:
		return STKClassCancelled
	case 1, 1001, 1019, 1025, 1037, 2001:
		return STKClassFailed
	case 4999:
		return STKClassPending
	default:
		return STKClassPending
	}
}

// IsFinalSTKResultCode reports whether code is a documented final Daraja STK outcome
// (success, user cancellation, timeout, insufficient funds, wrong PIN, or other terminal error).
func IsFinalSTKResultCode(code int) bool {
	return ClassifySTKResultCode(code) != STKClassPending
}

func (c *DarajaClient) QuerySTKStatus(ctx context.Context, checkoutRequestID string) (*STKQueryResult, error) {
	if c.cfg.MpesaKey == "" || c.cfg.MpesaSecret == "" {
		if c.cfg.AppEnv == "production" {
			return nil, errors.New("daraja credentials not configured in production")
		}
		// Mock query response for testing
		return &STKQueryResult{
			ResponseCode:        "0",
			ResponseDescription: "The service request has been accepted successfully",
			CheckoutRequestID:   checkoutRequestID,
			ResultCode:          0,
			ResultDesc:          "The service request is processed successfully.",
			IsPending:           false,
		}, nil
	}

	token, err := c.getAccessToken(ctx)
	if err != nil {
		return nil, &TokenUnavailableError{Err: err}
	}

	timestamp := time.Now().Format("20060102150405")
	passString := c.cfg.MpesaShortcode + c.cfg.MpesaPasskey + timestamp
	password := base64.StdEncoding.EncodeToString([]byte(passString))

	shortcodeInt, _ := strconv.Atoi(c.cfg.MpesaShortcode)
	if shortcodeInt == 0 {
		shortcodeInt = 174379
	}

	payload := map[string]any{
		"BusinessShortCode": shortcodeInt,
		"Password":          password,
		"Timestamp":         timestamp,
		"CheckoutRequestID": checkoutRequestID,
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	url := c.baseURL() + "/mpesa/stkpushquery/v1/query"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}

	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read query body: %w", err)
	}

	if resp.StatusCode == http.StatusInternalServerError {
		var errResp struct {
			ErrorCode    string `json:"errorCode"`
			ErrorMessage string `json:"errorMessage"`
		}
		if json.Unmarshal(respBytes, &errResp) == nil {
			if errResp.ErrorCode == "500.001.1001" || strings.Contains(strings.ToLower(errResp.ErrorMessage), "being processed") {
				return &STKQueryResult{
					CheckoutRequestID: checkoutRequestID,
					IsPending:         true,
				}, nil
			}
		}
		lowerBody := strings.ToLower(string(respBytes))
		if strings.Contains(lowerBody, "500.001.1001") || strings.Contains(lowerBody, "being processed") {
			return &STKQueryResult{
				CheckoutRequestID: checkoutRequestID,
				IsPending:         true,
			}, nil
		}
		return nil, fmt.Errorf("daraja query returned status 500: %s", string(respBytes))
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("daraja query returned status %d: %s", resp.StatusCode, string(respBytes))
	}

	var qResp struct {
		ResponseCode        string          `json:"ResponseCode"`
		ResponseDescription string          `json:"ResponseDescription"`
		MerchantRequestID   string          `json:"MerchantRequestID"`
		CheckoutRequestID   string          `json:"CheckoutRequestID"`
		ResultCode          json.RawMessage `json:"ResultCode"`
		ResultDesc          string          `json:"ResultDesc"`
		ErrorCode           string          `json:"errorCode"`
		ErrorMessage        string          `json:"errorMessage"`
	}

	if err := json.Unmarshal(respBytes, &qResp); err != nil {
		return nil, fmt.Errorf("daraja query returned invalid json: %w", err)
	}

	if qResp.ErrorCode == "500.001.1001" || strings.Contains(strings.ToLower(qResp.ErrorMessage), "being processed") {
		return &STKQueryResult{
			CheckoutRequestID: checkoutRequestID,
			IsPending:         true,
		}, nil
	}

	if qResp.ResponseCode != "0" {
		errMsg := qResp.ResponseDescription
		if errMsg == "" {
			errMsg = qResp.ErrorMessage
		}
		return nil, fmt.Errorf("daraja query returned error ResponseCode %q: %s", qResp.ResponseCode, errMsg)
	}

	if len(qResp.ResultCode) == 0 || string(qResp.ResultCode) == "null" {
		return nil, errors.New("daraja query response missing or null ResultCode")
	}

	var resultCodeInt int
	var parsed bool

	var num float64
	if err := json.Unmarshal(qResp.ResultCode, &num); err == nil {
		if num != float64(int(num)) {
			return nil, fmt.Errorf("daraja query response non-integer ResultCode: %s", string(qResp.ResultCode))
		}
		resultCodeInt = int(num)
		parsed = true
	} else {
		var str string
		if err := json.Unmarshal(qResp.ResultCode, &str); err == nil {
			trimmed := strings.TrimSpace(str)
			if trimmed == "" {
				return nil, errors.New("daraja query response empty ResultCode")
			}
			if n, err := strconv.Atoi(trimmed); err == nil {
				resultCodeInt = n
				parsed = true
			}
		}
	}

	if !parsed {
		return nil, fmt.Errorf("daraja query response non-numeric ResultCode: %s", string(qResp.ResultCode))
	}

	return &STKQueryResult{
		ResponseCode:        qResp.ResponseCode,
		ResponseDescription: qResp.ResponseDescription,
		MerchantRequestID:   qResp.MerchantRequestID,
		CheckoutRequestID:   checkoutRequestID,
		ResultCode:          resultCodeInt,
		ResultDesc:          qResp.ResultDesc,
		IsPending:           !IsFinalSTKResultCode(resultCodeInt),
	}, nil
}

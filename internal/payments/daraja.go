package payments

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
)

type DarajaClient struct {
	cfg        *config.Config
	httpClient *http.Client
	mu         sync.Mutex
	token      string
	tokenExp   time.Time
}

func NewDarajaClient(cfg *config.Config) *DarajaClient {
	return &DarajaClient{
		cfg: cfg,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

func (c *DarajaClient) baseURL() string {
	if c.cfg.MpesaEnv == "production" {
		return "https://api.safaricom.co.ke"
	}
	return "https://sandbox.safaricom.co.ke"
}

func (c *DarajaClient) getAccessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.token != "" && time.Now().Before(c.tokenExp) {
		return c.token, nil
	}

	if c.cfg.MpesaKey == "" || c.cfg.MpesaSecret == "" {
		// Mock token for development when keys not provided
		c.token = "mock-daraja-token-dev"
		c.tokenExp = time.Now().Add(50 * time.Minute)
		return c.token, nil
	}

	url := c.baseURL() + "/oauth/v1/generate?grant_type=client_credentials"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}

	auth := base64.StdEncoding.EncodeToString([]byte(c.cfg.MpesaKey + ":" + c.cfg.MpesaSecret))
	req.Header.Set("Authorization", "Basic "+auth)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("daraja oauth returned status %d", resp.StatusCode)
	}

	var res struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   string `json:"expires_in"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return "", err
	}

	c.token = res.AccessToken
	c.tokenExp = time.Now().Add(50 * time.Minute)
	return c.token, nil
}

type STKPushResult struct {
	MerchantRequestID string
	CheckoutRequestID string
	CustomerMessage   string
}

func (c *DarajaClient) InitiateSTKPush(ctx context.Context, phone string, amount int32, bookingRef string) (*STKPushResult, error) {
	token, err := c.getAccessToken(ctx)
	if err != nil {
		return nil, fmt.Errorf("get access token: %w", err)
	}

	timestamp := time.Now().Format("20060102150405")
	passString := c.cfg.MpesaShortcode + c.cfg.MpesaPasskey + timestamp
	password := base64.StdEncoding.EncodeToString([]byte(passString))

	callbackURL := fmt.Sprintf("%s/hooks/%s/stk", c.cfg.AppBaseURL, c.cfg.MpesaSecretHook)
	if strings.HasPrefix(callbackURL, "http://") || strings.Contains(callbackURL, "localhost") {
		// Safaricom Daraja strictly requires an https:// callback URL scheme
		callbackURL = fmt.Sprintf("https://kisumusocialadventures.co.ke/hooks/%s/stk", c.cfg.MpesaSecretHook)
	}

	if c.cfg.MpesaKey == "" || c.cfg.MpesaSecret == "" {
		// Development simulation
		b := make([]byte, 8)
		_, _ = rand.Read(b)
		mockCheckoutID := fmt.Sprintf("ws_CO_%s_%x", timestamp, b)
		return &STKPushResult{
			MerchantRequestID: "MOCK-MERCHANT-" + timestamp,
			CheckoutRequestID: mockCheckoutID,
			CustomerMessage:   "Success. Request accepted for processing",
		}, nil
	}

	shortcodeInt, _ := strconv.Atoi(c.cfg.MpesaShortcode)
	if shortcodeInt == 0 {
		shortcodeInt = 174379
	}
	phoneInt, _ := strconv.ParseInt(phone, 10, 64)

	payload := map[string]any{
		"BusinessShortCode": shortcodeInt,
		"Password":          password,
		"Timestamp":         timestamp,
		"TransactionType":   c.cfg.MpesaTxnType,
		"Amount":            amount,
		"PartyA":            phoneInt,
		"PartyB":            shortcodeInt,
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

	var stkResp struct {
		MerchantRequestID   string `json:"MerchantRequestID"`
		CheckoutRequestID   string `json:"CheckoutRequestID"`
		ResponseCode        string `json:"ResponseCode"`
		ResponseDescription string `json:"ResponseDescription"`
		CustomerMessage     string `json:"CustomerMessage"`
		ErrorCode           string `json:"errorCode"`
		ErrorMessage         string `json:"errorMessage"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&stkResp); err != nil {
		return nil, err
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

func (c *DarajaClient) QuerySTKStatus(ctx context.Context, checkoutRequestID string) (*STKQueryResult, error) {
	if c.cfg.MpesaKey == "" || c.cfg.MpesaSecret == "" {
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
		return nil, fmt.Errorf("get access token: %w", err)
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

	var qResp struct {
		ResponseCode        string `json:"ResponseCode"`
		ResponseDescription string `json:"ResponseDescription"`
		MerchantRequestID   string `json:"MerchantRequestID"`
		CheckoutRequestID   string `json:"CheckoutRequestID"`
		ResultCode          any    `json:"ResultCode"`
		ResultDesc          string `json:"ResultDesc"`
		ErrorCode           string `json:"errorCode"`
		ErrorMessage         string `json:"errorMessage"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&qResp); err != nil {
		return nil, err
	}

	if qResp.ErrorCode == "500.001.1001" || strings.Contains(strings.ToLower(qResp.ErrorMessage), "being processed") {
		return &STKQueryResult{
			CheckoutRequestID: checkoutRequestID,
			IsPending:         true,
		}, nil
	}

	var resultCodeInt int
	switch v := qResp.ResultCode.(type) {
	case float64:
		resultCodeInt = int(v)
	case string:
		resultCodeInt, _ = strconv.Atoi(v)
	}

	return &STKQueryResult{
		ResponseCode:        qResp.ResponseCode,
		ResponseDescription: qResp.ResponseDescription,
		MerchantRequestID:   qResp.MerchantRequestID,
		CheckoutRequestID:   checkoutRequestID,
		ResultCode:          resultCodeInt,
		ResultDesc:          qResp.ResultDesc,
		IsPending:           false,
	}, nil
}

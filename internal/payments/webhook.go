package payments

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/notify"
)

type WebhookHandler struct {
	cfg       *config.Config
	db        *db.DB
	processor *Processor
	audit     *audit.Service
	notify    *notify.Service
}

func NewWebhookHandler(cfg *config.Config, database *db.DB, audit *audit.Service, notify *notify.Service) *WebhookHandler {
	if cfg != nil && cfg.MpesaSecretHook != "" {
		httpx.RegisterRedactedSecret(cfg.MpesaSecretHook)
	}
	processor := NewProcessor(cfg, database, audit, notify)
	return &WebhookHandler{
		cfg:       cfg,
		db:        database,
		processor: processor,
		audit:     audit,
		notify:    notify,
	}
}

type StkCallbackPayload struct {
	Body struct {
		StkCallback struct {
			MerchantRequestID string          `json:"MerchantRequestID"`
			CheckoutRequestID string          `json:"CheckoutRequestID"`
			ResultCode        json.RawMessage `json:"ResultCode"`
			ResultDesc        string          `json:"ResultDesc"`
			CallbackMetadata  *struct {
				Item []struct {
					Name  string `json:"Name"`
					Value any    `json:"Value"`
				} `json:"Item"`
			} `json:"CallbackMetadata"`
		} `json:"stkCallback"`
	} `json:"Body"`
}

func GenerateTicketCode() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "KSA1:" + base64.RawURLEncoding.EncodeToString(b), nil
}

func (h *WebhookHandler) HandleCallback(w http.ResponseWriter, r *http.Request) {
	// 1. Constant-time secret path validation
	if !strings.HasPrefix(r.URL.Path, "/hooks/") || !strings.HasSuffix(r.URL.Path, "/stk") {
		slog.Warn("unauthorized webhook attempt", "path", httpx.SanitizePath(r.URL.Path, h.cfg.MpesaSecretHook), "ip", httpx.ClientIP(r))
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	secret := strings.TrimPrefix(r.URL.Path, "/hooks/")
	secret = strings.TrimSuffix(secret, "/stk")
	if subtle.ConstantTimeCompare([]byte(secret), []byte(h.cfg.MpesaSecretHook)) != 1 {
		slog.Warn("unauthorized webhook attempt", "path", httpx.SanitizePath(r.URL.Path, h.cfg.MpesaSecretHook), "ip", httpx.ClientIP(r))
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64*1024))
	if err != nil {
		slog.Error("webhook body read failed", "error", err)
		http.Error(w, "Payload too large", http.StatusBadRequest)
		return
	}

	var payload StkCallbackPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		slog.Error("webhook invalid json", "error", err)
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	cb := payload.Body.StkCallback
	checkoutID := cb.CheckoutRequestID
	ipStr := httpx.ClientIP(r)

	// Callback with no ResultCode (or null, or non-numeric) gets a 400
	if len(cb.ResultCode) == 0 || string(cb.ResultCode) == "null" {
		slog.Warn("webhook payload missing ResultCode", "path", httpx.SanitizePath(r.URL.Path, h.cfg.MpesaSecretHook), "ip", ipStr)
		http.Error(w, "Missing ResultCode", http.StatusBadRequest)
		return
	}

	var resultCodeInt int
	var resultCodeValid bool
	var num float64
	if err := json.Unmarshal(cb.ResultCode, &num); err == nil {
		resultCodeInt = int(num)
		resultCodeValid = true
	} else {
		var str string
		if err := json.Unmarshal(cb.ResultCode, &str); err == nil {
			if n, err := strconv.Atoi(str); err == nil {
				resultCodeInt = n
				resultCodeValid = true
			}
		}
	}

	if !resultCodeValid {
		slog.Warn("webhook payload non-numeric ResultCode", "path", httpx.SanitizePath(r.URL.Path, h.cfg.MpesaSecretHook), "ip", ipStr)
		http.Error(w, "Invalid ResultCode", http.StatusBadRequest)
		return
	}

	// 2. Always store raw callback payload first
	var callbackID int64
	savedCallback, err := h.db.Queries.SaveMpesaCallback(r.Context(), gen.SaveMpesaCallbackParams{
		CheckoutRequestID: &checkoutID,
		Payload:           body,
		SourceIp:          httpx.ParseIP(ipStr),
		ProcessResult:     nil,
	})
	if err != nil {
		slog.Error("failed to save raw mpesa callback", "error", err, "checkout_id", checkoutID)
	} else {
		callbackID = savedCallback.ID
	}

	// 3. Parse callback metadata items
	var mpesaReceipt string
	var amountPaid int32
	var phonePaid string
	var txnTime time.Time = time.Now()

	nairobiLoc, err := time.LoadLocation("Africa/Nairobi")
	if err != nil {
		nairobiLoc = time.FixedZone("EAT", 3*3600)
	}

	if cb.CallbackMetadata != nil {
		for _, item := range cb.CallbackMetadata.Item {
			switch item.Name {
			case "MpesaReceiptNumber":
				if s, ok := item.Value.(string); ok {
					mpesaReceipt = strings.TrimSpace(s)
				}
			case "Amount":
				if f, ok := item.Value.(float64); ok {
					amountPaid = int32(f)
				} else if s, ok := item.Value.(string); ok {
					if f, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
						amountPaid = int32(f)
					}
				}
			case "PhoneNumber":
				if f, ok := item.Value.(float64); ok {
					phonePaid = fmt.Sprintf("%.0f", f)
				} else if s, ok := item.Value.(string); ok {
					phonePaid = strings.TrimSpace(s)
				}
			case "TransactionDate":
				var tStr string
				if d, ok := item.Value.(float64); ok {
					tStr = fmt.Sprintf("%.0f", d)
				} else if s, ok := item.Value.(string); ok {
					tStr = strings.TrimSpace(s)
				}
				if tStr != "" {
					if parsed, err := time.ParseInLocation("20060102150405", tStr, nairobiLoc); err == nil {
						txnTime = parsed
					}
				}
			}
		}
	}

	// A success callback without a receipt or amount is stored and not processed.
	if resultCodeInt == 0 && (mpesaReceipt == "" || amountPaid <= 0) {
		slog.Warn("success callback missing receipt or amount, stored without processing",
			"checkout_id", checkoutID,
			"receipt", mpesaReceipt,
			"amount", amountPaid,
		)
		if callbackID != 0 {
			resStr := "unprocessed_missing_data"
			_ = h.db.Queries.UpdateMpesaCallbackResult(r.Context(), gen.UpdateMpesaCallbackResultParams{
				ID:            callbackID,
				ProcessResult: &resStr,
			})
		}
		httpx.JSON(w, http.StatusOK, map[string]any{
			"ResultCode": 0,
			"ResultDesc": "Accepted",
		})
		return
	}

	// 4. Delegate to the single shared processor function
	procResult, err := h.processor.ProcessPaymentResult(r.Context(), PaymentInput{
		CheckoutRequestID: checkoutID,
		MerchantRequestID: cb.MerchantRequestID,
		ResultCode:        resultCodeInt,
		ResultDesc:        cb.ResultDesc,
		MpesaReceipt:      mpesaReceipt,
		AmountPaid:        amountPaid,
		PhonePaid:         phonePaid,
		TransactionAt:     txnTime,
		Source:            "callback",
		ClientIP:          ipStr,
	})

	if err != nil {
		slog.Warn("payment processing notice", "result", procResult, "error", err, "checkout_id", checkoutID)
	} else {
		slog.Info("payment callback processed successfully", "result", procResult, "checkout_id", checkoutID, "receipt", mpesaReceipt)
	}

	// 5. Update mpesa_callbacks.process_result and processed_at
	if callbackID != 0 {
		resStr := string(procResult)
		_ = h.db.Queries.UpdateMpesaCallbackResult(r.Context(), gen.UpdateMpesaCallbackResultParams{
			ID:            callbackID,
			ProcessResult: &resStr,
		})
	}

	// 6. Safaricom expects ResultCode 0 response
	httpx.JSON(w, http.StatusOK, map[string]any{
		"ResultCode": 0,
		"ResultDesc": "Accepted",
	})
}

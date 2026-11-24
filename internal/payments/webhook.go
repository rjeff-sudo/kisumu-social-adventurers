package payments

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/notify"
)

type WebhookHandler struct {
	cfg    *config.Config
	db     *db.DB
	audit  *audit.Service
	notify *notify.Service
}

func NewWebhookHandler(cfg *config.Config, database *db.DB, audit *audit.Service, notify *notify.Service) *WebhookHandler {
	return &WebhookHandler{
		cfg:    cfg,
		db:     database,
		audit:  audit,
		notify: notify,
	}
}

type StkCallbackPayload struct {
	Body struct {
		StkCallback struct {
			MerchantRequestID string `json:"MerchantRequestID"`
			CheckoutRequestID string `json:"CheckoutRequestID"`
			ResultCode        int    `json:"ResultCode"`
			ResultDesc        string `json:"ResultDesc"`
			CallbackMetadata  struct {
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
	// Secret URL check
	secret := strings.TrimPrefix(r.URL.Path, "/hooks/")
	secret = strings.TrimSuffix(secret, "/stk")
	if secret != h.cfg.MpesaSecretHook {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64*1024))
	if err != nil {
		http.Error(w, "Payload too large", http.StatusBadRequest)
		return
	}

	var payload StkCallbackPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	cb := payload.Body.StkCallback
	checkoutID := cb.CheckoutRequestID
	ipStr := httpx.ClientIP(r)

	// Save raw callback
	_, _ = h.db.Queries.SaveMpesaCallback(r.Context(), gen.SaveMpesaCallbackParams{
		CheckoutRequestID: &checkoutID,
		Payload:           body,
		SourceIp:          httpx.ParseIP(ipStr),
		ProcessResult:     nil,
	})

	// Process in transaction
	_ = h.db.WithTx(r.Context(), func(q *gen.Queries, tx pgx.Tx) error {
		payment, err := q.GetPaymentByCheckoutReqIDForUpdate(r.Context(), &checkoutID)
		if err != nil {
			return nil // Payment not found in our DB, ignore
		}

		if payment.Status == "succeeded" || payment.Status == "failed" {
			return nil // Already processed (idempotent duplicate)
		}

		booking, err := q.GetBookingForUpdate(r.Context(), payment.BookingID)
		if err != nil {
			return err
		}

		resultDesc := cb.ResultDesc
		resultCode := fmt.Sprintf("%d", cb.ResultCode)

		if cb.ResultCode != 0 {
			// Payment failed or cancelled
			status := "failed"
			if cb.ResultCode == 1032 {
				status = "cancelled"
			}
			_, _ = q.UpdatePaymentStatus(r.Context(), gen.UpdatePaymentStatusParams{
				ID:         payment.ID,
				Status:     status,
				ResultCode: &resultCode,
				ResultDesc: &resultDesc,
			})
			return nil
		}

		// Success: parse metadata
		var mpesaReceipt string
		var amountPaid int32
		var phonePaid string

		for _, item := range cb.CallbackMetadata.Item {
			switch item.Name {
			case "MpesaReceiptNumber":
				if s, ok := item.Value.(string); ok {
					mpesaReceipt = s
				}
			case "Amount":
				if f, ok := item.Value.(float64); ok {
					amountPaid = int32(f)
				}
			case "PhoneNumber":
				if f, ok := item.Value.(float64); ok {
					phonePaid = fmt.Sprintf("%.0f", f)
				} else if s, ok := item.Value.(string); ok {
					phonePaid = s
				}
			}
		}

		// Amount verification
		if amountPaid != payment.AmountKes {
			flagReason := fmt.Sprintf("Amount mismatch: expected KES %d, received KES %d", payment.AmountKes, amountPaid)
			_, _ = q.UpdatePaymentStatus(r.Context(), gen.UpdatePaymentStatusParams{
				ID:            payment.ID,
				Status:        "flagged",
				MpesaReceipt:  &mpesaReceipt,
				ResultCode:    &resultCode,
				ResultDesc:    &resultDesc,
				FlaggedReason: &flagReason,
			})
			return nil
		}

		// Update payment to succeeded
		now := time.Now()
		_, err = q.UpdatePaymentStatus(r.Context(), gen.UpdatePaymentStatusParams{
			ID:                payment.ID,
			Status:            "succeeded",
			MpesaReceipt:      &mpesaReceipt,
			ResultCode:        &resultCode,
			ResultDesc:        &resultDesc,
			CallbackAmountKes: &amountPaid,
			CallbackPhone:     &phonePaid,
			TransactionAt:     pgtype.Timestamptz{Time: now, Valid: true},
		})
		if err != nil {
			return err
		}

		// Confirm booking
		_, err = q.UpdateBookingStatus(r.Context(), gen.UpdateBookingStatusParams{
			ID:     booking.ID,
			Status: "confirmed",
		})
		if err != nil {
			return err
		}

		// Create tickets for booking (1 row per seat)
		for seatNo := int16(1); seatNo <= booking.Seats; seatNo++ {
			code, err := GenerateTicketCode()
			if err != nil {
				return err
			}
			_, err = q.CreateTicket(r.Context(), gen.CreateTicketParams{
				BookingID: booking.ID,
				SeatNo:    seatNo,
				Code:      code,
			})
			if err != nil {
				return err
			}
		}

		// Queue confirmation notification and audit trail
		user, _ := q.GetUserByID(r.Context(), booking.UserID)
		event, _ := q.GetEventByID(r.Context(), booking.EventID)

		if h.notify != nil {
			h.notify.SendBookingConfirmed(r.Context(), booking.UserID, user.Email, phonePaid, booking.Reference, event.Title, int(booking.Seats), amountPaid)
		}
		if h.audit != nil {
			_ = h.audit.Log(r.Context(), &booking.UserID, "system", "booking_confirmed_mpesa", "booking", booking.Reference, nil, map[string]any{
				"amount_kes":    amountPaid,
				"mpesa_receipt": mpesaReceipt,
				"seats":         booking.Seats,
			}, ipStr)
		}

		return nil
	})

	// Safaricom expects ResultCode 0 response
	httpx.JSON(w, http.StatusOK, map[string]any{
		"ResultCode": 0,
		"ResultDesc": "Accepted",
	})
}

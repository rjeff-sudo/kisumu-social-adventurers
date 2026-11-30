package payments_test

import (
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/booking"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
)

func TestFlagUnconfirmedSuccess_Flow(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	defer database.Close()
	ctx := context.Background()

	cfg := &config.Config{
		AppEnv:          "development",
		MpesaSecretHook: "hook-secret-12345",
	}
	processor := payments.NewProcessor(cfg, database, nil, nil)

	user := createTestUser(ctx, t, database)
	event := createTestEvent(ctx, t, database, 10, false)

	ref, _ := booking.GenerateReference()
	expiresAt := time.Now().Add(10 * time.Minute)
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          user.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    5500,
		TotalKes:        5500,
		ExpiresAt:       pgtype.Timestamptz{Time: expiresAt, Valid: true},
		Plan:            "full",
		TermsVersion:    user.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	checkoutID := fmt.Sprintf("ws_CO_FLAG_%d", rand.Intn(1000000))
	payment, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         bkg.ID,
		AmountKes:         5500,
		Phone:             "254712345678",
		CheckoutRequestID: &checkoutID,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}

	// Move payment to 'pending' state
	merchantID := "MR-FLAG-123"
	_, err = database.Queries.UpdatePaymentPending(ctx, gen.UpdatePaymentPendingParams{
		ID:                payment.ID,
		MerchantRequestID: &merchantID,
		CheckoutRequestID: &checkoutID,
	})
	if err != nil {
		t.Fatalf("update payment pending: %v", err)
	}

	// 1. Reconciliation query returns success -> calls FlagUnconfirmedSuccess
	err = processor.FlagUnconfirmedSuccess(ctx, checkoutID)
	if err != nil {
		t.Fatalf("FlagUnconfirmedSuccess failed: %v", err)
	}

	// Verify payment is flagged
	pRow, err := database.Queries.GetPaymentByID(ctx, payment.ID)
	if err != nil {
		t.Fatalf("get payment: %v", err)
	}
	if pRow.Status != "flagged" {
		t.Errorf("expected status 'flagged', got: %s", pRow.Status)
	}
	if pRow.FlaggedReason == nil || *pRow.FlaggedReason != "verify in the M-Pesa statement" {
		t.Errorf("expected flagged_reason 'verify in the M-Pesa statement', got: %v", pRow.FlaggedReason)
	}

	// Verify booking is NOT confirmed (still 'pending_payment') and no tickets issued
	bRow, err := database.Queries.GetBookingByID(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get booking: %v", err)
	}
	if bRow.Status != "pending_payment" {
		t.Errorf("expected booking status 'pending_payment', got: %s", bRow.Status)
	}
	tickets, err := database.Queries.GetTicketsForBooking(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get tickets: %v", err)
	}
	if len(tickets) != 0 {
		t.Errorf("expected 0 tickets, got: %d", len(tickets))
	}

	// Calling FlagUnconfirmedSuccess again on non-pending payment is a no-op
	err = processor.FlagUnconfirmedSuccess(ctx, checkoutID)
	if err != nil {
		t.Fatalf("subsequent FlagUnconfirmedSuccess returned error: %v", err)
	}

	// 2. Genuine callback arrives later -> completes payment
	receipt := fmt.Sprintf("RCPTGEN%d", rand.Intn(100000))
	procRes, err := processor.ProcessPaymentResult(ctx, payments.PaymentInput{
		CheckoutRequestID: checkoutID,
		ResultCode:        0,
		ResultDesc:        "The service request is processed successfully.",
		MpesaReceipt:      receipt,
		AmountPaid:        5500,
		PhonePaid:         "254712345678",
		TransactionAt:     time.Now(),
		Source:            "callback",
		ClientIP:          "127.0.0.1",
	})
	if err != nil {
		t.Fatalf("ProcessPaymentResult failed: %v", err)
	}
	if procRes != payments.ResultApplied {
		t.Errorf("expected ResultApplied, got: %v", procRes)
	}

	// Verify payment is now succeeded with genuine receipt
	pRowAfter, err := database.Queries.GetPaymentByID(ctx, payment.ID)
	if err != nil {
		t.Fatalf("get payment after callback: %v", err)
	}
	if pRowAfter.Status != "succeeded" {
		t.Errorf("expected status 'succeeded', got: %s", pRowAfter.Status)
	}
	if pRowAfter.MpesaReceipt == nil || *pRowAfter.MpesaReceipt != receipt {
		t.Errorf("expected receipt %s, got: %v", receipt, pRowAfter.MpesaReceipt)
	}

	// Verify booking is confirmed and ticket is issued
	bRowAfter, err := database.Queries.GetBookingByID(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get booking after callback: %v", err)
	}
	if bRowAfter.Status != "confirmed" {
		t.Errorf("expected booking status 'confirmed', got: %s", bRowAfter.Status)
	}
	ticketsAfter, err := database.Queries.GetTicketsForBooking(ctx, bkg.ID)
	if err != nil || len(ticketsAfter) != 1 {
		t.Errorf("expected 1 ticket, got: %d (err: %v)", len(ticketsAfter), err)
	}
}

func TestWebhook_SuccessWithoutReceiptOrAmountIgnored(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	defer database.Close()
	ctx := context.Background()

	secret := "test-secret-webhook-key-999"
	cfg := &config.Config{
		AppEnv:          "development",
		MpesaSecretHook: secret,
	}
	handler := payments.NewWebhookHandler(cfg, database, nil, nil)

	user := createTestUser(ctx, t, database)
	event := createTestEvent(ctx, t, database, 10, false)

	ref, _ := booking.GenerateReference()
	expiresAt := time.Now().Add(10 * time.Minute)
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          user.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    3000,
		TotalKes:        3000,
		ExpiresAt:       pgtype.Timestamptz{Time: expiresAt, Valid: true},
		Plan:            "full",
		TermsVersion:    user.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	checkoutID := fmt.Sprintf("ws_CO_NO_RCPT_%d", rand.Intn(1000000))
	payment, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         bkg.ID,
		AmountKes:         3000,
		Phone:             "254712345678",
		CheckoutRequestID: &checkoutID,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}

	// Move payment to 'pending' state
	merchantID := "MR-NORCPT-123"
	_, err = database.Queries.UpdatePaymentPending(ctx, gen.UpdatePaymentPendingParams{
		ID:                payment.ID,
		MerchantRequestID: &merchantID,
		CheckoutRequestID: &checkoutID,
	})
	if err != nil {
		t.Fatalf("update payment pending: %v", err)
	}

	// Payload with ResultCode 0 but missing MpesaReceiptNumber and Amount
	payload := fmt.Sprintf(`{
		"Body": {
			"stkCallback": {
				"MerchantRequestID": "MR-123",
				"CheckoutRequestID": "%s",
				"ResultCode": 0,
				"ResultDesc": "Success",
				"CallbackMetadata": {
					"Item": [
						{"Name": "PhoneNumber", "Value": "254712345678"}
					]
				}
			}
		}
	}`, checkoutID)

	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/hooks/%s/stk", secret), strings.NewReader(payload))
	rec := httptest.NewRecorder()
	handler.HandleCallback(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 OK to Daraja, got: %d", rec.Code)
	}

	// Payment must remain pending
	pRow, err := database.Queries.GetPaymentByID(ctx, payment.ID)
	if err != nil {
		t.Fatalf("get payment: %v", err)
	}
	if pRow.Status != "pending" {
		t.Errorf("expected payment status to remain 'pending', got: %s", pRow.Status)
	}

	// Booking must remain in pending_payment
	bRow, err := database.Queries.GetBookingByID(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get booking: %v", err)
	}
	if bRow.Status != "pending_payment" {
		t.Errorf("expected booking status to remain 'pending_payment', got: %s", bRow.Status)
	}
}

func TestWebhook_TransactionDateParsedInNairobiTime(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	defer database.Close()
	ctx := context.Background()

	secret := "test-secret-webhook-key-999"
	cfg := &config.Config{
		AppEnv:          "development",
		MpesaSecretHook: secret,
	}
	handler := payments.NewWebhookHandler(cfg, database, nil, nil)

	user := createTestUser(ctx, t, database)
	event := createTestEvent(ctx, t, database, 10, false)

	ref, _ := booking.GenerateReference()
	expiresAt := time.Now().Add(10 * time.Minute)
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          user.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    4000,
		TotalKes:        4000,
		ExpiresAt:       pgtype.Timestamptz{Time: expiresAt, Valid: true},
		Plan:            "full",
		TermsVersion:    user.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	checkoutID := fmt.Sprintf("ws_CO_TIME_%d", rand.Intn(1000000))
	payment, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         bkg.ID,
		AmountKes:         4000,
		Phone:             "254712345678",
		CheckoutRequestID: &checkoutID,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}

	// 2026-11-30 15:04:05 Nairobi time is UTC+3, so 12:04:05 UTC.
	dateStr := "20261130150405"
	receipt := fmt.Sprintf("RCPTTIME%d", rand.Intn(100000))

	payload := fmt.Sprintf(`{
		"Body": {
			"stkCallback": {
				"MerchantRequestID": "MR-TIME",
				"CheckoutRequestID": "%s",
				"ResultCode": 0,
				"ResultDesc": "Success",
				"CallbackMetadata": {
					"Item": [
						{"Name": "Amount", "Value": 4000},
						{"Name": "MpesaReceiptNumber", "Value": "%s"},
						{"Name": "PhoneNumber", "Value": "254712345678"},
						{"Name": "TransactionDate", "Value": "%s"}
					]
				}
			}
		}
	}`, checkoutID, receipt, dateStr)

	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/hooks/%s/stk", secret), strings.NewReader(payload))
	rec := httptest.NewRecorder()
	handler.HandleCallback(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 OK, got: %d", rec.Code)
	}

	pRow, err := database.Queries.GetPaymentByID(ctx, payment.ID)
	if err != nil {
		t.Fatalf("get payment: %v", err)
	}
	if pRow.Status != "succeeded" {
		t.Errorf("expected payment succeeded, got: %s", pRow.Status)
	}

	if !pRow.TransactionAt.Valid {
		t.Fatal("expected TransactionAt to be valid")
	}

	// Expected UTC hour: 15 - 3 = 12
	utcTime := pRow.TransactionAt.Time.UTC()
	if utcTime.Hour() != 12 || utcTime.Minute() != 4 || utcTime.Second() != 5 {
		t.Errorf("expected TransactionAt UTC time 12:04:05, got: %v", utcTime)
	}
}

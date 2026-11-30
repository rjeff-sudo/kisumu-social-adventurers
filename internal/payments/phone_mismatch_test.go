package payments_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/booking"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
)

func TestPhoneMismatch_FlaggedNotRejected(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	defer database.Close()
	ctx := context.Background()

	cfg := &config.Config{
		AppEnv: "development",
	}
	processor := payments.NewProcessor(cfg, database, nil, nil)

	user := createTestUser(ctx, t, database)
	event := createTestEvent(ctx, t, database, 10, false)

	ref, _ := booking.GenerateReference()
	expiresAt := time.Now().Add(15 * time.Minute)
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          user.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    2500,
		TotalKes:        2500,
		ExpiresAt:       pgtype.Timestamptz{Time: expiresAt, Valid: true},
		Plan:            "full",
		TermsVersion:    user.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	randInt := rand.Intn(1000000)
	checkoutID := fmt.Sprintf("ws_CO_MISMATCH_%d", randInt)
	merchantID := fmt.Sprintf("MR_MISMATCH_%d", randInt)
	expectedPhone := "254712345678"
	mismatchedPhone := "254799887766"

	pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         bkg.ID,
		AmountKes:         2500,
		Phone:             expectedPhone,
		CheckoutRequestID: &checkoutID,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}

	_, err = database.Queries.UpdatePaymentPending(ctx, gen.UpdatePaymentPendingParams{
		ID:                pmt.ID,
		MerchantRequestID: &merchantID,
		CheckoutRequestID: &checkoutID,
	})
	if err != nil {
		t.Fatalf("update payment pending: %v", err)
	}

	receipt := fmt.Sprintf("MISMATCH%05d", randInt%100000)
	res, err := processor.ProcessPaymentResult(ctx, payments.PaymentInput{
		CheckoutRequestID: checkoutID,
		MerchantRequestID: merchantID,
		ResultCode:        0,
		ResultDesc:        "The service request is processed successfully.",
		MpesaReceipt:      receipt,
		AmountPaid:        2500,
		PhonePaid:         mismatchedPhone,
		TransactionAt:     time.Now(),
		Source:            "callback",
		ClientIP:          "127.0.0.1",
	})

	if err != nil {
		t.Fatalf("expected nil error (flagged, not rejected), got: %v", err)
	}
	if res != payments.ResultPhoneMismatch {
		t.Errorf("expected ResultPhoneMismatch, got: %v", res)
	}

	// 1. Verify payment status is flagged (not failed, not succeeded)
	pmtAfter, err := database.Queries.GetPaymentByID(ctx, pmt.ID)
	if err != nil {
		t.Fatalf("get payment: %v", err)
	}
	if pmtAfter.Status != "flagged" {
		t.Errorf("expected payment status 'flagged', got '%s'", pmtAfter.Status)
	}
	if pmtAfter.FlaggedReason == nil || *pmtAfter.FlaggedReason == "" {
		t.Errorf("expected flagged reason to be set")
	}
	if pmtAfter.MpesaReceipt == nil || *pmtAfter.MpesaReceipt != receipt {
		t.Errorf("expected receipt %s to be saved, got %v", receipt, pmtAfter.MpesaReceipt)
	}
	if pmtAfter.CallbackPhone == nil || *pmtAfter.CallbackPhone != mismatchedPhone {
		t.Errorf("expected callback phone %s, got %v", mismatchedPhone, pmtAfter.CallbackPhone)
	}

	// 2. Verify booking is NOT confirmed (remains pending_payment)
	bkgAfter, err := database.Queries.GetBookingByID(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get booking: %v", err)
	}
	if bkgAfter.Status != "pending_payment" {
		t.Errorf("expected booking to remain pending_payment, got %s", bkgAfter.Status)
	}
	if bkgAfter.PaidKes != 0 {
		t.Errorf("expected paid_kes 0, got %d", bkgAfter.PaidKes)
	}

	// 3. Verify no tickets were issued
	tickets, err := database.Queries.GetTicketsForBooking(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get tickets: %v", err)
	}
	if len(tickets) != 0 {
		t.Errorf("expected 0 tickets issued for flagged payment, got %d", len(tickets))
	}

	// 4. Verify payment appears in flagged payments admin list
	flagged, err := database.Queries.ListFlaggedPaymentsAdmin(ctx)
	if err != nil {
		t.Fatalf("list flagged payments: %v", err)
	}
	found := false
	for _, fp := range flagged {
		if fp.ID == pmt.ID {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("payment %s not found in ListFlaggedPaymentsAdmin", pmt.ID)
	}
}

func TestPhoneMismatch_WebhookAcceptedNotRejected(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	defer database.Close()
	ctx := context.Background()

	secret := "test_secret_hook_12345"
	cfg := &config.Config{
		AppEnv:          "development",
		MpesaSecretHook: secret,
	}
	webhookHandler := payments.NewWebhookHandler(cfg, database, nil, nil)

	user := createTestUser(ctx, t, database)
	event := createTestEvent(ctx, t, database, 10, false)

	ref, _ := booking.GenerateReference()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          user.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    1500,
		TotalKes:        1500,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    user.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	randInt := rand.Intn(1000000)
	checkoutID := fmt.Sprintf("ws_CO_WH_%d", randInt)
	merchantID := fmt.Sprintf("MR_WH_%d", randInt)
	expectedPhone := "254712345678"
	mismatchedPhone := "254722113344"

	pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         bkg.ID,
		AmountKes:         1500,
		Phone:             expectedPhone,
		CheckoutRequestID: &checkoutID,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}

	_, err = database.Queries.UpdatePaymentPending(ctx, gen.UpdatePaymentPendingParams{
		ID:                pmt.ID,
		MerchantRequestID: &merchantID,
		CheckoutRequestID: &checkoutID,
	})
	if err != nil {
		t.Fatalf("update payment pending: %v", err)
	}

	// Prepare Daraja STK callback payload with mismatched phone
	receipt := fmt.Sprintf("WHMIS%05d", randInt%100000)
	payload := map[string]any{
		"Body": map[string]any{
			"stkCallback": map[string]any{
				"MerchantRequestID": merchantID,
				"CheckoutRequestID": checkoutID,
				"ResultCode":        0,
				"ResultDesc":        "The service request is processed successfully.",
				"CallbackMetadata": map[string]any{
					"Item": []map[string]any{
						{"Name": "Amount", "Value": 1500},
						{"Name": "MpesaReceiptNumber", "Value": receipt},
						{"Name": "TransactionDate", "Value": 20261130120000.0},
						{"Name": "PhoneNumber", "Value": 254722113344.0},
					},
				},
			},
		},
	}
	bodyBytes, _ := json.Marshal(payload)

	req := httptest.NewRequest("POST", fmt.Sprintf("/hooks/%s/stk", secret), bytes.NewReader(bodyBytes))
	rec := httptest.NewRecorder()

	webhookHandler.HandleCallback(rec, req)

	// Webhook MUST return 200 OK (accepted to Daraja, NOT rejected)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK to Daraja, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify payment is flagged in database
	pmtAfter, err := database.Queries.GetPaymentByID(ctx, pmt.ID)
	if err != nil {
		t.Fatalf("get payment: %v", err)
	}
	if pmtAfter.Status != "flagged" {
		t.Errorf("expected payment status flagged, got %s", pmtAfter.Status)
	}
	if pmtAfter.CallbackPhone == nil || *pmtAfter.CallbackPhone != mismatchedPhone {
		t.Errorf("expected callback phone %s, got %v", mismatchedPhone, pmtAfter.CallbackPhone)
	}
}

func TestPhoneMatching_NormalizedPhonesMatch(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	defer database.Close()
	ctx := context.Background()

	cfg := &config.Config{
		AppEnv: "development",
	}
	processor := payments.NewProcessor(cfg, database, nil, nil)

	user := createTestUser(ctx, t, database)
	event := createTestEvent(ctx, t, database, 10, false)

	ref, _ := booking.GenerateReference()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          user.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    2000,
		TotalKes:        2000,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    user.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	randInt := rand.Intn(1000000)
	checkoutID := fmt.Sprintf("ws_CO_NORM_%d", randInt)
	merchantID := fmt.Sprintf("MR_NORM_%d", randInt)

	// Payment record in DB has normalized '254712345678', callback sends local '0712345678'
	pmt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         bkg.ID,
		AmountKes:         2000,
		Phone:             "254712345678",
		CheckoutRequestID: &checkoutID,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}

	_, err = database.Queries.UpdatePaymentPending(ctx, gen.UpdatePaymentPendingParams{
		ID:                pmt.ID,
		MerchantRequestID: &merchantID,
		CheckoutRequestID: &checkoutID,
	})
	if err != nil {
		t.Fatalf("update payment pending: %v", err)
	}

	receipt := fmt.Sprintf("NORM%05d", randInt%100000)
	res, err := processor.ProcessPaymentResult(ctx, payments.PaymentInput{
		CheckoutRequestID: checkoutID,
		MerchantRequestID: merchantID,
		ResultCode:        0,
		ResultDesc:        "The service request is processed successfully.",
		MpesaReceipt:      receipt,
		AmountPaid:        2000,
		PhonePaid:         "0712345678",
		TransactionAt:     time.Now(),
		Source:            "callback",
		ClientIP:          "127.0.0.1",
	})

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res != payments.ResultApplied {
		t.Errorf("expected ResultApplied when normalized phones match, got %v", res)
	}

	// Verify payment succeeded
	pmtAfter, err := database.Queries.GetPaymentByID(ctx, pmt.ID)
	if err != nil {
		t.Fatalf("get payment: %v", err)
	}
	if pmtAfter.Status != "succeeded" {
		t.Errorf("expected payment status succeeded, got %s", pmtAfter.Status)
	}

	// Verify booking confirmed
	bkgAfter, err := database.Queries.GetBookingByID(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get booking: %v", err)
	}
	if bkgAfter.Status != "confirmed" {
		t.Errorf("expected booking status confirmed, got %s", bkgAfter.Status)
	}
}

package payments_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/admin"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/booking"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
)

func getTestDB(t *testing.T) *db.DB {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://ksa_owner:ksa_dev_password@localhost:5435/ksa?sslmode=disable"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	database, err := db.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("cannot connect to Postgres at %s: %v", dbURL, err)
		return nil
	}
	t.Cleanup(func() {
		database.Close()
	})
	return database
}

func createTestUser(ctx context.Context, t *testing.T, database *db.DB) gen.User {
	randInt := rand.Intn(1000000)
	uniq := uuid.NewString()[:8]
	email := fmt.Sprintf("testuser%d_%s@example.com", randInt, uniq)
	phone := fmt.Sprintf("2547%08d", randInt%100000000)
	user, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email:           email,
		PasswordHash:    "dummy_hash",
		FullName:        "Test User",
		Phone:           &phone,
		Role:            "member",
		TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create test user: %v", err)
	}
	return user
}

func createTestEvent(ctx context.Context, t *testing.T, database *db.DB, capacity int32, allowInstalments bool) gen.Event {
	randInt := rand.Intn(1000000)
	slug := fmt.Sprintf("test-event-%d-%s", randInt, uuid.NewString()[:8])
	startsAt := time.Now().Add(7 * 24 * time.Hour)
	cover := "lake-cruise.jpg"

	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Slug:             slug,
		Title:            fmt.Sprintf("Test Adventure %d", randInt),
		Category:         "safari",
		Description:      "Test event description",
		Included:         []string{"Transport", "Guide"},
		ToBring:          []string{"Water"},
		LocationName:     "Kisumu",
		MeetingPoint:     "Main Gate",
		PriceKes:         5500,
		Capacity:         capacity,
		StartsAt:         startsAt,
		Status:           "published",
		CoverKey:         &cover,
		CoverAlt:         "Test Cover",
		RefundPolicy:     []byte(`{"tiers":[]}`),
		AllowInstalments: allowInstalments,
		ShowCountdown:    true,
	})
	if err != nil {
		t.Fatalf("create test event: %v", err)
	}
	return event
}

func createSucceededPayment(ctx context.Context, t *testing.T, database *db.DB, bookingID uuid.UUID, amountKes int32) gen.Payment {
	randReceipt := fmt.Sprintf("QA%08d%c%c", rand.Intn(100000000), 'A'+rand.Intn(26), 'A'+rand.Intn(26))
	phone := "254712345678"
	p, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bookingID,
		AmountKes: amountKes,
		Phone:     phone,
	})
	if err != nil {
		t.Fatalf("create test payment: %v", err)
	}

	resultCode := "0"
	resultDesc := "The service request is processed successfully."
	succeeded, err := database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:                p.ID,
		Status:            "succeeded",
		MpesaReceipt:      &randReceipt,
		ResultCode:        &resultCode,
		ResultDesc:        &resultDesc,
		CallbackAmountKes: &amountKes,
		CallbackPhone:     &phone,
		TransactionAt:     pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("update test payment succeeded: %v", err)
	}
	return succeeded
}

// 1. Seat-Hold Race Test (Atomic HoldSeats UPDATE never oversells)
func TestSeatHoldRace(t *testing.T) {
	database := getTestDB(t)
	defer database.Close()
	ctx := context.Background()

	event := createTestEvent(ctx, t, database, 2, false) // Capacity = 2

	var successfulHolds int32
	var failedHolds int32
	var wg sync.WaitGroup

	// 5 concurrent attempts to hold 1 seat each on an event with capacity 2
	concurrency := 5
	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{
				ID:        event.ID,
				SeatsHeld: 1,
			})
			if err == nil {
				atomic.AddInt32(&successfulHolds, 1)
			} else {
				atomic.AddInt32(&failedHolds, 1)
			}
		}()
	}
	wg.Wait()

	if successfulHolds != 2 {
		t.Errorf("Expected exactly 2 successful holds, got %d", successfulHolds)
	}
	if failedHolds != 3 {
		t.Errorf("Expected exactly 3 failed holds, got %d", failedHolds)
	}

	updatedEvent, err := database.Queries.GetEventByID(ctx, event.ID)
	if err != nil {
		t.Fatalf("get updated event: %v", err)
	}
	if updatedEvent.SeatsHeld != 2 {
		t.Errorf("Expected seats_held == 2, got %d", updatedEvent.SeatsHeld)
	}
}

// 2. Duplicate Payment Callback Test
func TestDuplicatePaymentCallback(t *testing.T) {
	database := getTestDB(t)
	defer database.Close()
	ctx := context.Background()

	cfg := &config.Config{}
	processor := payments.NewProcessor(cfg, database, nil, nil)

	user := createTestUser(ctx, t, database)
	event := createTestEvent(ctx, t, database, 10, false)

	// Create a booking for 1 seat at 5,500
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

	checkoutID := fmt.Sprintf("ws_CO_TEST_DUP_%d", rand.Intn(1000000))
	payment, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         bkg.ID,
		AmountKes:         5500,
		Phone:             "254712345678",
		CheckoutRequestID: &checkoutID,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}
	_ = payment

	input := payments.PaymentInput{
		CheckoutRequestID: checkoutID,
		ResultCode:        0,
		ResultDesc:        "Success",
		MpesaReceipt:      fmt.Sprintf("RCPTDUP%d", rand.Intn(100000)),
		AmountPaid:        5500,
		PhonePaid:         "254712345678",
		TransactionAt:     time.Now(),
		Source:            "callback",
	}

	// 1st Callback: Success
	res1, err := processor.ProcessPaymentResult(ctx, input)
	if err != nil {
		t.Fatalf("process result 1 failed: %v", err)
	}
	if res1 != payments.ResultApplied {
		t.Errorf("Expected ResultApplied, got %v", res1)
	}

	// Verify tickets issued
	tickets1, err := database.Queries.GetTicketsForBooking(ctx, bkg.ID)
	if err != nil || len(tickets1) != 1 {
		t.Fatalf("Expected 1 ticket, got %d (err: %v)", len(tickets1), err)
	}

	// 2nd Callback: Duplicate
	res2, err := processor.ProcessPaymentResult(ctx, input)
	if err != payments.ErrDuplicatePayment {
		t.Errorf("Expected ErrDuplicatePayment, got %v", err)
	}
	if res2 != payments.ResultDuplicate {
		t.Errorf("Expected ResultDuplicate, got %v", res2)
	}

	// Verify no double tickets
	tickets2, err := database.Queries.GetTicketsForBooking(ctx, bkg.ID)
	if err != nil || len(tickets2) != 1 {
		t.Fatalf("Expected still 1 ticket after duplicate callback, got %d", len(tickets2))
	}
}

// 3. Late Payment When Sold Out (Triggers needs_refund and inserts refund row)
func TestLatePaymentWhenSoldOut(t *testing.T) {
	database := getTestDB(t)
	defer database.Close()
	ctx := context.Background()

	cfg := &config.Config{}
	processor := payments.NewProcessor(cfg, database, nil, nil)

	user := createTestUser(ctx, t, database)
	event := createTestEvent(ctx, t, database, 1, false) // Capacity = 1

	// Create booking that is EXPIRED
	ref, _ := booking.GenerateReference()
	pastExpired := time.Now().Add(-5 * time.Minute)
	booking, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          user.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    5500,
		TotalKes:        5500,
		ExpiresAt:       pgtype.Timestamptz{Time: pastExpired, Valid: true},
		Plan:            "full",
		TermsVersion:    user.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	// In the meantime, another member bought the last remaining seat so event is full!
	_, err = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{
		ID:        event.ID,
		SeatsHeld: 1,
	})
	if err != nil {
		t.Fatalf("hold remaining seat: %v", err)
	}

	checkoutID := fmt.Sprintf("ws_CO_TEST_EXP_%d", rand.Intn(1000000))
	_, err = database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         booking.ID,
		AmountKes:         5500,
		Phone:             "254712345678",
		CheckoutRequestID: &checkoutID,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}

	input := payments.PaymentInput{
		CheckoutRequestID: checkoutID,
		ResultCode:        0,
		ResultDesc:        "Success",
		MpesaReceipt:      fmt.Sprintf("RCPTEXP%d", rand.Intn(100000)),
		AmountPaid:        5500,
		PhonePaid:         "254712345678",
		TransactionAt:     time.Now(),
		Source:            "callback",
	}

	// Process payment: seats cannot be re-held because event is sold out
	res, err := processor.ProcessPaymentResult(ctx, input)
	if err != nil {
		t.Fatalf("process result failed: %v", err)
	}
	if res != payments.ResultApplied {
		t.Errorf("Expected ResultApplied, got %v", res)
	}

	// Verify booking status is needs_refund and refundDueKes == 5500
	updatedBooking, err := database.Queries.GetBookingByID(ctx, booking.ID)
	if err != nil {
		t.Fatalf("get booking: %v", err)
	}
	if updatedBooking.Status != "needs_refund" {
		t.Errorf("Expected booking status needs_refund, got %s", updatedBooking.Status)
	}
	if updatedBooking.RefundDueKes != 5500 {
		t.Errorf("Expected refund_due_kes == 5500, got %d", updatedBooking.RefundDueKes)
	}

	// Verify refund row was inserted in refunds table
	refunds, err := database.Queries.ListDueRefundsAdmin(ctx)
	if err != nil {
		t.Fatalf("list refunds: %v", err)
	}
	var foundRefund bool
	for _, r := range refunds {
		if r.BookingID == booking.ID && r.AmountKes == 5500 {
			foundRefund = true
			break
		}
	}
	if !foundRefund {
		t.Errorf("Expected refund row inserted for booking %s", booking.ID)
	}
}

// 4. Wrong Amount Callback (Flags payment, logs event, no tickets)
func TestWrongAmountCallback(t *testing.T) {
	database := getTestDB(t)
	defer database.Close()
	ctx := context.Background()

	cfg := &config.Config{}
	processor := payments.NewProcessor(cfg, database, nil, nil)

	user := createTestUser(ctx, t, database)
	event := createTestEvent(ctx, t, database, 10, false)

	ref, _ := booking.GenerateReference()
	expiresAt := time.Now().Add(10 * time.Minute)
	booking, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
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

	checkoutID := fmt.Sprintf("ws_CO_TEST_AMT_%d", rand.Intn(1000000))
	payment, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         booking.ID,
		AmountKes:         5500, // Expected 5,500
		Phone:             "254712345678",
		CheckoutRequestID: &checkoutID,
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}

	// Callback reports only 3,000 paid!
	input := payments.PaymentInput{
		CheckoutRequestID: checkoutID,
		ResultCode:        0,
		ResultDesc:        "Success",
		MpesaReceipt:      fmt.Sprintf("RCPTWRG%d", rand.Intn(100000)),
		AmountPaid:        3000,
		PhonePaid:         "254712345678",
		TransactionAt:     time.Now(),
		Source:            "callback",
	}

	res, err := processor.ProcessPaymentResult(ctx, input)
	if err != payments.ErrAmountMismatch {
		t.Errorf("Expected ErrAmountMismatch, got %v", err)
	}
	if res != payments.ResultAmountMismatch {
		t.Errorf("Expected ResultAmountMismatch, got %v", res)
	}

	// Verify payment is flagged
	p, err := database.Queries.GetPaymentByID(ctx, payment.ID)
	if err != nil {
		t.Fatalf("get payment: %v", err)
	}
	if p.Status != "flagged" {
		t.Errorf("Expected payment status flagged, got %s", p.Status)
	}

	// Verify NO tickets issued
	tickets, err := database.Queries.GetTicketsForBooking(ctx, booking.ID)
	if err == nil && len(tickets) > 0 {
		t.Errorf("Expected 0 tickets on wrong amount callback, got %d", len(tickets))
	}
}

// 5. Lipa Mdogo Mdogo Instalment Flow: 3000 -> 1500 -> 700 -> 300 on 5500 total
func TestInstalmentFlow(t *testing.T) {
	database := getTestDB(t)
	defer database.Close()
	ctx := context.Background()

	cfg := &config.Config{}
	processor := payments.NewProcessor(cfg, database, nil, nil)

	user := createTestUser(ctx, t, database)
	event := createTestEvent(ctx, t, database, 10, true) // Allow instalments

	ref, _ := booking.GenerateReference()
	expiresAt := time.Now().Add(10 * time.Minute)
	balanceDueAt := time.Now().Add(48 * time.Hour)

	booking, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          user.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    5500,
		TotalKes:        5500,
		PaidKes:         0,
		ExpiresAt:       pgtype.Timestamptz{Time: expiresAt, Valid: true},
		Plan:            "instalment",
		BalanceDueAt:    pgtype.Timestamptz{Time: balanceDueAt, Valid: true},
		TermsVersion:    user.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create instalment booking: %v", err)
	}

	// Step 1: Pay 3,000 (Deposit >= 50%)
	co1 := fmt.Sprintf("co_lipa_1_%d", rand.Intn(100000))
	_, _ = database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         booking.ID,
		AmountKes:         3000,
		Phone:             "254712345678",
		CheckoutRequestID: &co1,
	})
	_, err = processor.ProcessPaymentResult(ctx, payments.PaymentInput{
		CheckoutRequestID: co1,
		ResultCode:        0,
		AmountPaid:        3000,
		MpesaReceipt:      fmt.Sprintf("RLIPA1%06d", rand.Intn(1000000)),
		PhonePaid:         "254712345678",
		TransactionAt:     time.Now(),
		Source:            "callback",
	})
	if err != nil {
		t.Fatalf("instalment 1 failed: %v", err)
	}

	b1, _ := database.Queries.GetBookingByID(ctx, booking.ID)
	if b1.Status != "reserved" {
		t.Errorf("Step 1: Expected status 'reserved', got '%s'", b1.Status)
	}
	if b1.PaidKes != 3000 {
		t.Errorf("Step 1: Expected paid_kes 3000, got %d", b1.PaidKes)
	}
	tk1, _ := database.Queries.GetTicketsForBooking(ctx, booking.ID)
	if len(tk1) != 0 {
		t.Errorf("Step 1: Expected 0 tickets on partial payment, got %d", len(tk1))
	}

	// Step 2: Pay 1,500
	co2 := fmt.Sprintf("co_lipa_2_%d", rand.Intn(100000))
	_, _ = database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         booking.ID,
		AmountKes:         1500,
		Phone:             "254712345678",
		CheckoutRequestID: &co2,
	})
	_, err = processor.ProcessPaymentResult(ctx, payments.PaymentInput{
		CheckoutRequestID: co2,
		ResultCode:        0,
		AmountPaid:        1500,
		MpesaReceipt:      fmt.Sprintf("RLIPA2%06d", rand.Intn(1000000)),
		PhonePaid:         "254712345678",
		TransactionAt:     time.Now(),
		Source:            "callback",
	})
	if err != nil {
		t.Fatalf("instalment 2 failed: %v", err)
	}

	b2, _ := database.Queries.GetBookingByID(ctx, booking.ID)
	if b2.Status != "reserved" {
		t.Errorf("Step 2: Expected status 'reserved', got '%s'", b2.Status)
	}
	if b2.PaidKes != 4500 {
		t.Errorf("Step 2: Expected paid_kes 4500, got %d", b2.PaidKes)
	}

	// Step 3: Pay 700
	co3 := fmt.Sprintf("co_lipa_3_%d", rand.Intn(100000))
	_, _ = database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         booking.ID,
		AmountKes:         700,
		Phone:             "254712345678",
		CheckoutRequestID: &co3,
	})
	_, err = processor.ProcessPaymentResult(ctx, payments.PaymentInput{
		CheckoutRequestID: co3,
		ResultCode:        0,
		AmountPaid:        700,
		MpesaReceipt:      fmt.Sprintf("RLIPA3%06d", rand.Intn(1000000)),
		PhonePaid:         "254712345678",
		TransactionAt:     time.Now(),
		Source:            "callback",
	})
	if err != nil {
		t.Fatalf("instalment 3 failed: %v", err)
	}

	b3, _ := database.Queries.GetBookingByID(ctx, booking.ID)
	if b3.Status != "reserved" {
		t.Errorf("Step 3: Expected status 'reserved', got '%s'", b3.Status)
	}
	if b3.PaidKes != 5200 {
		t.Errorf("Step 3: Expected paid_kes 5200, got %d", b3.PaidKes)
	}

	// Step 4: Pay final 300 (Reaches 5,500 total) -> Transitions to CONFIRMED!
	co4 := fmt.Sprintf("co_lipa_4_%d", rand.Intn(100000))
	_, _ = database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         booking.ID,
		AmountKes:         300,
		Phone:             "254712345678",
		CheckoutRequestID: &co4,
	})
	_, err = processor.ProcessPaymentResult(ctx, payments.PaymentInput{
		CheckoutRequestID: co4,
		ResultCode:        0,
		AmountPaid:        300,
		MpesaReceipt:      fmt.Sprintf("RLIPA4%06d", rand.Intn(1000000)),
		PhonePaid:         "254712345678",
		TransactionAt:     time.Now(),
		Source:            "callback",
	})
	if err != nil {
		t.Fatalf("instalment 4 failed: %v", err)
	}

	b4, _ := database.Queries.GetBookingByID(ctx, booking.ID)
	if b4.Status != "confirmed" {
		t.Errorf("Step 4: Expected status 'confirmed', got '%s'", b4.Status)
	}
	if b4.PaidKes != 5500 {
		t.Errorf("Step 4: Expected paid_kes 5500, got %d", b4.PaidKes)
	}

	// Verify tickets ARE NOW issued!
	tk4, err := database.Queries.GetTicketsForBooking(ctx, booking.ID)
	if err != nil || len(tk4) != 1 {
		t.Fatalf("Step 4: Expected 1 ticket issued on full completion, got %d", len(tk4))
	}
	if tk4[0].Code == "" {
		t.Errorf("Step 4: Ticket code is empty")
	}
}

// 6. Double STK Tap (Partial unique index payments_one_live_per_booking stops duplicate live payment)
func TestDoubleSTKTap(t *testing.T) {
	database := getTestDB(t)
	defer database.Close()
	ctx := context.Background()

	user := createTestUser(ctx, t, database)
	event := createTestEvent(ctx, t, database, 10, false)

	ref, _ := booking.GenerateReference()
	expiresAt := time.Now().Add(10 * time.Minute)
	booking, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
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

	co1 := fmt.Sprintf("co_tap_1_%d", rand.Intn(100000))
	// Insert 1st live payment (status defaults to 'initiated')
	_, err = database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         booking.ID,
		AmountKes:         5500,
		Phone:             "254712345678",
		CheckoutRequestID: &co1,
	})
	if err != nil {
		t.Fatalf("first payment create: %v", err)
	}

	// Attempt second live payment while first is still initiated/pending
	co2 := fmt.Sprintf("co_tap_2_%d", rand.Intn(100000))
	_, err = database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID:         booking.ID,
		AmountKes:         5500,
		Phone:             "254712345678",
		CheckoutRequestID: &co2,
	})

	if err == nil {
		t.Errorf("Expected partial unique index error on second live payment, but it succeeded")
	}
}

// 7. Carry-Forward Credits & Checkout Deduction (Oldest expiry first)
func TestCreditCheckoutDeduction(t *testing.T) {
	database := getTestDB(t)
	defer database.Close()
	ctx := context.Background()

	user := createTestUser(ctx, t, database)

	// Create 2 credits:
	// Credit 1: 1,000 KES expiring in 30 days
	// Credit 2: 2,000 KES expiring in 60 days
	now := time.Now()
	c1, err := database.Queries.CreateCredit(ctx, gen.CreateCreditParams{
		UserID:       user.ID,
		AmountKes:    1000,
		RemainingKes: 1000,
		ExpiresAt:    now.Add(30 * 24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("create credit 1: %v", err)
	}

	c2, err := database.Queries.CreateCredit(ctx, gen.CreateCreditParams{
		UserID:       user.ID,
		AmountKes:    2000,
		RemainingKes: 2000,
		ExpiresAt:    now.Add(60 * 24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("create credit 2: %v", err)
	}

	// Fetch active credits (ordered by expires_at ASC)
	activeCredits, err := database.Queries.GetActiveCreditsForUser(ctx, user.ID)
	if err != nil {
		t.Fatalf("get active credits: %v", err)
	}
	if len(activeCredits) != 2 {
		t.Fatalf("expected 2 active credits, got %d", len(activeCredits))
	}

	// Verify first credit has earlier expiry
	if activeCredits[0].ID != c1.ID {
		t.Errorf("Expected oldest credit %s first, got %s", c1.ID, activeCredits[0].ID)
	}

	// Deduct 2,500 KES across the credits:
	// Should deduct 1,000 from c1 (remaining = 0, status = used)
	// Should deduct 1,500 from c2 (remaining = 500, status = active)
	var needed int32 = 2500
	for _, cr := range activeCredits {
		if needed <= 0 {
			break
		}
		deduct := cr.RemainingKes
		if deduct > needed {
			deduct = needed
		}
		_, err := database.Queries.DeductCreditRemaining(ctx, gen.DeductCreditRemainingParams{
			ID:           cr.ID,
			RemainingKes: deduct,
		})
		if err != nil {
			t.Fatalf("deduct credit: %v", err)
		}
		needed -= deduct
	}

	if needed != 0 {
		t.Errorf("Expected needed == 0, got %d", needed)
	}

	c1After, _ := database.Queries.GetCreditByID(ctx, c1.ID)
	if c1After.RemainingKes != 0 || c1After.Status != "used" {
		t.Errorf("Expected c1 used with 0 remaining, got status=%s, remaining=%d", c1After.Status, c1After.RemainingKes)
	}

	c2After, _ := database.Queries.GetCreditByID(ctx, c2.ID)
	if c2After.RemainingKes != 500 || c2After.Status != "active" {
		t.Errorf("Expected c2 active with 500 remaining, got status=%s, remaining=%d", c2After.Status, c2After.RemainingKes)
	}
}

// 8. Forfeit Reserved Booking Past Deadline
func TestForfeitReservedBooking(t *testing.T) {
	database := getTestDB(t)
	defer database.Close()
	ctx := context.Background()

	user := createTestUser(ctx, t, database)
	event := createTestEvent(ctx, t, database, 10, true)

	// Hold 1 seat
	_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{
		ID:        event.ID,
		SeatsHeld: 1,
	})

	// Create reserved booking whose balance_due_at was 5 hours ago
	pastDeadline := time.Now().Add(-5 * time.Hour)
	expiresAt := time.Now().Add(10 * time.Minute)
	ref, _ := booking.GenerateReference()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          user.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    5500,
		TotalKes:        5500,
		PaidKes:         3000, // Member paid 3,000 deposit
		Plan:            "instalment",
		ExpiresAt:       pgtype.Timestamptz{Time: expiresAt, Valid: true},
		BalanceDueAt:    pgtype.Timestamptz{Time: pastDeadline, Valid: true},
		TermsVersion:    user.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	// Update status to reserved
	createSucceededPayment(ctx, t, database, bkg.ID, 3000)
	_, _ = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID:      bkg.ID,
		Status:  "reserved",
		PaidKes: 3000,
	})

	// Query bookings due for forfeit
	dueBookings, err := database.Queries.GetReservedBookingsDueForForfeit(ctx, "0")
	if err != nil {
		t.Fatalf("get due bookings: %v", err)
	}
	var found bool
	for _, b := range dueBookings {
		if b.ID == bkg.ID {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("Expected booking %s in due for forfeit list", bkg.ID)
	}

	// Forfeit the booking
	forfeited, err := database.Queries.ForfeitBooking(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("forfeit booking: %v", err)
	}
	if forfeited.Status != "forfeited" {
		t.Errorf("Expected status forfeited, got %s", forfeited.Status)
	}

	// Release seats
	_, err = database.Queries.ReleaseSeats(ctx, gen.ReleaseSeatsParams{
		ID:        event.ID,
		SeatsHeld: 1,
	})
	if err != nil {
		t.Fatalf("release seats: %v", err)
	}

	// Create carry-forward credit for paid 3,000
	credit, err := database.Queries.CreateCredit(ctx, gen.CreateCreditParams{
		UserID:          user.ID,
		SourceBookingID: pgtype.UUID{Bytes: bkg.ID, Valid: true},
		AmountKes:       3000,
		RemainingKes:    3000,
		ExpiresAt:       time.Now().AddDate(0, 0, 90),
	})
	if err != nil {
		t.Fatalf("create credit for forfeited booking: %v", err)
	}
	if credit.AmountKes != 3000 {
		t.Errorf("Expected credit amount 3000, got %d", credit.AmountKes)
	}
}

// 9. Invariant Check: paid_kes = SUM(succeeded payments)
func TestBookingPaidInvariant(t *testing.T) {
	database := getTestDB(t)
	defer database.Close()
	ctx := context.Background()

	violations, err := database.Queries.CheckBookingPaidInvariant(ctx)
	if err != nil {
		t.Fatalf("check booking paid invariant: %v", err)
	}

	if len(violations) > 0 {
		t.Errorf("Invariant violation detected! %d bookings have paid_kes != SUM(succeeded payments)", len(violations))
		for _, v := range violations {
			t.Logf("Violation: Booking %s (%s): paid_kes=%d, expected_paid_kes=%d", v.ID, v.Reference, v.PaidKes, v.ExpectedPaidKes)
		}
	}
}

// 10. Cancellation with >= 48h notice (Section 5: Carry-forward credit created, seats released, tickets voided)
func TestCancellationWith48hNotice(t *testing.T) {
	database := getTestDB(t)
	defer database.Close()
	ctx := context.Background()

	user := createTestUser(ctx, t, database)
	event := createTestEvent(ctx, t, database, 10, false) // Starts in 7 days (> 48h)

	// Hold 1 seat
	_, err := database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{
		ID:        event.ID,
		SeatsHeld: 1,
	})
	if err != nil {
		t.Fatalf("hold seat: %v", err)
	}

	// Create confirmed booking with 5,500 paid
	ref, _ := booking.GenerateReference()
	expiresAt := time.Now().Add(10 * time.Minute)
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          user.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    5500,
		TotalKes:        5500,
		PaidKes:         5500,
		Plan:            "full",
		ExpiresAt:       pgtype.Timestamptz{Time: expiresAt, Valid: true},
		TermsVersion:    user.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	createSucceededPayment(ctx, t, database, bkg.ID, 5500)
	_, err = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID:      bkg.ID,
		Status:  "confirmed",
		PaidKes: 5500,
	})
	if err != nil {
		t.Fatalf("update booking status: %v", err)
	}

	// Create ticket for confirmed booking
	tktCode, _ := booking.GenerateTicketCode()
	tkt, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{
		BookingID: bkg.ID,
		SeatNo:    1,
		Code:      tktCode,
	})
	if err != nil {
		t.Fatalf("create ticket: %v", err)
	}

	// Cancel booking inside a transaction (same logic as safe CancelBooking)
	err = database.WithTx(ctx, func(q *gen.Queries, tx pgx.Tx) error {
		bForUpdate, err := q.GetBookingForUpdate(ctx, bkg.ID)
		if err != nil {
			return err
		}
		if bForUpdate.Status != "confirmed" && bForUpdate.Status != "reserved" && bForUpdate.Status != "pending_payment" {
			return errors.New("booking is not in a cancellable state")
		}

		// >= 48 hours notice
		expiryDate := time.Now().AddDate(0, 0, 90)
		_, err = q.CreateCredit(ctx, gen.CreateCreditParams{
			UserID:          user.ID,
			SourceBookingID: pgtype.UUID{Bytes: bkg.ID, Valid: true},
			AmountKes:       bForUpdate.PaidKes,
			RemainingKes:    bForUpdate.PaidKes,
			ExpiresAt:       expiryDate,
		})
		if err != nil {
			return fmt.Errorf("create credit: %w", err)
		}

		cancelReason := "Cancelled with 48h+ notice"
		tier := "tier_transfer_carryforward"
		_, err = q.UpdateBookingStatus(ctx, gen.UpdateBookingStatusParams{
			ID:           bkg.ID,
			Status:       "cancelled",
			CancelledBy:  pgtype.UUID{Bytes: user.ID, Valid: true},
			CancelReason: &cancelReason,
			RefundTier:   &tier,
			RefundDueKes: 0,
		})
		if err != nil {
			return fmt.Errorf("update status: %w", err)
		}

		_, err = q.ReleaseSeats(ctx, gen.ReleaseSeatsParams{
			ID:        bForUpdate.EventID,
			SeatsHeld: int32(bForUpdate.Seats),
		})
		if err != nil {
			return fmt.Errorf("release seats: %w", err)
		}

		return q.VoidTicketsForBooking(ctx, bkg.ID)
	})
	if err != nil {
		t.Fatalf("cancel booking tx: %v", err)
	}

	// Verify booking status is cancelled
	updatedBkg, err := database.Queries.GetBookingByID(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get updated booking: %v", err)
	}
	if updatedBkg.Status != "cancelled" {
		t.Errorf("Expected status cancelled, got %s", updatedBkg.Status)
	}

	// Verify seats released (seats_held goes back to 0)
	updatedEvent, err := database.Queries.GetEventByID(ctx, event.ID)
	if err != nil {
		t.Fatalf("get updated event: %v", err)
	}
	if updatedEvent.SeatsHeld != 0 {
		t.Errorf("Expected seats_held == 0 after cancel, got %d", updatedEvent.SeatsHeld)
	}

	// Verify ticket is voided
	tkts, err := database.Queries.GetTicketsForBooking(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get tickets: %v", err)
	}
	if len(tkts) != 1 || !tkts[0].VoidedAt.Valid {
		t.Errorf("Expected ticket %s to be voided, but got VoidedAt=%v", tkt.ID, tkts[0].VoidedAt)
	}

	// Verify credit created
	userCredits, err := database.Queries.GetActiveCreditsForUser(ctx, user.ID)
	if err != nil {
		t.Fatalf("get active credits: %v", err)
	}
	if len(userCredits) != 1 || userCredits[0].RemainingKes != 5500 {
		t.Errorf("Expected 1 credit of 5500 KES, got %d credits", len(userCredits))
	}
}

// 11. Double Cancel on the Same Booking (Strictly rejected, no double seat release)
func TestDoubleCancelOnSameBooking(t *testing.T) {
	database := getTestDB(t)
	defer database.Close()
	ctx := context.Background()

	user := createTestUser(ctx, t, database)
	event := createTestEvent(ctx, t, database, 10, false)

	// Hold 1 seat
	_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{
		ID:        event.ID,
		SeatsHeld: 1,
	})

	ref, _ := booking.GenerateReference()
	expiresAt := time.Now().Add(10 * time.Minute)
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          user.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    5500,
		TotalKes:        5500,
		PaidKes:         5500,
		Plan:            "full",
		ExpiresAt:       pgtype.Timestamptz{Time: expiresAt, Valid: true},
		TermsVersion:    user.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	createSucceededPayment(ctx, t, database, bkg.ID, 5500)
	_, _ = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID:      bkg.ID,
		Status:  "confirmed",
		PaidKes: 5500,
	})

	// Cancel booking first time
	cancelFn := func() error {
		return database.WithTx(ctx, func(q *gen.Queries, tx pgx.Tx) error {
			bForUpdate, err := q.GetBookingForUpdate(ctx, bkg.ID)
			if err != nil {
				return err
			}
			if bForUpdate.Status != "confirmed" && bForUpdate.Status != "reserved" && bForUpdate.Status != "pending_payment" {
				return booking.ErrBookingNotCancellable
			}

			cancelReason := "Member requested cancel"
			tier := "tier_transfer_carryforward"
			_, err = q.UpdateBookingStatus(ctx, gen.UpdateBookingStatusParams{
				ID:           bkg.ID,
				Status:       "cancelled",
				CancelledBy:  pgtype.UUID{Bytes: user.ID, Valid: true},
				CancelReason: &cancelReason,
				RefundTier:   &tier,
				RefundDueKes: 0,
			})
			if err != nil {
				return err
			}

			_, err = q.ReleaseSeats(ctx, gen.ReleaseSeatsParams{
				ID:        bForUpdate.EventID,
				SeatsHeld: int32(bForUpdate.Seats),
			})
			return err
		})
	}

	// First cancel succeeds
	if err := cancelFn(); err != nil {
		t.Fatalf("first cancel failed: %v", err)
	}

	// Second cancel MUST fail with ErrBookingNotCancellable
	err = cancelFn()
	if !errors.Is(err, booking.ErrBookingNotCancellable) {
		t.Errorf("Expected ErrBookingNotCancellable on second cancel, got: %v", err)
	}

	// Ensure seats were released only once (seats_held == 0, not -1)
	updatedEvent, err := database.Queries.GetEventByID(ctx, event.ID)
	if err != nil {
		t.Fatalf("get updated event: %v", err)
	}
	if updatedEvent.SeatsHeld != 0 {
		t.Errorf("Expected seats_held == 0, got %d (seats released more than once!)", updatedEvent.SeatsHeld)
	}
}

// 12. Gate Check-In on Reserved Booking (Check-in strictly denied, reserved bookings have no tickets)
func TestGateCheckInReservedBooking(t *testing.T) {
	database := getTestDB(t)
	defer database.Close()
	ctx := context.Background()

	user := createTestUser(ctx, t, database)
	staffUser := createTestUser(ctx, t, database)
	event := createTestEvent(ctx, t, database, 10, true)

	// Hold 1 seat
	_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{
		ID:        event.ID,
		SeatsHeld: 1,
	})

	// Create reserved booking (deposit paid, not confirmed)
	ref, _ := booking.GenerateReference()
	expiresAt := time.Now().Add(10 * time.Minute)
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          user.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    5500,
		TotalKes:        5500,
		PaidKes:         3000,
		Plan:            "instalment",
		ExpiresAt:       pgtype.Timestamptz{Time: expiresAt, Valid: true},
		TermsVersion:    user.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	createSucceededPayment(ctx, t, database, bkg.ID, 3000)
	_, _ = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID:      bkg.ID,
		Status:  "reserved",
		PaidKes: 3000,
	})

	// 1. Assert no tickets were issued for reserved booking
	tkts, err := database.Queries.GetTicketsForBooking(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get tickets: %v", err)
	}
	if len(tkts) != 0 {
		t.Fatalf("Expected 0 tickets for reserved booking, got %d", len(tkts))
	}

	// 2. Even if an arbitrary code is scanned at gate, CheckInTicket MUST fail
	_, err = database.Queries.CheckInTicket(ctx, gen.CheckInTicketParams{
		Code:        "KSA1:nonexistent_or_reserved_code",
		CheckedInBy: pgtype.UUID{Bytes: staffUser.ID, Valid: true},
		Column3:     true, // bypass staff check for test
	})
	if err == nil {
		t.Errorf("Expected check-in to fail for unissued ticket")
	}

	// 3. Even if a ticket row was maliciously inserted for a reserved booking:
	fakeCode, _ := booking.GenerateTicketCode()
	_, err = database.Queries.CreateTicket(ctx, gen.CreateTicketParams{
		BookingID: bkg.ID,
		SeatNo:    1,
		Code:      fakeCode,
	})
	if err != nil {
		t.Fatalf("create ticket: %v", err)
	}

	// CheckInTicket has SQL predicate: b.id = t.booking_id AND b.status = 'confirmed'
	// Since bkg.Status == "reserved", CheckInTicket MUST fail (0 rows updated)
	_, err = database.Queries.CheckInTicket(ctx, gen.CheckInTicketParams{
		Code:        fakeCode,
		CheckedInBy: pgtype.UUID{Bytes: staffUser.ID, Valid: true},
		Column3:     true,
	})
	if err == nil {
		t.Errorf("Expected CheckInTicket to fail on reserved booking because b.status != 'confirmed'")
	}
}

// 13. Gate Check-In on Confirmed Booking (Check-in succeeds; second scan fails duplicate check)
func TestGateCheckInConfirmedBooking(t *testing.T) {
	database := getTestDB(t)
	defer database.Close()
	ctx := context.Background()

	user := createTestUser(ctx, t, database)
	staffUser := createTestUser(ctx, t, database)
	event := createTestEvent(ctx, t, database, 10, false)

	// Hold 1 seat
	_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{
		ID:        event.ID,
		SeatsHeld: 1,
	})

	// Create confirmed booking
	ref, _ := booking.GenerateReference()
	expiresAt := time.Now().Add(10 * time.Minute)
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          user.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    5500,
		TotalKes:        5500,
		PaidKes:         5500,
		Plan:            "full",
		ExpiresAt:       pgtype.Timestamptz{Time: expiresAt, Valid: true},
		TermsVersion:    user.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	createSucceededPayment(ctx, t, database, bkg.ID, 5500)
	_, _ = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID:      bkg.ID,
		Status:  "confirmed",
		PaidKes: 5500,
	})

	// Create legitimate ticket
	tktCode, _ := booking.GenerateTicketCode()
	tkt, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{
		BookingID: bkg.ID,
		SeatNo:    1,
		Code:      tktCode,
	})
	if err != nil {
		t.Fatalf("create ticket: %v", err)
	}

	// 1. First scan at gate -> succeeds
	checkedIn, err := database.Queries.CheckInTicket(ctx, gen.CheckInTicketParams{
		Code:        tkt.Code,
		CheckedInBy: pgtype.UUID{Bytes: staffUser.ID, Valid: true},
		Column3:     true,
	})
	if err != nil {
		t.Fatalf("first check-in failed: %v", err)
	}
	if checkedIn.Reference != bkg.Reference {
		t.Errorf("Expected booking ref %s, got %s", bkg.Reference, checkedIn.Reference)
	}

	// 2. Second scan at gate -> fails duplicate check (t.checked_in_at IS NULL is false)
	_, err = database.Queries.CheckInTicket(ctx, gen.CheckInTicketParams{
		Code:        tkt.Code,
		CheckedInBy: pgtype.UUID{Bytes: staffUser.ID, Valid: true},
		Column3:     true,
	})
	if err == nil {
		t.Errorf("Expected second check-in scan to fail as duplicate, but it succeeded")
	}
}

func createTestAdminUser(ctx context.Context, t *testing.T, database *db.DB) gen.User {
	randInt := rand.Intn(1000000)
	email := fmt.Sprintf("testadmin%d@example.com", randInt)
	phone := fmt.Sprintf("2547%08d", randInt%100000000)
	user, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email:           email,
		PasswordHash:    "dummy_hash",
		FullName:        "Test Admin",
		Phone:           &phone,
		Role:            "admin",
		TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create test admin: %v", err)
	}
	return user
}

// 12. Event Status Changes & Production Money Path
// Cancelling an event with confirmed, reserved, and pending bookings in ONE transaction creates due cash refunds,
// voids tickets, releases held seats, and is idempotent on repeat calls.
func TestEventCancellationByKSA(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	adminUser := createTestAdminUser(ctx, t, database)
	member1 := createTestUser(ctx, t, database)
	member2 := createTestUser(ctx, t, database)
	member3 := createTestUser(ctx, t, database)

	event := createTestEvent(ctx, t, database, 10, true)

	// Booking 1: Confirmed (5500 KES paid, 1 seat, ticket issued)
	ref1, _ := booking.GenerateReference()
	bkg1, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref1,
		UserID:          member1.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    5500,
		TotalKes:        5500,
		PaidKes:         5500,
		Plan:            "full",
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(1 * time.Hour), Valid: true},
		TermsVersion:    member1.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create bkg1: %v", err)
	}
	createSucceededPayment(ctx, t, database, bkg1.ID, 5500)
	_, _ = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID:      bkg1.ID,
		Status:  "confirmed",
		PaidKes: 5500,
	})
	tktCode, _ := booking.GenerateTicketCode()
	_, err = database.Queries.CreateTicket(ctx, gen.CreateTicketParams{
		BookingID: bkg1.ID,
		SeatNo:    1,
		Code:      tktCode,
	})
	if err != nil {
		t.Fatalf("create ticket bkg1: %v", err)
	}
	_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: event.ID, SeatsHeld: 1})

	// Booking 2: Reserved (3000 KES deposit paid out of 5500 KES, 1 seat)
	ref2, _ := booking.GenerateReference()
	bkg2, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref2,
		UserID:          member2.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    5500,
		TotalKes:        5500,
		PaidKes:         3000,
		Plan:            "instalment",
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(1 * time.Hour), Valid: true},
		BalanceDueAt:    pgtype.Timestamptz{Time: time.Now().Add(4 * 24 * time.Hour), Valid: true},
		TermsVersion:    member2.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create bkg2: %v", err)
	}
	createSucceededPayment(ctx, t, database, bkg2.ID, 3000)
	_, _ = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID:      bkg2.ID,
		Status:  "reserved",
		PaidKes: 3000,
	})
	_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: event.ID, SeatsHeld: 1})

	// Booking 3: Pending Payment (0 KES paid, 1 seat held)
	ref3, _ := booking.GenerateReference()
	bkg3, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref3,
		UserID:          member3.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    5500,
		TotalKes:        5500,
		PaidKes:         0,
		Plan:            "full",
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		TermsVersion:    member3.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create bkg3: %v", err)
	}
	_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: event.ID, SeatsHeld: 1})

	// Verify initial seats_held = 3
	evBefore, err := database.Queries.GetEventByID(ctx, event.ID)
	if err != nil || evBefore.SeatsHeld != 3 {
		t.Fatalf("expected 3 seats held before cancel, got %d (err: %v)", evBefore.SeatsHeld, err)
	}

	adminHandler := admin.NewHandler(database, nil, nil, nil, nil)

	// Admin executes cancellation
	form := url.Values{}
	form.Set("status", "cancelled")
	form.Set("cancel_reason", "Flooding alert on Lake Victoria")

	req := httptest.NewRequest("POST", "/admin/events/"+event.ID.String()+"/status", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.UpdateEventStatus(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected redirect StatusSeeOther (303), got %d; body: %s", rec.Code, rec.Body.String())
	}

	// 1. Verify Event status and seats
	evAfter, err := database.Queries.GetEventByID(ctx, event.ID)
	if err != nil {
		t.Fatalf("get event after cancel: %v", err)
	}
	if evAfter.Status != "cancelled" {
		t.Errorf("expected event status 'cancelled', got '%s'", evAfter.Status)
	}
	if evAfter.SeatsHeld != 0 {
		t.Errorf("expected seats_held to be reset to 0, got %d", evAfter.SeatsHeld)
	}

	// 2. Verify Booking 1 (Confirmed -> Cancelled, 5500 cash refund due, ticket voided)
	b1, err := database.Queries.GetBookingByID(ctx, bkg1.ID)
	if err != nil || b1.Status != "cancelled" {
		t.Errorf("expected bkg1 status 'cancelled', got '%s' (err: %v)", b1.Status, err)
	}
	if b1.RefundTier == nil || *b1.RefundTier != "event_cancelled_by_ksa" {
		t.Errorf("expected bkg1 refund tier 'event_cancelled_by_ksa', got %v", b1.RefundTier)
	}
	if b1.RefundDueKes != 5500 {
		t.Errorf("expected bkg1 refund due 5500, got %d", b1.RefundDueKes)
	}
	tkts1, _ := database.Queries.GetTicketsForBooking(ctx, bkg1.ID)
	if len(tkts1) == 0 || !tkts1[0].VoidedAt.Valid {
		t.Errorf("expected bkg1 ticket to be voided, got %v", tkts1)
	}
	refunds1, _ := database.Queries.GetRefundsForBooking(ctx, bkg1.ID)
	if len(refunds1) != 1 {
		t.Fatalf("expected 1 refund row for bkg1, got %d", len(refunds1))
	}
	if refunds1[0].Kind != "cash" || refunds1[0].Status != "due" || refunds1[0].AmountKes != 5500 || refunds1[0].Tier == nil || *refunds1[0].Tier != "event_cancelled_by_ksa" {
		t.Errorf("unexpected refund for bkg1: %+v", refunds1[0])
	}

	// 3. Verify Booking 2 (Reserved -> Cancelled, 3000 cash refund due)
	b2, err := database.Queries.GetBookingByID(ctx, bkg2.ID)
	if err != nil || b2.Status != "cancelled" {
		t.Errorf("expected bkg2 status 'cancelled', got '%s' (err: %v)", b2.Status, err)
	}
	if b2.RefundTier == nil || *b2.RefundTier != "event_cancelled_by_ksa" {
		t.Errorf("expected bkg2 refund tier 'event_cancelled_by_ksa', got %v", b2.RefundTier)
	}
	if b2.RefundDueKes != 3000 {
		t.Errorf("expected bkg2 refund due 3000, got %d", b2.RefundDueKes)
	}
	refunds2, _ := database.Queries.GetRefundsForBooking(ctx, bkg2.ID)
	if len(refunds2) != 1 {
		t.Fatalf("expected 1 refund row for bkg2, got %d", len(refunds2))
	}
	if refunds2[0].Kind != "cash" || refunds2[0].Status != "due" || refunds2[0].AmountKes != 3000 || refunds2[0].Tier == nil || *refunds2[0].Tier != "event_cancelled_by_ksa" {
		t.Errorf("unexpected refund for bkg2: %+v", refunds2[0])
	}

	// 4. Verify Booking 3 (Pending -> Cancelled, 0 refund)
	b3, err := database.Queries.GetBookingByID(ctx, bkg3.ID)
	if err != nil || b3.Status != "cancelled" {
		t.Errorf("expected bkg3 status 'cancelled', got '%s' (err: %v)", b3.Status, err)
	}
	refunds3, _ := database.Queries.GetRefundsForBooking(ctx, bkg3.ID)
	if len(refunds3) != 0 {
		t.Errorf("expected 0 refunds for pending bkg3 (0 KES paid), got %d", len(refunds3))
	}

	// 5. Test Idempotency: Cancelling twice does nothing the second time
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest("POST", "/admin/events/"+event.ID.String()+"/status", strings.NewReader(form.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req2 = req2.WithContext(ctxWithUser)

	adminHandler.UpdateEventStatus(rec2, req2)
	if rec2.Code != http.StatusSeeOther {
		t.Fatalf("expected second cancel to return 303, got %d", rec2.Code)
	}

	// Verify refund rows count did not increase
	refunds1Again, _ := database.Queries.GetRefundsForBooking(ctx, bkg1.ID)
	if len(refunds1Again) != 1 {
		t.Errorf("idempotency violation: expected still 1 refund row for bkg1, got %d", len(refunds1Again))
	}
	refunds2Again, _ := database.Queries.GetRefundsForBooking(ctx, bkg2.ID)
	if len(refunds2Again) != 1 {
		t.Errorf("idempotency violation: expected still 1 refund row for bkg2, got %d", len(refunds2Again))
	}
}

func TestEventPostponeMovesBalanceDeadline(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	adminUser := createTestAdminUser(ctx, t, database)
	member := createTestUser(ctx, t, database)

	event := createTestEvent(ctx, t, database, 10, true)

	oldStartsAt := time.Now().Add(7 * 24 * time.Hour).UTC().Truncate(time.Minute)
	oldBalanceDue := oldStartsAt.Add(-72 * time.Hour)

	_, _ = database.Queries.UpdateEventDatesAndPostpone(ctx, gen.UpdateEventDatesAndPostponeParams{
		ID:           event.ID,
		StartsAt:     oldStartsAt,
		EndsAt:       pgtype.Timestamptz{Valid: false},
		BalanceDueAt: pgtype.Timestamptz{Time: oldBalanceDue, Valid: true},
	})
	// Reset status back to published for test
	_, _ = database.Queries.UpdateEventStatus(ctx, gen.UpdateEventStatusParams{
		ID:     event.ID,
		Status: "published",
	})

	ref, _ := booking.GenerateReference()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          member.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    5500,
		TotalKes:        5500,
		PaidKes:         3000,
		Plan:            "instalment",
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(1 * time.Hour), Valid: true},
		BalanceDueAt:    pgtype.Timestamptz{Time: oldBalanceDue, Valid: true},
		TermsVersion:    member.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}
	createSucceededPayment(ctx, t, database, bkg.ID, 3000)
	_, _ = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID:      bkg.ID,
		Status:  "reserved",
		PaidKes: 3000,
	})

	adminHandler := admin.NewHandler(database, nil, nil, nil, nil)

	// Postpone event by 7 days
	loc, _ := time.LoadLocation("Africa/Nairobi")
	newStarts := time.Now().In(loc).Add(14 * 24 * time.Hour).Truncate(time.Minute)
	newBalanceDue := newStarts.Add(-72 * time.Hour)

	form := url.Values{}
	form.Set("status", "postponed")
	form.Set("new_starts_at", newStarts.Format("2006-01-02T15:04"))
	form.Set("new_balance_due_at", newBalanceDue.Format("2006-01-02T15:04"))
	form.Set("cancel_reason", "Logistical road maintenance")

	req := httptest.NewRequest("POST", "/admin/events/"+event.ID.String()+"/status", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.UpdateEventStatus(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected redirect StatusSeeOther (303), got %d; body: %s", rec.Code, rec.Body.String())
	}

	// Verify Event status and new dates
	evAfter, err := database.Queries.GetEventByID(ctx, event.ID)
	if err != nil || evAfter.Status != "postponed" {
		t.Errorf("expected event status 'postponed', got '%s' (err: %v)", evAfter.Status, err)
	}

	// Verify Booking stays reserved and balance_due_at shifted
	bkgAfter, err := database.Queries.GetBookingByID(ctx, bkg.ID)
	if err != nil {
		t.Fatalf("get booking after postpone: %v", err)
	}
	if bkgAfter.Status != "reserved" {
		t.Errorf("expected booking to remain 'reserved', got '%s'", bkgAfter.Status)
	}
	if !bkgAfter.BalanceDueAt.Valid || !bkgAfter.BalanceDueAt.Time.Equal(newBalanceDue.UTC()) {
		t.Errorf("expected booking balance_due_at %v, got %v", newBalanceDue.UTC(), bkgAfter.BalanceDueAt.Time)
	}
}

func TestRevertToDraftBlockedWithLiveBookings(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	adminUser := createTestAdminUser(ctx, t, database)
	member := createTestUser(ctx, t, database)
	event := createTestEvent(ctx, t, database, 10, false)

	// Create a live confirmed booking
	ref, _ := booking.GenerateReference()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          member.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    5500,
		TotalKes:        5500,
		PaidKes:         5500,
		Plan:            "full",
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(1 * time.Hour), Valid: true},
		TermsVersion:    member.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}
	createSucceededPayment(ctx, t, database, bkg.ID, 5500)
	_, _ = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID:      bkg.ID,
		Status:  "confirmed",
		PaidKes: 5500,
	})

	adminHandler := admin.NewHandler(database, nil, nil, nil, nil)

	form := url.Values{}
	form.Set("status", "draft")

	req := httptest.NewRequest("POST", "/admin/events/"+event.ID.String()+"/status", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.UpdateEventStatus(rec, req)

	// Must be blocked with 400 Bad Request
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request when reverting event with live bookings to draft, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Cannot unpublish or move event to draft while there are 1 active booking(s)") {
		t.Errorf("expected clear message in response body, got: %s", rec.Body.String())
	}

	// Verify event remained published
	evAfter, _ := database.Queries.GetEventByID(ctx, event.ID)
	if evAfter.Status != "published" {
		t.Errorf("expected event status to remain 'published', got '%s'", evAfter.Status)
	}
}

func TestMarkCompletedBlockedBeforeEventEndTime(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	adminUser := createTestAdminUser(ctx, t, database)
	// Event starting in 7 days (future)
	event := createTestEvent(ctx, t, database, 10, false)

	adminHandler := admin.NewHandler(database, nil, nil, nil, nil)

	form := url.Values{}
	form.Set("status", "completed")

	req := httptest.NewRequest("POST", "/admin/events/"+event.ID.String()+"/status", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.UpdateEventStatus(rec, req)

	// Must be blocked with 400 Bad Request
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request when completing future event, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Cannot mark event as completed before its conclusion") {
		t.Errorf("expected conclusion error message, got: %s", rec.Body.String())
	}

	// Verify event remained published
	evAfter, _ := database.Queries.GetEventByID(ctx, event.ID)
	if evAfter.Status != "published" {
		t.Errorf("expected event status to remain 'published', got '%s'", evAfter.Status)
	}
}

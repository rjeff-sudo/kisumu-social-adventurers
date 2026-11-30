package booking_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/booking"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
)

func TestRetryUpdatePaymentPending_SucceedsAfterTransientFailure(t *testing.T) {
	ctx := context.Background()

	attempts := 0
	expectedPayment := gen.Payment{
		Status: "pending",
	}

	result, err := booking.RetryUpdatePaymentPending(ctx, func(c context.Context) (gen.Payment, error) {
		attempts++
		if attempts < 3 {
			return gen.Payment{}, errors.New("connection reset by peer")
		}
		return expectedPayment, nil
	}, 3, 10*time.Millisecond)

	if err != nil {
		t.Fatalf("expected retry to succeed on attempt 3, got: %v", err)
	}
	if attempts != 3 {
		t.Errorf("expected 3 attempts, got %d", attempts)
	}
	if result.Status != "pending" {
		t.Errorf("expected status 'pending', got %s", result.Status)
	}
}

func TestRetryUpdatePaymentPending_FailsAfterMaxAttempts(t *testing.T) {
	ctx := context.Background()

	attempts := 0
	_, err := booking.RetryUpdatePaymentPending(ctx, func(c context.Context) (gen.Payment, error) {
		attempts++
		return gen.Payment{}, errors.New("database unavailable")
	}, 3, 10*time.Millisecond)

	if err == nil {
		t.Fatalf("expected error after max attempts, got nil")
	}
	if attempts != 3 {
		t.Errorf("expected 3 attempts, got %d", attempts)
	}
}

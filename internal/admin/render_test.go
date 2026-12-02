package admin_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/admin"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

func getTestWebEngine(t *testing.T) *web.Engine {
	t.Helper()
	tmplDir := filepath.Join("..", "web", "templates")
	if _, err := os.Stat(tmplDir); os.IsNotExist(err) {
		tmplDir = filepath.Join("internal", "web", "templates")
	}
	engine, err := web.NewEngine(tmplDir, false)
	if err != nil {
		t.Fatalf("failed to initialize real template engine: %v", err)
	}
	return engine
}

func TestRenderAdminAttentionPage_FlaggedPaymentCases(t *testing.T) {
	engine := getTestWebEngine(t)

	nilStr := (*string)(nil)
	otherReason := "Amount mismatch: expected 3000, received 1500"
	qsReason := payments.FlagReasonVerifyStatement
	callbackAmt := int32(1500)
	rcpt := "QATST12345"

	makeRow := func(ref string, reason *string, amt *int32, receipt *string) gen.ListFlaggedPaymentsAdminRow {
		return gen.ListFlaggedPaymentsAdminRow{
			ID:                uuid.New(),
			BookingID:         uuid.New(),
			AmountKes:         3000,
			Phone:             "254712345678",
			Status:            "flagged",
			MpesaReceipt:      receipt,
			CallbackAmountKes: amt,
			FlaggedReason:     reason,
			CreatedAt:         time.Now(),
			BookingRef:        ref,
			UserName:          "Test Member",
		}
	}

	renderAttention := func(rows []gen.ListFlaggedPaymentsAdminRow) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/admin/attention", nil)
		rec := httptest.NewRecorder()
		views := admin.BuildFlaggedPaymentViews(rows)
		engine.Render(rec, req, "admin/attention", web.PageData{
			Title:     "Attention Queue",
			ActiveNav: "admin_attention",
			CSRFToken: "csrf-test-token",
			CurrentUser: &httpx.UserContext{
				ID:    uuid.New(),
				Role:  "admin",
				Email: "admin@example.com",
			},
			Data: map[string]any{
				"Bookings":        []gen.ListAttentionBookingsAdminRow{},
				"FlaggedPayments": views,
				"Refunds":         []gen.ListDueRefundsAdminRow{},
				"Notifications":   []gen.ListFailedNotificationsAdminRow{},
			},
		})
		return rec
	}

	t.Run("no_rows", func(t *testing.T) {
		rec := renderAttention(nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected HTTP 200 rendering empty attention page, got %d: %s", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if !strings.Contains(body, "No flagged payments pending review.") {
			t.Errorf("expected empty-state message in body")
		}
		if strings.Contains(body, `name="statement_confirm"`) {
			t.Errorf("empty attention page must not contain statement_confirm checkbox")
		}
	})

	t.Run("nil_flagged_reason", func(t *testing.T) {
		rec := renderAttention([]gen.ListFlaggedPaymentsAdminRow{
			makeRow("KSA-NIL01", nilStr, nil, nil),
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("expected HTTP 200 rendering nil FlaggedReason row, got %d: %s", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if !strings.Contains(body, "KSA-NIL01") {
			t.Errorf("expected booking ref KSA-NIL01 in body")
		}
		if strings.Contains(body, `name="statement_confirm"`) {
			t.Errorf("nil FlaggedReason row must not contain statement_confirm checkbox")
		}
	})

	t.Run("non_query_success_reason_with_callback_amount_ptr", func(t *testing.T) {
		rec := renderAttention([]gen.ListFlaggedPaymentsAdminRow{
			makeRow("KSA-MISM01", &otherReason, &callbackAmt, &rcpt),
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("expected HTTP 200 rendering non-query-success row, got %d: %s", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if !strings.Contains(body, otherReason) {
			t.Errorf("expected flagged reason %q in body", otherReason)
		}
		if !strings.Contains(body, "KES 1,500") {
			t.Errorf("expected formatted callback amount 'KES 1,500' in body")
		}
		if strings.Contains(body, `name="statement_confirm"`) {
			t.Errorf("non-query-success row must not contain statement_confirm checkbox")
		}
	})

	t.Run("query_success_reason", func(t *testing.T) {
		rec := renderAttention([]gen.ListFlaggedPaymentsAdminRow{
			makeRow("KSA-QS001", &qsReason, &callbackAmt, nil),
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("expected HTTP 200 rendering query-success row, got %d: %s", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if !strings.Contains(body, qsReason) {
			t.Errorf("expected query-success reason %q in body", qsReason)
		}
		if !strings.Contains(body, `name="statement_confirm"`) {
			t.Errorf("query-success row MUST contain statement_confirm checkbox")
		}
		if !strings.Contains(body, "I checked the M-Pesa statement and no money was received") {
			t.Errorf("query-success row missing exact confirmation text")
		}
	})

	t.Run("pending_unconfirmed_past_10m_reason", func(t *testing.T) {
		unconfirmedReason := payments.FlagReasonPendingUnconfirmed
		rec := renderAttention([]gen.ListFlaggedPaymentsAdminRow{
			makeRow("KSA-10M01", &unconfirmedReason, nil, nil),
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("expected HTTP 200 rendering pending-unconfirmed row, got %d: %s", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if !strings.Contains(body, unconfirmedReason) {
			t.Errorf("expected reason %q in body", unconfirmedReason)
		}
		if !strings.Contains(body, `name="statement_confirm"`) {
			t.Errorf("pending-unconfirmed row MUST contain statement_confirm checkbox")
		}
		if !strings.Contains(body, "I checked the M-Pesa statement and no money was received") {
			t.Errorf("pending-unconfirmed row missing exact confirmation text")
		}
	})
}

func TestRenderAllAdminListPages_RealHandlerAndDB(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()
	engine := getTestWebEngine(t)

	adminUser := createTestAdminUser(ctx, t, database)
	memberUser := createTestMemberUser(ctx, t, database)
	adminHandler := admin.NewHandler(database, engine, nil, nil, nil)

	seq := testutil.NextSeq()
	event, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        fmt.Sprintf("Render Test Event %d", seq),
		Slug:         testutil.NextSlug("render-test-event"),
		Category:     "social",
		LocationName: "Kisumu Port",
		MeetingPoint: "Main Pier",
		PriceKes:     3500,
		Capacity:     25,
		StartsAt:     time.Now().Add(7 * 24 * time.Hour),
		Status:       "published",
		CreatedBy:    pgtype.UUID{Bytes: adminUser.ID, Valid: true},
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	// Reserved instalment booking (covers admin/reserved and admin/bookings)
	refRes := testutil.NextBookingRef()
	bkgRes, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       refRes,
		UserID:          memberUser.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    3500,
		TotalKes:        3500,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:            "instalment",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create reserved booking: %v", err)
	}
	rcptRes := testutil.NextReceipt10()
	pmtRes, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkgRes.ID, AmountKes: 1500, Phone: *memberUser.Phone,
	})
	if err != nil {
		t.Fatalf("create reserved payment: %v", err)
	}
	_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID: pmtRes.ID, Status: "succeeded", MpesaReceipt: &rcptRes,
	})
	if err != nil {
		t.Fatalf("mark reserved payment succeeded: %v", err)
	}
	_, err = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID: bkgRes.ID, Status: "reserved", PaidKes: 1500,
	})
	if err != nil {
		t.Fatalf("mark booking reserved: %v", err)
	}

	// Attention queue items: needs_refund booking + query-success flagged payment + due refund + dead notification
	refAtt := testutil.NextBookingRef()
	bkgAtt, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       refAtt,
		UserID:          memberUser.ID,
		EventID:         event.ID,
		Seats:           1,
		UnitPriceKes:    3500,
		TotalKes:        3500,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create attention booking: %v", err)
	}
	cancelReason := "Customer requested refund"
	_, err = database.Queries.UpdateBookingStatus(ctx, gen.UpdateBookingStatusParams{
		ID: bkgAtt.ID, Status: "needs_refund", CancelReason: &cancelReason,
	})
	if err != nil {
		t.Fatalf("set needs_refund: %v", err)
	}

	pmtAtt, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: bkgAtt.ID, AmountKes: 3500, Phone: *memberUser.Phone,
	})
	if err != nil {
		t.Fatalf("create attention payment: %v", err)
	}
	qsReason := payments.FlagReasonVerifyStatement
	cbAmt := int32(3500)
	_, err = database.Queries.UpdatePaymentStatus(ctx, gen.UpdatePaymentStatusParams{
		ID:                pmtAtt.ID,
		Status:            "flagged",
		CallbackAmountKes: &cbAmt,
		FlaggedReason:     &qsReason,
	})
	if err != nil {
		t.Fatalf("flag attention payment: %v", err)
	}

	_, err = database.Queries.InsertRefundForBooking(ctx, gen.InsertRefundForBookingParams{
		BookingID: bkgAtt.ID,
		PaymentID: pgtype.UUID{Bytes: pmtAtt.ID, Valid: true},
		AmountKes: 3500,
		Reason:    "Query success refund test",
	})
	if err != nil {
		t.Fatalf("insert due refund: %v", err)
	}

	dedupe := testutil.NextDedupeKey("render-dead")
	notif, err := database.Queries.QueueNotification(ctx, gen.QueueNotificationParams{
		Kind:      "booking_confirmed",
		Channel:   "email",
		UserID:    pgtype.UUID{Bytes: memberUser.ID, Valid: true},
		ToAddress: memberUser.Email,
		Payload:   []byte(`{"reference":"` + refAtt + `"}`),
		DedupeKey: &dedupe,
	})
	if err != nil {
		t.Fatalf("queue notification: %v", err)
	}
	lastErr := "simulated render test delivery failure"
	if err := database.Queries.MarkNotificationFailed(ctx, gen.MarkNotificationFailedParams{
		MaxAttempts: 1,
		LastError:   &lastErr,
		ID:          notif.ID,
	}); err != nil {
		t.Fatalf("mark notification failed: %v", err)
	}

	adminCtx := context.WithValue(ctx, httpx.UserKey, &httpx.UserContext{
		ID: adminUser.ID, Role: "admin", Email: adminUser.Email,
	})

	pages := []struct {
		name    string
		path    string
		handler http.HandlerFunc
		expect  []string
	}{
		{
			name:    "admin/dashboard",
			path:    "/admin",
			handler: adminHandler.Dashboard,
			expect:  []string{"Control Center", event.Title},
		},
		{
			name:    "admin/events",
			path:    "/admin/events",
			handler: adminHandler.ListEvents,
			expect:  []string{"Events Management", event.Title},
		},
		{
			name:    "admin/bookings",
			path:    "/admin/bookings",
			handler: adminHandler.ListBookings,
			expect:  []string{"Bookings", refRes, refAtt},
		},
		{
			name:    "admin/payments",
			path:    "/admin/payments",
			handler: adminHandler.ListPayments,
			expect:  []string{"Payments & M-Pesa Log", rcptRes},
		},
		{
			name:    "admin/reserved",
			path:    "/admin/reserved",
			handler: adminHandler.ListReservedBookings,
			expect:  []string{"Reserved Bookings", refRes},
		},
		{
			name:    "admin/attention",
			path:    "/admin/attention",
			handler: adminHandler.ListAttentionQueue,
			expect:  []string{"Payment Attention Queue", refAtt, qsReason, `name="statement_confirm"`, lastErr},
		},
	}

	for _, tc := range pages {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", tc.path, nil).WithContext(adminCtx)
			rec := httptest.NewRecorder()
			tc.handler(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("%s expected HTTP 200, got %d: %s", tc.name, rec.Code, rec.Body.String())
			}
			body := rec.Body.String()
			if strings.Contains(body, "Render error:") {
				t.Fatalf("%s failed template execution: %s", tc.name, body)
			}
			for _, want := range tc.expect {
				if !strings.Contains(body, want) {
					t.Errorf("%s expected substring %q in rendered HTML", tc.name, want)
				}
			}
		})
	}
}

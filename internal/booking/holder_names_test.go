package booking_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/booking"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/tickets"
)

func TestPerSlotHolderNames_PayAndTickets(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()
	engine := getTestEngine(t)

	auditSvc := audit.NewService(database.Queries)
	svc := booking.NewService(database)
	fakeDarajaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/oauth/") {
			_, _ = w.Write([]byte(`{"access_token":"tok_test","expires_in":"3599"}`))
			return
		}
		_, _ = w.Write([]byte(`{"MerchantRequestID":"mr_test","CheckoutRequestID":"ws_CO_TEST_HOLDER","ResponseCode":"0","ResponseDescription":"Success","CustomerMessage":"Success"}`))
	}))
	defer fakeDarajaSrv.Close()
	darajaCfg := &config.Config{
		AppBaseURL:      "https://example.test",
		MpesaKey:        "ck",
		MpesaSecret:     "cs",
		MpesaShortcode:  "174379",
		MpesaPasskey:    "pk",
		MpesaTxnType:    "CustomerPayBillOnline",
		MpesaSecretHook: "cbsec",
	}
	darajaClient := payments.NewDarajaClient(darajaCfg)
	darajaClient.SetBaseURL(fakeDarajaSrv.URL)

	bookingHandler := booking.NewHandler(svc, database, engine, darajaClient, auditSvc, nil)
	ticketsHandler := tickets.NewHandler(database, engine, auditSvc)

	user, event := createBookingTestMemberAndEvent(ctx, t, database, 1500, false)
	_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: event.ID, SeatsHeld: 2})
	ref := testutil.NextBookingRef()
	_, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: ref, UserID: user.ID, EventID: event.ID, Seats: 2,
		UnitPriceKes: 1500, TotalKes: 3000,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: user.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("CreateBooking: %v", err)
	}

	// 1. ShowPaymentPage renders per-slot holder inputs defaulted to account name.
	recPay := httptest.NewRecorder()
	bookingHandler.ShowPaymentPage(recPay, withMemberCtx(httptest.NewRequest("GET", "/pay/"+ref, nil), user))
	if recPay.Code != http.StatusOK {
		t.Fatalf("ShowPaymentPage status=%d body=%s", recPay.Code, recPay.Body.String())
	}
	payBody := recPay.Body.String()
	for _, want := range []string{"Name on Each Ticket", "Slot 1", "Slot 2", `name="holder_names"`, user.FullName} {
		if !strings.Contains(payBody, want) {
			t.Errorf("pay page missing %q", want)
		}
	}

	// 2. Reject over-long holder name (>100 chars).
	longForm := url.Values{
		"phone":        {"0712345678"},
		"holder_names": {strings.Repeat("A", 101), "Grace Achieng"},
	}
	reqLong := withMemberCtx(httptest.NewRequest("POST", "/pay/"+ref+"/start", strings.NewReader(longForm.Encode())), user)
	reqLong.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recLong := httptest.NewRecorder()
	bookingHandler.StartPayment(recLong, reqLong)
	if recLong.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for >100 char holder name, got %d: %s", recLong.Code, recLong.Body.String())
	}

	// 3. StartPayment saves per-slot holder names before STK initiation.
	form := url.Values{
		"phone":        {"0712345678"},
		"holder_names": {"Alice Otieno", "Grace Achieng"},
	}
	reqStart := withMemberCtx(httptest.NewRequest("POST", "/pay/"+ref+"/start", strings.NewReader(form.Encode())), user)
	reqStart.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recStart := httptest.NewRecorder()
	bookingHandler.StartPayment(recStart, reqStart)
	if recStart.Code != http.StatusOK {
		t.Fatalf("StartPayment status=%d body=%s", recStart.Code, recStart.Body.String())
	}

	updatedBkg, err := database.Queries.GetBookingByRef(ctx, ref)
	if err != nil {
		t.Fatalf("GetBookingByRef: %v", err)
	}
	if len(updatedBkg.SlotHolderNames) != 2 || updatedBkg.SlotHolderNames[0] != "Alice Otieno" || updatedBkg.SlotHolderNames[1] != "Grace Achieng" {
		t.Fatalf("unexpected SlotHolderNames: %#v", updatedBkg.SlotHolderNames)
	}

	// 4. Seed a failed payment or verify ShowPaymentPage renders saved SlotHolderNames when no live payment blocks it.
	_, _ = database.Pool.Exec(ctx, "UPDATE payments SET status = 'failed' WHERE booking_id = $1", updatedBkg.ID)
	recPay2 := httptest.NewRecorder()
	bookingHandler.ShowPaymentPage(recPay2, withMemberCtx(httptest.NewRequest("GET", "/pay/"+ref, nil), user))
	payBody2 := recPay2.Body.String()
	if !strings.Contains(payBody2, "Alice Otieno") || !strings.Contains(payBody2, "Grace Achieng") {
		t.Errorf("expected saved slot holder names on /pay/%s", ref)
	}
	_, _ = database.Pool.Exec(ctx, "UPDATE payments SET status = 'pending' WHERE booking_id = $1", updatedBkg.ID)

	// 5. Confirm payment via processor -> tickets inherit SlotHolderNames per seat.
	proc := payments.NewProcessor(&config.Config{}, database, auditSvc, nil)
	res, err := proc.ProcessPaymentResult(ctx, payments.PaymentInput{
		CheckoutRequestID: "ws_CO_TEST_HOLDER",
		ResultCode:        0,
		ResultDesc:        "Success",
		MpesaReceipt:      "RCPT" + ref,
		AmountPaid:        updatedBkg.TotalKes,
		PhonePaid:         "254712345678",
		TransactionAt:     time.Now(),
		Source:            "callback",
	})
	if err != nil || res != payments.ResultApplied {
		t.Fatalf("ProcessPaymentResult: res=%v err=%v", res, err)
	}

	tkts, err := database.Queries.GetTicketsForBooking(ctx, updatedBkg.ID)
	if err != nil || len(tkts) != 2 {
		t.Fatalf("GetTicketsForBooking: len=%d err=%v", len(tkts), err)
	}
	if tkts[0].HolderName != "Alice Otieno" || tkts[1].HolderName != "Grace Achieng" {
		t.Fatalf("expected ticket holder names [Alice Otieno, Grace Achieng], got [%q, %q]", tkts[0].HolderName, tkts[1].HolderName)
	}

	// 6. GetTicketByCode and ShowTickets both display the per-slot holder names.
	detail1, err := database.Queries.GetTicketByCode(ctx, tkts[0].Code)
	if err != nil || detail1.HolderName != "Alice Otieno" {
		t.Errorf("GetTicketByCode slot 1: got %q err=%v", detail1.HolderName, err)
	}
	detail2, err := database.Queries.GetTicketByCode(ctx, tkts[1].Code)
	if err != nil || detail2.HolderName != "Grace Achieng" {
		t.Errorf("GetTicketByCode slot 2: got %q err=%v", detail2.HolderName, err)
	}

	recTkts := httptest.NewRecorder()
	ticketsHandler.ShowTickets(recTkts, withMemberCtx(httptest.NewRequest("GET", "/tickets/"+ref, nil), user))
	if recTkts.Code != http.StatusOK {
		t.Fatalf("ShowTickets status=%d", recTkts.Code)
	}
	if !strings.Contains(recTkts.Body.String(), "Alice Otieno") || !strings.Contains(recTkts.Body.String(), "Grace Achieng") {
		t.Errorf("tickets page missing per-slot holder names")
	}

	// 7. DownloadTicketPNG renders without error for custom holder name.
	recPNG := httptest.NewRecorder()
	ticketsHandler.DownloadTicketPNG(recPNG, withMemberCtx(httptest.NewRequest("GET", "/tickets/"+ref+"/2/download.png", nil), user))
	if recPNG.Code != http.StatusOK || recPNG.Header().Get("Content-Type") != "image/png" {
		t.Errorf("DownloadTicketPNG status=%d content-type=%q", recPNG.Code, recPNG.Header().Get("Content-Type"))
	}

	// 8. SearchStaffTickets finds by custom holder name.
	matches, err := database.Queries.SearchStaffTickets(ctx, gen.SearchStaffTicketsParams{
		EventID:      event.ID,
		EscapedQuery: "Grace Achieng",
	})
	if err != nil || len(matches) != 1 || matches[0].Holder != "Grace Achieng" {
		t.Errorf("SearchStaffTickets by custom holder: matches=%+v err=%v", matches, err)
	}
}

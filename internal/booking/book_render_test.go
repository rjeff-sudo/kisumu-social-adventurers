package booking_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/booking"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/events"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/support"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/tickets"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

var (
	reScriptStyle = regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>`)
	reHTMLTags    = regexp.MustCompile(`<[^>]+>`)
	reSeatWord    = regexp.MustCompile(`(?i)\bseats?\b`)
)

func assertNoSeatInVisibleText(t *testing.T, page, htmlBody string) {
	t.Helper()
	noScripts := reScriptStyle.ReplaceAllString(htmlBody, " ")
	visible := reHTMLTags.ReplaceAllString(noScripts, " ")
	if match := reSeatWord.FindString(visible); match != "" {
		t.Errorf("%s visible text still contains %q", page, match)
	}
}

func assertNoTemplateError(t *testing.T, page string, rec *httptest.ResponseRecorder) {
	t.Helper()
	body := rec.Body.String()
	if rec.Code >= http.StatusInternalServerError {
		t.Fatalf("%s returned HTTP %d: %s", page, rec.Code, body)
	}
	for _, needle := range []string{
		"Render error:",
		"invalid type for comparison",
		"Something went wrong loading this page",
		"Template not found",
	} {
		if strings.Contains(body, needle) {
			t.Fatalf("%s rendered template failure %q: %s", page, needle, body)
		}
	}
}

func withMemberCtx(req *http.Request, user gen.User) *http.Request {
	return req.WithContext(context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:       user.ID,
		FullName: user.FullName,
		Email:    user.Email,
		Phone:    user.Phone,
		Role:     user.Role,
	}))
}

func TestBookingFormAndSubmit_TemplateAndErrorSafety(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()
	engine := getTestEngine(t)

	auditSvc := audit.NewService(database.Queries)
	svc := booking.NewService(database)
	handler := booking.NewHandler(svc, database, engine, nil, auditSvc, nil)

	user, event := createBookingTestMemberAndEvent(ctx, t, database, 2500, true)

	t.Run("normal_GET", func(t *testing.T) {
		req := withMemberCtx(httptest.NewRequest("GET", "/book/"+event.Slug, nil), user)
		rec := httptest.NewRecorder()
		handler.ShowBookingForm(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK on GET /book/%s, got %d: %s", event.Slug, rec.Code, rec.Body.String())
		}
		assertNoTemplateError(t, "GET booking/book", rec)
		if !strings.Contains(rec.Body.String(), event.Title) {
			t.Errorf("expected event title %q in booking form", event.Title)
		}
	})

	t.Run("terms_not_agreed_rerender_safe_and_preserves_inputs", func(t *testing.T) {
		form := url.Values{
			"seats":        {"2"},
			"promo_code":   {"KEEPME"},
			"plan":         {"instalment"},
			"apply_credits": {"on"},
		}
		req := withMemberCtx(httptest.NewRequest("POST", "/book/"+event.Slug, strings.NewReader(form.Encode())), user)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		handler.SubmitBooking(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 re-render when terms not agreed, got %d: %s", rec.Code, rec.Body.String())
		}
		assertNoTemplateError(t, "POST booking/book (terms not agreed)", rec)
		body := rec.Body.String()
		if !strings.Contains(body, "Membership Terms") {
			t.Errorf("expected terms error message, got body snippet: %s", body[:min(len(body), 300)])
		}
		if !strings.Contains(body, `value="KEEPME"`) || !strings.Contains(body, `value="2"`) {
			t.Errorf("expected submitted seats=2 and promo_code=KEEPME preserved on re-render")
		}
	})

	t.Run("invalid_promo_code_returns_domain_error", func(t *testing.T) {
		form := url.Values{
			"seats":        {"1"},
			"promo_code":   {"INVALID99"},
			"terms_agreed": {"on"},
		}
		req := withMemberCtx(httptest.NewRequest("POST", "/book/"+event.Slug, strings.NewReader(form.Encode())), user)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		handler.SubmitBooking(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 re-render on invalid promo, got %d: %s", rec.Code, rec.Body.String())
		}
		assertNoTemplateError(t, "POST booking/book (invalid promo)", rec)
		body := rec.Body.String()
		if !strings.Contains(strings.ToLower(body), "promo code") {
			t.Errorf("expected domain error mentioning promo code")
		}
		if strings.Contains(body, "no rows in result set") {
			t.Errorf("must never expose raw sql/pgx error to member")
		}
	})

	t.Run("sold_out_POST_and_GET_safe", func(t *testing.T) {
		// Create a nearly full event (capacity 2, 1 held) then request 2 seats -> DomainError
		u2, ev2 := createBookingTestMemberAndEvent(ctx, t, database, 2000, false)
		if _, err := database.Pool.Exec(ctx, "UPDATE events SET capacity = 2, seats_held = 1 WHERE id = $1", ev2.ID); err != nil {
			t.Fatalf("update capacity: %v", err)
		}
		form := url.Values{
			"seats":        {"2"},
			"terms_agreed": {"on"},
		}
		reqPost := withMemberCtx(httptest.NewRequest("POST", "/book/"+ev2.Slug, strings.NewReader(form.Encode())), u2)
		reqPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		recPost := httptest.NewRecorder()
		handler.SubmitBooking(recPost, reqPost)
		if recPost.Code != http.StatusOK {
			t.Fatalf("expected 200 re-render when sold out, got %d", recPost.Code)
		}
		assertNoTemplateError(t, "POST booking/book (sold out)", recPost)
		if !strings.Contains(recPost.Body.String(), "Only 1 slots are left for this event. Please choose fewer.") {
			t.Errorf("expected friendly insufficient slots message, got: %s", recPost.Body.String())
		}

		// Now fill last seat -> GET renders booking/sold_out cleanly without 500
		if _, err := database.Pool.Exec(ctx, "UPDATE events SET seats_held = 2 WHERE id = $1", ev2.ID); err != nil {
			t.Fatalf("fill event: %v", err)
		}
		reqGet := withMemberCtx(httptest.NewRequest("GET", "/book/"+ev2.Slug, nil), u2)
		recGet := httptest.NewRecorder()
		handler.ShowBookingForm(recGet, reqGet)
		if recGet.Code != http.StatusOK {
			t.Fatalf("expected 200 on sold out GET, got %d: %s", recGet.Code, recGet.Body.String())
		}
		assertNoTemplateError(t, "GET booking/sold_out", recGet)
		if !strings.Contains(recGet.Body.String(), "Sold Out") {
			t.Errorf("expected Sold Out notice on page")
		}
	})

	t.Run("second_booking_with_live_pending_redirects_to_pay", func(t *testing.T) {
		// Create first pending booking
		form := url.Values{
			"seats":        {"1"},
			"terms_agreed": {"on"},
		}
		reqFirst := withMemberCtx(httptest.NewRequest("POST", "/book/"+event.Slug, strings.NewReader(form.Encode())), user)
		reqFirst.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		recFirst := httptest.NewRecorder()
		handler.SubmitBooking(recFirst, reqFirst)
		if recFirst.Code != http.StatusSeeOther {
			t.Fatalf("expected first SubmitBooking 303, got %d: %s", recFirst.Code, recFirst.Body.String())
		}
		payLoc := recFirst.Header().Get("Location")
		if !strings.HasPrefix(payLoc, "/pay/KSA-") {
			t.Fatalf("expected redirect to /pay/KSA-..., got %q", payLoc)
		}

		// Second GET /book/<slug> must redirect cleanly to existing /pay/<ref>
		reqGetAgain := withMemberCtx(httptest.NewRequest("GET", "/book/"+event.Slug, nil), user)
		recGetAgain := httptest.NewRecorder()
		handler.ShowBookingForm(recGetAgain, reqGetAgain)
		if recGetAgain.Code != http.StatusSeeOther || recGetAgain.Header().Get("Location") != payLoc {
			t.Fatalf("expected GET second booking attempt to redirect 303 to %s, got %d loc=%q", payLoc, recGetAgain.Code, recGetAgain.Header().Get("Location"))
		}

		// Second POST /book/<slug> must also redirect cleanly to existing /pay/<ref> (no error page, no crash)
		reqPostAgain := withMemberCtx(httptest.NewRequest("POST", "/book/"+event.Slug, strings.NewReader(form.Encode())), user)
		reqPostAgain.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		recPostAgain := httptest.NewRecorder()
		handler.SubmitBooking(recPostAgain, reqPostAgain)
		if recPostAgain.Code != http.StatusSeeOther || recPostAgain.Header().Get("Location") != payLoc {
			t.Fatalf("expected POST second booking attempt to redirect 303 to %s, got %d loc=%q", payLoc, recPostAgain.Code, recPostAgain.Header().Get("Location"))
		}
	})

	t.Run("missing_event_returns_404_not_zero_event", func(t *testing.T) {
		form := url.Values{"seats": {"1"}}
		req := withMemberCtx(httptest.NewRequest("POST", "/book/does-not-exist-slug", strings.NewReader(form.Encode())), user)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		handler.SubmitBooking(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 on missing event submit, got %d", rec.Code)
		}
	})

	t.Run("book_template_missing_keys_safe", func(t *testing.T) {
		req := withMemberCtx(httptest.NewRequest("GET", "/book/"+event.Slug, nil), user)
		rec := httptest.NewRecorder()
		engine.Render(rec, req, "booking/book", web.PageData{
			Title: "Missing Keys Test",
			Data: map[string]any{
				"Event":     event,
				"SeatsLeft": int32(5),
				"User":      user,
			},
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("expected booking/book with missing optional keys to render 200, got %d: %s", rec.Code, rec.Body.String())
		}
		assertNoTemplateError(t, "booking/book missing keys", rec)
	})
}

func TestRenderAllMemberPages(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()
	engine := getTestEngine(t)

	auditSvc := audit.NewService(database.Queries)
	svc := booking.NewService(database)
	bookingHandler := booking.NewHandler(svc, database, engine, nil, auditSvc, nil)
	eventsHandler := events.NewHandler(database.Queries, engine)
	supportHandler := support.NewHandler(database.Queries, engine)
	ticketsHandler := tickets.NewHandler(database, engine, auditSvc)

	user, event := createBookingTestMemberAndEvent(ctx, t, database, 2000, true)

	// Pending booking for /pay page
	_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: event.ID, SeatsHeld: 1})
	pendingRef := testutil.NextBookingRef()
	_, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: pendingRef, UserID: user.ID, EventID: event.ID, Seats: 1,
		UnitPriceKes: 2000, TotalKes: 2000,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: user.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create pending booking: %v", err)
	}

	// Confirmed booking + ticket for /tickets page
	_, evConfirmed := createBookingTestMemberAndEvent(ctx, t, database, 1500, false)
	_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: evConfirmed.ID, SeatsHeld: 1})
	confRef := testutil.NextBookingRef()
	confBkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: confRef, UserID: user.ID, EventID: evConfirmed.ID, Seats: 1,
		UnitPriceKes: 1500, TotalKes: 1500,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: user.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create confirmed booking: %v", err)
	}
	if _, err := database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID: confBkg.ID, Status: "confirmed", PaidKes: 1500,
	}); err != nil {
		t.Fatalf("confirm booking: %v", err)
	}
	tktCode, err := booking.GenerateTicketCode()
	if err != nil {
		t.Fatalf("generate ticket code: %v", err)
	}
	if _, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{
		BookingID: confBkg.ID, SeatNo: 1, Code: tktCode,
	}); err != nil {
		t.Fatalf("create ticket: %v", err)
	}

	pages := []struct {
		name string
		fn   http.HandlerFunc
		path string
		user bool
	}{
		{"pay", bookingHandler.ShowPaymentPage, "/pay/" + pendingRef, true},
		{"tickets", ticketsHandler.ShowTickets, "/tickets/" + confRef, true},
		{"account", bookingHandler.AccountBookings, "/account", true},
		{"events", eventsHandler.ListEvents, "/events", false},
		{"event_detail", eventsHandler.EventDetail, fmt.Sprintf("/events/%s", event.Slug), false},
		{"trips", eventsHandler.TripsAndLodges, "/trips-and-lodges", false},
		{"support", supportHandler.Support, "/support", false},
		{"terms", supportHandler.Terms, "/terms", false},
	}

	for _, tc := range pages {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", tc.path, nil)
			if tc.user {
				req = withMemberCtx(req, user)
			}
			rec := httptest.NewRecorder()
			tc.fn(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("page %s returned HTTP %d: %s", tc.name, rec.Code, rec.Body.String())
			}
			assertNoTemplateError(t, tc.name, rec)
			body := rec.Body.String()
			assertNoSeatInVisibleText(t, tc.name, body)
			if strings.Contains(body, "/static/media/logo.png") {
				t.Errorf("page %s still references deleted /static/media/logo.png", tc.name)
			}
			if tc.name == "terms" {
				logoIdx := strings.Index(body, "/static/media/logo-adventures.png")
				taglineIdx := strings.Index(body, "Escape. Explore. Connect.")
				sec1Idx := strings.Index(body, "Membership Eligibility")
				if logoIdx < 0 || taglineIdx < 0 || sec1Idx < 0 {
					t.Errorf("terms page missing expected logo/tagline/section1 (logo=%d tagline=%d sec1=%d)", logoIdx, taglineIdx, sec1Idx)
				} else if taglineIdx > sec1Idx {
					t.Errorf("expected terms logo+tagline before Section 1, got tagline=%d sec1=%d", taglineIdx, sec1Idx)
				}
			}
		})
	}
}

func TestAccountBookings_MixedActiveAndCompactPast(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()
	engine := getTestEngine(t)

	auditSvc := audit.NewService(database.Queries)
	svc := booking.NewService(database)
	handler := booking.NewHandler(svc, database, engine, nil, auditSvc, nil)

	user, _ := createBookingTestMemberAndEvent(ctx, t, database, 2000, false)

	statuses := []string{"confirmed", "pending_payment", "reserved", "expired", "cancelled", "refunded"}
	refs := make(map[string]string, len(statuses))
	for _, st := range statuses {
		_, ev := createBookingTestMemberAndEvent(ctx, t, database, 2500, st == "reserved")
		ref := testutil.NextBookingRef()
		refs[st] = ref
		plan := "full"
		if st == "reserved" {
			plan = "instalment"
		}
		b, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
			Reference: ref, UserID: user.ID, EventID: ev.ID, Seats: 1,
			UnitPriceKes: 2500, TotalKes: 2500,
			ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
			Plan:      plan, TermsVersion: user.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		})
		if err != nil {
			t.Fatalf("create booking %s: %v", st, err)
		}
		switch st {
		case "confirmed":
			_, _ = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{ID: b.ID, Status: "confirmed", PaidKes: 2500})
		case "reserved":
			_, _ = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{ID: b.ID, Status: "reserved", PaidKes: 1250})
		case "expired", "cancelled", "refunded":
			_, _ = database.Queries.UpdateBookingStatus(ctx, gen.UpdateBookingStatusParams{ID: b.ID, Status: st})
		}
	}

	req := withMemberCtx(httptest.NewRequest("GET", "/account", nil), user)
	rec := httptest.NewRecorder()
	handler.AccountBookings(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on /account, got %d: %s", rec.Code, rec.Body.String())
	}
	assertNoTemplateError(t, "account mixed bookings", rec)

	body := rec.Body.String()
	for _, st := range statuses {
		if !strings.Contains(body, refs[st]) {
			t.Errorf("expected %s booking ref %s on account page", st, refs[st])
		}
	}
	if !strings.Contains(body, "Past &amp; Expired Bookings") {
		t.Errorf("expected compact Past & Expired Bookings section on account page")
	}
	// Active cards must appear before the compact Past & Expired section
	pastIdx := strings.Index(body, "Past &amp; Expired Bookings")
	if strings.Index(body, refs["confirmed"]) > pastIdx ||
		strings.Index(body, refs["pending_payment"]) > pastIdx ||
		strings.Index(body, refs["reserved"]) > pastIdx {
		t.Errorf("expected active bookings before compact past section")
	}
	if strings.Index(body, refs["expired"]) < pastIdx ||
		strings.Index(body, refs["cancelled"]) < pastIdx ||
		strings.Index(body, refs["refunded"]) < pastIdx {
		t.Errorf("expected finished bookings inside compact past section")
	}
}

func TestShowPaymentPage_DoesNotAutoPushOrCreatePayment(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()
	engine := getTestEngine(t)

	var darajaCalls atomic.Int64
	cfg := &config.Config{
		AppBaseURL:      "https://test.example.com",
		AppEnv:          "development",
		MpesaKey:        "test_key",
		MpesaSecret:     "test_secret",
		MpesaPasskey:    "test_passkey",
		MpesaShortcode:  "174379",
		MpesaSecretHook: "test_hook",
		MpesaTxnType:    "CustomerPayBillOnline",
	}
	darajaClient := payments.NewDarajaClient(cfg)
	darajaClient.SetHTTPClient(&http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			darajaCalls.Add(1)
			return nil, fmt.Errorf("unexpected Daraja call on GET /pay: %s %s", r.Method, r.URL.String())
		}),
	})

	auditSvc := audit.NewService(database.Queries)
	svc := booking.NewService(database)
	handler := booking.NewHandler(svc, database, engine, darajaClient, auditSvc, nil)

	user, ev := createBookingTestMemberAndEvent(ctx, t, database, 2000, false)
	ref := testutil.NextBookingRef()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: ref, UserID: user.ID, EventID: ev.ID, Seats: 1,
		UnitPriceKes: 2000, TotalKes: 2000,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: user.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	// Opening and refreshing GET /pay/<ref> must never create a payment row or call Daraja.
	for attempt := 0; attempt < 2; attempt++ {
		req := withMemberCtx(httptest.NewRequest("GET", "/pay/"+ref, nil), user)
		rec := httptest.NewRecorder()
		handler.ShowPaymentPage(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("attempt %d: expected 200 OK on GET /pay/%s, got %d: %s", attempt+1, ref, rec.Code, rec.Body.String())
		}
		assertNoTemplateError(t, "pay page", rec)

		body := rec.Body.String()
		if !strings.Contains(body, `id="paying-phone"`) {
			t.Errorf("expected editable phone input on pay page")
		}
		if !strings.Contains(body, "2,000") {
			t.Errorf("expected amount (2,000) on pay page")
		}
		if !strings.Contains(body, "Pay with M-Pesa") {
			t.Errorf("expected initial 'Pay with M-Pesa' button label on pay page")
		}
		if !strings.Contains(body, "Resend prompt") {
			t.Errorf("expected 'Resend prompt' post-push label in pay page script")
		}
		if strings.Contains(body, "addEventListener('load'") || strings.Contains(body, `addEventListener("load"`) {
			t.Errorf("rendered pay page must not contain a window load listener")
		}
	}

	if calls := darajaCalls.Load(); calls != 0 {
		t.Errorf("expected 0 Daraja calls on GET /pay/%s, got %d", ref, calls)
	}

	var paymentCount int
	if err := database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM payments WHERE booking_id = $1", bkg.ID).Scan(&paymentCount); err != nil {
		t.Fatalf("count payments: %v", err)
	}
	if paymentCount != 0 {
		t.Errorf("expected 0 payment rows created on GET /pay/%s, got %d", ref, paymentCount)
	}

	// Also verify the template source itself contains no auto-trigger on load or in polling.
	tmplBytes, err := os.ReadFile(filepath.Join("..", "web", "templates", "pages", "booking", "pay.html"))
	if err != nil {
		t.Fatalf("read pay.html: %v", err)
	}
	tmplSrc := string(tmplBytes)
	if strings.Contains(tmplSrc, "Auto-trigger STK push") ||
		strings.Contains(tmplSrc, "addEventListener('load'") ||
		strings.Contains(tmplSrc, `addEventListener("load"`) ||
		strings.Contains(tmplSrc, "onload") {
		t.Errorf("pay.html must not auto-trigger startSTK() on page load")
	}
	pollIdx := strings.Index(tmplSrc, "const pollInterval")
	if pollIdx < 0 {
		t.Fatalf("expected pollInterval status polling in pay.html")
	}
	if strings.Contains(tmplSrc[pollIdx:], "startSTK(") {
		t.Errorf("status polling in pay.html must never call startSTK()")
	}
}

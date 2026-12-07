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
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/events"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/support"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

func setPolicySetting(t *testing.T, ctx context.Context, database *db.DB, key, jsonVal string) {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, "UPDATE settings SET value = $1::jsonb WHERE key = $2", jsonVal, key); err != nil {
		t.Fatalf("update setting %s=%s: %v", key, jsonVal, err)
	}
}

func newPolicyEngine(t *testing.T, database *db.DB) *web.Engine {
	t.Helper()
	engine := getTestEngine(t)
	engine.SetSupportPhoneLoader(func(ctx context.Context) string {
		return db.ReadSupportPhone(ctx, database.Queries)
	})
	return engine
}

func TestPolicySettings_SafeDefaultsAndMigration0012(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()

	// Safe defaults on nil queries
	if db.IsMemberCancellationEnabled(ctx, nil) {
		t.Errorf("expected IsMemberCancellationEnabled default false on nil queries")
	}
	if db.IsCarryForwardEnabled(ctx, nil) {
		t.Errorf("expected IsCarryForwardEnabled default false on nil queries")
	}
	if got := db.ReadSupportPhone(ctx, nil); got != "" {
		t.Errorf("expected ReadSupportPhone default empty on nil queries, got %q", got)
	}
	if got := db.FormatSupportPhone("254714434805"); got != "0714 434 805" {
		t.Errorf("expected FormatSupportPhone('254714434805') = '0714 434 805', got %q", got)
	}

	// Migration 0012 values
	if db.IsMemberCancellationEnabled(ctx, database.Queries) {
		t.Errorf("expected migration 0012 member_cancellation_enabled = false")
	}
	if db.IsCarryForwardEnabled(ctx, database.Queries) {
		t.Errorf("expected migration 0012 carry_forward_enabled = false")
	}
	if got := db.ReadSupportPhone(ctx, database.Queries); got != "254714434805" {
		t.Errorf("expected migration 0012 support_phone = '254714434805', got %q", got)
	}
	latestTerms, err := database.Queries.GetLatestTermsVersion(ctx)
	if err != nil {
		t.Fatalf("GetLatestTermsVersion: %v", err)
	}
	if latestTerms.Version != "v2.0" {
		t.Errorf("expected latest terms version 'v2.0', got %q", latestTerms.Version)
	}
}

func TestCancelBooking_PolicyGate_BothSettings(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()
	engine := newPolicyEngine(t, database)

	auditSvc := audit.NewService(database.Queries)
	svc := booking.NewService(database)
	handler := booking.NewHandler(svc, database, engine, nil, auditSvc, nil)

	t.Cleanup(func() {
		setPolicySetting(t, ctx, database, "member_cancellation_enabled", "false")
		setPolicySetting(t, ctx, database, "carry_forward_enabled", "false")
	})

	createBooking := func(status string, paidKes int32) (gen.User, gen.Event, gen.Booking) {
		u, ev := createBookingTestMemberAndEvent(ctx, t, database, 3000, status == "reserved")
		_, _ = database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: ev.ID, SeatsHeld: 1})
		plan := "full"
		if status == "reserved" {
			plan = "instalment"
		}
		b, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
			Reference: testutil.NextBookingRef(), UserID: u.ID, EventID: ev.ID, Seats: 1,
			UnitPriceKes: 3000, TotalKes: 3000,
			ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
			Plan:      plan, TermsVersion: u.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		})
		if err != nil {
			t.Fatalf("create booking: %v", err)
		}
		b, err = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
			ID: b.ID, Status: status, PaidKes: paidKes,
		})
		if err != nil {
			t.Fatalf("update booking status: %v", err)
		}
		return u, ev, b
	}

	// 1. member_cancellation_enabled = false: confirmed & reserved bookings unchanged, friendly message with phone
	setPolicySetting(t, ctx, database, "member_cancellation_enabled", "false")
	for _, tc := range []struct {
		status string
		paid   int32
	}{
		{"confirmed", 3000},
		{"reserved", 1500},
	} {
		u, ev, b := createBooking(tc.status, tc.paid)
		req := withMemberCtx(httptest.NewRequest("POST", "/account/bookings/"+b.Reference+"/cancel", nil), u)
		rec := httptest.NewRecorder()
		handler.CancelBooking(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("status=%s: expected 403 Forbidden, got %d: %s", tc.status, rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if !strings.Contains(body, "0714 434 805") {
			t.Errorf("status=%s: expected support phone '0714 434 805' in response, got: %s", tc.status, body)
		}
		gotBkg, _ := database.Queries.GetBookingByID(ctx, b.ID)
		if gotBkg.Status != tc.status || gotBkg.PaidKes != tc.paid {
			t.Errorf("status=%s: booking mutated when cancellation disabled: status=%s paid=%d", tc.status, gotBkg.Status, gotBkg.PaidKes)
		}
		gotEv, _ := database.Queries.GetEventByID(ctx, ev.ID)
		if gotEv.SeatsHeld != 1 {
			t.Errorf("status=%s: expected seats_held unchanged (1), got %d", tc.status, gotEv.SeatsHeld)
		}
		var crCount int
		_ = database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM credits WHERE source_booking_id = $1", b.ID).Scan(&crCount)
		if crCount != 0 {
			t.Errorf("status=%s: expected 0 credits created, got %d", tc.status, crCount)
		}
	}

	// 2. member_cancellation_enabled = true, carry_forward_enabled = false: cancels booking, creates 0 credits
	setPolicySetting(t, ctx, database, "member_cancellation_enabled", "true")
	setPolicySetting(t, ctx, database, "carry_forward_enabled", "false")
	uNoCr, _, bNoCr := createBooking("confirmed", 3000)
	reqNoCr := withMemberCtx(httptest.NewRequest("POST", "/account/bookings/"+bNoCr.Reference+"/cancel", nil), uNoCr)
	recNoCr := httptest.NewRecorder()
	handler.CancelBooking(recNoCr, reqNoCr)
	if recNoCr.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 SeeOther when cancellation enabled, got %d: %s", recNoCr.Code, recNoCr.Body.String())
	}
	gotNoCr, _ := database.Queries.GetBookingByID(ctx, bNoCr.ID)
	if gotNoCr.Status != "cancelled" {
		t.Errorf("expected cancelled status, got %q", gotNoCr.Status)
	}
	var crNoCr int
	_ = database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM credits WHERE source_booking_id = $1", bNoCr.ID).Scan(&crNoCr)
	if crNoCr != 0 {
		t.Errorf("expected 0 credits created when carry_forward_enabled=false, got %d", crNoCr)
	}

	// 3. member_cancellation_enabled = true, carry_forward_enabled = true: cancels booking AND creates credit
	setPolicySetting(t, ctx, database, "carry_forward_enabled", "true")
	uCr, _, bCr := createBooking("confirmed", 3000)
	reqCr := withMemberCtx(httptest.NewRequest("POST", "/account/bookings/"+bCr.Reference+"/cancel", nil), uCr)
	recCr := httptest.NewRecorder()
	handler.CancelBooking(recCr, reqCr)
	if recCr.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 SeeOther when both enabled, got %d: %s", recCr.Code, recCr.Body.String())
	}
	var crYes int
	_ = database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM credits WHERE source_booking_id = $1 AND amount_kes = 3000", bCr.ID).Scan(&crYes)
	if crYes != 1 {
		t.Errorf("expected 1 credit of 3000 created when carry_forward_enabled=true, got %d", crYes)
	}
}

func TestCheckout_CreditsHiddenAndNotAppliedWhenDisabled(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()
	engine := newPolicyEngine(t, database)

	auditSvc := audit.NewService(database.Queries)
	svc := booking.NewService(database)
	handler := booking.NewHandler(svc, database, engine, nil, auditSvc, nil)

	t.Cleanup(func() {
		setPolicySetting(t, ctx, database, "carry_forward_enabled", "false")
	})

	u, ev := createBookingTestMemberAndEvent(ctx, t, database, 2500, false)
	cr, err := database.Queries.CreateCredit(ctx, gen.CreateCreditParams{
		UserID: u.ID, AmountKes: 1000, RemainingKes: 1000,
		ExpiresAt: time.Now().Add(30 * 24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("create credit: %v", err)
	}

	// 1. carry_forward_enabled = false: book page hides credit, POST with apply_credits=on ignores credit
	setPolicySetting(t, ctx, database, "carry_forward_enabled", "false")
	reqGet := withMemberCtx(httptest.NewRequest("GET", "/book/"+ev.Slug, nil), u)
	recGet := httptest.NewRecorder()
	handler.ShowBookingForm(recGet, reqGet)
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET book failed: %d", recGet.Code)
	}
	if strings.Contains(recGet.Body.String(), "Carry-Forward Credit Available") {
		t.Errorf("expected Carry-Forward Credit Available hidden when carry_forward_enabled=false")
	}

	form := url.Values{
		"seats":         {"1"},
		"plan":          {"full"},
		"apply_credits": {"on"},
		"terms_agreed":  {"on"},
		"terms_version": {"v2.0"},
	}
	reqPost := withMemberCtx(httptest.NewRequest("POST", "/book/"+ev.Slug, strings.NewReader(form.Encode())), u)
	reqPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recPost := httptest.NewRecorder()
	handler.SubmitBooking(recPost, reqPost)
	if recPost.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect to /pay, got %d: %s", recPost.Code, recPost.Body.String())
	}
	ref := strings.TrimPrefix(recPost.Header().Get("Location"), "/pay/")
	bkg, err := database.Queries.GetBookingByRef(ctx, ref)
	if err != nil {
		t.Fatalf("get booking %s: %v", ref, err)
	}
	if bkg.TotalKes != 2500 {
		t.Errorf("expected full total 2500 (credits not applied), got %d", bkg.TotalKes)
	}
	gotCr, _ := database.Queries.GetCreditByID(ctx, cr.ID)
	if gotCr.RemainingKes != 1000 {
		t.Errorf("expected credit remaining unchanged (1000), got %d", gotCr.RemainingKes)
	}

	// 2. carry_forward_enabled = true: book page shows credit and CreateHold applies it
	setPolicySetting(t, ctx, database, "carry_forward_enabled", "true")
	_, ev2 := createBookingTestMemberAndEvent(ctx, t, database, 2500, false)
	reqGet2 := withMemberCtx(httptest.NewRequest("GET", "/book/"+ev2.Slug, nil), u)
	recGet2 := httptest.NewRecorder()
	handler.ShowBookingForm(recGet2, reqGet2)
	if !strings.Contains(recGet2.Body.String(), "Carry-Forward Credit Available") {
		t.Errorf("expected Carry-Forward Credit Available shown when carry_forward_enabled=true")
	}

	res, err := svc.CreateHold(ctx, booking.CreateBookingParams{
		UserID: u.ID, EventSlug: ev2.Slug, Seats: 1, AdultConfirmed: true,
		Plan: "full", ApplyCredits: true, TermsVersion: "v2.0", TermsAgreed: true,
	})
	if err != nil {
		t.Fatalf("CreateHold with carry_forward_enabled=true: %v", err)
	}
	if res.CreditsApplied != 1000 || res.Booking.TotalKes != 1500 {
		t.Errorf("expected 1000 credits applied and total 1500, got credits=%d total=%d", res.CreditsApplied, res.Booking.TotalKes)
	}
}

func TestPolicyRender_DisabledAndReEnabled(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()
	engine := newPolicyEngine(t, database)

	auditSvc := audit.NewService(database.Queries)
	svc := booking.NewService(database)
	bookingHandler := booking.NewHandler(svc, database, engine, nil, auditSvc, nil)
	eventsHandler := events.NewHandler(database.Queries, engine)
	supportHandler := support.NewHandler(database.Queries, engine)

	t.Cleanup(func() {
		setPolicySetting(t, ctx, database, "member_cancellation_enabled", "false")
		setPolicySetting(t, ctx, database, "carry_forward_enabled", "false")
	})

	u, ev := createBookingTestMemberAndEvent(ctx, t, database, 2000, true)
	_, _ = database.Queries.CreateCredit(ctx, gen.CreateCreditParams{
		UserID: u.ID, AmountKes: 500, RemainingKes: 500,
		ExpiresAt: time.Now().Add(30 * 24 * time.Hour),
	})
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: testutil.NextBookingRef(), UserID: u.ID, EventID: ev.ID, Seats: 1,
		UnitPriceKes: 2000, TotalKes: 2000,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		Plan:      "instalment", TermsVersion: u.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}
	_, _ = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID: bkg.ID, Status: "reserved", PaidKes: 1000,
	})

	// 1. Terms page: no-refund text + formatted phone + WhatsApp uses 254714434805
	recTerms := httptest.NewRecorder()
	supportHandler.Terms(recTerms, httptest.NewRequest("GET", "/terms", nil))
	assertNoTemplateError(t, "terms", recTerms)
	termsBody := recTerms.Body.String()
	if !strings.Contains(termsBody, "All payments are non-refundable.") || !strings.Contains(termsBody, "0714 434 805") {
		t.Errorf("terms page missing no-refund text or support phone '0714 434 805'")
	}
	if !strings.Contains(termsBody, "wa.me/254714434805") || strings.Contains(termsBody, "254712345678") {
		t.Errorf("expected WhatsApp button to use 254714434805 instead of placeholder 254712345678")
	}

	// 2. Event detail page: no cancellation/refund policy box
	recEvent := httptest.NewRecorder()
	eventsHandler.EventDetail(recEvent, httptest.NewRequest("GET", "/events/"+ev.Slug, nil))
	assertNoTemplateError(t, "event_detail", recEvent)
	eventBody := recEvent.Body.String()
	if strings.Contains(strings.ToLower(eventBody), "refund") || strings.Contains(strings.ToLower(eventBody), "non-refundable") {
		t.Errorf("event detail page must not contain refund or non-refundable wording")
	}

	// 3. Support page: link card to /terms + Contact KSA Admin with phone, no non-refundable text
	recSupport := httptest.NewRecorder()
	supportHandler.Support(recSupport, httptest.NewRequest("GET", "/support", nil))
	assertNoTemplateError(t, "support", recSupport)
	supportBody := recSupport.Body.String()
	if !strings.Contains(supportBody, "Booking, cancellation &amp; refunds: see our Terms &amp; Conditions") || !strings.Contains(supportBody, "0714 434 805") {
		t.Errorf("support page missing Terms link card or support phone")
	}
	if strings.Contains(strings.ToLower(supportBody), "non-refundable") {
		t.Errorf("support page must not contain non-refundable wording")
	}

	// 4. Member account page when disabled: no cancel button, no wallet, shows neutral contact admin + phone (no refund wording)
	setPolicySetting(t, ctx, database, "member_cancellation_enabled", "false")
	setPolicySetting(t, ctx, database, "carry_forward_enabled", "false")
	recAccOff := httptest.NewRecorder()
	bookingHandler.AccountBookings(recAccOff, withMemberCtx(httptest.NewRequest("GET", "/account", nil), u))
	assertNoTemplateError(t, "account_off", recAccOff)
	accOffBody := recAccOff.Body.String()
	if strings.Contains(accOffBody, "/cancel") {
		t.Errorf("account page must not show cancel button when member_cancellation_enabled=false")
	}
	if strings.Contains(accOffBody, "KSA Carry-Forward Wallet") {
		t.Errorf("account page must not show credit wallet when carry_forward_enabled=false")
	}
	if !strings.Contains(accOffBody, "Need help with a booking? Contact admin") || !strings.Contains(accOffBody, "0714 434 805") {
		t.Errorf("account page missing neutral contact admin message with phone")
	}
	if strings.Contains(strings.ToLower(accOffBody), "refund") {
		t.Errorf("account page must not contain refund wording")
	}

	// 5. Member account page when both enabled: shows cancel button AND wallet
	setPolicySetting(t, ctx, database, "member_cancellation_enabled", "true")
	setPolicySetting(t, ctx, database, "carry_forward_enabled", "true")
	recAccOn := httptest.NewRecorder()
	bookingHandler.AccountBookings(recAccOn, withMemberCtx(httptest.NewRequest("GET", "/account", nil), u))
	assertNoTemplateError(t, "account_on", recAccOn)
	accOnBody := recAccOn.Body.String()
	if !strings.Contains(accOnBody, "/cancel") {
		t.Errorf("account page should show cancel button when member_cancellation_enabled=true")
	}
	if !strings.Contains(accOnBody, "KSA Carry-Forward Wallet") {
		t.Errorf("account page should show credit wallet when carry_forward_enabled=true")
	}
}


func TestRefundWording_OnlyInTerms_BookAndPayAndFooter(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()
	engine := newPolicyEngine(t, database)

	setPolicySetting(t, ctx, database, "support_phone", "254714434805")
	auditSvc := audit.NewService(database.Queries)
	svc := booking.NewService(database)
	bookingHandler := booking.NewHandler(svc, database, engine, nil, auditSvc, nil)

	phone := testutil.NextPhone()
	u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: testutil.NextEmail("refword"), PasswordHash: "hash", FullName: "Word Tester",
		Phone: &phone, Role: "member", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Lake Walk", Slug: testutil.NextSlug("lake-walk"), Category: "social",
		StartsAt: time.Now().Add(48 * time.Hour), PriceKes: 2000, Capacity: 20, Status: "published", AllowInstalments: true,
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	// Book page: no "refund" or "non-refundable", checkbox links to /terms, footer links to /terms
	recBook := httptest.NewRecorder()
	bookingHandler.ShowBookingForm(recBook, withMemberCtx(httptest.NewRequest("GET", "/book/"+ev.Slug, nil), u))
	assertNoTemplateError(t, "book", recBook)
	bookBody := recBook.Body.String()
	if strings.Contains(strings.ToLower(bookBody), "refund") || strings.Contains(strings.ToLower(bookBody), "non-refundable") {
		t.Errorf("book page must not contain refund or non-refundable wording")
	}
	if !strings.Contains(bookBody, `href="/terms"`) {
		t.Errorf("book page must link to /terms")
	}

	// Pay page (instalment): no "refund" or "non-refundable"
	ref := testutil.NextBookingRef()
	_, err = database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: ref, UserID: u.ID, EventID: ev.ID, Seats: 1,
		UnitPriceKes: 2000, TotalKes: 2000,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:      "instalment", TermsVersion: u.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}
	recPay := httptest.NewRecorder()
	bookingHandler.ShowPaymentPage(recPay, withMemberCtx(httptest.NewRequest("GET", "/pay/"+ref, nil), u))
	assertNoTemplateError(t, "pay", recPay)
	payBody := recPay.Body.String()
	if strings.Contains(strings.ToLower(payBody), "refund") || strings.Contains(strings.ToLower(payBody), "non-refundable") {
		t.Errorf("pay page must not contain refund or non-refundable wording")
	}
}


func TestAgeBannerRemoved_And_BookingAgreementKeeps20(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()
	engine := newPolicyEngine(t, database)

	auditSvc := audit.NewService(database.Queries)
	svc := booking.NewService(database)
	bookingHandler := booking.NewHandler(svc, database, engine, nil, auditSvc, nil)
	eventsHandler := events.NewHandler(database.Queries, engine)

	phone := testutil.NextPhone()
	u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: testutil.NextEmail("age20"), PasswordHash: "hash", FullName: "Age Tester",
		Phone: &phone, Role: "member", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Age Rule Event", Slug: testutil.NextSlug("age-rule"), Category: "social",
		StartsAt: time.Now().Add(48 * time.Hour), PriceKes: 1500, Capacity: 20, Status: "published",
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	recHome := httptest.NewRecorder()
	eventsHandler.Home(recHome, httptest.NewRequest("GET", "/", nil))
	assertNoTemplateError(t, "home", recHome)

	recEvents := httptest.NewRecorder()
	eventsHandler.ListEvents(recEvents, httptest.NewRequest("GET", "/events", nil))
	assertNoTemplateError(t, "events", recEvents)

	recBook := httptest.NewRecorder()
	bookingHandler.ShowBookingForm(recBook, withMemberCtx(httptest.NewRequest("GET", "/book/"+ev.Slug, nil), u))
	assertNoTemplateError(t, "book", recBook)

	for _, page := range []struct {
		name string
		body string
	}{
		{"home", recHome.Body.String()},
		{"events", recEvents.Body.String()},
		{"book", recBook.Body.String()},
	} {
		if strings.Contains(page.body, "age-notice-banner") || strings.Contains(page.body, "aged 20 and above") {
			t.Errorf("%s page must not contain top age banner", page.name)
		}
	}

	if !strings.Contains(recBook.Body.String(), "confirm I am 20 or older") {
		t.Errorf("book page agreement must still mention 20")
	}
}


func TestExpiredHold_And_VerifyingPayment_Screens(t *testing.T) {
	database := getTestDB(t)
	ctx := context.Background()
	engine := newPolicyEngine(t, database)

	setPolicySetting(t, ctx, database, "support_phone", "254714434805")
	auditSvc := audit.NewService(database.Queries)
	svc := booking.NewService(database)
	bookingHandler := booking.NewHandler(svc, database, engine, nil, auditSvc, nil)

	phone := testutil.NextPhone()
	u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: testutil.NextEmail("exphold"), PasswordHash: "hash", FullName: "Hold Tester",
		Phone: &phone, Role: "member", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Hold Display Event", Slug: testutil.NextSlug("hold-disp"), Category: "social",
		StartsAt: time.Now().Add(48 * time.Hour), PriceKes: 1500, Capacity: 20, Status: "published",
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	// 1. Expired hold with NO blocking payment
	expRef := testutil.NextBookingRef()
	_, err = database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: expRef, UserID: u.ID, EventID: ev.ID, Seats: 1,
		UnitPriceKes: 1500, TotalKes: 1500,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(-10 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: u.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create expired hold booking: %v", err)
	}

	recAccExp := httptest.NewRecorder()
	bookingHandler.AccountBookings(recAccExp, withMemberCtx(httptest.NewRequest("GET", "/account", nil), u))
	assertNoTemplateError(t, "account_expired_hold", recAccExp)
	accExpBody := recAccExp.Body.String()
	if strings.Contains(accExpBody, "Pay Now") || !strings.Contains(accExpBody, "Hold ended") || !strings.Contains(accExpBody, "/events/"+ev.Slug) {
		t.Errorf("account expired hold must show 'Hold ended' + Book again link and no 'Pay Now'")
	}

	recPayExp := httptest.NewRecorder()
	bookingHandler.ShowPaymentPage(recPayExp, withMemberCtx(httptest.NewRequest("GET", "/pay/"+expRef, nil), u))
	assertNoTemplateError(t, "pay_expired_hold", recPayExp)
	payExpBody := recPayExp.Body.String()
	if !strings.Contains(payExpBody, "Slot Hold Expired") || !strings.Contains(payExpBody, "Book again") {
		t.Errorf("pay page expired hold missing 'Slot Hold Expired' or 'Book again'")
	}
	if strings.Contains(payExpBody, "Slots held for") || strings.Contains(payExpBody, `id="resend-section"`) {
		t.Errorf("pay page expired hold must hide countdown pill and payment form")
	}

	// 2. Pending_payment booking with a blocking payment (initiated/pending/flagged)
	ev2, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Verifying Display Event", Slug: testutil.NextSlug("ver-disp"), Category: "social",
		StartsAt: time.Now().Add(72 * time.Hour), PriceKes: 1500, Capacity: 20, Status: "published",
	})
	if err != nil {
		t.Fatalf("create ev2: %v", err)
	}
	verRef := testutil.NextBookingRef()
	verBkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: verRef, UserID: u.ID, EventID: ev2.ID, Seats: 1,
		UnitPriceKes: 1500, TotalKes: 1500,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(-10 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: u.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create verifying booking: %v", err)
	}
	if _, err := database.Queries.CreatePayment(ctx, gen.CreatePaymentParams{
		BookingID: verBkg.ID, AmountKes: 1500, Phone: phone,
	}); err != nil {
		t.Fatalf("create blocking payment: %v", err)
	}

	recAccVer := httptest.NewRecorder()
	bookingHandler.AccountBookings(recAccVer, withMemberCtx(httptest.NewRequest("GET", "/account", nil), u))
	assertNoTemplateError(t, "account_verifying", recAccVer)
	if !strings.Contains(recAccVer.Body.String(), "Payment being verified") || strings.Contains(recAccVer.Body.String(), "Pay Now") {
		t.Errorf("account verifying booking must show 'Payment being verified' and no 'Pay Now'")
	}

	recPayVer := httptest.NewRecorder()
	bookingHandler.ShowPaymentPage(recPayVer, withMemberCtx(httptest.NewRequest("GET", "/pay/"+verRef, nil), u))
	assertNoTemplateError(t, "pay_verifying", recPayVer)
	payVerBody := recPayVer.Body.String()
	if !strings.Contains(payVerBody, "We are verifying your payment") || !strings.Contains(payVerBody, "0714 434 805") {
		t.Errorf("pay page verifying booking missing verifying message or support phone")
	}
	if strings.Contains(payVerBody, `id="resend-section"`) {
		t.Errorf("pay page verifying booking must hide payment form")
	}
}

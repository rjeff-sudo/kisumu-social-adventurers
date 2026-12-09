package admin_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/admin"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/booking"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
)

func TestMain(m *testing.M) {
	os.Exit(testutil.RunTestMain(m, "admin"))
}

func getTestDB(t *testing.T) *db.DB {
	return testutil.ConnectTestDB(t)
}

func createTestAdminUser(ctx context.Context, t *testing.T, database *db.DB) gen.User {
	email := testutil.NextEmail("testadmin")
	phone := testutil.NextPhone()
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

func createTestMemberUser(ctx context.Context, t *testing.T, database *db.DB) gen.User {
	email := testutil.NextEmail("testmember")
	phone := testutil.NextPhone()
	user, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email:           email,
		PasswordHash:    "dummy_hash",
		FullName:        "Test Member",
		Phone:           &phone,
		Role:            "member",
		TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create test member: %v", err)
	}
	return user
}

// 1. Create event with ALL optional fields empty (included, to_bring, balance_due_at, desc, cover_key)
// Must succeed without violating NOT NULL on included or to_bring, and balance_due_at must save as NULL.
func TestCreateEventWithAllOptionalFieldsEmpty(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	adminUser := createTestAdminUser(ctx, t, database)
	adminHandler := admin.NewHandler(database, nil, nil, nil, nil)

	seq := testutil.NextSeq()
	slug := testutil.NextSlug("test-opt-empty")
	startsAt := time.Now().Add(7 * 24 * time.Hour).Format("2006-01-02T15:04")

	form := url.Values{}
	form.Set("title", fmt.Sprintf("Test Adventure %d", seq))
	form.Set("slug", slug)
	form.Set("category", "social")
	form.Set("location_name", "Dunga Beach")
	form.Set("meeting_point", "Main Gate")
	form.Set("price_kes", "3500")
	form.Set("capacity", "30")
	form.Set("starts_at", startsAt)
	form.Set("status", "published")
	// Leave all optional fields empty:
	form.Set("included", "")
	form.Set("to_bring", "")
	form.Set("balance_due_at", "")
	form.Set("description", "")
	form.Set("cover_key", "")

	req := httptest.NewRequest("POST", "/admin/events", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.CreateEvent(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 See Other, got %d; response body: %s", rec.Code, rec.Body.String())
	}

	event, err := database.Queries.GetEventBySlug(ctx, slug)
	if err != nil {
		t.Fatalf("failed to retrieve created event: %v", err)
	}

	if event.Title != fmt.Sprintf("Test Adventure %d", seq) {
		t.Errorf("unexpected event title: %s", event.Title)
	}
	if !event.EndsAt.Valid || !event.EndsAt.Time.Equal(event.StartsAt.Add(24*time.Hour)) {
		t.Errorf("expected omitted ends_at to default to starts_at + 24h (%v), got %+v", event.StartsAt.Add(24*time.Hour), event.EndsAt)
	}
	// Verify included and to_bring are non-nil empty arrays
	if event.Included == nil {
		t.Errorf("expected Included to be non-nil empty slice, got nil")
	}
	if len(event.Included) != 0 {
		t.Errorf("expected Included to have 0 items, got %d: %v", len(event.Included), event.Included)
	}
	if event.ToBring == nil {
		t.Errorf("expected ToBring to be non-nil empty slice, got nil")
	}
	if len(event.ToBring) != 0 {
		t.Errorf("expected ToBring to have 0 items, got %d: %v", len(event.ToBring), event.ToBring)
	}
	// Verify balance_due_at is NULL in database (Valid == false)
	if event.BalanceDueAt.Valid {
		t.Errorf("expected BalanceDueAt to be NULL (Valid=false), got %v", event.BalanceDueAt.Time)
	}
}

// 2. Create event with included and to_bring items (multi-line textarea input)
func TestCreateEventWithIncludedAndToBring(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	adminUser := createTestAdminUser(ctx, t, database)
	adminHandler := admin.NewHandler(database, nil, nil, nil, nil)

	seq := testutil.NextSeq()
	slug := testutil.NextSlug("test-included")
	startsAt := time.Now().Add(10 * 24 * time.Hour).Format("2006-01-02T15:04")

	form := url.Values{}
	form.Set("title", fmt.Sprintf("Safari Adventure %d", seq))
	form.Set("slug", slug)
	form.Set("category", "safari")
	form.Set("location_name", "Ruma National Park")
	form.Set("meeting_point", "Park Gate")
	form.Set("price_kes", "7500")
	form.Set("capacity", "25")
	form.Set("starts_at", startsAt)
	form.Set("status", "published")
	form.Set("included", "Transport to and from Kisumu\nPark entry fees\nProfessional safari guide\nBottled water")
	form.Set("to_bring", "Hiking shoes\nCamera\nSunscreen")

	req := httptest.NewRequest("POST", "/admin/events", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.CreateEvent(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 See Other, got %d; response: %s", rec.Code, rec.Body.String())
	}

	event, err := database.Queries.GetEventBySlug(ctx, slug)
	if err != nil {
		t.Fatalf("get event: %v", err)
	}

	if len(event.Included) != 4 {
		t.Fatalf("expected 4 included items, got %d: %v", len(event.Included), event.Included)
	}
	if event.Included[0] != "Transport to and from Kisumu" || event.Included[3] != "Bottled water" {
		t.Errorf("unexpected included items: %v", event.Included)
	}

	if len(event.ToBring) != 3 {
		t.Fatalf("expected 3 to_bring items, got %d: %v", len(event.ToBring), event.ToBring)
	}
	if event.ToBring[0] != "Hiking shoes" || event.ToBring[2] != "Sunscreen" {
		t.Errorf("unexpected to_bring items: %v", event.ToBring)
	}
}

// 3. Balance Due Deadline override validation:
// Must be after now and before event starts_at; show clear error otherwise.
func TestCreateEventBalanceDueDeadlineValidation(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	adminUser := createTestAdminUser(ctx, t, database)
	adminHandler := admin.NewHandler(database, nil, nil, nil, nil)

	seq := testutil.NextSeq()
	slug := testutil.NextSlug("test-deadline-val")
	loc, _ := time.LoadLocation("Africa/Nairobi")
	startsAtTime := time.Now().In(loc).Add(7 * 24 * time.Hour)
	startsAtStr := startsAtTime.Format("2006-01-02T15:04")

	baseForm := func() url.Values {
		f := url.Values{}
		f.Set("title", fmt.Sprintf("Deadline Test %d", seq))
		f.Set("slug", slug)
		f.Set("category", "adventure")
		f.Set("location_name", "Kakamega Forest")
		f.Set("meeting_point", "Forest Gate")
		f.Set("price_kes", "5000")
		f.Set("capacity", "20")
		f.Set("starts_at", startsAtStr)
		f.Set("status", "published")
		return f
	}

	// Case A: Deadline in the past (yesterday)
	pastForm := baseForm()
	pastForm.Set("balance_due_at", time.Now().In(loc).Add(-24*time.Hour).Format("2006-01-02T15:04"))

	req := httptest.NewRequest("POST", "/admin/events", strings.NewReader(pastForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.CreateEvent(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 Bad Request for past deadline, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Balance Due Deadline override must be in the future") {
		t.Errorf("expected error about future deadline, got: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Request ID:") {
		t.Errorf("expected response to include Request ID, got: %s", rec.Body.String())
	}

	// Case B: Deadline after event start date
	afterForm := baseForm()
	afterForm.Set("balance_due_at", startsAtTime.Add(24*time.Hour).Format("2006-01-02T15:04"))

	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/admin/events", strings.NewReader(afterForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(ctxWithUser)

	adminHandler.CreateEvent(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 Bad Request for deadline after event start, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "before the event departure date") {
		t.Errorf("expected error about deadline before departure date, got: %s", rec.Body.String())
	}

	// Case C: Valid deadline (e.g. 4 days before event starts)
	validDeadline := startsAtTime.Add(-4 * 24 * time.Hour).Truncate(time.Minute)
	validForm := baseForm()
	validForm.Set("slug", slug+"-valid")
	validForm.Set("balance_due_at", validDeadline.Format("2006-01-02T15:04"))

	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/admin/events", strings.NewReader(validForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(ctxWithUser)

	adminHandler.CreateEvent(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 See Other for valid deadline override, got %d: %s", rec.Code, rec.Body.String())
	}

	ev, err := database.Queries.GetEventBySlug(ctx, slug+"-valid")
	if err != nil {
		t.Fatalf("get event: %v", err)
	}
	if !ev.BalanceDueAt.Valid || !ev.BalanceDueAt.Time.Equal(validDeadline.UTC()) {
		t.Errorf("expected balance_due_at %v, got %v", validDeadline.UTC(), ev.BalanceDueAt.Time)
	}
}

// 4. Test that an event saved with the field empty gets the default deadline on instalment bookings
func TestEventSavedWithEmptyDeadlineGetsDefaultOnInstalmentBooking(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	adminUser := createTestAdminUser(ctx, t, database)
	member := createTestMemberUser(ctx, t, database)
	adminHandler := admin.NewHandler(database, nil, nil, nil, nil)

	seq := testutil.NextSeq()
	slug := testutil.NextSlug("test-instalment-default")
	loc, _ := time.LoadLocation("Africa/Nairobi")
	startsAtTime := time.Now().In(loc).Add(10 * 24 * time.Hour).Truncate(time.Minute)

	form := url.Values{}
	form.Set("title", fmt.Sprintf("Instalment Default Test %d", seq))
	form.Set("slug", slug)
	form.Set("category", "adventure")
	form.Set("location_name", "Kit Mikayi")
	form.Set("meeting_point", "Main Gate")
	form.Set("price_kes", "6000")
	form.Set("capacity", "20")
	form.Set("starts_at", startsAtTime.Format("2006-01-02T15:04"))
	form.Set("status", "published")
	form.Set("allow_instalments", "on")
	// balance_due_at left completely empty
	form.Set("balance_due_at", "")

	req := httptest.NewRequest("POST", "/admin/events", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.CreateEvent(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 See Other, got %d: %s", rec.Code, rec.Body.String())
	}

	event, err := database.Queries.GetEventBySlug(ctx, slug)
	if err != nil {
		t.Fatalf("get event: %v", err)
	}
	if event.BalanceDueAt.Valid {
		t.Fatalf("expected event BalanceDueAt to be NULL (Valid=false), but was: %v", event.BalanceDueAt.Time)
	}

	// Create an instalment booking using booking.Service
	bookingSvc := booking.NewService(database)
	res, err := bookingSvc.CreateHold(ctx, booking.CreateBookingParams{
		UserID:         member.ID,
		EventSlug:      slug,
		Seats:          1,
		AdultConfirmed: true,
		HoldMinutes:    15,
		Plan:           "instalment",
		TermsAgreed:    true,
	})
	if err != nil {
		t.Fatalf("create instalment booking: %v", err)
	}

	if res.Booking.Plan != "instalment" {
		t.Errorf("expected booking plan 'instalment', got '%s'", res.Booking.Plan)
	}
	if !res.Booking.BalanceDueAt.Valid {
		t.Fatalf("expected booking BalanceDueAt to be set, but was NULL")
	}

	// Default setting is 72 hours before event starts_at
	expectedDeadline := event.StartsAt.Add(-72 * time.Hour)
	if !res.Booking.BalanceDueAt.Time.Equal(expectedDeadline) {
		t.Errorf("expected booking balance_due_at %v (StartsAt - 72h), got %v", expectedDeadline, res.Booking.BalanceDueAt.Time)
	}
}

// 5. Test raw database errors are NOT leaked to the browser; friendly message with Request ID is returned.
func TestAdminHandlersSanitizeRawDatabaseErrors(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	adminUser := createTestAdminUser(ctx, t, database)
	adminHandler := admin.NewHandler(database, nil, nil, nil, nil)

	slug := testutil.NextSlug("test-leak-guard")
	startsAt := time.Now().Add(5 * 24 * time.Hour).Format("2006-01-02T15:04")

	form := url.Values{}
	form.Set("title", "First Event")
	form.Set("slug", slug)
	form.Set("category", "social")
	form.Set("location_name", "Kisumu")
	form.Set("meeting_point", "Port")
	form.Set("price_kes", "3000")
	form.Set("capacity", "10")
	form.Set("starts_at", startsAt)
	form.Set("status", "published")

	req := httptest.NewRequest("POST", "/admin/events", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctxWithUser := context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	})
	req = req.WithContext(ctxWithUser)
	rec := httptest.NewRecorder()

	adminHandler.CreateEvent(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected first create to succeed, got %d: %s", rec.Code, rec.Body.String())
	}

	// Now attempt to insert duplicate slug, which triggers a unique constraint violation in Postgres
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest("POST", "/admin/events", strings.NewReader(form.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req2.Header.Set("X-Request-ID", "req-test-security-12345")
	req2 = req2.WithContext(ctxWithUser)

	adminHandler.CreateEvent(rec2, req2)

	body := rec2.Body.String()

	// Must NOT contain raw Postgres strings or schema identifiers
	rawPostgresPhrases := []string{
		"ERROR:",
		"SQLSTATE",
		"23505",
		"unique constraint",
		"events_slug_key",
		"relation \"events\"",
	}
	for _, phrase := range rawPostgresPhrases {
		if strings.Contains(body, phrase) {
			t.Errorf("Security leak! Browser response contains raw Postgres text %q: %s", phrase, body)
		}
	}

	// Must contain a friendly message and Request ID
	if !strings.Contains(body, "This slug is already used. Choose another.") {
		t.Errorf("expected friendly error message, got: %s", body)
	}
	if !strings.Contains(body, "Request ID: req-test-security-12345") {
		t.Errorf("expected response to display Request ID, got: %s", body)
	}
}

func TestRespondDomainOrInternalError_HidesNonDomainErrors(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	adminUser := createTestAdminUser(ctx, t, database)
	adminHandler := admin.NewHandler(database, nil, nil, nil, nil)

	// ConfirmFlaggedPayment on a missing payment UUID triggers an internal non-DomainError
	// ("lock payment: no rows in result set"). Browser must NOT see the raw internal text.
	missingID := uuid.New()
	form := url.Values{}
	form.Set("receipt", "RCPT999999")
	form.Set("amount", "2500")

	req := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", missingID), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Request-ID", "req-domain-err-check-1")
	req = req.WithContext(context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    adminUser.ID,
		Role:  "admin",
		Email: adminUser.Email,
	}))
	rec := httptest.NewRecorder()

	adminHandler.ConfirmFlaggedPayment(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected HTTP 500 for non-domain error, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, leaked := range []string{"lock payment", "no rows in result set", "pgx"} {
		if strings.Contains(body, leaked) {
			t.Errorf("non-domain internal error leaked %q to browser: %s", leaked, body)
		}
	}
	if !strings.Contains(body, "Failed to confirm flagged payment") {
		t.Errorf("expected fixed fallback message, got: %s", body)
	}
	if !strings.Contains(body, "Request ID: req-domain-err-check-1") {
		t.Errorf("expected Request ID in response, got: %s", body)
	}

	// Compare with explicit domain validation error (missing receipt -> 400 Bad Request, domain message shown)
	formBad := url.Values{}
	formBad.Set("amount", "2500")
	reqBad := httptest.NewRequest("POST", fmt.Sprintf("/admin/payments/%s/confirm", missingID), strings.NewReader(formBad.Encode()))
	reqBad.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqBad.Header.Set("X-Request-ID", "req-domain-err-check-2")
	reqBad = reqBad.WithContext(req.Context())
	recBad := httptest.NewRecorder()

	adminHandler.ConfirmFlaggedPayment(recBad, reqBad)

	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 for domain validation error, got %d: %s", recBad.Code, recBad.Body.String())
	}
	if !strings.Contains(recBad.Body.String(), "M-Pesa receipt is required") {
		t.Errorf("expected domain error message, got: %s", recBad.Body.String())
	}
}

func TestOverridePaymentLimit_RequiresTypedReason(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()

	adminUser := createTestAdminUser(ctx, t, database)
	auditSvc := audit.NewService(database.Queries)
	adminHandler := admin.NewHandler(database, nil, auditSvc, nil, nil)

	bookingID := uuid.New()
	for _, rawReason := range []string{"", "   \t\n  "} {
		form := url.Values{}
		form.Set("reason", rawReason)

		req := httptest.NewRequest("POST", fmt.Sprintf("/admin/bookings/%s/override-payment-limit", bookingID), strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req = req.WithContext(context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
			ID:    adminUser.ID,
			Role:  "admin",
			Email: adminUser.Email,
		}))
		rec := httptest.NewRecorder()

		adminHandler.OverridePaymentLimit(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected HTTP 400 for blank reason %q, got %d: %s", rawReason, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "a typed override reason is required") {
			t.Errorf("expected domain error message for blank reason %q, got: %s", rawReason, rec.Body.String())
		}
	}

	var auditCount int
	if err := database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM audit_log WHERE action = 'payment_limit_override' AND after->>'booking_id' = $1", bookingID.String()).Scan(&auditCount); err != nil {
		t.Fatalf("query audit_log: %v", err)
	}
	if auditCount != 0 {
		t.Errorf("expected 0 audit rows when override reason is blank, got %d", auditCount)
	}
}

package admin_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/admin"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
)

func TestSmallFixes_EventErrorsAndAuditActorRole(t *testing.T) {
	database := testutil.ConnectTestDB(t)
	ctx := context.Background()
	engine := getTestWebEngine(t)

	var logBuf bytes.Buffer
	oldDefault := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	defer slog.SetDefault(oldDefault)

	h := admin.NewHandler(database, engine, audit.NewService(database.Queries), nil, nil)

	p := testutil.NextPhone()
	adminUser, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: testutil.NextEmail("fixadm"), PasswordHash: "hash", FullName: "Fix Admin",
		Phone: &p, Role: "admin", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}

	dupSlug := testutil.NextSlug("dup-slug")
	ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Existing Event", Slug: dupSlug, Category: "social",
		StartsAt: time.Now().Add(48 * time.Hour), LocationName: "Dunga", MeetingPoint: "Pier",
		PriceKes: 1000, Capacity: 10, Status: "published",
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	postCreate := func(mut func(url.Values)) *httptest.ResponseRecorder {
		form := url.Values{
			"title":         {"Valid Event Title"},
			"slug":          {testutil.NextSlug("fix-ev")},
			"category":      {"social"},
			"price_kes":     {"1000"},
			"capacity":      {"10"},
			"starts_at":     {time.Now().Add(48 * time.Hour).Format("2006-01-02T15:04")},
			"location_name": {"Dunga"},
			"meeting_point": {"Pier"},
			"status":        {"published"},
		}
		mut(form)
		req := httptest.NewRequest("POST", "/admin/events", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.CreateEvent(rec, withAdminCtx(req, adminUser))
		return rec
	}

	// 10a: Unique slug violation
	recDup := postCreate(func(v url.Values) { v.Set("slug", dupSlug) })
	if recDup.Code != http.StatusBadRequest || !strings.Contains(recDup.Body.String(), "This slug is already used. Choose another.") {
		t.Errorf("expected 400 duplicate slug message, got %d: %s", recDup.Code, recDup.Body.String())
	}

	// 10a: Slug format check violation
	recBadSlug := postCreate(func(v url.Values) { v.Set("slug", "BAD SLUG!!") })
	if recBadSlug.Code != http.StatusBadRequest || !strings.Contains(recBadSlug.Body.String(), "Slug must use lowercase letters, numbers, and hyphens only.") {
		t.Errorf("expected 400 slug format message, got %d: %s", recBadSlug.Code, recBadSlug.Body.String())
	}

	// 10a: Category check violation
	recCat := postCreate(func(v url.Values) { v.Set("category", "invalid_cat") })
	if recCat.Code != http.StatusBadRequest || !strings.Contains(recCat.Body.String(), "Category must be one of:") {
		t.Errorf("expected 400 category message, got %d: %s", recCat.Code, recCat.Body.String())
	}

	// 10a: Title length check violation (< 3 chars)
	recTitle := postCreate(func(v url.Values) { v.Set("title", "Hi") })
	if recTitle.Code != http.StatusBadRequest || !strings.Contains(recTitle.Body.String(), "Event title must be between 3 and 120 characters.") {
		t.Errorf("expected 400 title length message, got %d: %s", recTitle.Code, recTitle.Body.String())
	}

	// 10a: End date <= start date
	recDates := postCreate(func(v url.Values) {
		v.Set("starts_at", "2027-01-10T10:00")
		v.Set("ends_at", "2027-01-10T09:00")
	})
	if recDates.Code != http.StatusBadRequest || !strings.Contains(recDates.Body.String(), "Event end date and time must be after the start date and time") {
		t.Errorf("expected 400 end date message, got %d: %s", recDates.Code, recDates.Body.String())
	}

	// 10b: Audit log line logs actor_role=admin (never admin email)
	ref := testutil.NextBookingRef()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: ref, UserID: adminUser.ID, EventID: ev.ID, Seats: 1,
		UnitPriceKes: 1000, TotalKes: 1000,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: adminUser.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}
	ovForm := url.Values{"reason": {"Member called to retry payment"}}
	reqOv := httptest.NewRequest("POST", "/admin/bookings/"+bkg.ID.String()+"/override-payment-limit", strings.NewReader(ovForm.Encode()))
	reqOv.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recOv := httptest.NewRecorder()
	h.OverridePaymentLimit(recOv, withAdminCtx(reqOv, adminUser))
	if recOv.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on override, got %d: %s", recOv.Code, recOv.Body.String())
	}
	logs := logBuf.String()
	if !strings.Contains(logs, "actor_role=admin") || strings.Contains(logs, "actor_role="+adminUser.Email) {
		t.Errorf("expected audit log to record actor_role=admin (not email %s), got:\n%s", adminUser.Email, logs)
	}
}

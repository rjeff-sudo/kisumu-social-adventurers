package admin_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/admin"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
)

func TestEditEvent_UpdatePriceFloorSlugAuditAndAuth(t *testing.T) {
	database := testutil.ConnectTestDB(t)
	ctx := context.Background()
	engine := getTestWebEngine(t)
	h := admin.NewHandler(database, engine, audit.NewService(database.Queries), nil, nil)

	mkUser := func(role, prefix string) gen.User {
		p := testutil.NextPhone()
		u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
			Email: testutil.NextEmail(prefix), PasswordHash: "hash", FullName: "Edit Tester",
			Phone: &p, Role: role, TermsAcceptedAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("create %s: %v", role, err)
		}
		return u
	}
	adminUser := mkUser("admin", "edadm")
	memberUser := mkUser("member", "edmem")

	origSlug := testutil.NextSlug("edit-ev")
	ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Original Title", Slug: origSlug, Category: "social",
		StartsAt: time.Now().Add(48 * time.Hour), LocationName: "Dunga", MeetingPoint: "Pier",
		PriceKes: 1500, Capacity: 20, Status: "published",
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	// 1. Non-admin refused on GET & POST
	protGet := auth.RequireRole("admin")(http.HandlerFunc(h.ShowEditEventForm))
	recMemGet := httptest.NewRecorder()
	protGet.ServeHTTP(recMemGet, httptest.NewRequest("GET", "/admin/events/"+ev.ID.String()+"/edit", nil).WithContext(
		context.WithValue(ctx, httpx.UserKey, &httpx.UserContext{ID: memberUser.ID, Role: "member"}),
	))
	if recMemGet.Code != http.StatusForbidden {
		t.Errorf("expected 403 for member GET edit, got %d", recMemGet.Code)
	}

	// 2. Edit works when no bookings exist (including price change), and slug stays immutable
	form := url.Values{
		"title":         {"Updated Event Title"},
		"slug":          {"attempted-new-slug"},
		"category":      {"adventure"},
		"price_kes":     {"2000"},
		"capacity":      {"25"},
		"starts_at":     {time.Now().Add(72 * time.Hour).Format("2006-01-02T15:04")},
		"location_name": {"Kit Mikayi"},
		"meeting_point": {"Main Gate"},
		"description":   {"Updated description"},
		"cover_key":     {"kit-mikayi.jpg"},
		"cover_alt":     {"Kit Mikayi rocks"},
	}
	reqEdit := httptest.NewRequest("POST", "/admin/events/"+ev.ID.String()+"/edit", strings.NewReader(form.Encode()))
	reqEdit.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recEdit := httptest.NewRecorder()
	h.UpdateEvent(recEdit, withAdminCtx(reqEdit, adminUser))
	if recEdit.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on valid edit, got %d: %s", recEdit.Code, recEdit.Body.String())
	}

	updated, err := database.Queries.GetEventByID(ctx, ev.ID)
	if err != nil {
		t.Fatalf("reload event: %v", err)
	}
	if updated.Title != "Updated Event Title" || updated.PriceKes != 2000 || updated.Capacity != 25 || updated.Slug != origSlug {
		t.Errorf("unexpected updated event: title=%q price=%d cap=%d slug=%q (want %q)", updated.Title, updated.PriceKes, updated.Capacity, updated.Slug, origSlug)
	}

	// Audit log entry written with before/after
	var auditCnt int
	if err := database.Pool.QueryRow(ctx, "SELECT count(*) FROM audit_log WHERE action = 'update_event' AND entity_id = $1", origSlug).Scan(&auditCnt); err != nil || auditCnt != 1 {
		t.Errorf("expected 1 update_event audit entry for %s, got %d (err=%v)", origSlug, auditCnt, err)
	}

	// 3. Seed a confirmed booking holding 5 slots -> price change refused, capacity < 5 refused
	ref := testutil.NextBookingRef()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: ref, UserID: memberUser.ID, EventID: ev.ID, Seats: 5,
		UnitPriceKes: 2000, TotalKes: 10000,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: memberUser.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}
	if _, err := database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID: bkg.ID, Status: "confirmed", PaidKes: 10000,
	}); err != nil {
		t.Fatalf("confirm booking: %v", err)
	}
	if _, err := database.Queries.HoldSeats(ctx, gen.HoldSeatsParams{ID: ev.ID, SeatsHeld: 5}); err != nil {
		t.Fatalf("hold 5 seats: %v", err)
	}

	// GET edit form shows starts_at warning & price notice
	recForm := httptest.NewRecorder()
	h.ShowEditEventForm(recForm, withAdminCtx(httptest.NewRequest("GET", "/admin/events/"+ev.ID.String()+"/edit", nil), adminUser))
	if recForm.Code != http.StatusOK || !strings.Contains(recForm.Body.String(), "Price cannot be changed after bookings exist") || !strings.Contains(recForm.Body.String(), "Warning: bookings exist") {
		t.Errorf("edit form should show price lock and starts_at warning when bookings exist")
	}

	// Price change refused
	form.Set("price_kes", "2500")
	reqPrice := httptest.NewRequest("POST", "/admin/events/"+ev.ID.String()+"/edit", strings.NewReader(form.Encode()))
	reqPrice.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recPrice := httptest.NewRecorder()
	h.UpdateEvent(recPrice, withAdminCtx(reqPrice, adminUser))
	if recPrice.Code != http.StatusBadRequest || !strings.Contains(recPrice.Body.String(), "Price cannot be changed after bookings exist. Contact support.") {
		t.Errorf("expected 400 price refusal, got %d: %s", recPrice.Code, recPrice.Body.String())
	}

	// Capacity below 5 refused
	form.Set("price_kes", "2000")
	form.Set("capacity", "4")
	reqCap := httptest.NewRequest("POST", "/admin/events/"+ev.ID.String()+"/edit", strings.NewReader(form.Encode()))
	reqCap.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recCap := httptest.NewRecorder()
	h.UpdateEvent(recCap, withAdminCtx(reqCap, adminUser))
	if recCap.Code != http.StatusBadRequest || !strings.Contains(recCap.Body.String(), "Capacity cannot be less than slots currently held or booked") {
		t.Errorf("expected 400 capacity floor refusal, got %d: %s", recCap.Code, recCap.Body.String())
	}

	// Admin Events tab links to /admin/events/{id}/edit
	recList := httptest.NewRecorder()
	h.ListEvents(recList, withAdminCtx(httptest.NewRequest("GET", "/admin/events", nil), adminUser))
	if !strings.Contains(recList.Body.String(), "/admin/events/"+ev.ID.String()+"/edit") {
		t.Errorf("admin events list missing Edit link for %s", ev.ID)
	}
}

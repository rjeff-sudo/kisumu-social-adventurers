package admin_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/admin"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
)

func withAdminCtx(req *http.Request, u gen.User) *http.Request {
	return req.WithContext(context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    u.ID,
		Role:  "admin",
		Email: u.Email,
	}))
}

func TestAdminTabs_AttentionLinkAndBadgeCount(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()
	engine := getTestWebEngine(t)
	adminUser := createTestAdminUser(ctx, t, database)
	h := admin.NewHandler(database, engine, nil, nil, nil)

	// Start with a clean attention queue + add a failed notification (must NOT count!)
	if _, err := database.Pool.Exec(ctx, "TRUNCATE events, bookings, notifications CASCADE"); err != nil {
		t.Fatalf("clean tables: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `INSERT INTO notifications (kind, channel, to_address, payload, status, dedupe_key) VALUES ('booking_confirmed', 'email', 'fail@example.com', '{}'::jsonb, 'failed', $1)`, fmt.Sprintf("test-fail-notif-%d", time.Now().UnixNano())); err != nil {
		t.Fatalf("insert failed notification: %v", err)
	}

	pages := []struct {
		name string
		fn   http.HandlerFunc
		path string
	}{
		{"overview", h.Dashboard, "/admin"},
		{"events", h.ListEvents, "/admin/events"},
		{"bookings", h.ListBookings, "/admin/bookings"},
		{"reserved", h.ListReservedBookings, "/admin/reserved"},
		{"payments", h.ListPayments, "/admin/payments"},
		{"attention", h.ListAttentionQueue, "/admin/attention"},
	}

	// 1. At count 0 (even with a failed notification): href="/admin/attention" is on every page, no red badge
	for _, tc := range pages {
		rec := httptest.NewRecorder()
		tc.fn(rec, withAdminCtx(httptest.NewRequest("GET", tc.path, nil), adminUser))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s returned %d: %s", tc.name, rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if !strings.Contains(body, `href="/admin/attention"`) {
			t.Errorf("%s missing href=\"/admin/attention\"", tc.name)
		}
		if strings.Contains(body, "bg-rose-600 text-white") {
			t.Errorf("%s should not render red attention badge when count is 0", tc.name)
		}
		noScripts := regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>`).ReplaceAllString(body, " ")
		visible := regexp.MustCompile(`<[^>]+>`).ReplaceAllString(noScripts, " ")
		if m := regexp.MustCompile(`(?i)\bseats?\b`).FindString(visible); m != "" {
			t.Errorf("admin page %s visible text still contains %q", tc.name, m)
		}
	}

	// 2. Add 1 flagged payment + 1 forfeited booking -> attention count = 2 (failed notification still excluded)
	ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Attention Badge Event", Slug: testutil.NextSlug("att-badge"), Category: "social",
		StartsAt: time.Now().Add(48 * time.Hour), PriceKes: 1500, Capacity: 20, Status: "published",
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: testutil.NextBookingRef(), UserID: adminUser.ID, EventID: ev.ID, Seats: 1,
		UnitPriceKes: 1500, TotalKes: 1500,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: adminUser.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}
	if _, err := database.Queries.UpdateBookingStatus(ctx, gen.UpdateBookingStatusParams{
		ID: bkg.ID, Status: "forfeited",
	}); err != nil {
		t.Fatalf("forfeit booking: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `INSERT INTO payments (booking_id, phone, amount_kes, status, flagged_reason) VALUES ($1, '254712345678', 1500, 'flagged', 'late_callback')`, bkg.ID); err != nil {
		t.Fatalf("insert flagged payment: %v", err)
	}

	rec := httptest.NewRecorder()
	h.ListBookings(rec, withAdminCtx(httptest.NewRequest("GET", "/admin/bookings", nil), adminUser))
	body := rec.Body.String()
	if !strings.Contains(body, `bg-rose-600 text-white">2</span>`) {
		t.Errorf("expected attention badge count 2 on bookings page, got body snippet without badge")
	}
}

func TestAdminBookings_ColumnsRefundButtonSearchFilterPaging(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()
	engine := getTestWebEngine(t)
	adminUser := createTestAdminUser(ctx, t, database)
	h := admin.NewHandler(database, engine, nil, nil, nil)

	if _, err := database.Pool.Exec(ctx, "TRUNCATE bookings CASCADE"); err != nil {
		t.Fatalf("clean tables: %v", err)
	}

	ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Admin Bookings Event", Slug: testutil.NextSlug("adm-bkg"), Category: "social",
		StartsAt: time.Now().Add(48 * time.Hour), PriceKes: 2000, Capacity: 200, Status: "published",
		AllowInstalments: true,
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	phone := testutil.NextPhone()
	memberEmail := testutil.NextEmail("alice.search")
	member, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: memberEmail, PasswordHash: "hash", FullName: "Alice Searchable",
		Phone: &phone, Role: "member", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create member: %v", err)
	}

	makeBooking := func(u gen.User, ref, status string, paidKes int32) gen.Booking {
		b, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
			Reference: ref, UserID: u.ID, EventID: ev.ID, Seats: 1,
			UnitPriceKes: 2000, TotalKes: 2000,
			ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
			Plan:      "instalment", TermsVersion: u.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		})
		if err != nil {
			t.Fatalf("create booking %s: %v", ref, err)
		}
		if paidKes > 0 {
			b, err = database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
				ID: b.ID, Status: status, PaidKes: paidKes,
			})
		} else if status != "pending_payment" {
			b, err = database.Queries.UpdateBookingStatus(ctx, gen.UpdateBookingStatusParams{
				ID: b.ID, Status: status,
			})
		}
		if err != nil {
			t.Fatalf("update booking %s: %v", ref, err)
		}
		return b
	}

	bConfirmed := makeBooking(member, testutil.NextBookingRef(), "confirmed", 2000)
	bReserved := makeBooking(member, testutil.NextBookingRef(), "reserved", 1000)
	bZeroPaid := makeBooking(member, testutil.NextBookingRef(), "confirmed", 0)
	bExpired := makeBooking(member, testutil.NextBookingRef(), "expired", 500)
	bCancelled := makeBooking(member, testutil.NextBookingRef(), "cancelled", 500)
	bPending := makeBooking(member, testutil.NextBookingRef(), "pending_payment", 0)

	// 1. Refund & Void button visibility + Paid/Balance columns + confirmation attrs
	rec := httptest.NewRecorder()
	h.ListBookings(rec, withAdminCtx(httptest.NewRequest("GET", "/admin/bookings", nil), adminUser))
	if rec.Code != http.StatusOK {
		t.Fatalf("ListBookings returned %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"Paid KES", "Balance KES", "KES 1,000", fmt.Sprintf(`action="/admin/bookings/%s/refund-void"`, bConfirmed.ID), fmt.Sprintf(`action="/admin/bookings/%s/refund-void"`, bReserved.ID), fmt.Sprintf(`data-ref="%s"`, bConfirmed.Reference), `data-member="Alice Searchable"`, `data-paid="2,000"`} {
		if !strings.Contains(body, want) {
			t.Errorf("bookings page missing %q", want)
		}
	}
	for _, noBtn := range []gen.Booking{bZeroPaid, bExpired, bCancelled, bPending} {
		if strings.Contains(body, fmt.Sprintf(`action="/admin/bookings/%s/refund-void"`, noBtn.ID)) {
			t.Errorf("bookings page must NOT show Refund & Void for %s (status=%s paid=%d)", noBtn.Reference, noBtn.Status, noBtn.PaidKes)
		}
	}

	// 2. Search by ref, email, and name
	for _, q := range []string{bReserved.Reference, memberEmail, "Alice Searchable"} {
		recQ := httptest.NewRecorder()
		h.ListBookings(recQ, withAdminCtx(httptest.NewRequest("GET", "/admin/bookings?q="+strings.ReplaceAll(q, " ", "+"), nil), adminUser))
		if !strings.Contains(recQ.Body.String(), bReserved.Reference) {
			t.Errorf("search q=%q did not return %s", q, bReserved.Reference)
		}
	}

	// 3. Status filter
	recSt := httptest.NewRecorder()
	h.ListBookings(recSt, withAdminCtx(httptest.NewRequest("GET", "/admin/bookings?status=expired", nil), adminUser))
	stBody := recSt.Body.String()
	if !strings.Contains(stBody, bExpired.Reference) || strings.Contains(stBody, bConfirmed.Reference) {
		t.Errorf("status=expired filter did not isolate %s", bExpired.Reference)
	}

	// 4. Paging (create 50 more bookings so total = 56 -> page 1 has 50, page 2 has 6)
	for i := 0; i < 50; i++ {
		makeBooking(adminUser, testutil.NextBookingRef(), "expired", 0)
	}
	recP1 := httptest.NewRecorder()
	h.ListBookings(recP1, withAdminCtx(httptest.NewRequest("GET", "/admin/bookings?page=1", nil), adminUser))
	if !strings.Contains(recP1.Body.String(), "page=2") {
		t.Errorf("expected Next link to page=2 on page 1")
	}
	recP2 := httptest.NewRecorder()
	h.ListBookings(recP2, withAdminCtx(httptest.NewRequest("GET", "/admin/bookings?page=2", nil), adminUser))
	p2Body := recP2.Body.String()
	if !strings.Contains(p2Body, bConfirmed.Reference) || !strings.Contains(p2Body, "page=1") {
		t.Errorf("expected oldest booking %s and Previous link on page 2", bConfirmed.Reference)
	}
}

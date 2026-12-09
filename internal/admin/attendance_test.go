package admin_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/admin"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
)

func TestAdminAttendance_CountsFiltersAuthAndIsolation(t *testing.T) {
	database := testutil.ConnectTestDB(t)
	ctx := context.Background()
	engine := getTestWebEngine(t)
	h := admin.NewHandler(database, engine, audit.NewService(database.Queries), nil, nil)

	mkUser := func(role, name, prefix string) gen.User {
		p := testutil.NextPhone()
		u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
			Email: testutil.NextEmail(prefix), PasswordHash: "hash", FullName: name,
			Phone: &p, Role: role, TermsAcceptedAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("create %s: %v", role, err)
		}
		return u
	}

	adminUser := mkUser("admin", "Admin Boss", "attadm")
	staffUser := mkUser("staff", "Grace Scanner", "attstf")
	alice := mkUser("member", "Alice Scanned", "attalc")
	bob := mkUser("member", "Bob Unscanned", "attbob")

	ev1, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Attendance Event 1", Slug: testutil.NextSlug("att-ev1"), Category: "social",
		StartsAt: time.Now().Add(24 * time.Hour), LocationName: "Dunga", MeetingPoint: "Pier",
		PriceKes: 1500, Capacity: 10, Status: "published",
	})
	if err != nil {
		t.Fatalf("create ev1: %v", err)
	}
	ev2, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Other Event 2", Slug: testutil.NextSlug("att-ev2"), Category: "social",
		StartsAt: time.Now().Add(24 * time.Hour), LocationName: "Dunga", MeetingPoint: "Pier",
		PriceKes: 1500, Capacity: 10, Status: "published",
	})
	if err != nil {
		t.Fatalf("create ev2: %v", err)
	}

	seedConfirmed := func(u gen.User, ev gen.Event, seats int16, checkInSeat1 bool) string {
		ref := testutil.NextBookingRef()
		bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
			Reference: ref, UserID: u.ID, EventID: ev.ID, Seats: seats,
			UnitPriceKes: 1500, TotalKes: int32(seats) * 1500,
			ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
			Plan:      "full", TermsVersion: u.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		})
		if err != nil {
			t.Fatalf("create booking: %v", err)
		}
		if _, err := database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
			ID: bkg.ID, Status: "confirmed", PaidKes: int32(seats) * 1500,
		}); err != nil {
			t.Fatalf("confirm booking: %v", err)
		}
		for s := int16(1); s <= seats; s++ {
			tk, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{
				BookingID: bkg.ID, SeatNo: s, Code: fmt.Sprintf("KSA1:ATTD%03d%020d", s, time.Now().UnixNano()),
			})
			if err != nil {
				t.Fatalf("create ticket: %v", err)
			}
			if checkInSeat1 && s == 1 {
				if _, err := database.Pool.Exec(ctx, "UPDATE tickets SET checked_in_at = NOW(), checked_in_by = $1 WHERE id = $2", staffUser.ID, tk.ID); err != nil {
					t.Fatalf("check in ticket: %v", err)
				}
			}
		}
		return ref
	}

	aliceRef := seedConfirmed(alice, ev1, 2, true) // 2 booked, 1 scanned, 1 not scanned
	bobRef := seedConfirmed(bob, ev1, 1, false)   // 1 booked, 0 scanned, 1 not scanned
	otherRef := seedConfirmed(alice, ev2, 1, false)

	// Unconfirmed booking (held unpaid) on ev1 -> must NOT count as booked
	unconfRef := testutil.NextBookingRef()
	if _, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference: unconfRef, UserID: bob.ID, EventID: ev1.ID, Seats: 2,
		UnitPriceKes: 1500, TotalKes: 3000,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		Plan:      "full", TermsVersion: bob.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	}); err != nil {
		t.Fatalf("create unconfirmed booking: %v", err)
	}

	// 1. Non-admin refused (member and staff get 403)
	for _, nonAdmin := range []gen.User{alice, staffUser} {
		req := httptest.NewRequest("GET", "/admin/events/"+ev1.ID.String()+"/attendance", nil)
		req = req.WithContext(context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
			ID: nonAdmin.ID, Role: nonAdmin.Role, Email: nonAdmin.Email,
		}))
		rec := httptest.NewRecorder()
		h.ShowEventAttendance(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("expected 403 for role %s, got %d", nonAdmin.Role, rec.Code)
		}
	}

	// 2. All tab: summary counts, isolation, no full phone/email
	recAll := httptest.NewRecorder()
	h.ShowEventAttendance(recAll, withAdminCtx(httptest.NewRequest("GET", "/admin/events/"+ev1.ID.String()+"/attendance", nil), adminUser))
	if recAll.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", recAll.Code, recAll.Body.String())
	}
	bodyAll := recAll.Body.String()
	for _, want := range []string{
		"Booked 3 / Capacity 10 slots",
		"Scanned 1",
		"Not yet scanned 2",
		"Held (unpaid)",
		"2 slots",
		"Alice Scanned",
		"Slot 1 of 2",
		aliceRef + "-1",
		"Bob Unscanned",
		bobRef + "-1",
		"by Grace",
		"Not yet scanned",
	} {
		if !strings.Contains(bodyAll, want) {
			t.Errorf("attendance page missing %q", want)
		}
	}
	for _, forbid := range []string{otherRef, unconfRef, *alice.Phone, alice.Email, *bob.Phone, bob.Email} {
		if strings.Contains(bodyAll, forbid) {
			t.Errorf("attendance page must not contain %q", forbid)
		}
	}

	// 3. Scanned filter
	recScanned := httptest.NewRecorder()
	h.ShowEventAttendance(recScanned, withAdminCtx(httptest.NewRequest("GET", "/admin/events/"+ev1.ID.String()+"/attendance?show=scanned", nil), adminUser))
	if !strings.Contains(recScanned.Body.String(), aliceRef+"-1") || strings.Contains(recScanned.Body.String(), bobRef) {
		t.Errorf("scanned filter should show alice-1 and exclude bob")
	}

	// 4. Not yet scanned filter + search query
	recNotScanned := httptest.NewRecorder()
	h.ShowEventAttendance(recNotScanned, withAdminCtx(httptest.NewRequest("GET", "/admin/events/"+ev1.ID.String()+"/attendance?show=not_scanned&q=Bob", nil), adminUser))
	if !strings.Contains(recNotScanned.Body.String(), bobRef) || strings.Contains(recNotScanned.Body.String(), aliceRef) {
		t.Errorf("not_scanned+q=Bob filter should show only Bob")
	}

	// 5. Dashboard Overview has Scanned column & attendance link; Events tab has Attendance link
	recDash := httptest.NewRecorder()
	h.Dashboard(recDash, withAdminCtx(httptest.NewRequest("GET", "/admin", nil), adminUser))
	dashBody := recDash.Body.String()
	if !strings.Contains(dashBody, "/admin/events/"+ev1.ID.String()+"/attendance") || !strings.Contains(dashBody, "1 / 3") {
		t.Errorf("dashboard should link to attendance and show 1 / 3 scanned")
	}
	recEvs := httptest.NewRecorder()
	h.ListEvents(recEvs, withAdminCtx(httptest.NewRequest("GET", "/admin/events", nil), adminUser))
	if !strings.Contains(recEvs.Body.String(), "/admin/events/"+ev1.ID.String()+"/attendance") {
		t.Errorf("admin events list should link to attendance")
	}
}

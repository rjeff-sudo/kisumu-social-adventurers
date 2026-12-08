package db_test

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
)

func TestMain(m *testing.M) {
	os.Exit(testutil.RunTestMain(m, "db"))
}

func TestResetTestDataScript(t *testing.T) {
	database := testutil.ConnectTestDB(t)
	ctx := context.Background()

	// Locate scripts/reset_test_data.sql relative to repo root.
	scriptPath, err := filepath.Abs(filepath.Join("..", "..", "scripts", "reset_test_data.sql"))
	if err != nil {
		t.Fatalf("resolve script path: %v", err)
	}

	rawDSN := database.Pool.Config().ConnString()
	parsedDSN, err := url.Parse(rawDSN)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	q := parsedDSN.Query()
	searchPath := q.Get("search_path")
	q.Del("search_path")
	parsedDSN.RawQuery = q.Encode()
	psqlDSN := parsedDSN.String()

	runPsql := func(vars ...string) (string, error) {
		args := []string{psqlDSN, "-v", "ON_ERROR_STOP=1"}
		for _, v := range vars {
			args = append(args, "-v", v)
		}
		args = append(args, "-f", scriptPath)
		cmd := exec.CommandContext(ctx, "psql", args...)
		if searchPath != "" {
			cmd.Env = append(os.Environ(), "PGOPTIONS=-csearch_path="+searchPath)
		}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	// Seed kept accounts (admin, staff, member)
	mkUser := func(role, name, prefix string) gen.User {
		p := testutil.NextPhone()
		u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
			Email:           testutil.NextEmail(prefix),
			PasswordHash:    "hash",
			FullName:        name,
			Phone:           &p,
			Role:            role,
			TermsAcceptedAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("create %s: %v", role, err)
		}
		return u
	}
	adminUser := mkUser("admin", "Reset Admin", "rstadm")
	staffUser := mkUser("staff", "Reset Staff", "rststf")
	memberUser := mkUser("member", "Reset Member", "rstmem")

	// Seed kept setting, lodge, global promo code, standalone album/photo, audit_log, and verify_email notification
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO settings (key, value, updated_by)
		VALUES ('reset_test_flag', '"keep_me"', $1)
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value
	`, adminUser.ID); err != nil {
		t.Fatalf("seed setting: %v", err)
	}

	lodgeSlug := testutil.NextSlug("lodge-keep")
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO lodges (slug, name, location, description, price_from_kes, is_active)
		VALUES ($1, 'Keep Lodge', 'Kisumu', 'Kept lodge description', 5000, true)
	`, lodgeSlug); err != nil {
		t.Fatalf("seed lodge: %v", err)
	}

	promoCode := fmt.Sprintf("KEEP%s", testutil.NextBookingRef()[4:])
	var promoID uuid.UUID
	if err := database.Pool.QueryRow(ctx, `
		INSERT INTO promo_codes (code, kind, value, event_id, used_count, created_by)
		VALUES ($1, 'fixed', 500, NULL, 3, $2)
		RETURNING id
	`, promoCode, adminUser.ID).Scan(&promoID); err != nil {
		t.Fatalf("seed promo_code: %v", err)
	}

	var standaloneAlbumID uuid.UUID
	if err := database.Pool.QueryRow(ctx, `
		INSERT INTO albums (slug, title, album_date, event_id)
		VALUES ($1, 'Standalone Album', CURRENT_DATE, NULL)
		RETURNING id
	`, testutil.NextSlug("keep-album")).Scan(&standaloneAlbumID); err != nil {
		t.Fatalf("seed standalone album: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO photos (album_id, file_key, width, height, uploaded_by)
		VALUES ($1, $2, 800, 600, $3)
	`, standaloneAlbumID, testutil.NextSlug("keep-photo"), adminUser.ID); err != nil {
		t.Fatalf("seed standalone photo: %v", err)
	}

	auditEntityID := "reset-" + uuid.NewString()
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO audit_log (actor_id, actor_role, action, entity, entity_id)
		VALUES ($1, 'admin', 'reset_test_seed', 'setting', $2)
	`, adminUser.ID, auditEntityID); err != nil {
		t.Fatalf("seed audit_log: %v", err)
	}

	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO notifications (kind, channel, user_id, to_address, payload, dedupe_key)
		VALUES ('verify_email', 'email', $1, $2, '{}', $3)
	`, memberUser.ID, memberUser.Email, "verify_email:"+uuid.NewString()); err != nil {
		t.Fatalf("seed verify_email notification: %v", err)
	}

	// Seed sandbox data to be wiped: event, event_staff, event album/photo, confirmed booking, tickets,
	// succeeded payment, flagged payment, payment_events, mpesa_callbacks, refund, credit + credit_use,
	// booking notification, stk_push_attempts, rate_limit_events.
	ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        "Sandbox Event",
		Slug:         testutil.NextSlug("sandbox-ev"),
		Category:     "social",
		StartsAt:     time.Now().Add(48 * time.Hour),
		LocationName: "Dunga",
		MeetingPoint: "Pier",
		PriceKes:     1500,
		Capacity:     20,
		Status:       "published",
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}
	if err := database.Queries.AssignEventStaff(ctx, gen.AssignEventStaffParams{EventID: ev.ID, UserID: staffUser.ID}); err != nil {
		t.Fatalf("assign event_staff: %v", err)
	}

	var evAlbumID uuid.UUID
	if err := database.Pool.QueryRow(ctx, `
		INSERT INTO albums (slug, title, album_date, event_id)
		VALUES ($1, 'Event Album', CURRENT_DATE, $2)
		RETURNING id
	`, testutil.NextSlug("wipe-album"), ev.ID).Scan(&evAlbumID); err != nil {
		t.Fatalf("seed event album: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO photos (album_id, file_key, width, height, uploaded_by)
		VALUES ($1, $2, 800, 600, $3)
	`, evAlbumID, testutil.NextSlug("wipe-photo"), adminUser.ID); err != nil {
		t.Fatalf("seed event photo: %v", err)
	}

	ref := testutil.NextBookingRef()
	bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
		Reference:       ref,
		UserID:          memberUser.ID,
		EventID:         ev.ID,
		Seats:           2,
		UnitPriceKes:    1500,
		TotalKes:        3000,
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
		Plan:            "full",
		TermsVersion:    memberUser.TermsVersion,
		TermsAcceptedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}
	if _, err := database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
		ID: bkg.ID, Status: "confirmed", PaidKes: 3000,
	}); err != nil {
		t.Fatalf("confirm booking: %v", err)
	}
	for s := int16(1); s <= 2; s++ {
		if _, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{
			BookingID: bkg.ID, SeatNo: s, Code: fmt.Sprintf("KSA1:RST%04d%020d", s, time.Now().UnixNano()),
		}); err != nil {
			t.Fatalf("create ticket: %v", err)
		}
	}

	var succeededPayID, flaggedPayID uuid.UUID
	if err := database.Pool.QueryRow(ctx, `
		INSERT INTO payments (booking_id, phone, amount_kes, status, checkout_request_id, mpesa_receipt)
		VALUES ($1, $2, 3000, 'succeeded', $3, $4)
		RETURNING id
	`, bkg.ID, *memberUser.Phone, "ws_CO_"+uuid.NewString(), testutil.NextReceipt10()).Scan(&succeededPayID); err != nil {
		t.Fatalf("seed succeeded payment: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `
		INSERT INTO payments (booking_id, phone, amount_kes, status, checkout_request_id, flagged_reason)
		VALUES ($1, $2, 3000, 'flagged', $3, 'test_flag')
		RETURNING id
	`, bkg.ID, *memberUser.Phone, "ws_CO_"+uuid.NewString()).Scan(&flaggedPayID); err != nil {
		t.Fatalf("seed flagged payment: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO payment_events (payment_id, to_status, source, detail, created_by)
		VALUES ($1, 'succeeded', 'callback', '{}', $2)
	`, succeededPayID, adminUser.ID); err != nil {
		t.Fatalf("seed payment_events: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO mpesa_callbacks (checkout_request_id, payload, process_result)
		VALUES ($1, '{}', 'applied')
	`, "ws_CO_cb_"+uuid.NewString()); err != nil {
		t.Fatalf("seed mpesa_callbacks: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO refunds (booking_id, payment_id, amount_kes, kind, status, reason, method, recorded_by)
		VALUES ($1, $2, 1500, 'cash', 'due', 'test refund', 'mpesa_manual', $3)
	`, bkg.ID, succeededPayID, adminUser.ID); err != nil {
		t.Fatalf("seed refund: %v", err)
	}
	var creditID uuid.UUID
	if err := database.Pool.QueryRow(ctx, `
		INSERT INTO credits (user_id, source_booking_id, amount_kes, remaining_kes, expires_at)
		VALUES ($1, $2, 500, 0, NOW() + interval '30 days')
		RETURNING id
	`, memberUser.ID, bkg.ID).Scan(&creditID); err != nil {
		t.Fatalf("seed credit: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO credit_uses (credit_id, booking_id, amount_kes)
		VALUES ($1, $2, 500)
	`, creditID, bkg.ID); err != nil {
		t.Fatalf("seed credit_uses: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO notifications (kind, channel, user_id, to_address, payload, dedupe_key)
		VALUES ('booking_confirmed', 'email', $1, $2, $3::jsonb, $4)
	`, memberUser.ID, memberUser.Email, fmt.Sprintf(`{"booking_id":"%s"}`, bkg.ID), "booking_confirmed:"+bkg.ID.String()); err != nil {
		t.Fatalf("seed booking notification: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO stk_push_attempts (booking_id, user_id, phone)
		VALUES ($1, $2, $3)
	`, bkg.ID, memberUser.ID, *memberUser.Phone); err != nil {
		t.Fatalf("seed stk_push_attempts: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO rate_limit_events (bucket, key)
		VALUES ('login', 'test-key')
	`); err != nil {
		t.Fatalf("seed rate_limit_events: %v", err)
	}

	countQuery := func(sql string) int {
		var n int
		if err := database.Pool.QueryRow(ctx, sql).Scan(&n); err != nil {
			t.Fatalf("count %q: %v", sql, err)
		}
		return n
	}

	nairobi := time.FixedZone("EAT", 3*3600)
	futureCutoff := time.Now().In(nairobi).Add(10 * time.Minute).Format("2006-01-02 15:04-07")
	// Format as +03 as documented in the prompt
	futureCutoff = strings.ReplaceAll(futureCutoff, "+03", "+03")
	if strings.HasSuffix(futureCutoff, ":00") {
		futureCutoff = strings.TrimSuffix(futureCutoff, ":00")
	}
	pastCutoff := time.Now().In(nairobi).Add(-1 * time.Hour).Format("2006-01-02 15:04") + "+03"

	// 1. Abort cases: missing confirm, wrong confirm, missing cutoff, newer booking/payment than cutoff
	abortCases := []struct {
		name        string
		vars        []string
		wantMessage string
	}{
		{"missing_confirm", []string{"cutoff=" + futureCutoff}, "confirm=WIPE-SANDBOX-DATA"},
		{"wrong_confirm", []string{"confirm=WRONG", "cutoff=" + futureCutoff}, "confirm=WIPE-SANDBOX-DATA"},
		{"missing_cutoff", []string{"confirm=WIPE-SANDBOX-DATA"}, "cutoff="},
		{"newer_than_cutoff", []string{"confirm=WIPE-SANDBOX-DATA", "cutoff=" + pastCutoff, "do_commit=1"}, "created after cutoff"},
	}
	for _, tc := range abortCases {
		t.Run("Abort_"+tc.name, func(t *testing.T) {
			out, err := runPsql(tc.vars...)
			if err == nil {
				t.Fatalf("expected psql to abort for %s, output:\n%s", tc.name, out)
			}
			if !strings.Contains(out, tc.wantMessage) {
				t.Fatalf("expected abort output for %s to contain %q, got:\n%s", tc.name, tc.wantMessage, out)
			}
			if countQuery("SELECT count(*) FROM bookings") == 0 {
				t.Fatalf("bookings should be untouched after abort %s", tc.name)
			}
		})
	}

	// 2. Dry-run mode (default do_commit=0): nothing changed
	dryOut, err := runPsql("confirm=WIPE-SANDBOX-DATA", "cutoff="+futureCutoff)
	if err != nil {
		t.Fatalf("dry run failed: %v\n%s", err, dryOut)
	}
	if !strings.Contains(dryOut, "DRY RUN ONLY: ROLLED BACK") {
		t.Errorf("expected dry run notice in output:\n%s", dryOut)
	}
	if countQuery("SELECT count(*) FROM bookings") == 0 || countQuery("SELECT count(*) FROM tickets") == 0 || countQuery("SELECT count(*) FROM payments") == 0 {
		t.Fatalf("dry run must not delete any rows")
	}

	// 3. Commit mode (do_commit=1): wipe tables empty, kept tables untouched
	commitOut, err := runPsql("confirm=WIPE-SANDBOX-DATA", "cutoff="+futureCutoff, "do_commit=1")
	if err != nil {
		t.Fatalf("commit run failed: %v\n%s", err, commitOut)
	}
	if !strings.Contains(commitOut, "COMMITTED sandbox data reset.") {
		t.Errorf("expected commit notice in output:\n%s", commitOut)
	}

	wipeTables := []string{
		"tickets", "credit_uses", "credits", "refunds", "payment_issues",
		"payment_events", "mpesa_callbacks", "stk_push_attempts", "payments",
		"bookings", "event_staff", "events", "rate_limit_events",
	}
	for _, tbl := range wipeTables {
		if n := countQuery("SELECT count(*) FROM " + tbl); n != 0 {
			t.Errorf("expected wiped table %s to have 0 rows, got %d", tbl, n)
		}
	}
	if n := countQuery("SELECT count(*) FROM albums WHERE event_id IS NOT NULL"); n != 0 {
		t.Errorf("expected 0 event-linked albums, got %d", n)
	}
	if n := countQuery("SELECT count(*) FROM photos WHERE album_id = '" + evAlbumID.String() + "'"); n != 0 {
		t.Errorf("expected 0 event-linked photos, got %d", n)
	}
	if n := countQuery("SELECT count(*) FROM notifications WHERE kind = 'booking_confirmed'"); n != 0 {
		t.Errorf("expected 0 booking_confirmed notifications, got %d", n)
	}

	// Kept tables untouched
	if n := countQuery("SELECT count(*) FROM users WHERE id IN ('" + adminUser.ID.String() + "','" + staffUser.ID.String() + "','" + memberUser.ID.String() + "')"); n != 3 {
		t.Errorf("expected all 3 users kept, got %d", n)
	}
	if n := countQuery("SELECT count(*) FROM settings WHERE key = 'reset_test_flag'"); n != 1 {
		t.Errorf("expected kept setting, got %d", n)
	}
	if n := countQuery("SELECT count(*) FROM lodges WHERE slug = '" + lodgeSlug + "'"); n != 1 {
		t.Errorf("expected kept lodge, got %d", n)
	}
	if n := countQuery("SELECT count(*) FROM albums WHERE id = '" + standaloneAlbumID.String() + "'"); n != 1 {
		t.Errorf("expected kept standalone album, got %d", n)
	}
	if n := countQuery("SELECT count(*) FROM photos WHERE album_id = '" + standaloneAlbumID.String() + "'"); n != 1 {
		t.Errorf("expected kept standalone photo, got %d", n)
	}
	if n := countQuery("SELECT count(*) FROM notifications WHERE kind = 'verify_email'"); n == 0 {
		t.Errorf("expected kept verify_email notification")
	}
	if n := countQuery("SELECT count(*) FROM audit_log WHERE entity_id = '" + auditEntityID + "'"); n != 1 {
		t.Errorf("expected kept audit_log entry, got %d", n)
	}
	var usedCount int
	if err := database.Pool.QueryRow(ctx, "SELECT used_count FROM promo_codes WHERE id = $1", promoID).Scan(&usedCount); err != nil {
		t.Fatalf("query kept promo_code: %v", err)
	}
	if usedCount != 0 {
		t.Errorf("expected kept promo_code used_count reset to 0, got %d", usedCount)
	}
}

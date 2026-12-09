package jobs_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/jobs"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/notify"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
)

type capturedEmail struct {
	To      string
	Subject string
	HTML    string
	Text    string
}

type fakeReminderEmailSender struct {
	mu   sync.Mutex
	sent []capturedEmail
}

func (f *fakeReminderEmailSender) SendEmail(_ context.Context, n gen.Notification) error {
	var p map[string]any
	if err := json.Unmarshal(n.Payload, &p); err != nil {
		return err
	}
	sub, txt, htmlBody, err := notify.RenderEventReminderEmailForPreview(p)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, capturedEmail{To: n.ToAddress, Subject: sub, HTML: htmlBody, Text: txt})
	return nil
}

func TestEventReminderJob_WindowDedupeEscapingAndExclusions(t *testing.T) {
	database := testutil.ConnectTestDB(t)
	ctx := context.Background()

	cfg := &config.Config{
		AppEnv:     "development",
		AppBaseURL: "https://kisumusocialadventures.co.ke",
	}
	notifySvc := notify.NewService(database.Queries, cfg)
	fakeSender := &fakeReminderEmailSender{}
	notifySvc.SetEmailSender(fakeSender)

	auditSvc := audit.NewService(database.Queries)
	darajaSrv := httptest.NewServer(http.NotFoundHandler())
	defer darajaSrv.Close()
	daraja := payments.NewDarajaClient(cfg)
	daraja.SetBaseURL(darajaSrv.URL)
	proc := payments.NewProcessor(cfg, database, auditSvc, notifySvc)

	wm := jobs.NewWorkerManager(database, daraja, proc, auditSvc, notifySvc, nil)

	// Base clock: 2026-12-20 12:00 EAT
	loc, _ := time.LoadLocation("Africa/Nairobi")
	baseNow := time.Date(2026, 12, 20, 12, 0, 0, 0, loc)

	mkUser := func(name, prefix string) gen.User {
		p := testutil.NextPhone()
		u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
			Email: testutil.NextEmail(prefix), PasswordHash: "hash", FullName: name,
			Phone: &p, Role: "member", TermsAcceptedAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("create user: %v", err)
		}
		return u
	}

	xssUser := mkUser(`<script>alert("xss")</script> Tester`, "remxss")
	lateUser := mkUser("Late Booker", "remlate")
	otherUser := mkUser("Other Member", "remoth")

	// Eligible event: starts in 18h (inside [24h, 2h] window at baseNow)
	evEligible, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title:        `Sunset <script>alert(1)</script> Cruise`,
		Slug:         testutil.NextSlug("rem-elig"),
		Category:     "social",
		StartsAt:     baseNow.Add(18 * time.Hour),
		LocationName: `Dunga <b>Beach</b>`,
		MeetingPoint: `Pier <img src=x>`,
		PriceKes:     1500,
		Capacity:     20,
		Status:       "published",
	})
	if err != nil {
		t.Fatalf("create eligible event: %v", err)
	}

	// Too early event: starts in 30h (outside 24h window)
	evTooEarly, _ := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Too Early Event", Slug: testutil.NextSlug("rem-early"), Category: "social",
		StartsAt: baseNow.Add(30 * time.Hour), LocationName: "Kisumu", MeetingPoint: "Gate",
		PriceKes: 1500, Capacity: 20, Status: "published",
	})
	// Cancelled, postponed, draft events in window
	evCancelled, _ := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Cancelled Event", Slug: testutil.NextSlug("rem-canc"), Category: "social",
		StartsAt: baseNow.Add(18 * time.Hour), LocationName: "Kisumu", MeetingPoint: "Gate",
		PriceKes: 1500, Capacity: 20, Status: "published",
	})
	cancReason := "Rain"
	_, _ = database.Queries.UpdateEventStatus(ctx, gen.UpdateEventStatusParams{ID: evCancelled.ID, Status: "cancelled", CancelReason: &cancReason})

	evPostponed, _ := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Postponed Event", Slug: testutil.NextSlug("rem-post"), Category: "social",
		StartsAt: baseNow.Add(18 * time.Hour), LocationName: "Kisumu", MeetingPoint: "Gate",
		PriceKes: 1500, Capacity: 20, Status: "published",
	})
	_, _ = database.Queries.UpdateEventStatus(ctx, gen.UpdateEventStatusParams{ID: evPostponed.ID, Status: "postponed"})

	evDraft, _ := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Draft Event", Slug: testutil.NextSlug("rem-drft"), Category: "social",
		StartsAt: baseNow.Add(18 * time.Hour), LocationName: "Kisumu", MeetingPoint: "Gate",
		PriceKes: 1500, Capacity: 20, Status: "draft",
	})

	seedBooking := func(u gen.User, ev gen.Event, status string, confirmedAt time.Time) string {
		ref := testutil.NextBookingRef()
		bkg, err := database.Queries.CreateBooking(ctx, gen.CreateBookingParams{
			Reference: ref, UserID: u.ID, EventID: ev.ID, Seats: 1,
			UnitPriceKes: 1500, TotalKes: 1500,
			ExpiresAt: pgtype.Timestamptz{Time: baseNow.Add(15 * time.Minute), Valid: true},
			Plan:      "full", TermsVersion: u.TermsVersion, TermsAcceptedAt: pgtype.Timestamptz{Time: baseNow, Valid: true},
		})
		if err != nil {
			t.Fatalf("create booking: %v", err)
		}
		if status == "confirmed" {
			if _, err := database.Queries.UpdateBookingPaidAndStatus(ctx, gen.UpdateBookingPaidAndStatusParams{
				ID: bkg.ID, Status: "confirmed", PaidKes: 1500,
			}); err != nil {
				t.Fatalf("confirm booking: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, "UPDATE bookings SET confirmed_at = $1 WHERE id = $2", confirmedAt, bkg.ID); err != nil {
				t.Fatalf("set confirmed_at: %v", err)
			}
			if _, err := database.Queries.CreateTicket(ctx, gen.CreateTicketParams{
				BookingID: bkg.ID, SeatNo: 1, Code: fmt.Sprintf("KSA1:REMK%03d%020d", 1, time.Now().UnixNano()),
			}); err != nil {
				t.Fatalf("create ticket: %v", err)
			}
		}
		return ref
	}

	// Eligible booking: confirmed 15h before baseNow (>= 12h)
	eligRef := seedBooking(xssUser, evEligible, "confirmed", baseNow.Add(-15*time.Hour))
	// Late booking: confirmed 2h before baseNow (< 12h -> skip)
	lateRef := seedBooking(lateUser, evEligible, "confirmed", baseNow.Add(-2*time.Hour))
	// Unconfirmed booking on eligible event
	unconfRef := seedBooking(otherUser, evEligible, "pending_payment", baseNow.Add(-15*time.Hour))
	// Too early, cancelled, postponed, draft bookings
	earlyRef := seedBooking(otherUser, evTooEarly, "confirmed", baseNow.Add(-15*time.Hour))
	cancRef := seedBooking(otherUser, evCancelled, "confirmed", baseNow.Add(-15*time.Hour))
	postRef := seedBooking(otherUser, evPostponed, "confirmed", baseNow.Add(-15*time.Hour))
	draftRef := seedBooking(otherUser, evDraft, "confirmed", baseNow.Add(-15*time.Hour))

	// 1. Before window (baseNow - 10h -> 28h before evEligible) -> queues nothing
	wm.SetNowFuncForTest(func() time.Time { return baseNow.Add(-10 * time.Hour) })
	wm.RunEventReminders(ctx)
	var cnt int
	_ = database.Pool.QueryRow(ctx, "SELECT count(*) FROM notifications WHERE dedupe_key = $1", "email:event_reminder:"+eligRef).Scan(&cnt)
	if cnt != 0 {
		t.Fatalf("expected 0 notifications before window, got %d", cnt)
	}

	// 2. Inside window (baseNow) -> queues ONLY eligRef, email only (no SMS)
	wm.SetNowFuncForTest(func() time.Time { return baseNow })
	wm.RunEventReminders(ctx)

	// 3. Second run -> queues nothing more (dedupe)
	wm.RunEventReminders(ctx)

	rows, err := database.Pool.Query(ctx, "SELECT channel, dedupe_key FROM notifications WHERE kind = 'event_reminder' AND dedupe_key = ANY($1)", []string{
		"email:event_reminder:" + eligRef,
		"email:event_reminder:" + lateRef,
		"email:event_reminder:" + unconfRef,
		"email:event_reminder:" + earlyRef,
		"email:event_reminder:" + cancRef,
		"email:event_reminder:" + postRef,
		"email:event_reminder:" + draftRef,
	})
	if err != nil {
		t.Fatalf("query notifications: %v", err)
	}
	defer rows.Close()
	var dedupes []string
	for rows.Next() {
		var ch, dk string
		_ = rows.Scan(&ch, &dk)
		if ch != "email" {
			t.Errorf("expected email channel only, got %q", ch)
		}
		dedupes = append(dedupes, dk)
	}
	if len(dedupes) != 1 || dedupes[0] != "email:event_reminder:"+eligRef {
		t.Fatalf("expected exactly [email:event_reminder:%s], got %v (excluded refs: %s %s %s %s %s %s)",
			eligRef, dedupes, lateRef, unconfRef, earlyRef, cancRef, postRef, draftRef)
	}

	// Dispatch queued notification through fake sender and verify content + HTML escaping
	var payloadBytes []byte
	var toAddr string
	if err := database.Pool.QueryRow(ctx, "SELECT to_address, payload FROM notifications WHERE dedupe_key = $1", "email:event_reminder:"+eligRef).Scan(&toAddr, &payloadBytes); err != nil {
		t.Fatalf("load notification payload: %v", err)
	}
	if err := fakeSender.SendEmail(ctx, gen.Notification{ToAddress: toAddr, Payload: payloadBytes}); err != nil {
		t.Fatalf("fakeSender.SendEmail failed: %v", err)
	}
	fakeSender.mu.Lock()
	defer fakeSender.mu.Unlock()
	if len(fakeSender.sent) != 1 {
		t.Fatalf("expected 1 sent email, got %d", len(fakeSender.sent))
	}
	em := fakeSender.sent[0]
	if !strings.HasPrefix(em.Subject, "Reminder: ") || !strings.HasSuffix(em.Subject, " is coming up") {
		t.Errorf("unexpected subject: %q", em.Subject)
	}
	if strings.Contains(em.HTML, "<script>") || strings.Contains(em.HTML, "<img src=x>") {
		t.Errorf("HTML body must escape user/event strings: %s", em.HTML)
	}
	for _, want := range []string{
		"Open your tickets",
		"https://kisumusocialadventures.co.ke/tickets/" + eligRef,
		eligRef + "-1",
		"Need help? Reply to this email",
		"Hi ",
	} {
		if !strings.Contains(em.HTML, want) {
			t.Errorf("HTML missing %q", want)
		}
	}
	for _, forbid := range []string{"arrive 15 minutes early", "non-refundable", "refund"} {
		if strings.Contains(strings.ToLower(em.HTML), forbid) || strings.Contains(strings.ToLower(em.Text), forbid) {
			t.Errorf("reminder email must not contain %q", forbid)
		}
	}
}

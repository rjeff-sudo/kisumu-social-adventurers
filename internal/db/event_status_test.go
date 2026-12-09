package db_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
)

func TestEventEndsAtAndLifecycleState(t *testing.T) {
	loc, _ := time.LoadLocation("Africa/Nairobi")
	start := time.Date(2026, 12, 15, 10, 0, 0, 0, loc)

	// 1. No explicit EndsAt -> defaults to StartsAt + 24h
	evDefault := gen.Event{StartsAt: start}
	wantEnd := start.Add(24 * time.Hour)
	if got := db.EventEndsAt(evDefault); !got.Equal(wantEnd) {
		t.Fatalf("expected default end %v, got %v", wantEnd, got)
	}

	// 2. Explicit EndsAt -> uses EndsAt
	explicitEnd := start.Add(6 * time.Hour)
	evExplicit := gen.Event{
		StartsAt: start,
		EndsAt:   pgtype.Timestamptz{Time: explicitEnd, Valid: true},
	}
	if got := db.EventEndsAt(evExplicit); !got.Equal(explicitEnd) {
		t.Fatalf("expected explicit end %v, got %v", explicitEnd, got)
	}

	// 3. Lifecycle states including exact end boundary
	cases := []struct {
		name      string
		now       time.Time
		wantState string
		wantEnded bool
	}{
		{"before_start", start.Add(-1 * time.Second), "upcoming", false},
		{"at_start", start, "happening_now", false},
		{"mid_event", start.Add(12 * time.Hour), "happening_now", false},
		{"just_before_end", wantEnd.Add(-1 * time.Second), "happening_now", false},
		{"exactly_at_end", wantEnd, "past", true},
		{"after_end", wantEnd.Add(1 * time.Minute), "past", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := db.EventLifecycleState(evDefault, tc.now); got != tc.wantState {
				t.Errorf("EventLifecycleState = %q, want %q", got, tc.wantState)
			}
			if got := db.HasEventEnded(evDefault, tc.now); got != tc.wantEnded {
				t.Errorf("HasEventEnded = %v, want %v", got, tc.wantEnded)
			}
		})
	}
}

func TestTicketState_Precedence(t *testing.T) {
	loc, _ := time.LoadLocation("Africa/Nairobi")
	start := time.Date(2026, 12, 15, 10, 0, 0, 0, loc)
	ev := gen.Event{StartsAt: start}
	beforeEnd := start.Add(1 * time.Hour)
	afterEnd := start.Add(25 * time.Hour)

	confirmed := gen.Booking{Status: "confirmed"}
	cancelled := gen.Booking{Status: "cancelled"}
	validTicket := gen.Ticket{}
	usedTicket := gen.Ticket{CheckedInAt: pgtype.Timestamptz{Time: start.Add(10 * time.Minute), Valid: true}}
	voidTicket := gen.Ticket{VoidedAt: pgtype.Timestamptz{Time: start, Valid: true}, CheckedInAt: pgtype.Timestamptz{Time: start, Valid: true}}

	if got := db.TicketState(validTicket, cancelled, ev, beforeEnd); got != "void" {
		t.Errorf("unconfirmed booking -> %q, want void", got)
	}
	if got := db.TicketState(voidTicket, confirmed, ev, beforeEnd); got != "void" {
		t.Errorf("voided ticket -> %q, want void", got)
	}
	if got := db.TicketState(usedTicket, confirmed, ev, beforeEnd); got != "used" {
		t.Errorf("used before end -> %q, want used", got)
	}
	if got := db.TicketState(usedTicket, confirmed, ev, afterEnd); got != "used" {
		t.Errorf("used after end must stay 'used', got %q", got)
	}
	if got := db.TicketState(validTicket, confirmed, ev, afterEnd); got != "expired" {
		t.Errorf("unused after end -> %q, want expired", got)
	}
	if got := db.TicketState(validTicket, confirmed, ev, beforeEnd); got != "valid" {
		t.Errorf("unused before end -> %q, want valid", got)
	}
}

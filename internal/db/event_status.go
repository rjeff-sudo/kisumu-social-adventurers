package db

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
)

const DefaultEventDuration = 24 * time.Hour

func nairobiLocation() *time.Location {
	loc, err := time.LoadLocation("Africa/Nairobi")
	if err != nil {
		return time.FixedZone("EAT", 3*3600)
	}
	return loc
}

// EventEndsAt returns the event's explicit EndsAt if valid, otherwise StartsAt + DefaultEventDuration (24h).
func EventEndsAt(ev gen.Event) time.Time {
	if ev.EndsAt.Valid {
		return ev.EndsAt.Time
	}
	return ev.StartsAt.Add(DefaultEventDuration)
}

// EventLifecycleState returns "upcoming", "happening_now", or "past" in Africa/Nairobi time.
// Exactly at EventEndsAt counts as "past".
func EventLifecycleState(ev gen.Event, now time.Time) string {
	loc := nairobiLocation()
	n := now.In(loc)
	if n.Before(ev.StartsAt.In(loc)) {
		return "upcoming"
	}
	if n.Before(EventEndsAt(ev).In(loc)) {
		return "happening_now"
	}
	return "past"
}

// EventClosedStatus reports whether an event is closed for new bookings at now
// (in Africa/Nairobi time) and returns the reason ("cancelled", "started",
// "sold_out", or "closed").
func EventClosedStatus(ev gen.Event, now time.Time) (bool, string) {
	if ev.Status == "cancelled" {
		return true, "cancelled"
	}
	loc := nairobiLocation()
	if !now.In(loc).Before(ev.StartsAt.In(loc)) {
		return true, "started"
	}
	if ev.Capacity-ev.SeatsHeld <= 0 {
		return true, "sold_out"
	}
	if ev.Status != "published" {
		return true, "closed"
	}
	return false, ""
}

// IsEventClosed reports whether an event is closed for new bookings.
func IsEventClosed(ev gen.Event, now time.Time) bool {
	closed, _ := EventClosedStatus(ev, now)
	return closed
}

// HasEventStarted reports whether an event's start time has been reached or passed in Africa/Nairobi.
func HasEventStarted(ev gen.Event, now time.Time) bool {
	loc := nairobiLocation()
	return !now.In(loc).Before(ev.StartsAt.In(loc))
}

// HasEventEnded reports whether an event's effective end time (EventEndsAt) has been reached or passed in Africa/Nairobi.
func HasEventEnded(ev gen.Event, now time.Time) bool {
	loc := nairobiLocation()
	return !now.In(loc).Before(EventEndsAt(ev).In(loc))
}

// TicketState derives a ticket's display state ("valid", "used", "expired", or "void")
// without modifying the database.
func TicketState(ticket gen.Ticket, booking gen.Booking, event gen.Event, now time.Time) string {
	if booking.Status != "confirmed" || ticket.VoidedAt.Valid {
		return "void"
	}
	if ticket.CheckedInAt.Valid {
		return "used"
	}
	if HasEventEnded(event, now) {
		return "expired"
	}
	return "valid"
}

// AdjustEventsSeatsHeldForExpired subtracts expired unblocked pending_payment holds
// from each event's SeatsHeld in memory so expired holds never make an event look
// sold out before the background expiry job reaps them.
func AdjustEventsSeatsHeldForExpired(ctx context.Context, q *gen.Queries, events []gen.Event) []gen.Event {
	if q == nil || len(events) == 0 {
		return events
	}
	rows, err := q.ListExpiredUnblockedHeldSeatsByEvent(ctx)
	if err != nil || len(rows) == 0 {
		return events
	}
	expiredByEvent := make(map[uuid.UUID]int32, len(rows))
	for _, r := range rows {
		if r.Seats > 0 {
			expiredByEvent[r.EventID] = r.Seats
		}
	}
	for i := range events {
		if exp := expiredByEvent[events[i].ID]; exp > 0 {
			if exp >= events[i].SeatsHeld {
				events[i].SeatsHeld = 0
			} else {
				events[i].SeatsHeld -= exp
			}
		}
	}
	return events
}

// AdjustEventSeatsHeldForExpired adjusts a single event's SeatsHeld in memory
// to exclude expired unblocked holds.
func AdjustEventSeatsHeldForExpired(ctx context.Context, q *gen.Queries, ev gen.Event) gen.Event {
	adjusted := AdjustEventsSeatsHeldForExpired(ctx, q, []gen.Event{ev})
	return adjusted[0]
}

package db

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
)

func nairobiLocation() *time.Location {
	loc, err := time.LoadLocation("Africa/Nairobi")
	if err != nil {
		return time.FixedZone("EAT", 3*3600)
	}
	return loc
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

// HasEventEnded reports whether an event has an end time that has been reached or passed in Africa/Nairobi.
func HasEventEnded(ev gen.Event, now time.Time) bool {
	if !ev.EndsAt.Valid {
		return false
	}
	loc := nairobiLocation()
	return !now.In(loc).Before(ev.EndsAt.Time.In(loc))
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

package events

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

type Handler struct {
	q      *gen.Queries
	engine *web.Engine
}

func NewHandler(q *gen.Queries, engine *web.Engine) *Handler {
	return &Handler{
		q:      q,
		engine: engine,
	}
}

func (h *Handler) isCountdownEnabled(r *http.Request) bool {
	if sVal, err := h.q.GetSetting(r.Context(), "countdown_enabled"); err == nil {
		var b bool
		if err := json.Unmarshal(sVal, &b); err == nil {
			return b
		}
	}
	return true
}

func (h *Handler) Home(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	upcoming, err := h.q.ListUpcomingEvents(r.Context())
	if err != nil {
		http.Error(w, "Failed to load events", http.StatusInternalServerError)
		return
	}
	upcoming = db.AdjustEventsSeatsHeldForExpired(r.Context(), h.q, upcoming)

	var nextEvent *gen.Event
	var featured []gen.Event

	if len(upcoming) > 0 {
		nextEvent = &upcoming[0]
		if len(upcoming) > 3 {
			featured = upcoming[:3]
		} else {
			featured = upcoming
		}
	}

	h.engine.Render(w, r, "home", web.PageData{
		Title:     "Kisumu Social Adventures | Outings, Trips and Nights Out in Kisumu",
		ActiveNav: "home",
		Data: map[string]any{
			"NextEvent":        nextEvent,
			"FeaturedEvents":   featured,
			"CountdownEnabled": h.isCountdownEnabled(r),
		},
	})
}

func (h *Handler) ListEvents(w http.ResponseWriter, r *http.Request) {
	showPast := r.URL.Query().Get("show") == "past"
	category := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("category")))
	query := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))

	var allEvents []gen.Event
	var err error

	if showPast {
		allEvents, err = h.q.ListPastEvents(r.Context())
	} else {
		allEvents, err = h.q.ListUpcomingEvents(r.Context())
	}

	if err != nil {
		http.Error(w, "Failed to load events", http.StatusInternalServerError)
		return
	}
	allEvents = db.AdjustEventsSeatsHeldForExpired(r.Context(), h.q, allEvents)

	var filtered []gen.Event
	for _, e := range allEvents {
		if category != "" && e.Category != category {
			continue
		}
		if query != "" {
			titleMatch := strings.Contains(strings.ToLower(e.Title), query)
			locMatch := strings.Contains(strings.ToLower(e.LocationName), query)
			if !titleMatch && !locMatch {
				continue
			}
		}
		filtered = append(filtered, e)
	}

	eventAlbums := make(map[string]string)
	if showPast {
		if rows, aErr := h.q.ListEventAlbumSlugs(r.Context()); aErr == nil {
			for _, row := range rows {
				if row.EventID.Valid {
					eventAlbums[uuid.UUID(row.EventID.Bytes).String()] = row.Slug
				}
			}
		}
	}

	h.engine.Render(w, r, "events", web.PageData{
		Title:     "Events & Social Trips | Kisumu Social Adventures",
		ActiveNav: "events",
		Data: map[string]any{
			"Events":           filtered,
			"ShowPast":         showPast,
			"Category":         category,
			"Query":            query,
			"CountdownEnabled": h.isCountdownEnabled(r),
			"EventAlbums":      eventAlbums,
		},
	})
}

func (h *Handler) readHoldMinutes(r *http.Request) int {
	if sVal, err := h.q.GetSetting(r.Context(), "hold_minutes"); err == nil {
		var asInt int
		if err := json.Unmarshal(sVal, &asInt); err == nil && asInt > 0 {
			return asInt
		}
		var asStr string
		if err := json.Unmarshal(sVal, &asStr); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(asStr)); err == nil && n > 0 {
				return n
			}
		}
	}
	return 5
}

func (h *Handler) EventDetail(w http.ResponseWriter, r *http.Request) {
	slug := strings.TrimPrefix(r.URL.Path, "/events/")
	if slug == "" {
		http.NotFound(w, r)
		return
	}

	event, err := h.q.GetEventBySlug(r.Context(), slug)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	event = db.AdjustEventSeatsHeldForExpired(r.Context(), h.q, event)

	photoAlbumSlug := ""
	if db.HasEventStarted(event, time.Now()) {
		if album, aErr := h.q.GetPublishedAlbumByEventID(r.Context(), pgtype.UUID{Bytes: event.ID, Valid: true}); aErr == nil && album.PhotoCount > 0 {
			photoAlbumSlug = album.Slug
		}
	}

	h.engine.Render(w, r, "event_detail", web.PageData{
		Title:     event.Title + " | Kisumu Social Adventures",
		ActiveNav: "events",
		Data: map[string]any{
			"Event":            event,
			"CountdownEnabled": h.isCountdownEnabled(r),
			"HoldMinutes":      h.readHoldMinutes(r),
			"PhotoAlbumSlug":   photoAlbumSlug,
		},
	})
}

func (h *Handler) TripsAndLodges(w http.ResponseWriter, r *http.Request) {
	trips, err := h.q.ListTrips(r.Context())
	if err != nil {
		http.Error(w, "Failed to load trips", http.StatusInternalServerError)
		return
	}
	trips = db.AdjustEventsSeatsHeldForExpired(r.Context(), h.q, trips)

	lodges, err := h.q.ListActiveLodges(r.Context())
	if err != nil {
		http.Error(w, "Failed to load lodges", http.StatusInternalServerError)
		return
	}

	h.engine.Render(w, r, "trips_lodges", web.PageData{
		Title:     "Trips, Lodges & Campsites | Kisumu Social Adventures",
		ActiveNav: "trips",
		Data: map[string]any{
			"Trips":  trips,
			"Lodges": lodges,
		},
	})
}

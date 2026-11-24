package admin

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

type Handler struct {
	db     *db.DB
	engine *web.Engine
	audit  *audit.Service
}

func NewHandler(database *db.DB, engine *web.Engine, audit *audit.Service) *Handler {
	return &Handler{
		db:     database,
		engine: engine,
		audit:  audit,
	}
}

func (h *Handler) Dashboard(w http.ResponseWriter, r *http.Request) {
	upcoming, _ := h.db.Queries.ListUpcomingEvents(r.Context())
	flagged, _ := h.db.Queries.ListFlaggedPaymentsAdmin(r.Context())
	dueRefunds, _ := h.db.Queries.ListDueRefundsAdmin(r.Context())
	reports, _ := h.db.Queries.ListPaymentIssuesAdmin(r.Context())

	var openReports int
	for _, rp := range reports {
		if rp.Status == "open" || rp.Status == "needs_review" {
			openReports++
		}
	}

	h.engine.Render(w, r, "admin/dashboard", web.PageData{
		Title:     "Admin Dashboard | Kisumu Social Adventures",
		ActiveNav: "admin",
		Data: map[string]any{
			"UpcomingCount": len(upcoming),
			"FlaggedCount":  len(flagged),
			"RefundsCount":  len(dueRefunds),
			"ReportsCount":  openReports,
			"FlaggedList":   flagged,
			"Upcoming":      upcoming,
		},
	})
}

func (h *Handler) ListEvents(w http.ResponseWriter, r *http.Request) {
	eventsList, err := h.db.Queries.ListAllEventsAdmin(r.Context())
	if err != nil {
		eventsList = []gen.Event{}
	}

	h.engine.Render(w, r, "admin/events", web.PageData{
		Title:     "Manage Events | Admin",
		ActiveNav: "admin_events",
		Data: map[string]any{
			"Events": eventsList,
		},
	})
}

func (h *Handler) ShowNewEventForm(w http.ResponseWriter, r *http.Request) {
	h.engine.Render(w, r, "admin/event_form", web.PageData{
		Title:     "Create New Event | Admin",
		ActiveNav: "admin_events",
		Data: map[string]any{
			"IsNew": true,
			"Event": gen.Event{},
		},
	})
}

func (h *Handler) CreateEvent(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	title := strings.TrimSpace(r.FormValue("title"))
	slug := strings.ToLower(strings.TrimSpace(r.FormValue("slug")))
	category := r.FormValue("category")
	desc := strings.TrimSpace(r.FormValue("description"))
	location := strings.TrimSpace(r.FormValue("location_name"))
	meetingPoint := strings.TrimSpace(r.FormValue("meeting_point"))
	price, _ := strconv.Atoi(r.FormValue("price_kes"))
	capacity, _ := strconv.Atoi(r.FormValue("capacity"))
	startsAtStr := r.FormValue("starts_at")
	status := r.FormValue("status")
	isTrip := r.FormValue("is_trip") == "true" || r.FormValue("is_trip") == "on"
	isAdultOnly := r.FormValue("is_adult_only") == "true" || r.FormValue("is_adult_only") == "on"
	coverKey := r.FormValue("cover_key")

	loc, _ := time.LoadLocation("Africa/Nairobi")
	startsAt, err := time.ParseInLocation("2006-01-02T15:04", startsAtStr, loc)
	if err != nil {
		startsAt = time.Now().Add(7 * 24 * time.Hour)
	}

	user := auth.CurrentUser(r)
	var creatorID pgtype.UUID
	if user != nil {
		creatorID = pgtype.UUID{Bytes: user.ID, Valid: true}
	}

	_, err = h.db.Queries.CreateEvent(r.Context(), gen.CreateEventParams{
		Slug:          slug,
		Title:         title,
		Category:      category,
		IsTrip:        isTrip,
		IsAdultOnly:   isAdultOnly,
		Description:   desc,
		LocationName:  location,
		MeetingPoint:  meetingPoint,
		StartsAt:      startsAt.UTC(),
		PriceKes:      int32(price),
		Capacity:      int32(capacity),
		Status:        status,
		CoverKey:      &coverKey,
		CreatedBy:     creatorID,
	})
	if err != nil {
		http.Error(w, "Failed to create event: "+err.Error(), http.StatusInternalServerError)
		return
	}

	if h.audit != nil {
		var uid *uuid.UUID
		if user != nil {
			uid = &user.ID
		}
		_ = h.audit.Log(r.Context(), uid, "admin", "create_event", "event", slug, nil, map[string]any{"title": title, "price": price}, httpx.ClientIP(r))
	}

	http.Redirect(w, r, "/admin/events", http.StatusSeeOther)
}

func (h *Handler) ExportGuestsCSV(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimPrefix(r.URL.Path, "/admin/events/")
	idStr = strings.TrimSuffix(idStr, "/guests.csv")

	eventUUID, err := uuid.Parse(idStr)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	event, err := h.db.Queries.GetEventByID(r.Context(), eventUUID)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	bookings, err := h.db.Queries.ListBookingsForEventAdmin(r.Context(), eventUUID)
	if err != nil {
		http.Error(w, "Failed to load bookings", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=guests-%s.csv", event.Slug))

	cw := csv.NewWriter(w)
	defer cw.Flush()

	// Header
	_ = cw.Write([]string{"Booking Ref", "Holder Name", "Email", "Phone", "Seats", "Total KES", "Status", "Created At"})

	for _, b := range bookings {
		phone := ""
		if b.UserPhone != nil {
			phone = sanitizeCSV(*b.UserPhone)
		}

		_ = cw.Write([]string{
			sanitizeCSV(b.Reference),
			sanitizeCSV(b.UserName),
			sanitizeCSV(b.UserEmail),
			phone,
			strconv.Itoa(int(b.Seats)),
			strconv.Itoa(int(b.TotalKes)),
			sanitizeCSV(b.Status),
			b.CreatedAt.Format(time.RFC3339),
		})
	}
}

// sanitizeCSV escapes formula triggers (=, +, -, @) to stop CSV injection
func sanitizeCSV(s string) string {
	if len(s) > 0 && (s[0] == '=' || s[0] == '+' || s[0] == '-' || s[0] == '@') {
		return "'" + s
	}
	return s
}

func (h *Handler) ListBookings(w http.ResponseWriter, r *http.Request) {
	bookings, err := h.db.Queries.ListAllBookingsAdmin(r.Context(), gen.ListAllBookingsAdminParams{
		Limit:  50,
		Offset: 0,
	})
	if err != nil {
		bookings = []gen.ListAllBookingsAdminRow{}
	}

	h.engine.Render(w, r, "admin/bookings", web.PageData{
		Title:     "Manage Bookings | Admin",
		ActiveNav: "admin_bookings",
		Data: map[string]any{
			"Bookings": bookings,
		},
	})
}

func (h *Handler) ListPayments(w http.ResponseWriter, r *http.Request) {
	paymentsList, err := h.db.Queries.ListPaymentsAdmin(r.Context(), gen.ListPaymentsAdminParams{
		Limit:  50,
		Offset: 0,
	})
	if err != nil {
		paymentsList = []gen.ListPaymentsAdminRow{}
	}

	h.engine.Render(w, r, "admin/payments", web.PageData{
		Title:     "Manage Payments | Admin",
		ActiveNav: "admin_payments",
		Data: map[string]any{
			"Payments": paymentsList,
		},
	})
}

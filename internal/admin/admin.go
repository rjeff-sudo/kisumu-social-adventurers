package admin

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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

	allowInstalments := r.FormValue("allow_instalments") == "true" || r.FormValue("allow_instalments") == "on"
	showCountdown := r.FormValue("show_countdown") == "true" || r.FormValue("show_countdown") == "on"
	var balanceDueAt pgtype.Timestamptz
	if bDueStr := r.FormValue("balance_due_at"); bDueStr != "" {
		if t, err := time.ParseInLocation("2006-01-02T15:04", bDueStr, loc); err == nil {
			balanceDueAt = pgtype.Timestamptz{Time: t.UTC(), Valid: true}
		}
	}

	_, err = h.db.Queries.CreateEvent(r.Context(), gen.CreateEventParams{
		Slug:             slug,
		Title:            title,
		Category:         category,
		IsTrip:           isTrip,
		IsAdultOnly:      isAdultOnly,
		Description:      desc,
		LocationName:     location,
		MeetingPoint:     meetingPoint,
		StartsAt:         startsAt.UTC(),
		PriceKes:         int32(price),
		Capacity:         int32(capacity),
		Status:           status,
		CoverKey:         &coverKey,
		CreatedBy:        creatorID,
		AllowInstalments: allowInstalments,
		BalanceDueAt:     balanceDueAt,
		ShowCountdown:    showCountdown,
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


func (h *Handler) ListReservedBookings(w http.ResponseWriter, r *http.Request) {
	reserved, err := h.db.Queries.ListReservedBookingsAdmin(r.Context())
	if err != nil {
		reserved = []gen.ListReservedBookingsAdminRow{}
	}

	h.engine.Render(w, r, "admin/reserved", web.PageData{
		Title:     "Reserved Bookings (Instalments) | Admin",
		ActiveNav: "admin_reserved",
		Data: map[string]any{
			"Bookings": reserved,
		},
	})
}

func (h *Handler) ListAttentionQueue(w http.ResponseWriter, r *http.Request) {
	attentionBookings, err := h.db.Queries.ListAttentionBookingsAdmin(r.Context())
	if err != nil {
		attentionBookings = []gen.ListAttentionBookingsAdminRow{}
	}

	flaggedPayments, err := h.db.Queries.ListFlaggedPaymentsAdmin(r.Context())
	if err != nil {
		flaggedPayments = []gen.ListFlaggedPaymentsAdminRow{}
	}

	dueRefunds, err := h.db.Queries.ListDueRefundsAdmin(r.Context())
	if err != nil {
		dueRefunds = []gen.ListDueRefundsAdminRow{}
	}

	h.engine.Render(w, r, "admin/attention", web.PageData{
		Title:     "Payment & Booking Attention Queue | Admin",
		ActiveNav: "admin_attention",
		Data: map[string]any{
			"Bookings": attentionBookings,
			"Flagged":  flaggedPayments,
			"Refunds":  dueRefunds,
		},
	})
}

func (h *Handler) ReinstateBooking(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimPrefix(r.URL.Path, "/admin/bookings/")
	idStr = strings.TrimSuffix(idStr, "/reinstate")

	bookingID, err := uuid.Parse(idStr)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	adminUser := auth.CurrentUser(r)
	if adminUser == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	err = h.db.WithTx(r.Context(), func(q *gen.Queries, tx pgx.Tx) error {
		booking, err := q.GetBookingForUpdate(r.Context(), bookingID)
		if err != nil {
			return err
		}
		if booking.Status != "forfeited" {
			return fmt.Errorf("booking is in status '%s', only forfeited bookings can be reinstated", booking.Status)
		}

		// Check if seats can be re-held
		_, err = q.HoldSeats(r.Context(), gen.HoldSeatsParams{
			ID:        booking.EventID,
			SeatsHeld: int32(booking.Seats),
		})
		if err != nil {
			return fmt.Errorf("cannot reinstate: event capacity full or event expired (%w)", err)
		}

		// Reinstate to reserved
		reinstated, err := q.ReinstateForfeitedBooking(r.Context(), booking.ID)
		if err != nil {
			return err
		}

		// Log audit
		if h.audit != nil {
			_ = h.audit.Log(r.Context(), &adminUser.ID, "admin", "booking_reinstated", "booking", reinstated.Reference, map[string]any{"status": "forfeited"}, map[string]any{"status": "reserved"}, httpx.ClientIP(r))
		}

		return nil
	})

	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	http.Redirect(w, r, "/admin/attention", http.StatusSeeOther)
}

func (h *Handler) TransferBooking(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimPrefix(r.URL.Path, "/admin/bookings/")
	idStr = strings.TrimSuffix(idStr, "/transfer")

	bookingID, err := uuid.Parse(idStr)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	adminUser := auth.CurrentUser(r)
	if adminUser == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	targetEmail := strings.ToLower(strings.TrimSpace(r.FormValue("target_email")))
	if targetEmail == "" || !strings.Contains(targetEmail, "@") {
		http.Error(w, "Valid target email is required", http.StatusBadRequest)
		return
	}

	err = h.db.WithTx(r.Context(), func(q *gen.Queries, tx pgx.Tx) error {
		booking, err := q.GetBookingForUpdate(r.Context(), bookingID)
		if err != nil {
			return err
		}
		if booking.Status != "confirmed" && booking.Status != "reserved" {
			return fmt.Errorf("cannot transfer booking in status '%s'", booking.Status)
		}

		targetUser, err := q.GetUserByEmail(r.Context(), targetEmail)
		if err != nil {
			return fmt.Errorf("target user with email %s not found (%w)", targetEmail, err)
		}

		// Update booking owner
		_, err = tx.Exec(r.Context(), "UPDATE bookings SET user_id = $1, updated_at = now() WHERE id = $2", targetUser.ID, booking.ID)
		if err != nil {
			return fmt.Errorf("transfer booking owner: %w", err)
		}

		// Log audit
		if h.audit != nil {
			_ = h.audit.Log(r.Context(), &adminUser.ID, "admin", "booking_transferred", "booking", booking.Reference, map[string]any{
				"from_user_id": booking.UserID,
			}, map[string]any{
				"to_user_id": targetUser.ID,
				"to_email":   targetEmail,
			}, httpx.ClientIP(r))
		}

		return nil
	})

	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	http.Redirect(w, r, "/admin/bookings", http.StatusSeeOther)
}

func (h *Handler) ToggleCountdown(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimPrefix(r.URL.Path, "/admin/events/")
	idStr = strings.TrimSuffix(idStr, "/countdown")

	eventID, err := uuid.Parse(idStr)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	adminUser := auth.CurrentUser(r)
	if adminUser == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	showCountdown := r.FormValue("show_countdown") == "true" || r.FormValue("show_countdown") == "on" || r.FormValue("show_countdown") == "1"

	updated, err := h.db.Queries.ToggleEventCountdown(r.Context(), gen.ToggleEventCountdownParams{
		ID:            eventID,
		ShowCountdown: showCountdown,
	})
	if err != nil {
		http.Error(w, "Failed to toggle countdown: "+err.Error(), http.StatusInternalServerError)
		return
	}

	if h.audit != nil {
		_ = h.audit.Log(r.Context(), &adminUser.ID, "admin", "event_countdown_toggled", "event", updated.Slug, nil, map[string]any{
			"show_countdown": showCountdown,
		}, httpx.ClientIP(r))
	}

	http.Redirect(w, r, "/admin/events", http.StatusSeeOther)
}

func (h *Handler) UpdateEventStatus(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimPrefix(r.URL.Path, "/admin/events/")
	idStr = strings.TrimSuffix(idStr, "/status")

	eventID, err := uuid.Parse(idStr)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	adminUser := auth.CurrentUser(r)
	if adminUser == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	newStatus := r.FormValue("status")
	cancelReason := strings.TrimSpace(r.FormValue("cancel_reason"))

	if newStatus != "draft" && newStatus != "published" && newStatus != "cancelled" && newStatus != "completed" {
		http.Error(w, "Invalid status", http.StatusBadRequest)
		return
	}

	if newStatus == "cancelled" && cancelReason == "" {
		cancelReason = "Cancelled by administrator"
	}

	var cancelReasonPtr *string
	if cancelReason != "" {
		cancelReasonPtr = &cancelReason
	}

	updated, err := h.db.Queries.UpdateEventStatus(r.Context(), gen.UpdateEventStatusParams{
		ID:           eventID,
		Status:       newStatus,
		CancelReason: cancelReasonPtr,
	})
	if err != nil {
		http.Error(w, "Failed to update event status: "+err.Error(), http.StatusInternalServerError)
		return
	}

	if h.audit != nil {
		_ = h.audit.Log(r.Context(), &adminUser.ID, "admin", "event_status_updated", "event", updated.Slug, nil, map[string]any{
			"new_status": newStatus,
			"reason":     cancelReason,
		}, httpx.ClientIP(r))
	}

	http.Redirect(w, r, "/admin/events", http.StatusSeeOther)
}

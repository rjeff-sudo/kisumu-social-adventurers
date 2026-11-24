package tickets

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

func (h *Handler) ShowScannerPage(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r)
	if user == nil || (user.Role != "staff" && user.Role != "admin") {
		http.Error(w, "Unauthorized", http.StatusForbidden)
		return
	}

	var eventsList []gen.Event
	var err error

	if user.Role == "admin" {
		eventsList, err = h.db.Queries.ListUpcomingEvents(r.Context())
	} else {
		eventsList, err = h.db.Queries.ListEventsForStaff(r.Context(), user.ID)
	}

	if err != nil {
		eventsList = []gen.Event{}
	}

	h.engine.Render(w, r, "staff/scan", web.PageData{
		Title: "Gate Ticket Scanner | Kisumu Social Adventures",
		Data: map[string]any{
			"Events": eventsList,
			"User":   user,
		},
	})
}

type CheckInRequest struct {
	Code    string `json:"code"`
	EventID string `json:"event_id"`
}

func (h *Handler) CheckIn(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r)
	if user == nil || (user.Role != "staff" && user.Role != "admin") {
		httpx.ErrorJSON(w, http.StatusForbidden, "forbidden", "Unauthorized", httpx.GetRequestID(r))
		return
	}

	var req CheckInRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.ErrorJSON(w, http.StatusBadRequest, "bad_request", "Invalid JSON", httpx.GetRequestID(r))
		return
	}

	code := strings.TrimSpace(req.Code)
	if !strings.HasPrefix(code, "KSA1:") {
		httpx.JSON(w, http.StatusOK, map[string]any{
			"result":  "invalid",
			"message": "Not a valid Kisumu Social Adventures ticket QR code.",
		})
		return
	}

	eventUUID, err := uuid.Parse(req.EventID)
	if err != nil {
		httpx.ErrorJSON(w, http.StatusBadRequest, "bad_event_id", "Invalid event ID", httpx.GetRequestID(r))
		return
	}

	isAdmin := (user.Role == "admin")

	// Atomic Check-in Update
	res, err := h.db.Queries.CheckInTicket(r.Context(), gen.CheckInTicketParams{
		Code:        code,
		CheckedInBy: pgtype.UUID{Bytes: user.ID, Valid: true},
		Column3:     isAdmin,
	})

	if err == nil {
		// Valid check-in!
		counts, _ := h.db.Queries.GetStaffEventCounts(r.Context(), eventUUID)
		ticketDetail, _ := h.db.Queries.GetTicketByCode(r.Context(), code)

		holder := "Attendee"
		if ticketDetail.HolderName != "" {
			holder = ticketDetail.HolderName
		}

		if h.audit != nil {
			_ = h.audit.Log(r.Context(), &user.ID, user.Role, "ticket_checkin", "ticket", res.ID.String(), nil, map[string]any{
				"reference": res.Reference,
				"seat_no":   res.SeatNo,
				"event_id":  eventUUID.String(),
			}, httpx.ClientIP(r))
		}

		httpx.JSON(w, http.StatusOK, map[string]any{
			"result":     "valid",
			"holder":     holder,
			"seat":       fmt.Sprintf("Seat %d", res.SeatNo),
			"reference":  res.Reference,
			"checked_in": counts.CheckedInCount,
			"total":      counts.TotalTickets,
			"message":    "Valid ticket! Check-in successful.",
		})
		return
	}

	// Lookup why it failed
	ticket, err := h.db.Queries.GetTicketByCode(r.Context(), code)
	if err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{
			"result":  "invalid",
			"message": "Ticket code not found in system.",
		})
		return
	}

	if ticket.EventID != eventUUID {
		httpx.JSON(w, http.StatusOK, map[string]any{
			"result":  "wrong_event",
			"message": fmt.Sprintf("Ticket is for '%s', not this event.", ticket.EventTitle),
		})
		return
	}

	if ticket.VoidedAt.Valid {
		httpx.JSON(w, http.StatusOK, map[string]any{
			"result":  "cancelled",
			"message": "This ticket was cancelled or refunded.",
		})
		return
	}

	if ticket.CheckedInAt.Valid {
		httpx.JSON(w, http.StatusOK, map[string]any{
			"result":  "already_used",
			"message": fmt.Sprintf("Already checked in at %s.", ticket.CheckedInAt.Time.Format("3:04 PM")),
		})
		return
	}

	httpx.JSON(w, http.StatusOK, map[string]any{
		"result":  "invalid",
		"message": "Ticket cannot be checked in.",
	})
}

func (h *Handler) SearchTickets(w http.ResponseWriter, r *http.Request) {
	eventIDStr := r.URL.Query().Get("event_id")
	q := strings.TrimSpace(r.URL.Query().Get("q"))

	eventUUID, err := uuid.Parse(eventIDStr)
	if err != nil {
		httpx.ErrorJSON(w, http.StatusBadRequest, "bad_event_id", "Invalid event ID", httpx.GetRequestID(r))
		return
	}

	results, err := h.db.Queries.SearchStaffTickets(r.Context(), gen.SearchStaffTicketsParams{
		EventID: eventUUID,
		Column2: &q,
	})
	if err != nil {
		httpx.JSON(w, http.StatusOK, []any{})
		return
	}

	httpx.JSON(w, http.StatusOK, results)
}

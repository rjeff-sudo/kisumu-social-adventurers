package tickets

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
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
		eventsList, err = h.db.Queries.ListActiveScannerEventsAdmin(r.Context())
	} else {
		eventsList, err = h.db.Queries.ListActiveScannerEventsStaff(r.Context(), user.ID)
	}

	if err != nil {
		eventsList = []gen.Event{}
	}

	h.engine.Render(w, r, "staff/scan", web.PageData{
		Title:     "Gate Ticket Scanner | Kisumu Social Adventures",
		ActiveNav: "staff_scan",
		Data: map[string]any{
			"Events":  eventsList,
			"User":    user,
			"IsAdmin": user.Role == "admin",
		},
	})
}

type CheckInRequest struct {
	Code    string `json:"code"`
	EventID string `json:"event_id"`
}

type TicketActionRequest struct {
	TicketID string `json:"ticket_id"`
	EventID  string `json:"event_id"`
}

func formatCheckedInNairobi(t pgtype.Timestamptz) string {
	return t.Time.In(nairobiLoc()).Format("02 Jan 2006, 3:04 PM")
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

	isAdmin := user.Role == "admin"

	if ev, evErr := h.db.Queries.GetEventByID(r.Context(), eventUUID); evErr == nil && db.HasEventEnded(ev, time.Now()) {
		httpx.JSON(w, http.StatusOK, map[string]any{
			"result":  "event_ended",
			"message": "This event has ended.",
		})
		return
	}

	res, err := h.db.Queries.CheckInTicket(r.Context(), gen.CheckInTicketParams{
		Code:        code,
		CheckedInBy: pgtype.UUID{Bytes: user.ID, Valid: true},
		Column3:     isAdmin,
		EventID:     eventUUID,
	})

	if err == nil {
		counts, _ := h.db.Queries.GetStaffEventCounts(r.Context(), eventUUID)
		ticketDetail, _ := h.db.Queries.GetTicketByCode(r.Context(), code)

		holder := "Attendee"
		if ticketDetail.HolderName != "" {
			holder = ticketDetail.HolderName
		}

		if h.audit != nil {
			_ = h.audit.Log(r.Context(), &user.ID, user.Role, "ticket_checkin", "ticket", res.ID.String(), nil, map[string]any{
				"reference": res.Reference,
				"slot_no":   res.SeatNo,
				"event_id":  eventUUID.String(),
			}, httpx.ClientIP(r))
		}

		httpx.JSON(w, http.StatusOK, map[string]any{
			"result":     "valid",
			"holder":     holder,
			"seat":       fmt.Sprintf("Slot %d", res.SeatNo),
			"reference":  res.Reference,
			"checked_in": counts.CheckedInCount,
			"total":      counts.TotalTickets,
			"message":    "Valid ticket! Check-in successful.",
		})
		return
	}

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
		httpx.JSON(w, http.StatusOK, alreadyUsedPayload(
			ticket.HolderName, ticket.EventTitle, ticket.SeatNo, ticket.TotalSeats, ticket.CheckedInAt, ticket.CheckedInByName,
		))
		return
	}

	httpx.JSON(w, http.StatusOK, map[string]any{
		"result":  "invalid",
		"message": "Ticket cannot be checked in.",
	})
}

func (h *Handler) CheckInByTicketID(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r)
	if user == nil || (user.Role != "staff" && user.Role != "admin") {
		httpx.ErrorJSON(w, http.StatusForbidden, "forbidden", "Unauthorized", httpx.GetRequestID(r))
		return
	}

	var req TicketActionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.ErrorJSON(w, http.StatusBadRequest, "bad_request", "Invalid JSON", httpx.GetRequestID(r))
		return
	}

	ticketUUID, err := uuid.Parse(req.TicketID)
	if err != nil {
		httpx.ErrorJSON(w, http.StatusBadRequest, "bad_ticket_id", "Invalid ticket ID", httpx.GetRequestID(r))
		return
	}
	eventUUID, err := uuid.Parse(req.EventID)
	if err != nil {
		httpx.ErrorJSON(w, http.StatusBadRequest, "bad_event_id", "Invalid event ID", httpx.GetRequestID(r))
		return
	}

	isAdmin := user.Role == "admin"

	if ev, evErr := h.db.Queries.GetEventByID(r.Context(), eventUUID); evErr == nil && db.HasEventEnded(ev, time.Now()) {
		httpx.JSON(w, http.StatusOK, map[string]any{
			"result":  "event_ended",
			"message": "This event has ended.",
		})
		return
	}

	res, err := h.db.Queries.CheckInTicketByID(r.Context(), gen.CheckInTicketByIDParams{
		ID:          ticketUUID,
		CheckedInBy: pgtype.UUID{Bytes: user.ID, Valid: true},
		Column3:     isAdmin,
		EventID:     eventUUID,
	})
	if err == nil {
		counts, _ := h.db.Queries.GetStaffEventCounts(r.Context(), eventUUID)
		ticketDetail, _ := h.db.Queries.GetTicketByID(r.Context(), ticketUUID)

		holder := "Attendee"
		if ticketDetail.HolderName != "" {
			holder = ticketDetail.HolderName
		}

		if h.audit != nil {
			_ = h.audit.Log(r.Context(), &user.ID, user.Role, "ticket_checkin_manual", "ticket", res.ID.String(), nil, map[string]any{
				"reference": res.Reference,
				"slot_no":   res.SeatNo,
				"event_id":  eventUUID.String(),
			}, httpx.ClientIP(r))
		}

		httpx.JSON(w, http.StatusOK, map[string]any{
			"result":     "valid",
			"holder":     holder,
			"seat":       fmt.Sprintf("Slot %d", res.SeatNo),
			"reference":  res.Reference,
			"checked_in": counts.CheckedInCount,
			"total":      counts.TotalTickets,
			"message":    "Valid ticket! Check-in successful.",
		})
		return
	}

	ticket, err := h.db.Queries.GetTicketByID(r.Context(), ticketUUID)
	if err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{
			"result":  "invalid",
			"message": "Ticket not found in system.",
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
		httpx.JSON(w, http.StatusOK, alreadyUsedPayload(
			ticket.HolderName, ticket.EventTitle, ticket.SeatNo, ticket.TotalSeats, ticket.CheckedInAt, ticket.CheckedInByName,
		))
		return
	}

	httpx.JSON(w, http.StatusOK, map[string]any{
		"result":  "invalid",
		"message": "Ticket cannot be checked in.",
	})
}

func alreadyUsedPayload(holder, eventTitle string, seatNo, totalSeats int16, checkedInAt pgtype.Timestamptz, checkedInByName string) map[string]any {
	if holder == "" {
		holder = "Attendee"
	}
	checkedInStr := formatCheckedInNairobi(checkedInAt)
	staffFirst := ""
	if parts := strings.Fields(checkedInByName); len(parts) > 0 {
		staffFirst = parts[0]
	}
	out := map[string]any{
		"result":        "already_used",
		"message":       fmt.Sprintf("Already checked in at %s.", checkedInStr),
		"holder":        holder,
		"seat":          fmt.Sprintf("Slot %d of %d", seatNo, totalSeats),
		"event_name":    eventTitle,
		"checked_in_at": checkedInStr,
	}
	if staffFirst != "" {
		out["checked_in_by"] = staffFirst
	}
	return out
}

func (h *Handler) UndoCheckIn(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r)
	if user == nil || user.Role != "admin" {
		httpx.ErrorJSON(w, http.StatusForbidden, "forbidden", "Admin access required", httpx.GetRequestID(r))
		return
	}

	var req TicketActionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.ErrorJSON(w, http.StatusBadRequest, "bad_request", "Invalid JSON", httpx.GetRequestID(r))
		return
	}

	ticketUUID, err := uuid.Parse(req.TicketID)
	if err != nil {
		httpx.ErrorJSON(w, http.StatusBadRequest, "bad_ticket_id", "Invalid ticket ID", httpx.GetRequestID(r))
		return
	}
	eventUUID, err := uuid.Parse(req.EventID)
	if err != nil {
		httpx.ErrorJSON(w, http.StatusBadRequest, "bad_event_id", "Invalid event ID", httpx.GetRequestID(r))
		return
	}

	ticket, err := h.db.Queries.GetTicketByID(r.Context(), ticketUUID)
	if err != nil || ticket.EventID != eventUUID {
		httpx.ErrorJSON(w, http.StatusNotFound, "not_found", "Ticket not found for selected event", httpx.GetRequestID(r))
		return
	}
	if !ticket.CheckedInAt.Valid {
		httpx.JSON(w, http.StatusOK, map[string]any{
			"result":  "invalid",
			"message": "Ticket is not currently checked in.",
		})
		return
	}

	prevAt := formatCheckedInNairobi(ticket.CheckedInAt)
	if _, err := h.db.Queries.UndoCheckIn(r.Context(), ticketUUID); err != nil {
		httpx.ErrorJSON(w, http.StatusInternalServerError, "undo_failed", "Could not undo check-in", httpx.GetRequestID(r))
		return
	}

	counts, _ := h.db.Queries.GetStaffEventCounts(r.Context(), eventUUID)
	if h.audit != nil {
		_ = h.audit.Log(r.Context(), &user.ID, user.Role, "ticket_undo_checkin", "ticket", ticketUUID.String(), map[string]any{
			"checked_in_at": prevAt,
		}, map[string]any{
			"reference": ticket.BookingRef,
			"slot_no":   ticket.SeatNo,
			"event_id":  eventUUID.String(),
		}, httpx.ClientIP(r))
	}

	httpx.JSON(w, http.StatusOK, map[string]any{
		"result":     "undone",
		"holder":     ticket.HolderName,
		"seat":       fmt.Sprintf("Slot %d", ticket.SeatNo),
		"reference":  ticket.BookingRef,
		"checked_in": counts.CheckedInCount,
		"total":      counts.TotalTickets,
		"message":    "Check-in undone.",
	})
}

type staffSearchResult struct {
	ID          string  `json:"id"`
	Holder      string  `json:"holder"`
	SeatNo      int16   `json:"seat_no"`
	TotalSeats  int16   `json:"total_seats"`
	TicketNo    string  `json:"ticket_no"`
	Reference   string  `json:"reference"`
	PhoneLast3  string  `json:"phone_last3"`
	CheckedInAt *string `json:"checked_in_at"`
}

func escapeLikeQuery(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(q)
}

func extractSearchPhoneDigits(q string) (normPhone, rawDigits string) {
	var b strings.Builder
	for i := 0; i < len(q); i++ {
		if q[i] >= '0' && q[i] <= '9' {
			b.WriteByte(q[i])
		}
	}
	digits := b.String()
	if len(digits) < 4 {
		return "", ""
	}
	switch {
	case strings.HasPrefix(digits, "0") && (digits[1] == '7' || digits[1] == '1'):
		normPhone = "254" + digits[1:]
		if len(digits[1:]) >= 4 {
			rawDigits = digits[1:]
		} else {
			rawDigits = digits
		}
	case strings.HasPrefix(digits, "254"):
		normPhone = digits
		if len(digits[3:]) >= 4 {
			rawDigits = digits[3:]
		} else {
			rawDigits = digits
		}
	case digits[0] == '7' || digits[0] == '1':
		normPhone = "254" + digits
		rawDigits = digits
	default:
		normPhone = digits
		rawDigits = digits
	}
	return normPhone, rawDigits
}

func (h *Handler) SearchTickets(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r)
	if user == nil || (user.Role != "staff" && user.Role != "admin") {
		httpx.ErrorJSON(w, http.StatusForbidden, "forbidden", "Unauthorized", httpx.GetRequestID(r))
		return
	}

	eventIDStr := r.URL.Query().Get("event_id")
	q := strings.TrimSpace(r.URL.Query().Get("q"))

	eventUUID, err := uuid.Parse(eventIDStr)
	if err != nil {
		httpx.ErrorJSON(w, http.StatusBadRequest, "bad_event_id", "Invalid event ID", httpx.GetRequestID(r))
		return
	}

	if user.Role != "admin" {
		assigned, err := h.db.Queries.IsStaffAssignedToEvent(r.Context(), gen.IsStaffAssignedToEventParams{
			EventID: eventUUID,
			UserID:  user.ID,
		})
		if err != nil || !assigned {
			httpx.ErrorJSON(w, http.StatusForbidden, "forbidden", "Not assigned to this event", httpx.GetRequestID(r))
			return
		}
	}

	if len([]rune(q)) < 2 {
		httpx.JSON(w, http.StatusOK, []staffSearchResult{})
		return
	}

	normPhone, rawDigits := extractSearchPhoneDigits(q)
	results, err := h.db.Queries.SearchStaffTickets(r.Context(), gen.SearchStaffTicketsParams{
		EventID:        eventUUID,
		EscapedQuery:   escapeLikeQuery(q),
		NormPhone:      normPhone,
		RawPhoneDigits: rawDigits,
	})
	if err != nil {
		httpx.JSON(w, http.StatusOK, []staffSearchResult{})
		return
	}

	out := make([]staffSearchResult, 0, len(results))
	for _, row := range results {
		var checkedInStr *string
		if row.CheckedInAt.Valid {
			s := formatCheckedInNairobi(row.CheckedInAt)
			checkedInStr = &s
		}
		ticketNo := ""
		if row.Reference != "" && row.SeatNo > 0 {
			ticketNo = fmt.Sprintf("%s-%d", row.Reference, row.SeatNo)
		}
		out = append(out, staffSearchResult{
			ID:          row.ID.String(),
			Holder:      row.Holder,
			SeatNo:      row.SeatNo,
			TotalSeats:  row.TotalSeats,
			TicketNo:    ticketNo,
			Reference:   row.Reference,
			PhoneLast3:  row.PhoneLast3,
			CheckedInAt: checkedInStr,
		})
	}

	httpx.JSON(w, http.StatusOK, out)
}

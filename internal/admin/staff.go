package admin

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

type StaffMemberView struct {
	User        gen.ListStaffUsersRow
	Assignments []gen.ListStaffEventAssignmentsRow
}

func parseStaffUserID(path string) (uuid.UUID, error) {
	trimmed := strings.TrimPrefix(path, "/admin/staff/")
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		return uuid.Nil, fmt.Errorf("missing staff id")
	}
	return uuid.Parse(parts[0])
}

func staffRedirectURL(msgKey, msg, filterEventID string) string {
	vals := url.Values{}
	if msg != "" {
		vals.Set(msgKey, msg)
	}
	if filterEventID != "" {
		vals.Set("event_id", filterEventID)
	}
	if len(vals) == 0 {
		return "/admin/staff"
	}
	return "/admin/staff?" + vals.Encode()
}

func (h *Handler) ListStaff(w http.ResponseWriter, r *http.Request) {
	staffUsers, err := h.db.Queries.ListStaffUsers(r.Context())
	if err != nil {
		h.respondError(w, r, http.StatusInternalServerError, "Failed to load door staff", err)
		return
	}
	assignments, err := h.db.Queries.ListStaffEventAssignments(r.Context())
	if err != nil {
		assignments = []gen.ListStaffEventAssignmentsRow{}
	}
	assignableEvents, err := h.db.Queries.ListPublishedNotEndedEvents(r.Context())
	if err != nil {
		assignableEvents = []gen.Event{}
	}

	filterEventID := strings.TrimSpace(r.URL.Query().Get("event_id"))
	var filterEvent *gen.Event
	var filterUUID uuid.UUID
	if filterEventID != "" {
		if parsed, parseErr := uuid.Parse(filterEventID); parseErr == nil {
			filterUUID = parsed
			if ev, evErr := h.db.Queries.GetEventByID(r.Context(), parsed); evErr == nil {
				filterEvent = &ev
			}
		} else {
			filterEventID = ""
		}
	}

	byUser := make(map[uuid.UUID][]gen.ListStaffEventAssignmentsRow)
	assignedToFilter := make(map[uuid.UUID]bool)
	for _, a := range assignments {
		byUser[a.UserID] = append(byUser[a.UserID], a)
		if filterEvent != nil && a.EventID == filterUUID {
			assignedToFilter[a.UserID] = true
		}
	}

	var rows []StaffMemberView
	for _, u := range staffUsers {
		if filterEvent != nil && !assignedToFilter[u.ID] {
			continue
		}
		rows = append(rows, StaffMemberView{
			User:        u,
			Assignments: byUser[u.ID],
		})
	}

	h.renderAdmin(w, r, "admin/staff", web.PageData{
		Title:     "Door Staff | Admin",
		ActiveNav: "admin_staff",
		Success:   strings.TrimSpace(r.URL.Query().Get("success")),
		Error:     strings.TrimSpace(r.URL.Query().Get("error")),
		Data: map[string]any{
			"Staff":            rows,
			"AssignableEvents": assignableEvents,
			"FilterEvent":      filterEvent,
			"FilterEventID":    filterEventID,
			"ConfirmRemove":    strings.TrimSpace(r.URL.Query().Get("confirm_remove")),
		},
	})
}

func (h *Handler) AddDoorStaff(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.respondError(w, r, http.StatusBadRequest, "Invalid form submission", err)
		return
	}
	adminUser := auth.CurrentUser(r)
	if adminUser == nil || adminUser.Role != "admin" {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
	filterEventID := strings.TrimSpace(r.FormValue("filter_event_id"))
	if email == "" {
		http.Redirect(w, r, staffRedirectURL("error", "Please enter an email address.", filterEventID), http.StatusSeeOther)
		return
	}

	target, err := h.db.Queries.GetUserByEmail(r.Context(), email)
	if errors.Is(err, pgx.ErrNoRows) {
		http.Redirect(w, r, staffRedirectURL("error", "Ask them to register on the site first, then add them here", filterEventID), http.StatusSeeOther)
		return
	}
	if err != nil {
		h.respondError(w, r, http.StatusInternalServerError, "Failed to look up user", err)
		return
	}

	if target.ID == adminUser.ID || target.Role == "admin" {
		http.Redirect(w, r, staffRedirectURL("error", "Admin accounts cannot be modified from this screen.", filterEventID), http.StatusSeeOther)
		return
	}
	if target.Role == "staff" {
		http.Redirect(w, r, staffRedirectURL("error", "This user already has door staff access.", filterEventID), http.StatusSeeOther)
		return
	}
	if target.Role != "member" || !target.IsActive {
		http.Redirect(w, r, staffRedirectURL("error", "Only active member accounts can be promoted to door staff.", filterEventID), http.StatusSeeOther)
		return
	}

	err = h.db.WithTx(r.Context(), func(q *gen.Queries, _ pgx.Tx) error {
		if _, err := q.UpdateUserRole(r.Context(), gen.UpdateUserRoleParams{
			ID:   target.ID,
			Role: "staff",
		}); err != nil {
			return err
		}
		return q.RevokeAllUserSessions(r.Context(), target.ID)
	})
	if err != nil {
		h.respondError(w, r, http.StatusInternalServerError, "Failed to promote member to door staff", err)
		return
	}

	if h.audit != nil {
		_ = h.audit.Log(r.Context(), &adminUser.ID, adminUser.Role, "promote_door_staff", "user", target.ID.String(), map[string]any{
			"role": "member",
		}, map[string]any{
			"role":  "staff",
			"email": target.Email,
		}, httpx.ClientIP(r))
	}

	http.Redirect(w, r, staffRedirectURL("success", "Door staff access granted. Existing sessions were revoked so the new role applies on next login.", filterEventID), http.StatusSeeOther)
}

func (h *Handler) AssignStaffEvent(w http.ResponseWriter, r *http.Request) {
	adminUser := auth.CurrentUser(r)
	if adminUser == nil || adminUser.Role != "admin" {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	staffID, err := parseStaffUserID(r.URL.Path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		h.respondError(w, r, http.StatusBadRequest, "Invalid form submission", err)
		return
	}
	filterEventID := strings.TrimSpace(r.FormValue("filter_event_id"))
	eventID, err := uuid.Parse(strings.TrimSpace(r.FormValue("event_id")))
	if err != nil {
		http.Redirect(w, r, staffRedirectURL("error", "Please select a valid event.", filterEventID), http.StatusSeeOther)
		return
	}

	target, err := h.db.Queries.GetUserByID(r.Context(), staffID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if target.ID == adminUser.ID || target.Role != "staff" {
		http.Redirect(w, r, staffRedirectURL("error", "Only door staff accounts can be assigned to events here.", filterEventID), http.StatusSeeOther)
		return
	}

	if _, err := h.db.Queries.GetEventByID(r.Context(), eventID); err != nil {
		http.Redirect(w, r, staffRedirectURL("error", "Selected event not found.", filterEventID), http.StatusSeeOther)
		return
	}

	if err := h.db.Queries.AssignEventStaff(r.Context(), gen.AssignEventStaffParams{
		EventID: eventID,
		UserID:  staffID,
	}); err != nil {
		h.respondError(w, r, http.StatusInternalServerError, "Failed to assign event", err)
		return
	}

	if h.audit != nil {
		_ = h.audit.Log(r.Context(), &adminUser.ID, adminUser.Role, "assign_event_staff", "event_staff", staffID.String(), nil, map[string]any{
			"event_id": eventID.String(),
			"user_id":  staffID.String(),
		}, httpx.ClientIP(r))
	}

	http.Redirect(w, r, staffRedirectURL("success", "Assigned staff member to event.", filterEventID), http.StatusSeeOther)
}

func (h *Handler) RemoveStaffEvent(w http.ResponseWriter, r *http.Request) {
	adminUser := auth.CurrentUser(r)
	if adminUser == nil || adminUser.Role != "admin" {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	staffID, err := parseStaffUserID(r.URL.Path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		h.respondError(w, r, http.StatusBadRequest, "Invalid form submission", err)
		return
	}
	filterEventID := strings.TrimSpace(r.FormValue("filter_event_id"))
	eventID, err := uuid.Parse(strings.TrimSpace(r.FormValue("event_id")))
	if err != nil {
		http.Redirect(w, r, staffRedirectURL("error", "Invalid event ID.", filterEventID), http.StatusSeeOther)
		return
	}

	target, err := h.db.Queries.GetUserByID(r.Context(), staffID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if target.ID == adminUser.ID || target.Role == "admin" {
		http.Redirect(w, r, staffRedirectURL("error", "Admin accounts cannot be modified from this screen.", filterEventID), http.StatusSeeOther)
		return
	}

	if err := h.db.Queries.RemoveEventStaff(r.Context(), gen.RemoveEventStaffParams{
		EventID: eventID,
		UserID:  staffID,
	}); err != nil {
		h.respondError(w, r, http.StatusInternalServerError, "Failed to remove event assignment", err)
		return
	}

	if h.audit != nil {
		_ = h.audit.Log(r.Context(), &adminUser.ID, adminUser.Role, "remove_event_staff", "event_staff", staffID.String(), map[string]any{
			"event_id": eventID.String(),
			"user_id":  staffID.String(),
		}, nil, httpx.ClientIP(r))
	}

	http.Redirect(w, r, staffRedirectURL("success", "Removed event assignment.", filterEventID), http.StatusSeeOther)
}

func (h *Handler) RemoveStaffAccess(w http.ResponseWriter, r *http.Request) {
	adminUser := auth.CurrentUser(r)
	if adminUser == nil || adminUser.Role != "admin" {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	staffID, err := parseStaffUserID(r.URL.Path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	_ = r.ParseForm()
	filterEventID := strings.TrimSpace(r.FormValue("filter_event_id"))

	target, err := h.db.Queries.GetUserByID(r.Context(), staffID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if target.ID == adminUser.ID || target.Role == "admin" {
		http.Redirect(w, r, staffRedirectURL("error", "Admin accounts cannot be demoted from this screen.", filterEventID), http.StatusSeeOther)
		return
	}
	if target.Role != "staff" {
		http.Redirect(w, r, staffRedirectURL("error", "User is not currently door staff.", filterEventID), http.StatusSeeOther)
		return
	}

	err = h.db.WithTx(r.Context(), func(q *gen.Queries, _ pgx.Tx) error {
		if _, err := q.UpdateUserRole(r.Context(), gen.UpdateUserRoleParams{
			ID:   staffID,
			Role: "member",
		}); err != nil {
			return err
		}
		if err := q.DeleteAllEventStaffForUser(r.Context(), staffID); err != nil {
			return err
		}
		return q.RevokeAllUserSessions(r.Context(), staffID)
	})
	if err != nil {
		h.respondError(w, r, http.StatusInternalServerError, "Failed to remove staff access", err)
		return
	}

	if h.audit != nil {
		_ = h.audit.Log(r.Context(), &adminUser.ID, adminUser.Role, "remove_door_staff", "user", staffID.String(), map[string]any{
			"role": "staff",
		}, map[string]any{
			"role":  "member",
			"email": target.Email,
		}, httpx.ClientIP(r))
	}

	http.Redirect(w, r, staffRedirectURL("success", "Door staff access removed and all active sessions revoked.", filterEventID), http.StatusSeeOther)
}

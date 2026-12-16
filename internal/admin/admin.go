package admin

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/notify"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

var mpesaReceiptRegex = regexp.MustCompile(`^[A-Z0-9]{10}$`)

func parseTransactionTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	nairobiLoc, err := time.LoadLocation("Africa/Nairobi")
	if err != nil {
		nairobiLoc = time.FixedZone("EAT", 3*3600)
	}
	formats := []string{
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04",
		"2006-01-02T15:04",
		"20060102150405", // Daraja 14-digit format
		"2006-01-02",
	}
	for _, fmtStr := range formats {
		if t, err := time.ParseInLocation(fmtStr, s, nairobiLoc); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func jsonDetail(msg string) []byte {
	b, _ := json.Marshal(map[string]string{"detail": msg})
	return b
}

type Handler struct {
	db          *db.DB
	engine      *web.Engine
	audit       *audit.Service
	notify      *notify.Service
	logger      *slog.Logger
	expireHooks db.ExpiryReleaseHooks
	mediaDir    string
	appBaseURL  string
}

// SetMediaDir configures the directory where uploaded gallery photos are stored.
func (h *Handler) SetMediaDir(dir string) {
	h.mediaDir = dir
}

// SetAppBaseURL configures the public base URL used in verification links.
func (h *Handler) SetAppBaseURL(u string) {
	h.appBaseURL = strings.TrimRight(strings.TrimSpace(u), "/")
}

func (h *Handler) SetExpiryReleaseHooksForTest(hooks db.ExpiryReleaseHooks) {
	h.expireHooks = hooks
}

func NewHandler(database *db.DB, engine *web.Engine, audit *audit.Service, notify *notify.Service, logger *slog.Logger) *Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handler{
		db:     database,
		engine: engine,
		audit:  audit,
		notify: notify,
		logger: logger,
	}
}

func (h *Handler) renderAdmin(w http.ResponseWriter, r *http.Request, pageKey string, data web.PageData) {
	if h.db != nil && h.db.Queries != nil {
		if cnt, err := h.db.Queries.CountAdminAttentionQueue(r.Context()); err == nil {
			data.AttentionCount = cnt
		}
	}
	h.engine.Render(w, r, pageKey, data)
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

	scannedByEvent := make(map[string]string)
	if scanRows, sErr := h.db.Queries.CountCheckedInByEvent(r.Context()); sErr == nil {
		for _, sr := range scanRows {
			scannedByEvent[sr.EventID.String()] = fmt.Sprintf("%d / %d", sr.ScannedCount, sr.BookedTickets)
		}
	}

	h.renderAdmin(w, r, "admin/dashboard", web.PageData{
		Title:     "Admin Dashboard | Kisumu Social Adventures",
		ActiveNav: "admin",
		Data: map[string]any{
			"UpcomingCount":  len(upcoming),
			"FlaggedCount":   len(flagged),
			"RefundsCount":   len(dueRefunds),
			"ReportsCount":   openReports,
			"FlaggedList":    flagged,
			"Upcoming":       upcoming,
			"ScannedByEvent": scannedByEvent,
		},
	})
}

func (h *Handler) ListEvents(w http.ResponseWriter, r *http.Request) {
	eventsList, err := h.db.Queries.ListAllEventsAdmin(r.Context())
	if err != nil {
		eventsList = []gen.Event{}
	}
	staffCounts := make(map[string]int32)
	if countRows, cErr := h.db.Queries.CountStaffByEvent(r.Context()); cErr == nil {
		for _, cr := range countRows {
			staffCounts[cr.EventID.String()] = cr.StaffCount
		}
	}

	h.renderAdmin(w, r, "admin/events", web.PageData{
		Title:     "Manage Events | Admin",
		ActiveNav: "admin_events",
		Data: map[string]any{
			"Events":      eventsList,
			"StaffCounts": staffCounts,
		},
	})
}

type attendanceRowView struct {
	Holder      string
	SlotLabel   string
	TicketNo    string
	Reference   string
	PhoneLast3  string
	IsScanned   bool
	StatusLabel string
}

func (h *Handler) ShowEventAttendance(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r)
	if user == nil || user.Role != "admin" {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	idStr := strings.TrimPrefix(r.URL.Path, "/admin/events/")
	idStr = strings.TrimSuffix(idStr, "/attendance")
	eventUUID, err := uuid.Parse(idStr)
	if err != nil {
		h.respondError(w, r, http.StatusBadRequest, "Invalid event ID", err)
		return
	}

	event, err := h.db.Queries.GetEventByID(r.Context(), eventUUID)
	if err != nil {
		h.respondError(w, r, http.StatusNotFound, "Event not found", err)
		return
	}

	show := strings.TrimSpace(r.URL.Query().Get("show"))
	switch show {
	case "scanned", "not_scanned":
	default:
		show = "all"
	}

	q := strings.TrimSpace(r.URL.Query().Get("q"))
	escapedQ := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q)

	summary, err := h.db.Queries.GetEventAttendanceSummary(r.Context(), eventUUID)
	if err != nil {
		h.respondError(w, r, http.StatusInternalServerError, "Failed to load attendance summary", err)
		return
	}

	rows, err := h.db.Queries.ListEventAttendance(r.Context(), gen.ListEventAttendanceParams{
		EventID:      eventUUID,
		ShowFilter:   show,
		EscapedQuery: escapedQ,
	})
	if err != nil {
		h.respondError(w, r, http.StatusInternalServerError, "Failed to load attendance list", err)
		return
	}

	loc, locErr := time.LoadLocation("Africa/Nairobi")
	if locErr != nil {
		loc = time.FixedZone("EAT", 3*3600)
	}

	views := make([]attendanceRowView, 0, len(rows))
	for _, row := range rows {
		statusLabel := "Not yet scanned"
		if row.CheckedInAt.Valid {
			tStr := row.CheckedInAt.Time.In(loc).Format("02 Jan 2006 3:04 PM")
			staffFirst := ""
			if parts := strings.Fields(row.CheckedInByName); len(parts) > 0 {
				staffFirst = parts[0]
			}
			if staffFirst != "" {
				statusLabel = fmt.Sprintf("Scanned at %s by %s", tStr, staffFirst)
			} else {
				statusLabel = fmt.Sprintf("Scanned at %s", tStr)
			}
		}
		views = append(views, attendanceRowView{
			Holder:      row.Holder,
			SlotLabel:   fmt.Sprintf("Slot %d of %d", row.SeatNo, row.TotalSeats),
			TicketNo:    fmt.Sprintf("%s-%d", row.Reference, row.SeatNo),
			Reference:   row.Reference,
			PhoneLast3:  row.PhoneLast3,
			IsScanned:   row.CheckedInAt.Valid,
			StatusLabel: statusLabel,
		})
	}

	notYetScanned := summary.TotalTickets - summary.ScannedCount
	if notYetScanned < 0 {
		notYetScanned = 0
	}

	h.renderAdmin(w, r, "admin/attendance", web.PageData{
		Title:     "Attendance: " + event.Title + " | Admin",
		ActiveNav: "admin_events",
		Data: map[string]any{
			"Event":         event,
			"Summary":       summary,
			"NotYetScanned": notYetScanned,
			"Rows":          views,
			"Show":          show,
			"Query":         q,
		},
	})
}

func (h *Handler) ShowNewEventForm(w http.ResponseWriter, r *http.Request) {
	h.renderAdmin(w, r, "admin/event_form", web.PageData{
		Title:     "Create New Event | Admin",
		ActiveNav: "admin_events",
		Data: map[string]any{
			"IsNew": true,
			"Event": gen.Event{},
		},
	})
}

func parseLines(s string) []string {
	res := []string{}
	for _, line := range strings.Split(s, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			res = append(res, trimmed)
		}
	}
	return res
}

func (h *Handler) getRequestID(r *http.Request) string {
	reqID := httpx.GetRequestID(r)
	if reqID == "" {
		reqID = r.Header.Get("X-Request-ID")
	}
	if reqID == "" {
		reqID = uuid.NewString()
	}
	return reqID
}

func (h *Handler) respondError(w http.ResponseWriter, r *http.Request, status int, userMsg string, err error) {
	reqID := h.getRequestID(r)
	if err != nil {
		h.logger.ErrorContext(r.Context(), userMsg, "error", err, "request_id", reqID)
	} else {
		h.logger.WarnContext(r.Context(), userMsg, "request_id", reqID)
	}
	http.Error(w, fmt.Sprintf("%s (Request ID: %s)", userMsg, reqID), status)
}

// DomainError marks a safe, user-facing validation or business-rule error whose
// message may be shown to the admin browser client.
type DomainError struct {
	Msg string
}

func (e *DomainError) Error() string {
	return e.Msg
}

func domainErr(format string, args ...any) error {
	return &DomainError{Msg: fmt.Sprintf(format, args...)}
}

func (h *Handler) respondDomainOrInternalError(w http.ResponseWriter, r *http.Request, err error, defaultMsg string) {
	if err == nil {
		return
	}
	errMsg := err.Error()
	if strings.Contains(errMsg, "payments_mpesa_receipt_key") {
		h.respondError(w, r, http.StatusBadRequest, "This M-Pesa receipt has already been used on another payment", err)
		return
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505":
			if pgErr.ConstraintName == "events_slug_key" || strings.Contains(pgErr.Detail, "slug") {
				h.respondError(w, r, http.StatusBadRequest, "This slug is already used. Choose another.", err)
				return
			}
		case "23514":
			switch pgErr.ConstraintName {
			case "events_slug_check":
				h.respondError(w, r, http.StatusBadRequest, "Slug must use lowercase letters, numbers, and hyphens only.", err)
				return
			case "events_category_check":
				h.respondError(w, r, http.StatusBadRequest, "Category must be one of: social, adventure, safari, or clubbing.", err)
				return
			case "events_title_check":
				h.respondError(w, r, http.StatusBadRequest, "Event title must be between 3 and 120 characters.", err)
				return
			case "events_ends_chk":
				h.respondError(w, r, http.StatusBadRequest, "Event end date and time must be after the start date and time.", err)
				return
			case "events_closes_chk":
				h.respondError(w, r, http.StatusBadRequest, "Booking close time must be on or before the event start time.", err)
				return
			case "events_seats_chk":
				h.respondError(w, r, http.StatusBadRequest, "Capacity cannot be less than slots currently held or booked.", err)
				return
			}
		}
	}

	var domErr *DomainError
	if errors.As(err, &domErr) {
		h.respondError(w, r, http.StatusBadRequest, domErr.Msg, err)
		return
	}

	h.respondError(w, r, http.StatusInternalServerError, defaultMsg, err)
}

func (h *Handler) parseRequestForm(r *http.Request) error {
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
		return r.ParseMultipartForm(10 << 20)
	}
	return r.ParseForm()
}

func (h *Handler) CreateEvent(w http.ResponseWriter, r *http.Request) {
	if err := h.parseRequestForm(r); err != nil {
		h.respondError(w, r, http.StatusBadRequest, "Invalid form data submitted", err)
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
	startsAtStr := strings.TrimSpace(r.FormValue("starts_at"))
	status := r.FormValue("status")
	isTrip := r.FormValue("is_trip") == "true" || r.FormValue("is_trip") == "on"
	isAdultOnly := r.FormValue("is_adult_only") == "true" || r.FormValue("is_adult_only") == "on"
	coverKey := strings.TrimSpace(r.FormValue("cover_key"))
	coverAlt := strings.TrimSpace(r.FormValue("cover_alt"))

	var savedDiskPath string
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
		if _, fh, fErr := r.FormFile("cover_image"); fErr == nil && fh != nil {
			fileKey, diskPath, _, _, upErr := h.saveValidatedUploadedImage(fh, "events")
			if upErr != nil {
				h.respondDomainOrInternalError(w, r, upErr, "Invalid event cover image")
				return
			}
			coverKey = fileKey
			savedDiskPath = diskPath
		} else if fErr != nil && !errors.Is(fErr, http.ErrMissingFile) {
			h.respondDomainOrInternalError(w, r, domainErr("failed to read uploaded cover image"), "Invalid cover image")
			return
		}
	}

	var coverKeyPtr *string
	if coverKey != "" {
		coverKeyPtr = &coverKey
	}

	included := parseLines(r.FormValue("included"))
	toBring := parseLines(r.FormValue("to_bring"))

	loc, _ := time.LoadLocation("Africa/Nairobi")
	if startsAtStr == "" {
		h.respondError(w, r, http.StatusBadRequest, "Event departure date and time is required", nil)
		return
	}
	startsAt, err := time.ParseInLocation("2006-01-02T15:04", startsAtStr, loc)
	if err != nil {
		h.respondError(w, r, http.StatusBadRequest, "Invalid departure date and time format (must be YYYY-MM-DDTHH:MM)", err)
		return
	}

	var endsAt time.Time
	if endsAtStr := strings.TrimSpace(r.FormValue("ends_at")); endsAtStr != "" {
		parsedEnd, endErr := time.ParseInLocation("2006-01-02T15:04", endsAtStr, loc)
		if endErr != nil {
			h.respondError(w, r, http.StatusBadRequest, "Invalid end date and time format (must be YYYY-MM-DDTHH:MM)", endErr)
			return
		}
		if !parsedEnd.After(startsAt) {
			h.respondError(w, r, http.StatusBadRequest, "Event end date and time must be after the start date and time", nil)
			return
		}
		endsAt = parsedEnd
	} else {
		endsAt = startsAt.Add(db.DefaultEventDuration)
	}

	user := auth.CurrentUser(r)
	var creatorID pgtype.UUID
	if user != nil {
		creatorID = pgtype.UUID{Bytes: user.ID, Valid: true}
	}

	allowInstalments := r.FormValue("allow_instalments") == "true" || r.FormValue("allow_instalments") == "on"
	showCountdown := r.FormValue("show_countdown") == "true" || r.FormValue("show_countdown") == "on"

	var balanceDueAt pgtype.Timestamptz
	if bDueStr := strings.TrimSpace(r.FormValue("balance_due_at")); bDueStr != "" {
		t, err := time.ParseInLocation("2006-01-02T15:04", bDueStr, loc)
		if err != nil {
			h.respondError(w, r, http.StatusBadRequest, "Invalid Balance Due Deadline format (must be YYYY-MM-DDTHH:MM)", err)
			return
		}
		now := time.Now().In(loc)
		if !t.After(now) {
			h.respondError(w, r, http.StatusBadRequest, "Balance Due Deadline override must be in the future (after current time)", nil)
			return
		}
		if !t.Before(startsAt) {
			h.respondError(w, r, http.StatusBadRequest, "Balance Due Deadline override must be before the event departure date and time", nil)
			return
		}
		balanceDueAt = pgtype.Timestamptz{Time: t.UTC(), Valid: true}
	}

	if title == "" {
		h.respondError(w, r, http.StatusBadRequest, "Event title is required", nil)
		return
	}
	if slug == "" {
		h.respondError(w, r, http.StatusBadRequest, "Event slug is required", nil)
		return
	}
	if price < 0 {
		h.respondError(w, r, http.StatusBadRequest, "Event price must be 0 or positive", nil)
		return
	}
	if capacity <= 0 {
		h.respondError(w, r, http.StatusBadRequest, "Event capacity must be at least 1 slot", nil)
		return
	}
	if status == "" {
		status = "published"
	}

	_, err = h.db.Queries.CreateEvent(r.Context(), gen.CreateEventParams{
		Slug:             slug,
		Title:            title,
		Category:         category,
		IsTrip:           isTrip,
		IsAdultOnly:      isAdultOnly,
		Description:      desc,
		Included:         included,
		ToBring:          toBring,
		LocationName:     location,
		MeetingPoint:     meetingPoint,
		StartsAt:         startsAt.UTC(),
		EndsAt:           pgtype.Timestamptz{Time: endsAt.UTC(), Valid: true},
		PriceKes:         int32(price),
		Capacity:         int32(capacity),
		Status:           status,
		CoverKey:         coverKeyPtr,
		CoverAlt:         coverAlt,
		CoverFocalX:      50,
		CoverFocalY:      50,
		CreatedBy:        creatorID,
		AllowInstalments: allowInstalments,
		BalanceDueAt:     balanceDueAt,
		ShowCountdown:    showCountdown,
	})
	if err != nil {
		if savedDiskPath != "" {
			_ = os.Remove(savedDiskPath)
		}
		h.respondDomainOrInternalError(w, r, err, "Failed to create event")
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

func (h *Handler) ShowEditEventForm(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r)
	if user == nil || user.Role != "admin" {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	idStr := strings.TrimPrefix(r.URL.Path, "/admin/events/")
	idStr = strings.TrimSuffix(idStr, "/edit")
	eventUUID, err := uuid.Parse(idStr)
	if err != nil {
		h.respondError(w, r, http.StatusBadRequest, "Invalid event ID", err)
		return
	}

	event, err := h.db.Queries.GetEventByID(r.Context(), eventUUID)
	if err != nil {
		h.respondError(w, r, http.StatusNotFound, "Event not found", err)
		return
	}

	loc, locErr := time.LoadLocation("Africa/Nairobi")
	if locErr != nil {
		loc = time.FixedZone("EAT", 3*3600)
	}

	startsAtInput := event.StartsAt.In(loc).Format("2006-01-02T15:04")
	endsAtInput := ""
	if event.EndsAt.Valid {
		endsAtInput = event.EndsAt.Time.In(loc).Format("2006-01-02T15:04")
	}
	balanceDueInput := ""
	if event.BalanceDueAt.Valid {
		balanceDueInput = event.BalanceDueAt.Time.In(loc).Format("2006-01-02T15:04")
	}

	confOrRes, _ := h.db.Queries.CountConfirmedOrReservedBookingsForEvent(r.Context(), event.ID)
	liveInfo, _ := h.db.Queries.CountLiveBookingsForEvent(r.Context(), event.ID)

	h.renderAdmin(w, r, "admin/event_form", web.PageData{
		Title:     "Edit Event | Admin",
		ActiveNav: "admin_events",
		Data: map[string]any{
			"IsNew":             false,
			"Event":             event,
			"HasBookings":       confOrRes > 0,
			"HasLiveBookings":   liveInfo.LiveCount > 0,
			"StartsAtInput":     startsAtInput,
			"EndsAtInput":       endsAtInput,
			"BalanceDueAtInput": balanceDueInput,
		},
	})
}

func (h *Handler) UpdateEvent(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r)
	if user == nil || user.Role != "admin" {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	idStr := strings.TrimPrefix(r.URL.Path, "/admin/events/")
	idStr = strings.TrimSuffix(idStr, "/edit")
	eventUUID, err := uuid.Parse(idStr)
	if err != nil {
		h.respondError(w, r, http.StatusBadRequest, "Invalid event ID", err)
		return
	}

	existing, err := h.db.Queries.GetEventByID(r.Context(), eventUUID)
	if err != nil {
		h.respondError(w, r, http.StatusNotFound, "Event not found", err)
		return
	}

	if err := h.parseRequestForm(r); err != nil {
		h.respondError(w, r, http.StatusBadRequest, "Invalid form data submitted", err)
		return
	}

	title := strings.TrimSpace(r.FormValue("title"))
	category := r.FormValue("category")
	desc := strings.TrimSpace(r.FormValue("description"))
	location := strings.TrimSpace(r.FormValue("location_name"))
	meetingPoint := strings.TrimSpace(r.FormValue("meeting_point"))
	price, _ := strconv.Atoi(r.FormValue("price_kes"))
	capacity, _ := strconv.Atoi(r.FormValue("capacity"))
	startsAtStr := strings.TrimSpace(r.FormValue("starts_at"))
	isTrip := r.FormValue("is_trip") == "true" || r.FormValue("is_trip") == "on"
	isAdultOnly := r.FormValue("is_adult_only") == "true" || r.FormValue("is_adult_only") == "on"
	allowInstalments := r.FormValue("allow_instalments") == "true" || r.FormValue("allow_instalments") == "on"
	showCountdown := r.FormValue("show_countdown") == "true" || r.FormValue("show_countdown") == "on"
	included := parseLines(r.FormValue("included"))
	toBring := parseLines(r.FormValue("to_bring"))

	if title == "" {
		h.respondError(w, r, http.StatusBadRequest, "Event title is required", nil)
		return
	}
	if price < 0 {
		h.respondError(w, r, http.StatusBadRequest, "Event price must be 0 or positive", nil)
		return
	}
	if capacity <= 0 {
		h.respondError(w, r, http.StatusBadRequest, "Event capacity must be at least 1 slot", nil)
		return
	}

	confOrRes, _ := h.db.Queries.CountConfirmedOrReservedBookingsForEvent(r.Context(), existing.ID)
	if confOrRes > 0 && int32(price) != existing.PriceKes {
		h.respondError(w, r, http.StatusBadRequest, "Price cannot be changed after bookings exist. Contact support.", nil)
		return
	}

	adj := db.AdjustEventSeatsHeldForExpired(r.Context(), h.db.Queries, existing)
	if int32(capacity) < adj.SeatsHeld {
		h.respondError(w, r, http.StatusBadRequest, fmt.Sprintf("Capacity cannot be less than slots currently held or booked (%d).", adj.SeatsHeld), nil)
		return
	}

	loc, locErr := time.LoadLocation("Africa/Nairobi")
	if locErr != nil {
		loc = time.FixedZone("EAT", 3*3600)
	}
	if startsAtStr == "" {
		h.respondError(w, r, http.StatusBadRequest, "Event departure date and time is required", nil)
		return
	}
	startsAt, err := time.ParseInLocation("2006-01-02T15:04", startsAtStr, loc)
	if err != nil {
		h.respondError(w, r, http.StatusBadRequest, "Invalid departure date and time format (must be YYYY-MM-DDTHH:MM)", err)
		return
	}

	var endsAt time.Time
	if endsAtStr := strings.TrimSpace(r.FormValue("ends_at")); endsAtStr != "" {
		parsedEnd, endErr := time.ParseInLocation("2006-01-02T15:04", endsAtStr, loc)
		if endErr != nil {
			h.respondError(w, r, http.StatusBadRequest, "Invalid end date and time format (must be YYYY-MM-DDTHH:MM)", endErr)
			return
		}
		if !parsedEnd.After(startsAt) {
			h.respondError(w, r, http.StatusBadRequest, "Event end date and time must be after the start date and time", nil)
			return
		}
		endsAt = parsedEnd
	} else {
		endsAt = startsAt.Add(db.DefaultEventDuration)
	}

	var balanceDueAt pgtype.Timestamptz
	if bDueStr := strings.TrimSpace(r.FormValue("balance_due_at")); bDueStr != "" {
		t, err := time.ParseInLocation("2006-01-02T15:04", bDueStr, loc)
		if err != nil {
			h.respondError(w, r, http.StatusBadRequest, "Invalid Balance Due Deadline format (must be YYYY-MM-DDTHH:MM)", err)
			return
		}
		if !t.Before(startsAt) {
			h.respondError(w, r, http.StatusBadRequest, "Balance Due Deadline override must be before the event departure date and time", nil)
			return
		}
		balanceDueAt = pgtype.Timestamptz{Time: t.UTC(), Valid: true}
	}

	coverKey := strings.TrimSpace(r.FormValue("cover_key"))
	coverAlt := strings.TrimSpace(r.FormValue("cover_alt"))
	var savedDiskPath string
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
		if _, fh, fErr := r.FormFile("cover_image"); fErr == nil && fh != nil {
			fileKey, diskPath, _, _, upErr := h.saveValidatedUploadedImage(fh, "events")
			if upErr != nil {
				h.respondDomainOrInternalError(w, r, upErr, "Invalid event cover image")
				return
			}
			coverKey = fileKey
			savedDiskPath = diskPath
		} else if fErr != nil && !errors.Is(fErr, http.ErrMissingFile) {
			h.respondDomainOrInternalError(w, r, domainErr("failed to read uploaded cover image"), "Invalid cover image")
			return
		}
	}
	var coverKeyPtr *string
	if coverKey != "" {
		coverKeyPtr = &coverKey
	} else if existing.CoverKey != nil {
		coverKeyPtr = existing.CoverKey
	}

	updated, err := h.db.Queries.UpdateEvent(r.Context(), gen.UpdateEventParams{
		ID:               existing.ID,
		Slug:             existing.Slug, // slug is immutable
		Title:            title,
		Category:         category,
		IsTrip:           isTrip,
		IsAdultOnly:      isAdultOnly,
		Description:      desc,
		Included:         included,
		ToBring:          toBring,
		LocationName:     location,
		MeetingPoint:     meetingPoint,
		Latitude:         existing.Latitude,
		Longitude:        existing.Longitude,
		StartsAt:         startsAt.UTC(),
		EndsAt:           pgtype.Timestamptz{Time: endsAt.UTC(), Valid: true},
		BookingClosesAt:  existing.BookingClosesAt,
		PriceKes:         int32(price),
		Capacity:         int32(capacity),
		Status:           existing.Status,
		CoverKey:         coverKeyPtr,
		CoverAlt:         coverAlt,
		CoverFocalX:      existing.CoverFocalX,
		CoverFocalY:      existing.CoverFocalY,
		RefundPolicy:     existing.RefundPolicy,
		AllowInstalments: allowInstalments,
		BalanceDueAt:     balanceDueAt,
		ShowCountdown:    showCountdown,
	})
	if err != nil {
		if savedDiskPath != "" {
			_ = os.Remove(savedDiskPath)
		}
		h.respondDomainOrInternalError(w, r, err, "Failed to update event")
		return
	}

	if h.audit != nil {
		before := map[string]any{}
		after := map[string]any{}
		if existing.Title != updated.Title {
			before["title"] = existing.Title
			after["title"] = updated.Title
		}
		if existing.Category != updated.Category {
			before["category"] = existing.Category
			after["category"] = updated.Category
		}
		if existing.PriceKes != updated.PriceKes {
			before["price_kes"] = existing.PriceKes
			after["price_kes"] = updated.PriceKes
		}
		if existing.Capacity != updated.Capacity {
			before["capacity"] = existing.Capacity
			after["capacity"] = updated.Capacity
		}
		if !existing.StartsAt.Equal(updated.StartsAt) {
			before["starts_at"] = existing.StartsAt
			after["starts_at"] = updated.StartsAt
		}
		if existing.LocationName != updated.LocationName {
			before["location_name"] = existing.LocationName
			after["location_name"] = updated.LocationName
		}
		if existing.MeetingPoint != updated.MeetingPoint {
			before["meeting_point"] = existing.MeetingPoint
			after["meeting_point"] = updated.MeetingPoint
		}
		_ = h.audit.Log(r.Context(), &user.ID, user.Role, "update_event", "event", updated.Slug, before, after, httpx.ClientIP(r))
	}

	http.Redirect(w, r, "/admin/events?success=Event+updated", http.StatusSeeOther)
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
		h.respondError(w, r, http.StatusInternalServerError, "Failed to load event bookings for CSV export", err)
		return
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=guests-%s.csv", event.Slug))

	cw := csv.NewWriter(w)
	defer cw.Flush()

	// Header
	_ = cw.Write([]string{"Booking Ref", "Holder Name", "Email", "Phone", "Slots", "Total KES", "Status", "Created At"})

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

// BookingAdminView wraps a booking row for admin/bookings.html with computed
// balance and Refund & Void eligibility.
type BookingAdminView struct {
	gen.SearchBookingsAdminRow
	BalanceKes    int32
	CanRefundVoid bool
}

func (h *Handler) ListBookings(w http.ResponseWriter, r *http.Request) {
	const pageSize = 50
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	page := 1
	if p, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("page"))); err == nil && p > 0 {
		page = p
	}

	totalCount, err := h.db.Queries.CountBookingsAdmin(r.Context(), gen.CountBookingsAdminParams{
		Column1: query,
		Column2: statusFilter,
	})
	if err != nil {
		totalCount = 0
	}

	totalPages := int((totalCount + pageSize - 1) / pageSize)
	if totalPages < 1 {
		totalPages = 1
	}
	if page > totalPages {
		page = totalPages
	}
	offset := int32((page - 1) * pageSize)

	rows, err := h.db.Queries.SearchBookingsAdmin(r.Context(), gen.SearchBookingsAdminParams{
		Column1: query,
		Column2: statusFilter,
		Limit:   pageSize,
		Offset:  offset,
	})
	if err != nil {
		rows = []gen.SearchBookingsAdminRow{}
	}

	views := make([]BookingAdminView, len(rows))
	for i, b := range rows {
		bal := b.TotalKes - b.PaidKes
		if bal < 0 {
			bal = 0
		}
		canRefund := (b.Status == "confirmed" || b.Status == "reserved" || b.Status == "needs_refund") && b.PaidKes > 0
		views[i] = BookingAdminView{
			SearchBookingsAdminRow: b,
			BalanceKes:             bal,
			CanRefundVoid:          canRefund,
		}
	}

	h.renderAdmin(w, r, "admin/bookings", web.PageData{
		Title:     "Manage Bookings | Admin",
		ActiveNav: "admin_bookings",
		Data: map[string]any{
			"Bookings":     views,
			"Query":        query,
			"StatusFilter": statusFilter,
			"Page":         page,
			"TotalPages":   totalPages,
			"TotalCount":   totalCount,
			"HasPrev":      page > 1,
			"HasNext":      page < totalPages,
			"PrevPage":     page - 1,
			"NextPage":     page + 1,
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

	h.renderAdmin(w, r, "admin/payments", web.PageData{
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

	h.renderAdmin(w, r, "admin/reserved", web.PageData{
		Title:     "Reserved Bookings (Instalments) | Admin",
		ActiveNav: "admin_reserved",
		Data: map[string]any{
			"Bookings": reserved,
		},
	})
}

// FlaggedPaymentView pairs a flagged payment queue row with computed view flags
// so templates never perform pointer comparisons.
type FlaggedPaymentView struct {
	gen.ListFlaggedPaymentsAdminRow
	IsQuerySuccessFlag bool
}

// BuildFlaggedPaymentViews wraps database flagged payment rows for safe template rendering.
func BuildFlaggedPaymentViews(rows []gen.ListFlaggedPaymentsAdminRow) []FlaggedPaymentView {
	views := make([]FlaggedPaymentView, len(rows))
	for i, fp := range rows {
		views[i] = FlaggedPaymentView{
			ListFlaggedPaymentsAdminRow: fp,
			IsQuerySuccessFlag:          payments.FlagMeansMoneyMayBeTaken(fp.FlaggedReason),
		}
	}
	return views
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
	flaggedViews := BuildFlaggedPaymentViews(flaggedPayments)

	dueRefunds, err := h.db.Queries.ListDueRefundsAdmin(r.Context())
	if err != nil {
		dueRefunds = []gen.ListDueRefundsAdminRow{}
	}

	failedNotifications, err := h.db.Queries.ListFailedNotificationsAdmin(r.Context())
	if err != nil {
		failedNotifications = []gen.ListFailedNotificationsAdminRow{}
	}

	lockedBookings, err := h.db.Queries.ListPaymentLockedBookingsAdmin(r.Context())
	if err != nil {
		lockedBookings = []gen.ListPaymentLockedBookingsAdminRow{}
	}

	h.renderAdmin(w, r, "admin/attention", web.PageData{
		Title:     "Payment & Booking Attention Queue | Admin",
		ActiveNav: "admin_attention",
		Data: map[string]any{
			"Bookings":        attentionBookings,
			"Flagged":         flaggedViews,
			"FlaggedPayments": flaggedViews,
			"Refunds":         dueRefunds,
			"Notifications":   failedNotifications,
			"LockedBookings":  lockedBookings,
		},
	})
}

// OverridePaymentLimit resets the 60-minute payment attempt lockout for a booking and
// its recent phone attempts so a member can retry STK payment immediately. Audited.
func (h *Handler) OverridePaymentLimit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	idStr := strings.TrimPrefix(r.URL.Path, "/admin/bookings/")
	idStr = strings.TrimSuffix(idStr, "/override-payment-limit")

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

	if err := r.ParseForm(); err != nil {
		h.respondDomainOrInternalError(w, r, domainErr("invalid form submission"), "Invalid form submission")
		return
	}
	reason := strings.TrimSpace(r.FormValue("reason"))
	if reason == "" {
		h.respondDomainOrInternalError(w, r, domainErr("a typed override reason is required"), "Override reason is required")
		return
	}

	clientIP := httpx.ClientIP(r)
	now := time.Now()

	err = h.db.WithTx(r.Context(), func(q *gen.Queries, tx pgx.Tx) error {
		bkg, err := q.GetBookingForUpdate(r.Context(), bookingID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domainErr("booking not found")
			}
			return fmt.Errorf("lock booking: %w", err)
		}

		if _, err := q.SetBookingPaymentLimitOverride(r.Context(), gen.SetBookingPaymentLimitOverrideParams{
			ID:                       bkg.ID,
			PaymentLimitOverriddenAt: pgtype.Timestamptz{Time: now, Valid: true},
			PaymentLimitOverriddenBy: pgtype.UUID{Bytes: adminUser.ID, Valid: true},
		}); err != nil {
			return fmt.Errorf("set booking override: %w", err)
		}

		if err := q.OverrideSTKPushAttemptsForBooking(r.Context(), gen.OverrideSTKPushAttemptsForBookingParams{
			BookingID:    bkg.ID,
			OverriddenAt: pgtype.Timestamptz{Time: now, Valid: true},
		}); err != nil {
			return fmt.Errorf("clear booking stk attempts: %w", err)
		}

		if latestPmt, pErr := q.GetLatestPaymentForBooking(r.Context(), bkg.ID); pErr == nil && latestPmt.Phone != "" {
			if err := q.OverrideSTKPushAttemptsForPhone(r.Context(), gen.OverrideSTKPushAttemptsForPhoneParams{
				Phone:        latestPmt.Phone,
				OverriddenAt: pgtype.Timestamptz{Time: now, Valid: true},
				CreatedAt:    now.Add(-60 * time.Minute),
			}); err != nil {
				return fmt.Errorf("clear phone stk attempts: %w", err)
			}
		}

		if h.audit != nil {
			if err := h.audit.Log(r.Context(), &adminUser.ID, adminUser.Role, "payment_limit_override", "booking", bkg.Reference, nil, map[string]any{
				"booking_id": bkg.ID.String(),
				"status":     bkg.Status,
				"reason":     reason,
			}, clientIP); err != nil {
				return fmt.Errorf("audit payment limit override: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		h.respondDomainOrInternalError(w, r, err, "Could not override payment attempt limit")
		return
	}

	http.Redirect(w, r, "/admin/attention", http.StatusSeeOther)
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
			return domainErr("booking is in status '%s', only forfeited bookings can be reinstated", booking.Status)
		}

		// Check if seats can be re-held
		_, err = q.HoldSeats(r.Context(), gen.HoldSeatsParams{
			ID:        booking.EventID,
			SeatsHeld: int32(booking.Seats),
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domainErr("cannot reinstate: event capacity full or event expired")
			}
			return fmt.Errorf("hold seats for reinstate: %w", err)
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
		h.respondDomainOrInternalError(w, r, err, "Failed to reinstate booking")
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
		h.respondError(w, r, http.StatusBadRequest, "Valid target email is required", nil)
		return
	}

	err = h.db.WithTx(r.Context(), func(q *gen.Queries, tx pgx.Tx) error {
		booking, err := q.GetBookingForUpdate(r.Context(), bookingID)
		if err != nil {
			return err
		}
		if booking.Status != "confirmed" && booking.Status != "reserved" {
			return domainErr("cannot transfer booking in status '%s'", booking.Status)
		}

		targetUser, err := q.GetUserByEmail(r.Context(), targetEmail)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domainErr("target user with email %s not found", targetEmail)
			}
			return fmt.Errorf("lookup target user: %w", err)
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
		h.respondDomainOrInternalError(w, r, err, "Failed to transfer booking")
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
		h.respondDomainOrInternalError(w, r, err, "Failed to toggle event countdown")
		return
	}

	if h.audit != nil {
		_ = h.audit.Log(r.Context(), &adminUser.ID, "admin", "event_countdown_toggled", "event", updated.Slug, nil, map[string]any{
			"show_countdown": showCountdown,
		}, httpx.ClientIP(r))
	}

	http.Redirect(w, r, "/admin/events", http.StatusSeeOther)
}

func (h *Handler) ShowCancelEventForm(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimPrefix(r.URL.Path, "/admin/events/")
	idStr = strings.TrimSuffix(idStr, "/cancel")
	reqID := h.getRequestID(r)

	eventUUID, err := uuid.Parse(idStr)
	if err != nil {
		h.logger.WarnContext(r.Context(), "invalid event uuid for cancellation review", "path", httpx.SanitizePath(r.URL.Path), "request_id", reqID)
		http.NotFound(w, r)
		return
	}

	event, err := h.db.Queries.GetEventByID(r.Context(), eventUUID)
	if err != nil {
		h.logger.WarnContext(r.Context(), "event not found for cancellation review", "event_id", eventUUID, "request_id", reqID)
		http.NotFound(w, r)
		return
	}

	counts, err := h.db.Queries.CountLiveBookingsForEvent(r.Context(), eventUUID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "failed to count live bookings for event", "error", err, "event_id", eventUUID, "request_id", reqID)
		http.Error(w, fmt.Sprintf("Failed to load booking summary (Request ID: %s)", reqID), http.StatusInternalServerError)
		return
	}

	bookings, err := h.db.Queries.ListBookingsForEventAdmin(r.Context(), eventUUID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "failed to list bookings for event", "error", err, "request_id", reqID)
		bookings = []gen.ListBookingsForEventAdminRow{}
	}

	var liveBookings []gen.ListBookingsForEventAdminRow
	for _, b := range bookings {
		if b.Status == "confirmed" || b.Status == "reserved" || b.Status == "pending_payment" {
			liveBookings = append(liveBookings, b)
		}
	}

	h.renderAdmin(w, r, "admin/event_cancel_confirm", web.PageData{
		Title:     fmt.Sprintf("Cancel Event: %s | Admin", event.Title),
		ActiveNav: "admin_events",
		Data: map[string]any{
			"Event":          event,
			"LiveCount":      counts.LiveCount,
			"TotalSeats":     counts.TotalSeats,
			"TotalRefundKes": counts.TotalPaidKes,
			"Bookings":       liveBookings,
		},
	})
}

func (h *Handler) ShowPostponeEventForm(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimPrefix(r.URL.Path, "/admin/events/")
	idStr = strings.TrimSuffix(idStr, "/postpone")
	reqID := h.getRequestID(r)

	eventUUID, err := uuid.Parse(idStr)
	if err != nil {
		h.logger.WarnContext(r.Context(), "invalid event uuid for postpone form", "path", httpx.SanitizePath(r.URL.Path), "request_id", reqID)
		http.NotFound(w, r)
		return
	}

	event, err := h.db.Queries.GetEventByID(r.Context(), eventUUID)
	if err != nil {
		h.logger.WarnContext(r.Context(), "event not found for postpone form", "event_id", eventUUID, "request_id", reqID)
		http.NotFound(w, r)
		return
	}

	counts, err := h.db.Queries.CountLiveBookingsForEvent(r.Context(), eventUUID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "failed to count live bookings for event", "error", err, "event_id", eventUUID, "request_id", reqID)
		http.Error(w, fmt.Sprintf("Failed to load booking summary (Request ID: %s)", reqID), http.StatusInternalServerError)
		return
	}

	h.renderAdmin(w, r, "admin/event_postpone", web.PageData{
		Title:     fmt.Sprintf("Postpone Event: %s | Admin", event.Title),
		ActiveNav: "admin_events",
		Data: map[string]any{
			"Event":     event,
			"LiveCount": counts.LiveCount,
		},
	})
}

func (h *Handler) RecordRefundPayout(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimPrefix(r.URL.Path, "/admin/refunds/")
	idStr = strings.TrimSuffix(idStr, "/payout")
	reqID := h.getRequestID(r)

	refundID, err := uuid.Parse(idStr)
	if err != nil {
		h.logger.WarnContext(r.Context(), "invalid refund uuid for payout", "path", httpx.SanitizePath(r.URL.Path), "request_id", reqID)
		http.NotFound(w, r)
		return
	}

	adminUser := auth.CurrentUser(r)
	if adminUser == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, fmt.Sprintf("Invalid request (Request ID: %s)", reqID), http.StatusBadRequest)
		return
	}

	method := strings.TrimSpace(r.FormValue("method"))
	if method == "" {
		method = "mpesa"
	}
	mpesaCode := strings.ToUpper(strings.TrimSpace(r.FormValue("mpesa_code")))
	if mpesaCode != "" && !mpesaReceiptRegex.MatchString(mpesaCode) {
		http.Error(w, fmt.Sprintf("Invalid M-Pesa receipt code: must be 10 uppercase alphanumeric characters (Request ID: %s)", reqID), http.StatusBadRequest)
		return
	}
	note := strings.TrimSpace(r.FormValue("note"))

	var methodPtr, mpesaCodePtr, notePtr *string
	methodPtr = &method
	if mpesaCode != "" {
		mpesaCodePtr = &mpesaCode
	}
	if note != "" {
		notePtr = &note
	}

	recordedBy := pgtype.UUID{Bytes: adminUser.ID, Valid: true}
	refund, err := h.db.Queries.MarkRefundPaid(r.Context(), gen.MarkRefundPaidParams{
		ID:         refundID,
		RecordedBy: recordedBy,
		Method:     methodPtr,
		MpesaCode:  mpesaCodePtr,
		Note:       notePtr,
	})
	if err != nil {
		h.logger.ErrorContext(r.Context(), "failed to mark refund paid", "error", err, "refund_id", refundID, "request_id", reqID)
		http.Error(w, fmt.Sprintf("Failed to record refund payout (Request ID: %s)", reqID), http.StatusInternalServerError)
		return
	}

	if h.audit != nil {
		_ = h.audit.Log(r.Context(), &adminUser.ID, "admin", "refund_payout_recorded", "refund", refund.ID.String(), nil, map[string]any{
			"amount_kes": refund.AmountKes,
			"booking_id": refund.BookingID.String(),
			"method":     method,
			"mpesa_code": mpesaCode,
		}, httpx.ClientIP(r))
	}

	http.Redirect(w, r, "/admin/attention", http.StatusSeeOther)
}

func (h *Handler) ConfirmFlaggedPayment(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	idStr := strings.TrimPrefix(r.URL.Path, "/admin/payments/")
	idStr = strings.TrimSuffix(idStr, "/confirm")

	paymentID, err := uuid.Parse(idStr)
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
		http.Error(w, "Invalid form data", http.StatusBadRequest)
		return
	}

	receipt := strings.ToUpper(strings.TrimSpace(r.FormValue("receipt")))
	if receipt == "" {
		receipt = strings.ToUpper(strings.TrimSpace(r.FormValue("mpesa_receipt")))
	}
	if receipt == "" {
		h.respondDomainOrInternalError(w, r, domainErr("M-Pesa receipt is required"), "Receipt is required to confirm payment")
		return
	}
	if !mpesaReceiptRegex.MatchString(receipt) {
		h.respondDomainOrInternalError(w, r, domainErr("invalid M-Pesa receipt '%s': must be 10 uppercase alphanumeric characters", receipt), "Invalid receipt format")
		return
	}

	var verifiedAmount int32
	if amtStr := strings.TrimSpace(r.FormValue("amount")); amtStr != "" {
		if v, err := strconv.Atoi(amtStr); err == nil && v > 0 {
			verifiedAmount = int32(v)
		} else {
			h.respondDomainOrInternalError(w, r, domainErr("invalid verified amount"), "Verified amount must be a positive integer")
			return
		}
	} else if amtStr := strings.TrimSpace(r.FormValue("amount_kes")); amtStr != "" {
		if v, err := strconv.Atoi(amtStr); err == nil && v > 0 {
			verifiedAmount = int32(v)
		} else {
			h.respondDomainOrInternalError(w, r, domainErr("invalid verified amount"), "Verified amount must be a positive integer")
			return
		}
	} else {
		h.respondDomainOrInternalError(w, r, domainErr("verified received amount is required"), "Verified received amount is required")
		return
	}

	var txnAt pgtype.Timestamptz
	transTimeInput := strings.TrimSpace(r.FormValue("transaction_at"))
	if transTimeInput == "" {
		transTimeInput = strings.TrimSpace(r.FormValue("trans_time"))
	}
	if transTimeInput != "" {
		if t, ok := parseTransactionTime(transTimeInput); ok {
			txnAt = pgtype.Timestamptz{Time: t, Valid: true}
		} else {
			h.respondDomainOrInternalError(w, r, domainErr("invalid transaction time format"), "Invalid transaction time")
			return
		}
	}

	clientIP := httpx.ClientIP(r)

	err = h.db.WithTx(r.Context(), func(q *gen.Queries, tx pgx.Tx) error {
		// 1. Refuse a receipt already used
		existing, err := q.GetPaymentByReceipt(r.Context(), &receipt)
		if err == nil && existing.ID != paymentID {
			return domainErr("M-Pesa receipt %s has already been used on payment %s", receipt, existing.ID)
		} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("check receipt: %w", err)
		}

		// 2. Lock payment FOR UPDATE
		payment, err := q.GetPaymentByIDForUpdate(r.Context(), paymentID)
		if err != nil {
			return fmt.Errorf("lock payment: %w", err)
		}
		if payment.Status != "flagged" {
			return domainErr("payment %s is no longer flagged (already processed: %s)", paymentID, payment.Status)
		}

		// Verified received amount is explicitly required (no silent defaults)
		receivedAmount := verifiedAmount
		if receivedAmount <= 0 {
			return domainErr("verified received amount is required and must be greater than zero")
		}

		// Determine TransactionAt: leave NULL unless admin entered real time or payment already had valid time from callback/statement
		paymentTxnAt := txnAt
		if !paymentTxnAt.Valid && payment.TransactionAt.Valid {
			paymentTxnAt = payment.TransactionAt
		}

		// 3. Lock booking FOR UPDATE
		booking, err := q.GetBookingForUpdate(r.Context(), payment.BookingID)
		if err != nil {
			return fmt.Errorf("lock booking: %w", err)
		}

		nowTime := time.Now()
		hasValidSelfHold := booking.Status == "reserved" ||
			(booking.Status == "pending_payment" && booking.ExpiresAt.Valid && booking.ExpiresAt.Time.After(nowTime))

		// 4. Only bookings whose own seat hold is still valid (reserved, or pending_payment with unexpired hold)
		// may be confirmed and issued tickets. Expired holds and finalized/inactive bookings must NEVER be confirmed
		// or consume another booking's held seats: record the real money, queue a refund, and issue no tickets.
		if !hasValidSelfHold {
			if booking.Status == "pending_payment" {
				cancelReason := "Slot hold expired"
				_, err = q.UpdateBookingStatus(r.Context(), gen.UpdateBookingStatusParams{
					ID:           booking.ID,
					Status:       "expired",
					CancelReason: &cancelReason,
					RefundDueKes: booking.RefundDueKes,
				})
				if err != nil {
					return fmt.Errorf("update booking status expired: %w", err)
				}
				booking.Status = "expired"

				// Release only this booking's held seats on the event
				_, err = q.ReleaseSeats(r.Context(), gen.ReleaseSeatsParams{
					ID:        booking.EventID,
					SeatsHeld: int32(booking.Seats),
				})
				if err != nil {
					return fmt.Errorf("release seats for expired booking: %w", err)
				}

				if booking.PromoCodeID.Valid {
					if _, err := q.ReleasePromo(r.Context(), booking.PromoCodeID.Bytes); err != nil {
						return fmt.Errorf("release promo for expired booking: %w", err)
					}
				}
				if _, err := q.ReleaseCreditUsesForBooking(r.Context(), booking.ID); err != nil {
					return fmt.Errorf("release credit uses for expired booking: %w", err)
				}
			}

			toStatus := "succeeded"
			flagReason := "duplicate_or_overpayment"
			resNote := fmt.Sprintf("Confirmed real money for %s booking; queued for refund review", booking.Status)
			_, err = q.UpdatePaymentStatus(r.Context(), gen.UpdatePaymentStatusParams{
				ID:                payment.ID,
				Status:            toStatus,
				MpesaReceipt:      &receipt,
				CallbackAmountKes: &receivedAmount,
				TransactionAt:     paymentTxnAt,
				FlaggedReason:     &flagReason,
			})
			if err != nil {
				if strings.Contains(err.Error(), "payments_mpesa_receipt_key") || strings.Contains(err.Error(), "unique constraint") {
					return domainErr("M-Pesa receipt %s has already been used on another payment", receipt)
				}
				return fmt.Errorf("update payment status: %w", err)
			}

			_, err = q.ResolvePaymentFlag(r.Context(), gen.ResolvePaymentFlagParams{
				ID:             payment.ID,
				Status:         toStatus,
				ResolvedBy:     pgtype.UUID{Bytes: adminUser.ID, Valid: true},
				ResolutionNote: &resNote,
			})
			if err != nil {
				return fmt.Errorf("resolve payment flag: %w", err)
			}

			// Check carry-forward credits (ensure credit and refund never cover the same payment)
			sourceCredits, err := q.GetCreditsBySourceBookingID(r.Context(), pgtype.UUID{Bytes: booking.ID, Valid: true})
			var activeOrUsedCredits int32
			if err == nil {
				for _, sc := range sourceCredits {
					if sc.Status != "cancelled" {
						activeOrUsedCredits += sc.AmountKes
					}
				}
			}

			// Check existing refunds for this booking/payment to ensure double click safety
			existingRefunds, err := q.GetRefundsForBooking(r.Context(), booking.ID)
			if err != nil {
				return fmt.Errorf("get existing refunds: %w", err)
			}
			for _, rf := range existingRefunds {
				if rf.PaymentID.Valid && rf.PaymentID.Bytes == payment.ID {
					return domainErr("a refund for payment %s has already been queued", payment.ID)
				}
			}

			// Queue a refund row for admin review with verified received amount
			refundReason := fmt.Sprintf("Real payment confirmed for %s booking %s: queued for refund review", booking.Status, booking.Reference)
			if activeOrUsedCredits > 0 {
				refundReason += fmt.Sprintf(" (separate from prior carry-forward credit of KES %d)", activeOrUsedCredits)
			}

			_, err = q.InsertRefundForBooking(r.Context(), gen.InsertRefundForBookingParams{
				BookingID: booking.ID,
				PaymentID: pgtype.UUID{Bytes: payment.ID, Valid: true},
				AmountKes: receivedAmount,
				Reason:    refundReason,
			})
			if err != nil {
				return fmt.Errorf("insert refund for booking: %w", err)
			}

			// Update booking refund_due_kes strictly for this new payment (never mix with or duplicate carry-forward credit)
			newRefundDueKes := booking.RefundDueKes + receivedAmount
			_, err = q.UpdateBookingStatus(r.Context(), gen.UpdateBookingStatusParams{
				ID:           booking.ID,
				Status:       booking.Status,
				CancelReason: booking.CancelReason,
				RefundTier:   booking.RefundTier,
				RefundDueKes: newRefundDueKes,
			})
			if err != nil {
				return fmt.Errorf("update booking refund due: %w", err)
			}

			// Log payment event & audit log
			detailMsg := fmt.Sprintf("Payment confirmed with receipt %s for %s booking %s; queued for refund review", receipt, booking.Status, booking.Reference)
			_, err = q.LogPaymentEvent(r.Context(), gen.LogPaymentEventParams{
				PaymentID:  payment.ID,
				FromStatus: &payment.Status,
				ToStatus:   toStatus,
				Source:     "admin",
				Detail:     jsonDetail(detailMsg),
				CreatedBy:  pgtype.UUID{Bytes: adminUser.ID, Valid: true},
			})
			if err != nil {
				return fmt.Errorf("log payment event: %w", err)
			}

			if h.audit != nil {
				_ = h.audit.Log(r.Context(), &adminUser.ID, adminUser.Role, "confirm_flagged_payment_queued_refund", "payment", payment.ID.String(), map[string]any{
					"previous_status": payment.Status,
					"booking_status":  booking.Status,
				}, map[string]any{
					"new_status":    toStatus,
					"mpesa_receipt": receipt,
					"booking_id":    booking.ID,
					"booking_ref":   booking.Reference,
					"refund_queued": receivedAmount,
				}, clientIP)
			}

			return nil
		}

		// 5. Booking has a valid self-hold (reserved or unexpired pending_payment),
		// matching processor.go's success path seat accounting.
		remainingBalance := booking.TotalKes - booking.PaidKes

		depositPercent := 50
		if sVal, err := q.GetSetting(r.Context(), "instalment_deposit_percent"); err == nil {
			var sStr string
			_ = json.Unmarshal(sVal, &sStr)
			if n, err := strconv.Atoi(sStr); err == nil && n > 0 {
				depositPercent = n
			}
		}

		minInstalmentKes := int32(500)
		if sVal, err := q.GetSetting(r.Context(), "instalment_min_kes"); err == nil {
			var sStr string
			_ = json.Unmarshal(sVal, &sStr)
			if n, err := strconv.Atoi(sStr); err == nil && n > 0 {
				minInstalmentKes = int32(n)
			}
		}

		// Apply plan underpayment and instalment deposit / minimum rules
		if booking.Plan == "full" {
			if receivedAmount < remainingBalance {
				return domainErr("underpayment: full booking requires KES %d, but verified amount received is KES %d", remainingBalance, receivedAmount)
			}
		} else if booking.Plan == "instalment" {
			if booking.PaidKes == 0 {
				minDeposit := int32(math.Ceil(float64(booking.TotalKes) * float64(depositPercent) / 100.0))
				if receivedAmount < minDeposit {
					return domainErr("underpayment: initial instalment must be at least %d%% (KES %d), but verified amount received is KES %d", depositPercent, minDeposit, receivedAmount)
				}
			} else {
				minAllowed := minInstalmentKes
				if remainingBalance < minAllowed {
					minAllowed = remainingBalance
				}
				if receivedAmount < minAllowed {
					return domainErr("underpayment: instalment must be at least KES %d or remaining balance (KES %d), but verified amount received is KES %d", minAllowed, remainingBalance, receivedAmount)
				}
			}
		}

		// Handle overpayment
		var creditedKes int32
		var overpaymentKes int32
		if receivedAmount > remainingBalance {
			creditedKes = remainingBalance
			overpaymentKes = receivedAmount - remainingBalance
		} else {
			creditedKes = receivedAmount
			overpaymentKes = 0
		}

		newPaidKes := booking.PaidKes + creditedKes
		newBookingStatus := "confirmed"
		if booking.Plan == "instalment" && newPaidKes < booking.TotalKes {
			newBookingStatus = "reserved"
		}

		// 6. Update payment to succeeded
		toStatus := "succeeded"
		resNote := fmt.Sprintf("Confirmed verified amount KES %d by admin after checking statement", receivedAmount)
		_, err = q.UpdatePaymentStatus(r.Context(), gen.UpdatePaymentStatusParams{
			ID:                payment.ID,
			Status:            toStatus,
			MpesaReceipt:      &receipt,
			CallbackAmountKes: &receivedAmount,
			TransactionAt:     paymentTxnAt,
		})
		if err != nil {
			if strings.Contains(err.Error(), "payments_mpesa_receipt_key") || strings.Contains(err.Error(), "unique constraint") {
				return domainErr("M-Pesa receipt %s has already been used on another payment", receipt)
			}
			return fmt.Errorf("update payment status succeeded: %w", err)
		}

		_, err = q.ResolvePaymentFlag(r.Context(), gen.ResolvePaymentFlagParams{
			ID:             payment.ID,
			Status:         toStatus,
			ResolvedBy:     pgtype.UUID{Bytes: adminUser.ID, Valid: true},
			ResolutionNote: &resNote,
		})
		if err != nil {
			return fmt.Errorf("resolve payment flag: %w", err)
		}

		// If there is an overpayment, queue a refund for the excess
		if overpaymentKes > 0 {
			refundReason := fmt.Sprintf("Overpayment on booking %s: received KES %d, applied KES %d, excess KES %d", booking.Reference, receivedAmount, creditedKes, overpaymentKes)

			// Double-check no refund for this payment already
			existingRefunds, err := q.GetRefundsForBooking(r.Context(), booking.ID)
			if err != nil {
				return fmt.Errorf("get existing refunds: %w", err)
			}
			for _, rf := range existingRefunds {
				if rf.PaymentID.Valid && rf.PaymentID.Bytes == payment.ID {
					return domainErr("a refund for payment %s has already been queued", payment.ID)
				}
			}

			_, err = q.InsertRefundForBooking(r.Context(), gen.InsertRefundForBookingParams{
				BookingID: booking.ID,
				PaymentID: pgtype.UUID{Bytes: payment.ID, Valid: true},
				AmountKes: overpaymentKes,
				Reason:    refundReason,
			})
			if err != nil {
				return fmt.Errorf("queue overpayment refund: %w", err)
			}

			newRefundDueKes := booking.RefundDueKes + overpaymentKes
			_, err = q.UpdateBookingStatus(r.Context(), gen.UpdateBookingStatusParams{
				ID:           booking.ID,
				Status:       booking.Status,
				CancelReason: booking.CancelReason,
				RefundTier:   booking.RefundTier,
				RefundDueKes: newRefundDueKes,
			})
			if err != nil {
				return fmt.Errorf("update booking refund due: %w", err)
			}
		}

		// 7. Complete booking in one transaction
		_, err = q.UpdateBookingPaidAndStatus(r.Context(), gen.UpdateBookingPaidAndStatusParams{
			ID:      booking.ID,
			Status:  newBookingStatus,
			PaidKes: newPaidKes,
		})
		if err != nil {
			return fmt.Errorf("update booking: %w", err)
		}

		// 8. Issue tickets if confirmed (idempotent)
		if newBookingStatus == "confirmed" {
			bookingOwner, _ := q.GetUserByID(r.Context(), booking.UserID)
			existingTickets, err := q.GetTicketsForBooking(r.Context(), booking.ID)
			if err != nil {
				return fmt.Errorf("get tickets: %w", err)
			}
			issuedSeats := make(map[int16]bool)
			for _, t := range existingTickets {
				issuedSeats[t.SeatNo] = true
			}

			for seatNo := int16(1); seatNo <= booking.Seats; seatNo++ {
				if issuedSeats[seatNo] {
					continue
				}
				code, err := payments.GenerateTicketCode()
				if err != nil {
					return fmt.Errorf("generate ticket code: %w", err)
				}
				_, err = q.CreateTicket(r.Context(), gen.CreateTicketParams{
					BookingID:  booking.ID,
					SeatNo:     seatNo,
					Code:       code,
					HolderName: db.ResolveSlotHolderName(booking.SlotHolderNames, seatNo, bookingOwner.FullName),
				})
				if err != nil {
					return fmt.Errorf("create ticket seat %d: %w", seatNo, err)
				}
			}
		}

		// 7. Write audit log
		if h.audit != nil {
			_ = h.audit.Log(r.Context(), &adminUser.ID, adminUser.Role, "confirm_flagged_payment", "payment", payment.ID.String(), map[string]any{
				"previous_status": payment.Status,
				"flagged_reason":  payment.FlaggedReason,
			}, map[string]any{
				"new_status":    toStatus,
				"mpesa_receipt": receipt,
				"booking_id":    booking.ID,
				"booking_ref":   booking.Reference,
				"paid_kes":      newPaidKes,
			}, clientIP)
		}

		// 8. Log payment event
		detailMsg := fmt.Sprintf("Confirmed flagged payment with M-Pesa receipt %s", receipt)
		_, err = q.LogPaymentEvent(r.Context(), gen.LogPaymentEventParams{
			PaymentID:  payment.ID,
			FromStatus: &payment.Status,
			ToStatus:   toStatus,
			Source:     "admin",
			Detail:     jsonDetail(detailMsg),
			CreatedBy:  pgtype.UUID{Bytes: adminUser.ID, Valid: true},
		})
		if err != nil {
			return fmt.Errorf("log payment event: %w", err)
		}

		// 9. Queue confirmation notification
		if h.notify != nil && newBookingStatus == "confirmed" {
			user, _ := q.GetUserByID(r.Context(), booking.UserID)
			event, _ := q.GetEventByID(r.Context(), booking.EventID)
			finalTickets, _ := q.GetTicketsForBooking(r.Context(), booking.ID)
			qrTickets := make([]notify.TicketQRInfo, 0, len(finalTickets))
			for _, t := range finalTickets {
				qrTickets = append(qrTickets, notify.TicketQRInfo{SeatNo: t.SeatNo, Code: t.Code})
			}
			h.notify.SendBookingConfirmed(r.Context(), booking.UserID, user.Email, payment.Phone, booking.Reference, event.Title, event.StartsAt, event.MeetingPoint, int(booking.Seats), newPaidKes, qrTickets)
		}

		return nil
	})

	if err != nil {
		h.respondDomainOrInternalError(w, r, err, "Failed to confirm flagged payment")
		return
	}

	h.logger.Info("confirmed flagged payment",
		slog.String("payment_id", idStr),
		slog.String("receipt", receipt),
		slog.String("admin_id", adminUser.ID.String()),
	)

	http.Redirect(w, r, "/admin/attention", http.StatusSeeOther)
}

// RejectFlaggedPayment rejects or resolves a flagged, initiated or pending payment that was not paid.
// It sets payment status to failed, unblocks hold expiry and forfeiture, logs an audit trail,
// and expires the booking hold if expired.
func (h *Handler) RejectFlaggedPayment(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	idStr := strings.TrimPrefix(r.URL.Path, "/admin/payments/")
	idStr = strings.TrimSuffix(idStr, "/reject")
	idStr = strings.TrimSuffix(idStr, "/resolve")

	paymentID, err := uuid.Parse(idStr)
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
		http.Error(w, "Invalid form data", http.StatusBadRequest)
		return
	}

	const expectedStatementConfirm = "I checked the M-Pesa statement and no money was received"

	reason := strings.TrimSpace(r.FormValue("reason"))
	if reason == "" {
		reason = strings.TrimSpace(r.FormValue("note"))
	}
	if reason == "" {
		h.respondDomainOrInternalError(w, r, domainErr("a typed rejection reason is required"), "Rejection reason is required")
		return
	}

	statementConfirm := strings.TrimSpace(r.FormValue("statement_confirm"))
	if statementConfirm == "" {
		statementConfirm = strings.TrimSpace(r.FormValue("confirm_statement"))
	}

	clientIP := httpx.ClientIP(r)

	err = h.db.WithTx(r.Context(), func(q *gen.Queries, tx pgx.Tx) error {
		// 1. Lock payment FOR UPDATE
		payment, err := q.GetPaymentByIDForUpdate(r.Context(), paymentID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domainErr("payment not found")
			}
			return fmt.Errorf("lock payment: %w", err)
		}

		// 2. Allowed statuses: flagged, initiated, pending
		if payment.Status != "flagged" && payment.Status != "initiated" && payment.Status != "pending" {
			return domainErr("payment %s cannot be rejected in status '%s'", paymentID, payment.Status)
		}

		// 2b. Payments whose flag indicates money may have been taken require explicit statement confirmation
		isQuerySuccessFlag := payments.FlagMeansMoneyMayBeTaken(payment.FlaggedReason)
		if isQuerySuccessFlag && statementConfirm != expectedStatementConfirm {
			return domainErr("explicit confirmation is required before rejecting a query-success payment: %q", expectedStatementConfirm)
		}

		toStatus := "failed"
		resNote := reason

		// Update payment status to failed and record resolution (never set TransactionAt on failed rejection)
		_, err = q.UpdatePaymentStatus(r.Context(), gen.UpdatePaymentStatusParams{
			ID:         payment.ID,
			Status:     toStatus,
			ResultDesc: &resNote,
		})
		if err != nil {
			return fmt.Errorf("update payment status: %w", err)
		}

		_, err = q.ResolvePaymentFlag(r.Context(), gen.ResolvePaymentFlagParams{
			ID:             payment.ID,
			Status:         toStatus,
			ResolvedBy:     pgtype.UUID{Bytes: adminUser.ID, Valid: true},
			ResolutionNote: &resNote,
		})
		if err != nil {
			return fmt.Errorf("resolve payment flag: %w", err)
		}

		// Log payment status event
		_, err = q.LogPaymentEvent(r.Context(), gen.LogPaymentEventParams{
			PaymentID:  payment.ID,
			FromStatus: &payment.Status,
			ToStatus:   toStatus,
			Source:     "admin",
			Detail:     jsonDetail(resNote),
			CreatedBy:  pgtype.UUID{Bytes: adminUser.ID, Valid: true},
		})
		if err != nil {
			return fmt.Errorf("log payment event: %w", err)
		}

		// Audit log
		if h.audit != nil {
			if err := h.audit.Log(r.Context(), &adminUser.ID, adminUser.Role, "reject_flagged_payment", "payment", payment.ID.String(), map[string]any{
				"previous_status": payment.Status,
				"flagged_reason":  payment.FlaggedReason,
			}, map[string]any{
				"new_status":          toStatus,
				"booking_id":          payment.BookingID,
				"reason":              resNote,
				"statement_confirmed": isQuerySuccessFlag,
				"checkout_request_id": payment.CheckoutRequestID,
			}, clientIP); err != nil {
				return fmt.Errorf("audit log: %w", err)
			}
		}

		// Check if the booking hold can now be expired since the blocking payment is failed.
		// Any failure in expiring or releasing seats/promo/credits aborts and rolls back the transaction.
		if _, err := db.ExpireAndReleaseHeldBookings(r.Context(), q, h.logger, h.expireHooks); err != nil {
			return err
		}

		return nil
	})

	if err != nil {
		h.respondDomainOrInternalError(w, r, err, "Could not reject payment")
		return
	}

	h.logger.Info("rejected flagged payment",
		slog.String("payment_id", idStr),
		slog.String("reason", reason),
		slog.String("admin_id", adminUser.ID.String()),
	)

	http.Redirect(w, r, "/admin/attention", http.StatusSeeOther)
}

func (h *Handler) RefundAndVoidBooking(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	idStr := strings.TrimPrefix(r.URL.Path, "/admin/bookings/")
	idStr = strings.TrimSuffix(idStr, "/refund-void")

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

	_ = r.ParseForm()
	reason := strings.TrimSpace(r.FormValue("reason"))
	if reason == "" {
		reason = "Refunded and voided by admin"
	}

	clientIP := httpx.ClientIP(r)

	var cashRefundDue int32
	var creditsRestored int32

	err = h.db.WithTx(r.Context(), func(q *gen.Queries, tx pgx.Tx) error {
		// 1. Lock booking FOR UPDATE
		booking, err := q.GetBookingForUpdate(r.Context(), bookingID)
		if err != nil {
			return fmt.Errorf("lock booking: %w", err)
		}

		// 1a. Restrict allowed statuses: confirmed, reserved, pending_payment, needs_refund
		if booking.Status != "confirmed" && booking.Status != "reserved" && booking.Status != "pending_payment" && booking.Status != "needs_refund" {
			return domainErr("booking %s in status '%s' cannot be refunded and voided (only confirmed, reserved, pending_payment, or needs_refund bookings are allowed)", booking.Reference, booking.Status)
		}

		prevStatus := booking.Status

		// 1b. Check carry-forward credits (prevent refund plus credit)
		sourceCredits, err := q.GetCreditsBySourceBookingID(r.Context(), pgtype.UUID{Bytes: booking.ID, Valid: true})
		if err != nil {
			return fmt.Errorf("get carry-forward credits: %w", err)
		}
		if len(sourceCredits) > 0 {
			var activeOrUsedCredits int32
			for _, sc := range sourceCredits {
				if sc.Status != "cancelled" {
					activeOrUsedCredits += sc.AmountKes
				}
			}
			if activeOrUsedCredits > 0 {
				return domainErr("cannot refund booking %s: carry-forward credit of KES %d was already issued from this booking", booking.Reference, activeOrUsedCredits)
			}
		}

		// 1c. Check existing refunds for this booking (prevent double refunds)
		existingRefunds, err := q.GetRefundsForBooking(r.Context(), booking.ID)
		if err != nil {
			return fmt.Errorf("get existing refunds: %w", err)
		}
		var totalAlreadyPaid int32
		for _, rf := range existingRefunds {
			if rf.Status == "paid" {
				totalAlreadyPaid += rf.AmountKes
			}
		}

		// 2. Handle store credits used to pay for this booking: restore them
		creditUses, err := q.GetCreditUsesForBooking(r.Context(), booking.ID)
		if err != nil {
			return fmt.Errorf("get credit uses: %w", err)
		}
		var creditUsesKes int32
		for _, cu := range creditUses {
			creditUsesKes += cu.AmountKes
		}
		if creditUsesKes > 0 {
			_, err = q.ReleaseCreditUsesForBooking(r.Context(), booking.ID)
			if err != nil {
				return fmt.Errorf("restore store credits: %w", err)
			}
			creditsRestored = creditUsesKes
		}

		// 3. Calculate net cash refundable
		// bookings.total_kes is already net of credits/promos, and bookings.paid_kes tracks cash paid only.
		cashPaid := booking.PaidKes
		if cashPaid < 0 {
			cashPaid = 0
		}
		netCashRefundDue := cashPaid - totalAlreadyPaid
		if netCashRefundDue < 0 {
			netCashRefundDue = 0
		}

		if totalAlreadyPaid > 0 && netCashRefundDue == 0 {
			return domainErr("booking %s has already been fully refunded (KES %d paid)", booking.Reference, totalAlreadyPaid)
		}

		cashRefundDue = netCashRefundDue

		// 4. Update or insert refund record in refunds table (keep accurate money records)
		if netCashRefundDue > 0 {
			refundReason := fmt.Sprintf("%s (Booking %s)", reason, booking.Reference)
			_, err = q.UpsertDueCashRefund(r.Context(), gen.UpsertDueCashRefundParams{
				BookingID: booking.ID,
				AmountKes: netCashRefundDue,
				Reason:    refundReason,
			})
			if err != nil {
				return fmt.Errorf("upsert due refund: %w", err)
			}
		} else {
			// If no cash refund is due (e.g. 0 paid or 100% credit), remove any dangling due refund row
			if err := q.DeleteDueRefundForBooking(r.Context(), booking.ID); err != nil {
				return fmt.Errorf("delete due refund: %w", err)
			}
		}

		// 5. Release seats if held
		if prevStatus == "confirmed" || prevStatus == "reserved" || prevStatus == "pending_payment" {
			_, err = q.ReleaseSeats(r.Context(), gen.ReleaseSeatsParams{
				ID:        booking.EventID,
				SeatsHeld: int32(booking.Seats),
			})
			if err != nil {
				return fmt.Errorf("release seats: %w", err)
			}
		}

		// 6. Release promo if applied
		if booking.PromoCodeID.Valid {
			if _, err := q.ReleasePromo(r.Context(), booking.PromoCodeID.Bytes); err != nil {
				return fmt.Errorf("release promo: %w", err)
			}
		}

		// 7. Void tickets so QR scan rejects them
		err = q.VoidTicketsForBooking(r.Context(), booking.ID)
		if err != nil {
			return fmt.Errorf("void tickets: %w", err)
		}

		// 8. Update booking status to refunded with exact refund_due_kes
		tier := "admin_refund_void"
		_, err = q.UpdateBookingStatus(r.Context(), gen.UpdateBookingStatusParams{
			ID:           booking.ID,
			Status:       "refunded",
			CancelledBy:  pgtype.UUID{Bytes: adminUser.ID, Valid: true},
			CancelReason: &reason,
			RefundTier:   &tier,
			RefundDueKes: netCashRefundDue,
		})
		if err != nil {
			return fmt.Errorf("update booking status: %w", err)
		}

		// 9. Write audit log (make clear it does not send money)
		if h.audit != nil {
			err = h.audit.Log(r.Context(), &adminUser.ID, "admin", "booking_refund_and_void", "booking", booking.Reference, map[string]any{
				"previous_status": prevStatus,
				"paid_kes":        booking.PaidKes,
				"credit_uses_kes": creditUsesKes,
				"seats":           booking.Seats,
			}, map[string]any{
				"status":              "refunded",
				"reason":              reason,
				"cash_refund_due_kes": netCashRefundDue,
				"credits_restored":    creditsRestored,
				"disbursement_note":   "Refund record created and queued for manual payout. This action does not disburse funds.",
			}, clientIP)
			if err != nil {
				return fmt.Errorf("audit log: %w", err)
			}
		}

		// 10. Notification if service present
		if h.notify != nil {
			user, _ := q.GetUserByID(r.Context(), booking.UserID)
			event, _ := q.GetEventByID(r.Context(), booking.EventID)
			phone := ""
			if user.Phone != nil {
				phone = *user.Phone
			}
			h.notify.SendBookingCancelled(r.Context(), booking.UserID, user.Email, phone, booking.Reference, event.Title, booking.PaidKes)
		}

		return nil
	})

	if err != nil {
		h.respondDomainOrInternalError(w, r, err, "Failed to refund and void booking")
		return
	}

	h.logger.Info("refunded and voided booking (queued for manual payout, no money sent)",
		slog.String("booking_id", idStr),
		slog.Int("cash_refund_due_kes", int(cashRefundDue)),
		slog.Int("credits_restored_kes", int(creditsRestored)),
		slog.String("admin_id", adminUser.ID.String()),
	)

	referer := r.Header.Get("Referer")
	if referer == "" {
		referer = "/admin/bookings"
	}
	http.Redirect(w, r, referer, http.StatusSeeOther)
}

func (h *Handler) UpdateEventStatus(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimPrefix(r.URL.Path, "/admin/events/")
	idStr = strings.TrimSuffix(idStr, "/status")
	reqID := h.getRequestID(r)

	eventID, err := uuid.Parse(idStr)
	if err != nil {
		h.logger.WarnContext(r.Context(), "invalid event uuid", "path", httpx.SanitizePath(r.URL.Path), "request_id", reqID)
		http.NotFound(w, r)
		return
	}

	adminUser := auth.CurrentUser(r)
	if adminUser == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, fmt.Sprintf("Bad request (Request ID: %s)", reqID), http.StatusBadRequest)
		return
	}

	newStatus := r.FormValue("status")
	cancelReason := strings.TrimSpace(r.FormValue("cancel_reason"))

	if newStatus != "draft" && newStatus != "published" && newStatus != "cancelled" && newStatus != "completed" && newStatus != "postponed" {
		http.Error(w, fmt.Sprintf("Invalid status '%s' (Request ID: %s)", newStatus, reqID), http.StatusBadRequest)
		return
	}

	loc, _ := time.LoadLocation("Africa/Nairobi")

	switch newStatus {
	case "draft":
		counts, err := h.db.Queries.CountLiveBookingsForEvent(r.Context(), eventID)
		if err != nil {
			h.logger.ErrorContext(r.Context(), "failed to check live bookings for draft revert", "error", err, "event_id", eventID, "request_id", reqID)
			http.Error(w, fmt.Sprintf("Failed to check event bookings (Request ID: %s)", reqID), http.StatusInternalServerError)
			return
		}
		if counts.LiveCount > 0 {
			msg := fmt.Sprintf("Cannot unpublish or move event to draft while there are %d active booking(s). Please cancel or manage existing bookings first.", counts.LiveCount)
			h.logger.WarnContext(r.Context(), "refused draft status change due to live bookings", "event_id", eventID, "live_count", counts.LiveCount, "request_id", reqID)
			http.Error(w, fmt.Sprintf("%s (Request ID: %s)", msg, reqID), http.StatusBadRequest)
			return
		}

		updated, err := h.db.Queries.UpdateEventStatus(r.Context(), gen.UpdateEventStatusParams{
			ID:           eventID,
			Status:       "draft",
			CancelReason: nil,
		})
		if err != nil {
			h.logger.ErrorContext(r.Context(), "failed to revert event to draft", "error", err, "event_id", eventID, "request_id", reqID)
			http.Error(w, fmt.Sprintf("Failed to update event status (Request ID: %s)", reqID), http.StatusInternalServerError)
			return
		}

		if h.audit != nil {
			_ = h.audit.Log(r.Context(), &adminUser.ID, "admin", "event_status_updated", "event", updated.Slug, nil, map[string]any{
				"new_status": "draft",
			}, httpx.ClientIP(r))
		}

	case "completed":
		event, err := h.db.Queries.GetEventByID(r.Context(), eventID)
		if err != nil {
			h.logger.WarnContext(r.Context(), "event not found for completion check", "error", err, "event_id", eventID, "request_id", reqID)
			http.NotFound(w, r)
			return
		}

		endTime := event.StartsAt
		if event.EndsAt.Valid {
			endTime = event.EndsAt.Time
		}
		if time.Now().UTC().Before(endTime.UTC()) {
			msg := fmt.Sprintf("Cannot mark event as completed before its conclusion (%s). Event is still upcoming or in progress.", endTime.In(loc).Format("02 Jan 2006 15:04 MST"))
			h.logger.WarnContext(r.Context(), "refused completed status before end time", "event_id", eventID, "end_time", endTime, "request_id", reqID)
			http.Error(w, fmt.Sprintf("%s (Request ID: %s)", msg, reqID), http.StatusBadRequest)
			return
		}

		updated, err := h.db.Queries.UpdateEventStatus(r.Context(), gen.UpdateEventStatusParams{
			ID:           eventID,
			Status:       "completed",
			CancelReason: nil,
		})
		if err != nil {
			h.logger.ErrorContext(r.Context(), "failed to mark event completed", "error", err, "event_id", eventID, "request_id", reqID)
			http.Error(w, fmt.Sprintf("Failed to update event status (Request ID: %s)", reqID), http.StatusInternalServerError)
			return
		}

		if h.audit != nil {
			_ = h.audit.Log(r.Context(), &adminUser.ID, "admin", "event_status_updated", "event", updated.Slug, nil, map[string]any{
				"new_status": "completed",
			}, httpx.ClientIP(r))
		}

	case "cancelled":
		if cancelReason == "" {
			cancelReason = "Cancelled by KSA management"
		}

		type memberNotice struct {
			userID    uuid.UUID
			email     string
			phone     string
			reference string
			refundKes int32
		}
		var noticesToSend []memberNotice
		var eventTitle string

		err := h.db.WithTx(r.Context(), func(q *gen.Queries, tx pgx.Tx) error {
			// 1. Lock event
			event, err := q.GetEventForUpdate(r.Context(), eventID)
			if err != nil {
				return fmt.Errorf("lock event: %w", err)
			}
			eventTitle = event.Title

			// Idempotent: cancelling twice does nothing the second time
			if event.Status == "cancelled" {
				return nil
			}

			// 2. Lock live bookings
			liveBookings, err := q.GetLiveBookingsForEventForUpdate(r.Context(), eventID)
			if err != nil {
				return fmt.Errorf("lock live bookings: %w", err)
			}

			adminUUID := pgtype.UUID{Bytes: adminUser.ID, Valid: true}
			tier := "event_cancelled_by_ksa"
			var totalRefundKes int32

			for _, b := range liveBookings {
				// Create full due cash refund if paid_kes > 0
				if b.PaidKes > 0 {
					_, err := q.CreateCashRefundForBooking(r.Context(), gen.CreateCashRefundForBookingParams{
						BookingID: b.ID,
						AmountKes: b.PaidKes,
						Reason:    cancelReason,
					})
					if err != nil {
						return fmt.Errorf("create refund for booking %s: %w", b.Reference, err)
					}
					totalRefundKes += b.PaidKes
				}

				// Void issued tickets
				if err := q.VoidTicketsForBooking(r.Context(), b.ID); err != nil {
					return fmt.Errorf("void tickets for booking %s: %w", b.Reference, err)
				}

				// Release promo if applied
				if b.PromoCodeID.Valid {
					if _, err := q.ReleasePromo(r.Context(), b.PromoCodeID.Bytes); err != nil {
						return fmt.Errorf("release promo for booking %s: %w", b.Reference, err)
					}
				}

				// Update booking to cancelled
				_, err = q.UpdateBookingStatus(r.Context(), gen.UpdateBookingStatusParams{
					ID:           b.ID,
					Status:       "cancelled",
					CancelledBy:  adminUUID,
					CancelReason: &cancelReason,
					RefundTier:   &tier,
					RefundDueKes: b.PaidKes,
				})
				if err != nil {
					return fmt.Errorf("cancel booking %s: %w", b.Reference, err)
				}

				phone := ""
				if b.UserPhone != nil {
					phone = *b.UserPhone
				}
				noticesToSend = append(noticesToSend, memberNotice{
					userID:    b.UserID,
					email:     b.UserEmail,
					phone:     phone,
					reference: b.Reference,
					refundKes: b.PaidKes,
				})
			}

			// 3. Reset held seats to 0
			_, err = q.ResetEventSeatsHeld(r.Context(), eventID)
			if err != nil {
				return fmt.Errorf("reset event seats: %w", err)
			}

			// 4. Update event status
			_, err = q.UpdateEventStatus(r.Context(), gen.UpdateEventStatusParams{
				ID:           eventID,
				Status:       "cancelled",
				CancelReason: &cancelReason,
			})
			if err != nil {
				return fmt.Errorf("update event to cancelled: %w", err)
			}

			// 5. Audit log in transaction
			if h.audit != nil {
				err = h.audit.Log(r.Context(), &adminUser.ID, "admin", "event_cancelled_by_ksa", "event", event.Slug, map[string]any{
					"previous_status": event.Status,
				}, map[string]any{
					"status":             "cancelled",
					"cancel_reason":      cancelReason,
					"bookings_cancelled": len(liveBookings),
					"total_refund_kes":   totalRefundKes,
				}, httpx.ClientIP(r))
				if err != nil {
					return fmt.Errorf("audit log: %w", err)
				}
			}

			return nil
		})

		if err != nil {
			h.logger.ErrorContext(r.Context(), "failed to cancel event in transaction", "error", err, "event_id", eventID, "request_id", reqID)
			http.Error(w, fmt.Sprintf("Failed to cancel event: an internal error occurred. (Request ID: %s)", reqID), http.StatusInternalServerError)
			return
		}

		// Queue notifications to affected members
		if h.notify != nil {
			for _, n := range noticesToSend {
				h.notify.SendBookingCancelled(r.Context(), n.userID, n.email, n.phone, n.reference, eventTitle, n.refundKes)
			}
		}

	case "postponed":
		newStartsStr := strings.TrimSpace(r.FormValue("new_starts_at"))
		if newStartsStr == "" {
			http.Error(w, fmt.Sprintf("New departure date is required (Request ID: %s)", reqID), http.StatusBadRequest)
			return
		}

		newStartsAt, err := time.ParseInLocation("2006-01-02T15:04", newStartsStr, loc)
		if err != nil {
			h.logger.WarnContext(r.Context(), "invalid new_starts_at date", "value", newStartsStr, "request_id", reqID)
			http.Error(w, fmt.Sprintf("Invalid departure date format (Request ID: %s)", reqID), http.StatusBadRequest)
			return
		}

		type postponeNotice struct {
			userID          uuid.UUID
			email           string
			phone           string
			reference       string
			oldDate         time.Time
			newDate         time.Time
			newBalanceDueAt *time.Time
		}
		var noticesToSend []postponeNotice
		var eventTitle string

		err = h.db.WithTx(r.Context(), func(q *gen.Queries, tx pgx.Tx) error {
			event, err := q.GetEventForUpdate(r.Context(), eventID)
			if err != nil {
				return fmt.Errorf("lock event: %w", err)
			}
			eventTitle = event.Title

			var endsAt pgtype.Timestamptz
			if newEndsStr := strings.TrimSpace(r.FormValue("new_ends_at")); newEndsStr != "" {
				if t, err := time.ParseInLocation("2006-01-02T15:04", newEndsStr, loc); err == nil {
					endsAt = pgtype.Timestamptz{Time: t.UTC(), Valid: true}
				}
			} else if event.EndsAt.Valid {
				duration := event.EndsAt.Time.Sub(event.StartsAt)
				endsAt = pgtype.Timestamptz{Time: newStartsAt.Add(duration).UTC(), Valid: true}
			}

			var balanceDueAt pgtype.Timestamptz
			if newBDueStr := strings.TrimSpace(r.FormValue("new_balance_due_at")); newBDueStr != "" {
				if t, err := time.ParseInLocation("2006-01-02T15:04", newBDueStr, loc); err == nil {
					balanceDueAt = pgtype.Timestamptz{Time: t.UTC(), Valid: true}
				}
			} else if event.AllowInstalments || event.BalanceDueAt.Valid {
				bTime := newStartsAt.Add(-72 * time.Hour)
				balanceDueAt = pgtype.Timestamptz{Time: bTime.UTC(), Valid: true}
			}

			updatedEvent, err := q.UpdateEventDatesAndPostpone(r.Context(), gen.UpdateEventDatesAndPostponeParams{
				ID:           eventID,
				StartsAt:     newStartsAt.UTC(),
				EndsAt:       endsAt,
				BalanceDueAt: balanceDueAt,
			})
			if err != nil {
				return fmt.Errorf("update event dates and postpone: %w", err)
			}

			if balanceDueAt.Valid {
				err = q.UpdateBookingsBalanceDueForEvent(r.Context(), gen.UpdateBookingsBalanceDueForEventParams{
					EventID:      eventID,
					BalanceDueAt: balanceDueAt,
				})
				if err != nil {
					return fmt.Errorf("update bookings balance due: %w", err)
				}
			}

			liveBookings, err := q.GetLiveBookingsForEventForUpdate(r.Context(), eventID)
			if err != nil {
				return fmt.Errorf("get bookings for notice: %w", err)
			}

			var bDuePtr *time.Time
			if balanceDueAt.Valid {
				bDuePtr = &balanceDueAt.Time
			}

			for _, b := range liveBookings {
				phone := ""
				if b.UserPhone != nil {
					phone = *b.UserPhone
				}
				noticesToSend = append(noticesToSend, postponeNotice{
					userID:          b.UserID,
					email:           b.UserEmail,
					phone:           phone,
					reference:       b.Reference,
					oldDate:         event.StartsAt,
					newDate:         newStartsAt,
					newBalanceDueAt: bDuePtr,
				})
			}

			if h.audit != nil {
				err = h.audit.Log(r.Context(), &adminUser.ID, "admin", "event_postponed", "event", updatedEvent.Slug, map[string]any{
					"previous_starts_at": event.StartsAt,
					"previous_status":    event.Status,
				}, map[string]any{
					"status":             "postponed",
					"new_starts_at":      newStartsAt,
					"new_balance_due_at": bDuePtr,
					"bookings_affected":  len(liveBookings),
				}, httpx.ClientIP(r))
				if err != nil {
					return fmt.Errorf("audit log: %w", err)
				}
			}

			return nil
		})

		if err != nil {
			h.logger.ErrorContext(r.Context(), "failed to postpone event in transaction", "error", err, "event_id", eventID, "request_id", reqID)
			http.Error(w, fmt.Sprintf("Failed to postpone event: an internal error occurred. (Request ID: %s)", reqID), http.StatusInternalServerError)
			return
		}

		if h.notify != nil {
			for _, n := range noticesToSend {
				h.notify.SendEventPostponed(r.Context(), n.userID, n.email, n.phone, n.reference, eventTitle, n.oldDate, n.newDate, n.newBalanceDueAt)
			}
		}

	case "published":
		updated, err := h.db.Queries.UpdateEventStatus(r.Context(), gen.UpdateEventStatusParams{
			ID:           eventID,
			Status:       "published",
			CancelReason: nil,
		})
		if err != nil {
			h.logger.ErrorContext(r.Context(), "failed to publish event", "error", err, "event_id", eventID, "request_id", reqID)
			http.Error(w, fmt.Sprintf("Failed to publish event (Request ID: %s)", reqID), http.StatusInternalServerError)
			return
		}

		if h.audit != nil {
			_ = h.audit.Log(r.Context(), &adminUser.ID, "admin", "event_status_updated", "event", updated.Slug, nil, map[string]any{
				"new_status": "published",
			}, httpx.ClientIP(r))
		}
	}

	http.Redirect(w, r, "/admin/events", http.StatusSeeOther)
}

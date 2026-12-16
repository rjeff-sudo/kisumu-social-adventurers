package tickets

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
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

func (h *Handler) ShowTickets(w http.ResponseWriter, r *http.Request) {
	ref := strings.TrimPrefix(r.URL.Path, "/tickets/")
	user := auth.CurrentUser(r)
	if user == nil {
		next := auth.SanitizeReturnPath(r.URL.RequestURI())
		if next == "" {
			next = "/account"
		}
		http.Redirect(w, r, "/login?next="+url.QueryEscape(next), http.StatusSeeOther)
		return
	}

	booking, err := h.db.Queries.GetBookingByRef(r.Context(), ref)
	if err != nil {
		h.engine.RenderError(w, r, http.StatusNotFound, "Tickets Not Found", "We could not find tickets for that booking reference.")
		return
	}

	if user.ID != booking.UserID && user.Role != "admin" && user.Role != "staff" {
		h.engine.RenderError(w, r, http.StatusNotFound, "Tickets Not Found", "We could not find tickets for that booking reference.")
		return
	}

	if booking.Status != "confirmed" {
		http.Redirect(w, r, "/pay/"+ref, http.StatusSeeOther)
		return
	}

	tickets, err := h.db.Queries.GetTicketsForBooking(r.Context(), booking.ID)
	if err != nil {
		http.Error(w, "Failed to load tickets", http.StatusInternalServerError)
		return
	}

	h.engine.Render(w, r, "booking/tickets", web.PageData{
		Title: "Tickets for " + booking.EventTitle + " | Kisumu Social Adventures",
		Data: map[string]any{
			"Booking": booking,
			"Tickets": tickets,
		},
	})
}

func (h *Handler) ServeTicketQR(w http.ResponseWriter, r *http.Request) {
	// Pattern: /tickets/{ref}/{seat}/qr.png
	user := auth.CurrentUser(r)
	if user == nil {
		http.NotFound(w, r)
		return
	}

	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) < 4 {
		http.NotFound(w, r)
		return
	}
	ref := parts[1]
	seatStr := parts[2]
	seatNo, err := strconv.Atoi(seatStr)
	if err != nil || seatNo < 1 {
		http.NotFound(w, r)
		return
	}

	booking, err := h.db.Queries.GetBookingByRef(r.Context(), ref)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	if user.ID != booking.UserID && user.Role != "admin" && user.Role != "staff" {
		http.NotFound(w, r)
		return
	}

	if booking.Status != "confirmed" {
		http.NotFound(w, r)
		return
	}

	tickets, err := h.db.Queries.GetTicketsForBooking(r.Context(), booking.ID)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	var code string
	for _, t := range tickets {
		if t.SeatNo == int16(seatNo) && !t.VoidedAt.Valid {
			code = t.Code
			break
		}
	}

	if code == "" {
		http.NotFound(w, r)
		return
	}

	// Generate QR code PNG
	png, err := qrcode.Encode(code, qrcode.Medium, 256)
	if err != nil {
		http.Error(w, "Failed to generate QR code", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(png)
}

func sanitizeFilenameRef(ref string) string {
	var b strings.Builder
	for _, r := range ref {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "ticket"
	}
	return b.String()
}

// DownloadTicketPNG renders and serves a single slot ticket as a downloadable PNG.
func (h *Handler) DownloadTicketPNG(w http.ResponseWriter, r *http.Request) {
	// Pattern: /tickets/{ref}/{n}/download.png
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) < 4 || parts[3] != "download.png" {
		http.NotFound(w, r)
		return
	}
	ref := parts[1]
	seatNo, err := strconv.Atoi(parts[2])
	if err != nil || seatNo < 1 {
		http.NotFound(w, r)
		return
	}

	user := auth.CurrentUser(r)
	if user == nil {
		next := auth.SanitizeReturnPath(r.URL.RequestURI())
		if next == "" {
			next = "/account"
		}
		http.Redirect(w, r, "/login?next="+url.QueryEscape(next), http.StatusSeeOther)
		return
	}

	booking, err := h.db.Queries.GetBookingByRef(r.Context(), ref)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	// Exact same owner check as ShowTickets.
	if user.ID != booking.UserID && user.Role != "admin" && user.Role != "staff" {
		http.NotFound(w, r)
		return
	}

	// Confirmed-only check.
	if booking.Status != "confirmed" {
		http.Error(w, "Tickets are only available for confirmed bookings.", http.StatusForbidden)
		return
	}

	if seatNo > int(booking.Seats) {
		http.NotFound(w, r)
		return
	}

	tickets, err := h.db.Queries.GetTicketsForBooking(r.Context(), booking.ID)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	var matched *gen.Ticket
	for i := range tickets {
		if tickets[i].SeatNo == int16(seatNo) {
			matched = &tickets[i]
			break
		}
	}
	if matched == nil || matched.Code == "" {
		http.NotFound(w, r)
		return
	}

	state := db.TicketState(
		*matched,
		gen.Booking{Status: booking.Status},
		gen.Event{StartsAt: booking.EventStartsAt, EndsAt: booking.EventEndsAt},
		time.Now(),
	)
	statusLabel := "PAID - VALID"
	qrOverlay := ""
	switch state {
	case "used":
		statusLabel = fmt.Sprintf("USED - checked in %s", matched.CheckedInAt.Time.In(nairobiLoc()).Format("02 Jan 2006 3:04 PM"))
		qrOverlay = "USED"
	case "expired":
		statusLabel = "EXPIRED - event ended"
		qrOverlay = "EXPIRED"
	case "void":
		if booking.Status == "refunded" {
			statusLabel = "REFUNDED"
		} else {
			statusLabel = "VOID"
		}
		qrOverlay = "VOID"
	}

	var endsAt *time.Time
	if booking.EventEndsAt.Valid {
		t := booking.EventEndsAt.Time
		endsAt = &t
	}
	supportPhone := db.FormatSupportPhone(db.ReadSupportPhone(r.Context(), h.db.Queries))

	holderName := matched.HolderName
	if holderName == "" {
		holderName = booking.UserName
	}

	pngBytes, err := RenderTicketPNG(TicketPNGData{
		Reference:     booking.Reference,
		SeatNo:        seatNo,
		TotalSeats:    int(booking.Seats),
		EventTitle:    booking.EventTitle,
		StartsAt:      booking.EventStartsAt,
		EndsAt:        endsAt,
		Venue:         booking.EventLocation,
		MeetingPoint:  booking.EventMeetingPoint,
		HolderName:    holderName,
		UnitPriceKes:  booking.UnitPriceKes,
		TotalKes:      booking.TotalKes,
		PaidKes:       booking.PaidKes,
		StatusLabel:   statusLabel,
		QROverlay:     qrOverlay,
		QRCodeContent: matched.Code,
		PurchasedAt:   booking.CreatedAt,
		SupportPhone:  supportPhone,
	})
	if err != nil {
		http.Error(w, "Failed to generate ticket image", http.StatusInternalServerError)
		return
	}

	safeRef := sanitizeFilenameRef(booking.Reference)
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="KSA-%s-%d.png"`, safeRef, seatNo))
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(pngBytes)
}

package tickets

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	qrcode "github.com/skip2/go-qrcode"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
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
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) < 4 {
		http.NotFound(w, r)
		return
	}
	ref := parts[1]
	seatStr := parts[2]
	seatNo, err := strconv.Atoi(seatStr)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	booking, err := h.db.Queries.GetBookingByRef(r.Context(), ref)
	if err != nil {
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
		if t.SeatNo == int16(seatNo) {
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
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(png)
}

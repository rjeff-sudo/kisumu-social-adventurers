package booking

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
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

type Handler struct {
	svc    *Service
	db     *db.DB
	engine *web.Engine
	daraja *payments.DarajaClient
	audit  *audit.Service
	notify *notify.Service
}

func NewHandler(svc *Service, database *db.DB, engine *web.Engine, daraja *payments.DarajaClient, audit *audit.Service, notify *notify.Service) *Handler {
	return &Handler{
		svc:    svc,
		db:     database,
		engine: engine,
		daraja: daraja,
		audit:  audit,
		notify: notify,
	}
}

func (h *Handler) ShowBookingForm(w http.ResponseWriter, r *http.Request) {
	slug := strings.TrimPrefix(r.URL.Path, "/book/")
	if slug == "" {
		http.NotFound(w, r)
		return
	}

	event, err := h.db.Queries.GetEventBySlug(r.Context(), slug)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	user := auth.CurrentUser(r)
	if user == nil {
		http.Redirect(w, r, "/login?next=/book/"+slug, http.StatusSeeOther)
		return
	}

	seatsLeft := event.Capacity - event.SeatsHeld
	if seatsLeft <= 0 {
		h.engine.Render(w, r, "booking/sold_out", web.PageData{
			Title: "Event Sold Out | Kisumu Social Adventures",
			Data:  map[string]any{"Event": event},
		})
		return
	}

	h.engine.Render(w, r, "booking/book", web.PageData{
		Title:     "Book Seats | " + event.Title,
		ActiveNav: "events",
		Data: map[string]any{
			"Event":     event,
			"SeatsLeft": seatsLeft,
			"User":      user,
		},
	})
}

func (h *Handler) CheckPromo(w http.ResponseWriter, r *http.Request) {
	code := strings.TrimSpace(r.FormValue("code"))
	slug := strings.TrimPrefix(r.URL.Path, "/book/")
	slug = strings.TrimSuffix(slug, "/promo")

	seatsStr := r.FormValue("seats")
	seats, _ := strconv.Atoi(seatsStr)
	if seats < 1 {
		seats = 1
	}

	event, err := h.db.Queries.GetEventBySlug(r.Context(), slug)
	if err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"valid": false, "message": "Event not found"})
		return
	}

	promo, err := h.db.Queries.GetPromoByCode(r.Context(), code)
	if err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"valid": false, "message": "Invalid or expired promo code"})
		return
	}

	if promo.EventID.Valid && promo.EventID.Bytes != event.ID {
		httpx.JSON(w, http.StatusOK, map[string]any{"valid": false, "message": "This code is not valid for this event"})
		return
	}

	total := event.PriceKes * int32(seats)
	var discount int32 = 0
	if promo.Kind == "percent" {
		discount = (total * promo.Value) / 100
	} else {
		discount = promo.Value
	}
	if discount > total {
		discount = total
	}

	httpx.JSON(w, http.StatusOK, map[string]any{
		"valid":        true,
		"discount_kes": discount,
		"new_total":    total - discount,
		"message":      "Promo code applied successfully!",
	})
}

func (h *Handler) SubmitBooking(w http.ResponseWriter, r *http.Request) {
	slug := strings.TrimPrefix(r.URL.Path, "/book/")
	user := auth.CurrentUser(r)
	if user == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	seats, _ := strconv.Atoi(r.FormValue("seats"))
	promoCode := strings.TrimSpace(r.FormValue("promo_code"))
	adultConfirmed := r.FormValue("adult_confirmed") == "on" || r.FormValue("adult_confirmed") == "true"

	res, err := h.svc.CreateHold(r.Context(), CreateBookingParams{
		UserID:         user.ID,
		EventSlug:      slug,
		Seats:          int32(seats),
		PromoCodeStr:   promoCode,
		AdultConfirmed: adultConfirmed,
		HoldMinutes:    10,
	})
	if err != nil {
		event, _ := h.db.Queries.GetEventBySlug(r.Context(), slug)
		h.engine.Render(w, r, "booking/book", web.PageData{
			Title: "Book Seats",
			Error: err.Error(),
			Data: map[string]any{
				"Event":     event,
				"SeatsLeft": event.Capacity - event.SeatsHeld,
				"User":      user,
			},
		})
		return
	}

	http.Redirect(w, r, "/pay/"+res.Booking.Reference, http.StatusSeeOther)
}

func (h *Handler) ShowPaymentPage(w http.ResponseWriter, r *http.Request) {
	ref := strings.TrimPrefix(r.URL.Path, "/pay/")
	booking, err := h.db.Queries.GetBookingByRef(r.Context(), ref)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	user := auth.CurrentUser(r)
	if user == nil || user.ID != booking.UserID {
		http.NotFound(w, r)
		return
	}

	if booking.Status == "confirmed" {
		http.Redirect(w, r, "/tickets/"+ref, http.StatusSeeOther)
		return
	}

	var secondsLeft int64 = 0
	if booking.ExpiresAt.Valid {
		secondsLeft = int64(time.Until(booking.ExpiresAt.Time).Seconds())
		if secondsLeft < 0 {
			secondsLeft = 0
		}
	}

	h.engine.Render(w, r, "booking/pay", web.PageData{
		Title: "Pay for " + booking.EventTitle + " | Kisumu Social Adventures",
		Data: map[string]any{
			"Booking":     booking,
			"SecondsLeft": secondsLeft,
		},
	})
}

func (h *Handler) StartPayment(w http.ResponseWriter, r *http.Request) {
	ref := strings.TrimPrefix(r.URL.Path, "/pay/")
	ref = strings.TrimSuffix(ref, "/start")

	booking, err := h.db.Queries.GetBookingByRef(r.Context(), ref)
	if err != nil {
		httpx.ErrorJSON(w, http.StatusNotFound, "not_found", "Booking not found", httpx.GetRequestID(r))
		return
	}

	user := auth.CurrentUser(r)
	if user == nil || user.ID != booking.UserID {
		httpx.ErrorJSON(w, http.StatusForbidden, "forbidden", "Unauthorized", httpx.GetRequestID(r))
		return
	}

	phoneToUse := r.FormValue("phone")
	if phoneToUse == "" && user.Phone != nil {
		phoneToUse = *user.Phone
	}

	normPhone, err := auth.NormalizePhone(phoneToUse)
	if err != nil {
		httpx.ErrorJSON(w, http.StatusBadRequest, "invalid_phone", "Please provide a valid Safaricom phone number", httpx.GetRequestID(r))
		return
	}

	// Check if already live payment
	livePayment, err := h.db.Queries.GetLivePaymentForBooking(r.Context(), booking.ID)
	if err == nil {
		httpx.JSON(w, http.StatusOK, map[string]any{
			"status":              "live_payment_exists",
			"checkout_request_id": livePayment.CheckoutRequestID,
		})
		return
	}

	// Initiate STK Push
	stkResult, err := h.daraja.InitiateSTKPush(r.Context(), normPhone, booking.TotalKes, booking.Reference)
	if err != nil {
		httpx.ErrorJSON(w, http.StatusInternalServerError, "stk_failed", err.Error(), httpx.GetRequestID(r))
		return
	}

	// Create payment row in DB
	payment, err := h.db.Queries.CreatePayment(r.Context(), gen.CreatePaymentParams{
		BookingID:         booking.ID,
		AmountKes:         booking.TotalKes,
		Phone:             normPhone,
		MerchantRequestID: &stkResult.MerchantRequestID,
		CheckoutRequestID: &stkResult.CheckoutRequestID,
	})
	if err != nil {
		httpx.ErrorJSON(w, http.StatusInternalServerError, "db_error", "Failed to save payment state", httpx.GetRequestID(r))
		return
	}

	// Update status to pending
	_, _ = h.db.Queries.UpdatePaymentPending(r.Context(), gen.UpdatePaymentPendingParams{
		ID:                payment.ID,
		MerchantRequestID: &stkResult.MerchantRequestID,
		CheckoutRequestID: &stkResult.CheckoutRequestID,
	})

	httpx.JSON(w, http.StatusOK, map[string]any{
		"status":              "prompt_sent",
		"checkout_request_id": stkResult.CheckoutRequestID,
		"message":             "Prompt sent to your phone. Please enter your M-Pesa PIN.",
	})
}

func (h *Handler) PaymentStatus(w http.ResponseWriter, r *http.Request) {
	ref := strings.TrimPrefix(r.URL.Path, "/pay/")
	ref = strings.TrimSuffix(ref, "/status")

	booking, err := h.db.Queries.GetBookingByRef(r.Context(), ref)
	if err != nil {
		httpx.ErrorJSON(w, http.StatusNotFound, "not_found", "Booking not found", httpx.GetRequestID(r))
		return
	}

	user := auth.CurrentUser(r)
	if user == nil || user.ID != booking.UserID {
		httpx.ErrorJSON(w, http.StatusForbidden, "forbidden", "Unauthorized", httpx.GetRequestID(r))
		return
	}

	payment, _ := h.db.Queries.GetLatestPaymentForBooking(r.Context(), booking.ID)

	var paymentStatus = "none"
	var resultCode = ""
	var resultDesc = ""
	if payment.ID != (gen.Payment{}).ID {
		paymentStatus = payment.Status
		if payment.ResultCode != nil {
			resultCode = *payment.ResultCode
		}
		if payment.ResultDesc != nil {
			resultDesc = *payment.ResultDesc
		}
	}

	var secondsLeft int64 = 0
	if booking.ExpiresAt.Valid {
		secondsLeft = int64(time.Until(booking.ExpiresAt.Time).Seconds())
		if secondsLeft < 0 {
			secondsLeft = 0
		}
	}

	redirect := ""
	if booking.Status == "confirmed" {
		redirect = "/tickets/" + booking.Reference
	}

	httpx.JSON(w, http.StatusOK, map[string]any{
		"booking_status": booking.Status,
		"payment_status": paymentStatus,
		"result_code":    resultCode,
		"result_desc":    resultDesc,
		"seconds_left":   secondsLeft,
		"redirect":       redirect,
	})
}

func (h *Handler) AccountBookings(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r)
	if user == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	bookings, err := h.db.Queries.ListBookingsByUser(r.Context(), user.ID)
	if err != nil {
		bookings = []gen.ListBookingsByUserRow{}
	}

	h.engine.Render(w, r, "account/index", web.PageData{
		Title:     "My Account | Kisumu Social Adventures",
		ActiveNav: "account",
		Data: map[string]any{
			"Bookings": bookings,
			"User":     user,
		},
	})
}

func (h *Handler) CancelBooking(w http.ResponseWriter, r *http.Request) {
	ref := strings.TrimPrefix(r.URL.Path, "/account/bookings/")
	ref = strings.TrimSuffix(ref, "/cancel")

	booking, err := h.db.Queries.GetBookingByRef(r.Context(), ref)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	user := auth.CurrentUser(r)
	if user == nil || user.ID != booking.UserID {
		http.NotFound(w, r)
		return
	}

	if booking.EventStartsAt.Before(time.Now()) {
		http.Error(w, "Cannot cancel an event that has already started", http.StatusBadRequest)
		return
	}

	// Calculate cancellation & refund eligibility per KSA Terms Section 5
	hoursBefore := time.Until(booking.EventStartsAt).Hours()
	tier := "tier_late_forfeited"
	var refundKes int32 = 0
	reason := "Late cancellation within 48h: non-transferable and forfeited per Section 5"

	if hoursBefore >= 48 { // Notified at least 48 hours before
		tier = "tier_transfer_carryforward"
		refundKes = booking.TotalKes // Full amount credited toward carry-forward or transfer
		reason = "Cancelled with 48h+ notice: eligible for transfer or carry-forward to next event"
	}
	_ = h.db.WithTx(r.Context(), func(q *gen.Queries, tx pgx.Tx) error {
		// Update booking
		_, err := q.UpdateBookingStatus(r.Context(), gen.UpdateBookingStatusParams{
			ID:           booking.ID,
			Status:       "cancelled",
			CancelledBy:  pgtype.UUID{Bytes: user.ID, Valid: true},
			CancelReason: &reason,
			RefundTier:   &tier,
			RefundDueKes: refundKes,
		})
		if err != nil {
			return err
		}

		// Release seats held
		_, _ = q.ReleaseSeats(r.Context(), gen.ReleaseSeatsParams{
			ID:        booking.EventID,
			SeatsHeld: int32(booking.Seats),
		})

		// Void tickets
		_ = q.VoidTicketsForBooking(r.Context(), booking.ID)

		// Create due refund row if refundable
		if refundKes > 0 {
			_, _ = q.CreateRefund(r.Context(), gen.CreateRefundParams{
				BookingID: booking.ID,
				AmountKes: refundKes,
				Kind:      "cash",
				Tier:      &tier,
				Reason:    reason,
			})
		}

		// Audit trail and notification
		if h.audit != nil {
			_ = h.audit.Log(r.Context(), &user.ID, user.Role, "booking_cancelled", "booking", booking.Reference, map[string]any{"status": "confirmed"}, map[string]any{"status": "cancelled", "tier": tier, "refund": refundKes}, httpx.ClientIP(r))
		}
		if h.notify != nil {
			phone := ""
			if user.Phone != nil {
				phone = *user.Phone
			}
			h.notify.SendBookingCancelled(r.Context(), user.ID, user.Email, phone, booking.Reference, booking.EventTitle, refundKes)
		}

		return nil
	})

	http.Redirect(w, r, "/account", http.StatusSeeOther)
}

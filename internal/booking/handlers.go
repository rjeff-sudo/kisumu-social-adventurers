package booking

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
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

var (
	ErrLivePaymentExists     = errors.New("live payment already in progress")
	ErrFlaggedPaymentPending = errors.New("flagged payment awaiting verification")
	ErrBookingNotPayable     = errors.New("booking is not in a payable status")
	ErrBookingAlreadyPaid    = errors.New("booking has already been paid in full")
	ErrHoldExpired           = errors.New("slot reservation hold has expired")
	ErrBalanceDeadlinePassed = errors.New("balance due deadline has passed")
	ErrBookingNotCancellable error = &DomainError{Msg: "This booking cannot be cancelled from its current status."}
)

func jsonDetail(msg string) []byte {
	b, _ := json.Marshal(map[string]string{"detail": msg})
	return b
}

var (
	bearerRegex  = regexp.MustCompile(`(?i)bearer\s+[a-zA-Z0-9_\-\.]+`)
	basicRegex   = regexp.MustCompile(`(?i)basic\s+[a-zA-Z0-9+/=]+`)
	passkeyRegex = regexp.MustCompile(`(?i)(passkey|password|secret|key)=([^&\s]+)`)
	urlRegex     = regexp.MustCompile(`https?://[^\s"'<>]+`)
)

func redactErrorText(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	s = bearerRegex.ReplaceAllString(s, "Bearer [REDACTED]")
	s = basicRegex.ReplaceAllString(s, "Basic [REDACTED]")
	s = passkeyRegex.ReplaceAllString(s, "$1=[REDACTED]")
	s = urlRegex.ReplaceAllString(s, "[URL REDACTED]")
	return strings.TrimSpace(s)
}

// IsNetworkOrTimeoutError reports whether an STK error leaves the transport outcome
// uncertain (where Safaricom may still have received and dispatched the prompt).
func IsNetworkOrTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "timeout") ||
		strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "i/o timeout") ||
		strings.Contains(msg, "context deadline exceeded") ||
		strings.Contains(msg, "dial tcp") ||
		strings.Contains(msg, "network is unreachable") ||
		strings.Contains(msg, "no such host")
}

type Handler struct {
	svc    *Service
	db     *db.DB
	engine *web.Engine
	daraja *payments.DarajaClient
	audit  *audit.Service
	notify *notify.Service
	nowFn  func() time.Time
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

// SetNowFuncForTest overrides the handler clock in tests.
func (h *Handler) SetNowFuncForTest(fn func() time.Time) {
	h.nowFn = fn
}

func (h *Handler) nowTime() time.Time {
	if h.nowFn != nil {
		return h.nowFn()
	}
	return time.Now()
}

type limitExceededError struct {
	kind    string // "booking" or "phone"
	retryAt time.Time
}

func (e *limitExceededError) Error() string {
	return fmt.Sprintf("%s payment limit exceeded until %s", e.kind, e.retryAt.Format(time.RFC3339))
}

func formatRetryTime(t time.Time) string {
	loc, err := time.LoadLocation("Africa/Nairobi")
	if err != nil {
		loc = time.FixedZone("EAT", 3*3600)
	}
	return t.In(loc).Format("3:04 PM")
}

type bookFormValues struct {
	Seats        int
	PromoCode    string
	Plan         string
	ApplyCredits bool
}

func (h *Handler) buildBookPageData(ctx context.Context, event gen.Event, user *httpx.UserContext, form bookFormValues) map[string]any {
	seatsLeft := event.Capacity - event.SeatsHeld
	if seatsLeft < 0 {
		seatsLeft = 0
	}

	carryForwardEnabled := db.IsCarryForwardEnabled(ctx, h.db.Queries)
	var totalCreditKes int32 = 0
	if carryForwardEnabled {
		if activeCredits, err := h.db.Queries.GetActiveCreditsForUser(ctx, user.ID); err == nil {
			for _, c := range activeCredits {
				totalCreditKes += c.RemainingKes
			}
		}
	}

	depositPercent := 50
	if sVal, err := h.db.Queries.GetSetting(ctx, "instalment_deposit_percent"); err == nil {
		var sStr string
		_ = json.Unmarshal(sVal, &sStr)
		if n, err := strconv.Atoi(sStr); err == nil && n > 0 {
			depositPercent = n
		}
	}

	termsVer := "v1.0"
	if latestTerms, err := h.db.Queries.GetLatestTermsVersion(ctx); err == nil {
		termsVer = latestTerms.Version
	}

	holdMinutes := ReadHoldMinutes(ctx, h.db.Queries)

	selectedSeats := form.Seats
	if selectedSeats < 1 {
		selectedSeats = 1
	} else if selectedSeats > 5 {
		selectedSeats = 5
	}

	selectedPlan := "full"
	if event.AllowInstalments && form.Plan == "instalment" {
		selectedPlan = "instalment"
	}

	return map[string]any{
		"Event":                event,
		"SeatsLeft":            seatsLeft,
		"User":                 user,
		"ActiveCreditKes":      totalCreditKes,
		"HasActiveCredit":      carryForwardEnabled && totalCreditKes > 0,
		"CarryForwardEnabled":  carryForwardEnabled,
		"InstalmentDepositPct": depositPercent,
		"LatestTermsVersion":   termsVer,
		"SelectedSeats":        selectedSeats,
		"SubmittedPromoCode":   form.PromoCode,
		"SelectedPlan":         selectedPlan,
		"IsInstalmentSelected": selectedPlan == "instalment",
		"ApplyCreditsChecked":  carryForwardEnabled && form.ApplyCredits,
		"HoldMinutes":          holdMinutes,
	}
}

func (h *Handler) hasLivePendingBooking(ctx context.Context, userID, eventID uuid.UUID) (string, bool) {
	existing, err := h.db.Queries.GetPendingBookingForUserEvent(ctx, gen.GetPendingBookingForUserEventParams{
		UserID:  userID,
		EventID: eventID,
	})
	if err != nil {
		return "", false
	}
	if !existing.ExpiresAt.Valid || existing.ExpiresAt.Time.After(time.Now()) {
		return existing.Reference, true
	}
	if _, blockErr := h.db.Queries.GetBlockingPaymentForBooking(ctx, existing.ID); blockErr == nil {
		return existing.Reference, true
	}
	return "", false
}

func (h *Handler) renderBookingLookupFailure(w http.ResponseWriter, r *http.Request, err error, slug string) {
	if errors.Is(err, pgx.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	reqID := httpx.GetRequestID(r)
	if reqID == "" {
		reqID = uuid.NewString()
	}
	slog.ErrorContext(r.Context(), "failed to load event for booking",
		"error", err,
		"slug", slug,
		"request_id", reqID,
	)
	http.Error(w, fmt.Sprintf("Unable to load booking page. Please try again. (Request ID: %s)", reqID), http.StatusInternalServerError)
}

func (h *Handler) ShowBookingForm(w http.ResponseWriter, r *http.Request) {
	slug := strings.TrimPrefix(r.URL.Path, "/book/")
	if slug == "" {
		http.NotFound(w, r)
		return
	}

	event, err := h.db.Queries.GetEventBySlug(r.Context(), slug)
	if err != nil {
		h.renderBookingLookupFailure(w, r, err, slug)
		return
	}
	event = db.AdjustEventSeatsHeldForExpired(r.Context(), h.db.Queries, event)

	user := auth.CurrentUser(r)
	if user == nil {
		http.Redirect(w, r, "/login?next=/book/"+slug, http.StatusSeeOther)
		return
	}

	if pendingRef, hasPending := h.hasLivePendingBooking(r.Context(), user.ID, event.ID); hasPending {
		http.Redirect(w, r, "/pay/"+pendingRef, http.StatusSeeOther)
		return
	}

	if closed, reason := db.EventClosedStatus(event, time.Now()); closed {
		if reason == "sold_out" {
			h.engine.Render(w, r, "booking/sold_out", web.PageData{
				Title:     "Event Sold Out | Kisumu Social Adventures",
				ActiveNav: "events",
				Data:      map[string]any{"Event": event},
			})
			return
		}
		h.engine.RenderError(w, r, http.StatusBadRequest, "Booking Closed", ErrEventPast.Error())
		return
	}

	data := h.buildBookPageData(r.Context(), event, user, bookFormValues{
		Seats:        1,
		Plan:         "full",
		ApplyCredits: true,
	})

	h.engine.Render(w, r, "booking/book", web.PageData{
		Title:     "Book Slots | " + event.Title,
		ActiveNav: "events",
		Data:      data,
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
	if slug == "" {
		http.NotFound(w, r)
		return
	}
	user := auth.CurrentUser(r)
	if user == nil {
		http.Redirect(w, r, "/login?next=/book/"+slug, http.StatusSeeOther)
		return
	}

	event, err := h.db.Queries.GetEventBySlug(r.Context(), slug)
	if err != nil {
		h.renderBookingLookupFailure(w, r, err, slug)
		return
	}
	event = db.AdjustEventSeatsHeldForExpired(r.Context(), h.db.Queries, event)

	if pendingRef, hasPending := h.hasLivePendingBooking(r.Context(), user.ID, event.ID); hasPending {
		http.Redirect(w, r, "/pay/"+pendingRef, http.StatusSeeOther)
		return
	}

	if closed, reason := db.EventClosedStatus(event, time.Now()); closed && reason != "sold_out" {
		h.engine.RenderError(w, r, http.StatusBadRequest, "Booking Closed", ErrEventPast.Error())
		return
	}

	_ = r.ParseForm()
	seats, _ := strconv.Atoi(r.FormValue("seats"))
	promoCode := strings.TrimSpace(r.FormValue("promo_code"))
	termsAgreed := r.FormValue("terms_agreed") == "on" || r.FormValue("terms_agreed") == "true"
	adultConfirmed := termsAgreed
	if r.Form.Has("adult_confirmed") {
		adultConfirmed = r.FormValue("adult_confirmed") == "on" || r.FormValue("adult_confirmed") == "true"
	}
	termsVersion := strings.TrimSpace(r.FormValue("terms_version"))
	plan := strings.TrimSpace(r.FormValue("plan"))
	applyCredits := db.IsCarryForwardEnabled(r.Context(), h.db.Queries) &&
		(r.FormValue("apply_credits") == "on" || r.FormValue("apply_credits") == "true")

	formVals := bookFormValues{
		Seats:        seats,
		PromoCode:    promoCode,
		Plan:         plan,
		ApplyCredits: applyCredits,
	}

	if !termsAgreed {
		h.engine.Render(w, r, "booking/book", web.PageData{
			Title:     "Book Slots | " + event.Title,
			ActiveNav: "events",
			Error:     ErrTermsRequired.Error(),
			Data:      h.buildBookPageData(r.Context(), event, user, formVals),
		})
		return
	}

	res, err := h.svc.CreateHold(r.Context(), CreateBookingParams{
		UserID:         user.ID,
		EventSlug:      slug,
		Seats:          int32(seats),
		PromoCodeStr:   promoCode,
		AdultConfirmed: adultConfirmed,
		HoldMinutes:    0,
		Plan:           plan,
		ApplyCredits:   applyCredits,
		TermsVersion:   termsVersion,
		TermsAgreed:    termsAgreed,
	})
	if err != nil {
		var pendingErr *PendingBookingError
		if errors.As(err, &pendingErr) && pendingErr.Reference != "" {
			http.Redirect(w, r, "/pay/"+pendingErr.Reference, http.StatusSeeOther)
			return
		}

		latestEvent, evErr := h.db.Queries.GetEventBySlug(r.Context(), slug)
		if evErr != nil {
			h.renderBookingLookupFailure(w, r, evErr, slug)
			return
		}
		latestEvent = db.AdjustEventSeatsHeldForExpired(r.Context(), h.db.Queries, latestEvent)

		var errMsg string
		var domErr *DomainError
		var insErr *InsufficientSlotsError
		if errors.As(err, &insErr) {
			errMsg = insErr.Error()
		} else if errors.As(err, &domErr) {
			errMsg = domErr.Msg
		} else {
			reqID := httpx.GetRequestID(r)
			if reqID == "" {
				reqID = uuid.NewString()
			}
			slog.ErrorContext(r.Context(), "booking hold creation failed",
				"error", err,
				"slug", slug,
				"user_id", user.ID,
				"request_id", reqID,
			)
			errMsg = fmt.Sprintf("Could not complete your booking right now. Please try again. (Request ID: %s)", reqID)
		}

		h.engine.Render(w, r, "booking/book", web.PageData{
			Title:     "Book Slots | " + latestEvent.Title,
			ActiveNav: "events",
			Error:     errMsg,
			Data:      h.buildBookPageData(r.Context(), latestEvent, user, formVals),
		})
		return
	}

	// If credits covered 100% of the cost, booking is already confirmed!
	if res.Booking.Status == "confirmed" {
		http.Redirect(w, r, "/tickets/"+res.Booking.Reference, http.StatusSeeOther)
		return
	}

	http.Redirect(w, r, "/pay/"+res.Booking.Reference, http.StatusSeeOther)
}

func (h *Handler) ShowPaymentPage(w http.ResponseWriter, r *http.Request) {
	ref := strings.TrimPrefix(r.URL.Path, "/pay/")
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
	if err != nil || user.ID != booking.UserID {
		h.engine.RenderError(w, r, http.StatusNotFound, "Booking Not Found", "We could not find that booking reference.")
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

	remainingBalance := booking.TotalKes - booking.PaidKes

	// Calculate deposit requirement or minimum instalment
	var minPayAmount int32 = remainingBalance
	depositPercent := 50
	if sVal, err := h.db.Queries.GetSetting(r.Context(), "instalment_deposit_percent"); err == nil {
		var sStr string
		_ = json.Unmarshal(sVal, &sStr)
		if n, err := strconv.Atoi(sStr); err == nil && n > 0 {
			depositPercent = n
		}
	}

	minInstalmentKes := int32(500)
	if sVal, err := h.db.Queries.GetSetting(r.Context(), "instalment_min_kes"); err == nil {
		var sStr string
		_ = json.Unmarshal(sVal, &sStr)
		if n, err := strconv.Atoi(sStr); err == nil && n > 0 {
			minInstalmentKes = int32(n)
		}
	}

	if booking.Plan == "instalment" {
		if booking.PaidKes == 0 {
			minPayAmount = int32(math.Ceil(float64(booking.TotalKes) * float64(depositPercent) / 100.0))
		} else {
			if minInstalmentKes < remainingBalance {
				minPayAmount = minInstalmentKes
			} else {
				minPayAmount = remainingBalance
			}
		}
	}

	holdMinutes := ReadHoldMinutes(r.Context(), h.db.Queries)
	_, blockErr := h.db.Queries.GetBlockingPaymentForBooking(r.Context(), booking.ID)
	paymentVerifying := blockErr == nil
	holdExpired := booking.Status == "pending_payment" && booking.ExpiresAt.Valid && !booking.ExpiresAt.Time.After(h.nowTime())

	type slotHolderField struct {
		SlotNo int
		Name   string
	}
	slotHolders := make([]slotHolderField, 0, booking.Seats)
	for i := int16(1); i <= booking.Seats; i++ {
		slotHolders = append(slotHolders, slotHolderField{
			SlotNo: int(i),
			Name:   db.ResolveSlotHolderName(booking.SlotHolderNames, i, booking.UserName),
		})
	}

	h.engine.Render(w, r, "booking/pay", web.PageData{
		Title: "Pay for " + booking.EventTitle + " | Kisumu Social Adventures",
		Data: map[string]any{
			"Booking":          booking,
			"SecondsLeft":      secondsLeft,
			"RemainingBalance": remainingBalance,
			"MinPayAmount":     minPayAmount,
			"DepositPercent":   depositPercent,
			"IsInstalment":     booking.Plan == "instalment",
			"HoldMinutes":      holdMinutes,
			"PaymentVerifying": paymentVerifying,
			"HoldExpired":      holdExpired,
			"SlotHolders":      slotHolders,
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

	// 1. Check booking is payable & unexpired
	now := h.nowTime()
	if booking.Status != "pending_payment" && booking.Status != "reserved" {
		httpx.ErrorJSON(w, http.StatusBadRequest, "not_payable", "This booking is not in a payable status", httpx.GetRequestID(r))
		return
	}
	if booking.Status == "pending_payment" && booking.ExpiresAt.Valid && booking.ExpiresAt.Time.Before(now) {
		httpx.ErrorJSON(w, http.StatusBadRequest, "hold_expired", "Slot reservation hold has expired. Please select slots again.", httpx.GetRequestID(r))
		return
	}
	if booking.Status == "reserved" && booking.BalanceDueAt.Valid && booking.BalanceDueAt.Time.Before(now) {
		httpx.ErrorJSON(w, http.StatusBadRequest, "deadline_passed", "The balance deadline has passed for this booking.", httpx.GetRequestID(r))
		return
	}

	remainingBalance := booking.TotalKes - booking.PaidKes
	if remainingBalance <= 0 {
		httpx.ErrorJSON(w, http.StatusBadRequest, "already_paid", "This booking has already been paid in full", httpx.GetRequestID(r))
		return
	}

	// 2. Validate phone number
	phoneToUse := r.FormValue("phone")
	if phoneToUse == "" && user.Phone != nil {
		phoneToUse = *user.Phone
	}

	normPhone, err := auth.NormalizePhone(phoneToUse)
	if err != nil {
		httpx.ErrorJSON(w, http.StatusBadRequest, "invalid_phone", "Please provide a valid Safaricom phone number (07... or 01...)", httpx.GetRequestID(r))
		return
	}

	// 2b. Save per-slot ticket holder names if provided
	if rawNames := r.Form["holder_names"]; len(rawNames) > 0 {
		names := make([]string, booking.Seats)
		for i := int16(1); i <= booking.Seats; i++ {
			idx := int(i) - 1
			val := ""
			if idx < len(rawNames) {
				val = strings.TrimSpace(rawNames[idx])
			}
			if len([]rune(val)) > 100 {
				httpx.ErrorJSON(w, http.StatusBadRequest, "invalid_holder_name", "Ticket holder name must be 100 characters or fewer.", httpx.GetRequestID(r))
				return
			}
			if val == "" {
				val = db.ResolveSlotHolderName(booking.SlotHolderNames, i, booking.UserName)
			}
			names[idx] = val
		}
		if err := h.db.Queries.UpdateBookingSlotHolderNames(r.Context(), gen.UpdateBookingSlotHolderNamesParams{
			ID:              booking.ID,
			SlotHolderNames: names,
		}); err != nil {
			httpx.ErrorJSON(w, http.StatusInternalServerError, "db_error", "Could not save ticket holder names", httpx.GetRequestID(r))
			return
		}
	}

	// 3. Calculate amount to pay (rate & failure limits are enforced transactionally below)
	amountToPay := remainingBalance
	if booking.Plan == "instalment" {
		reqAmtStr := strings.TrimSpace(r.FormValue("amount"))
		if reqAmtStr != "" && reqAmtStr != "full" {
			parsed, err := strconv.Atoi(reqAmtStr)
			if err != nil || parsed <= 0 {
				httpx.ErrorJSON(w, http.StatusBadRequest, "invalid_amount", "Invalid payment amount requested", httpx.GetRequestID(r))
				return
			}
			reqAmt := int32(parsed)

			depositPercent := 50
			if sVal, err := h.db.Queries.GetSetting(r.Context(), "instalment_deposit_percent"); err == nil {
				var sStr string
				_ = json.Unmarshal(sVal, &sStr)
				if n, err := strconv.Atoi(sStr); err == nil && n > 0 {
					depositPercent = n
				}
			}

			minInstalmentKes := int32(500)
			if sVal, err := h.db.Queries.GetSetting(r.Context(), "instalment_min_kes"); err == nil {
				var sStr string
				_ = json.Unmarshal(sVal, &sStr)
				if n, err := strconv.Atoi(sStr); err == nil && n > 0 {
					minInstalmentKes = int32(n)
				}
			}

			if booking.PaidKes == 0 {
				// Initial deposit requirement
				minDeposit := int32(math.Ceil(float64(booking.TotalKes) * float64(depositPercent) / 100.0))
				if reqAmt < minDeposit {
					httpx.ErrorJSON(w, http.StatusBadRequest, "min_deposit_required", fmt.Sprintf("Initial instalment must be at least %d%% (KES %d)", depositPercent, minDeposit), httpx.GetRequestID(r))
					return
				}
			} else {
				// Subsequent instalment rule: at least instalment_min_kes OR whole remaining balance, whichever is smaller
				minAllowed := minInstalmentKes
				if remainingBalance < minAllowed {
					minAllowed = remainingBalance
				}
				if reqAmt < minAllowed {
					httpx.ErrorJSON(w, http.StatusBadRequest, "min_instalment_required", fmt.Sprintf("Payment must be at least KES %d or the remaining balance (KES %d)", minAllowed, remainingBalance), httpx.GetRequestID(r))
					return
				}
			}

			if reqAmt > remainingBalance {
				reqAmt = remainingBalance
			}
			amountToPay = reqAmt
		}
	}

	// 5. Lock booking row and insert payments row inside a transaction
	// Locking the booking row serializes concurrent attempts and catches unresolved flagged payments
	// before inserting; `payments_one_live_per_booking` also guards initiated/pending duplicates.
	var payment gen.Payment
	var attemptID int64
	err = h.db.WithTx(r.Context(), func(q *gen.Queries, tx pgx.Tx) error {
		lockedBooking, err := q.GetBookingForUpdate(r.Context(), booking.ID)
		if err != nil {
			return fmt.Errorf("lock booking: %w", err)
		}
		if lockedBooking.Status != "pending_payment" && lockedBooking.Status != "reserved" {
			return ErrBookingNotPayable
		}
		txNow := h.nowTime()
		if lockedBooking.Status == "pending_payment" && lockedBooking.ExpiresAt.Valid && lockedBooking.ExpiresAt.Time.Before(txNow) {
			return ErrHoldExpired
		}
		if lockedBooking.Status == "reserved" && lockedBooking.BalanceDueAt.Valid && lockedBooking.BalanceDueAt.Time.Before(txNow) {
			return ErrBalanceDeadlinePassed
		}
		lockedRemaining := lockedBooking.TotalKes - lockedBooking.PaidKes
		if lockedRemaining <= 0 {
			return ErrBookingAlreadyPaid
		}
		if amountToPay > lockedRemaining {
			amountToPay = lockedRemaining
		}

		blockingPayment, err := q.GetBlockingPaymentForBooking(r.Context(), lockedBooking.ID)
		if err == nil {
			payment = blockingPayment
			if blockingPayment.Status == "flagged" {
				return ErrFlaggedPaymentPending
			}
			return ErrLivePaymentExists
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("check blocking payment: %w", err)
		}

		// Grace exception: reserved instalment bookings within 24h of balance deadline bypass lockouts.
		isDeadlineGrace := lockedBooking.Status == "reserved" &&
			lockedBooking.Plan == "instalment" &&
			lockedBooking.BalanceDueAt.Valid &&
			lockedBooking.BalanceDueAt.Time.After(txNow) &&
			lockedBooking.BalanceDueAt.Time.Sub(txNow) <= 24*time.Hour

		if !isDeadlineGrace {
			// Booking final-failure lockout: 3 final failures within 60 minutes (after any admin override).
			failSince := txNow.Add(-60 * time.Minute)
			if lockedBooking.PaymentLimitOverriddenAt.Valid && lockedBooking.PaymentLimitOverriddenAt.Time.After(failSince) {
				failSince = lockedBooking.PaymentLimitOverriddenAt.Time
			}
			failStats, err := q.CountRecentFinalFailedPaymentsForBooking(r.Context(), gen.CountRecentFinalFailedPaymentsForBookingParams{
				BookingID:   lockedBooking.ID,
				CompletedAt: pgtype.Timestamptz{Time: failSince, Valid: true},
			})
			if err != nil {
				return fmt.Errorf("count booking payment failures: %w", err)
			}
			if failStats.FailureCount >= 3 {
				retryAt := failStats.LatestFailureAt.Add(60 * time.Minute)
				if !retryAt.After(txNow) {
					retryAt = txNow.Add(60 * time.Minute)
				}
				return &limitExceededError{kind: "booking", retryAt: retryAt}
			}
		}

		// Record-then-check per-phone STK initiation limit (max 3/hour across all bookings/users).
		if err := q.AcquirePhoneSTKLock(r.Context(), normPhone); err != nil {
			return fmt.Errorf("acquire phone stk lock: %w", err)
		}
		attemptRow, err := q.RecordSTKPushAttempt(r.Context(), gen.RecordSTKPushAttemptParams{
			Phone:     normPhone,
			BookingID: lockedBooking.ID,
			UserID:    user.ID,
			CreatedAt: txNow,
		})
		if err != nil {
			return fmt.Errorf("record stk push attempt: %w", err)
		}
		attemptID = attemptRow.ID
		if !isDeadlineGrace {
			phoneStats, err := q.CountRecentSTKPushAttemptsForPhone(r.Context(), gen.CountRecentSTKPushAttemptsForPhoneParams{
				Phone:     normPhone,
				CreatedAt: txNow.Add(-60 * time.Minute),
			})
			if err != nil {
				return fmt.Errorf("count recent stk push attempts: %w", err)
			}
			if phoneStats.AttemptCount > 3 {
				retryAt := phoneStats.EarliestAttemptAt.Add(60 * time.Minute)
				if !retryAt.After(txNow) {
					retryAt = txNow.Add(60 * time.Minute)
				}
				return &limitExceededError{kind: "phone", retryAt: retryAt}
			}
		}

		p, err := q.CreatePayment(r.Context(), gen.CreatePaymentParams{
			BookingID: lockedBooking.ID,
			AmountKes: amountToPay,
			Phone:     normPhone,
		})
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" && strings.Contains(pgErr.ConstraintName, "payments_one_live_per_booking") {
				return ErrLivePaymentExists
			}
			return err
		}
		payment = p

		// Log initiated event
		initMsg := fmt.Sprintf("Initiated payment of KES %d", amountToPay)
		_, err = q.LogPaymentEvent(r.Context(), gen.LogPaymentEventParams{
			PaymentID:  p.ID,
			FromStatus: nil,
			ToStatus:   "initiated",
			Source:     "request",
			Detail:     jsonDetail(initMsg),
		})
		if err != nil {
			return fmt.Errorf("log initiated payment event: %w", err)
		}

		return nil
	})

	var limitErr *limitExceededError
	if errors.As(err, &limitErr) {
		reqID := httpx.GetRequestID(r)
		if reqID == "" {
			reqID = uuid.NewString()
		}
		retryStr := formatRetryTime(limitErr.retryAt)
		if limitErr.kind == "booking" {
			httpx.ErrorJSON(w, http.StatusTooManyRequests, "payment_attempts_exceeded",
				fmt.Sprintf("Too many failed payment attempts for this booking. You can try again after %s. (Request ID: %s)", retryStr, reqID),
				reqID)
			return
		}
		// Never reveal which counter was hit for the cross-booking/user phone limit.
		httpx.ErrorJSON(w, http.StatusTooManyRequests, "rate_limited",
			fmt.Sprintf("Too many payment requests right now. Please wait until %s before trying again. (Request ID: %s)", retryStr, reqID),
			reqID)
		return
	}
	if errors.Is(err, ErrFlaggedPaymentPending) {
		httpx.ErrorJSON(w, http.StatusConflict, "live_payment_exists",
			"A previous payment for this booking is being verified. Please wait or contact support.",
			httpx.GetRequestID(r))
		return
	}
	if errors.Is(err, ErrLivePaymentExists) {
		httpx.ErrorJSON(w, http.StatusConflict, "live_payment_exists",
			"A payment prompt or verification is already in progress. Please check your phone or wait a few minutes.",
			httpx.GetRequestID(r))
		return
	}
	if errors.Is(err, ErrBookingNotPayable) {
		httpx.ErrorJSON(w, http.StatusBadRequest, "not_payable", "This booking is not in a payable status", httpx.GetRequestID(r))
		return
	}
	if errors.Is(err, ErrHoldExpired) {
		httpx.ErrorJSON(w, http.StatusBadRequest, "hold_expired", "Slot reservation hold has expired. Please select slots again.", httpx.GetRequestID(r))
		return
	}
	if errors.Is(err, ErrBalanceDeadlinePassed) {
		httpx.ErrorJSON(w, http.StatusBadRequest, "deadline_passed", "The balance deadline has passed for this booking.", httpx.GetRequestID(r))
		return
	}
	if errors.Is(err, ErrBookingAlreadyPaid) {
		httpx.ErrorJSON(w, http.StatusBadRequest, "already_paid", "This booking has already been paid in full", httpx.GetRequestID(r))
		return
	}
	if err != nil {
		httpx.ErrorJSON(w, http.StatusInternalServerError, "db_error", "Failed to initialize payment", httpx.GetRequestID(r))
		return
	}

	// 6. Call Daraja STK Push
	stkResult, err := h.daraja.InitiateSTKPush(r.Context(), normPhone, amountToPay, booking.Reference)
	if err != nil {
		reqID := httpx.GetRequestID(r)
		if reqID == "" {
			reqID = uuid.New().String()
		}
		sanitizedErr := redactErrorText(err)
		slog.ErrorContext(r.Context(), "stk push initiation error",
			"error", sanitizedErr,
			"request_id", reqID,
			"payment_id", payment.ID,
		)

		if errors.Is(err, payments.ErrTokenUnavailable) {
			reason := "Could not reach M-Pesa to start the payment"
			if txErr := h.db.WithTx(r.Context(), func(q *gen.Queries, _ pgx.Tx) error {
				_, dbErr := q.MarkPaymentTokenUnavailable(r.Context(), gen.MarkPaymentTokenUnavailableParams{
					ID:         payment.ID,
					ResultDesc: &reason,
				})
				movedOn := errors.Is(dbErr, pgx.ErrNoRows)
				if dbErr != nil && !movedOn {
					return dbErr
				}
				if attemptID > 0 {
					if delErr := q.DeleteSTKPushAttemptByID(r.Context(), attemptID); delErr != nil {
						return delErr
					}
				}
				if movedOn {
					slog.InfoContext(r.Context(), "payment already moved on before token unavailable handling",
						"payment_id", payment.ID,
						"request_id", reqID,
					)
					return nil
				}
				_, logErr := q.LogPaymentEvent(r.Context(), gen.LogPaymentEventParams{
					PaymentID:  payment.ID,
					FromStatus: &payment.Status,
					ToStatus:   "failed",
					Source:     "request",
					Detail:     jsonDetail(reason),
				})
				return logErr
			}); txErr != nil {
				slog.ErrorContext(r.Context(), "failed to record token unavailable state",
					"error", txErr,
					"payment_id", payment.ID,
					"request_id", reqID,
				)
			}

			httpx.ErrorJSON(w, http.StatusBadGateway, "stk_unavailable",
				fmt.Sprintf("M-Pesa is not responding right now. No payment was started. Please try again in a few minutes. (Request ID: %s)", reqID),
				reqID)
			return
		}

		if IsNetworkOrTimeoutError(err) {
			// Network error or timeout: do NOT assume prompt was not sent.
			// Leave payment status as 'initiated'. If user completes prompt on phone, callback will process it;
			// otherwise the 3-minute stale worker will flag it for reconciliation.
			eventDetail := fmt.Sprintf("M-Pesa STK push network timeout: %s", sanitizedErr)
			if _, logErr := h.db.Queries.LogPaymentEvent(r.Context(), gen.LogPaymentEventParams{
				PaymentID:  payment.ID,
				FromStatus: nil,
				ToStatus:   "initiated",
				Source:     "request",
				Detail:     jsonDetail(eventDetail),
			}); logErr != nil {
				slog.ErrorContext(r.Context(), "failed to log network timeout payment event",
					"error", logErr,
					"payment_id", payment.ID,
					"request_id", reqID,
				)
			}

			httpx.ErrorJSON(w, http.StatusBadGateway, "stk_network_error",
				fmt.Sprintf("Network timeout contacting M-Pesa. A payment prompt may still arrive on your phone. If it does, enter your PIN to complete payment. (Request ID: %s)", reqID),
				reqID)
			return
		}

		// Explicit rejection from M-Pesa: mark payment failed so booking is not locked
		if _, dbErr := h.db.Queries.UpdatePaymentStatus(r.Context(), gen.UpdatePaymentStatusParams{
			ID:         payment.ID,
			Status:     "failed",
			ResultDesc: &sanitizedErr,
		}); dbErr != nil {
			slog.ErrorContext(r.Context(), "failed to mark payment failed after stk rejection",
				"error", dbErr,
				"payment_id", payment.ID,
				"request_id", reqID,
			)
			httpx.ErrorJSON(w, http.StatusInternalServerError, "db_error",
				fmt.Sprintf("Failed to record payment failure. Please try again. (Request ID: %s)", reqID),
				reqID)
			return
		}
		if _, logErr := h.db.Queries.LogPaymentEvent(r.Context(), gen.LogPaymentEventParams{
			PaymentID:  payment.ID,
			FromStatus: &payment.Status,
			ToStatus:   "failed",
			Source:     "request",
			Detail:     jsonDetail(sanitizedErr),
		}); logErr != nil {
			slog.ErrorContext(r.Context(), "failed to log failed payment event",
				"error", logErr,
				"payment_id", payment.ID,
				"request_id", reqID,
			)
		}

		httpx.ErrorJSON(w, http.StatusBadGateway, "stk_failed",
			fmt.Sprintf("Unable to initiate M-Pesa payment prompt. Please verify your phone number and try again. (Request ID: %s)", reqID),
			reqID)
		return
	}

	// 7. Update payment row with checkout IDs and status = pending (with retry)
	params := gen.UpdatePaymentPendingParams{
		ID:                payment.ID,
		MerchantRequestID: &stkResult.MerchantRequestID,
		CheckoutRequestID: &stkResult.CheckoutRequestID,
	}
	_, err = RetryUpdatePaymentPending(r.Context(), func(dbCtx context.Context) (gen.Payment, error) {
		return h.db.Queries.UpdatePaymentPending(dbCtx, params)
	}, 3, 100*time.Millisecond)
	if err != nil {
		slog.Error("failed to update payment pending after all retries",
			"error", err,
			"payment_id", payment.ID,
			"checkout_id", stkResult.CheckoutRequestID,
		)
		httpx.ErrorJSON(w, http.StatusInternalServerError, "db_error", "Failed to update payment status", httpx.GetRequestID(r))
		return
	}

	fromStatus := "initiated"
	pendMsg := "M-Pesa STK push dispatched successfully"
	if _, logErr := h.db.Queries.LogPaymentEvent(r.Context(), gen.LogPaymentEventParams{
		PaymentID:  payment.ID,
		FromStatus: &fromStatus,
		ToStatus:   "pending",
		Source:     "request",
		Detail:     jsonDetail(pendMsg),
	}); logErr != nil {
		slog.ErrorContext(r.Context(), "failed to log pending payment event",
			"error", logErr,
			"payment_id", payment.ID,
			"request_id", httpx.GetRequestID(r),
		)
	}

	httpx.JSON(w, http.StatusOK, map[string]any{
		"status":              "prompt_sent",
		"checkout_request_id": stkResult.CheckoutRequestID,
		"amount_kes":          amountToPay,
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

	payment, err := h.db.Queries.GetLatestPaymentForBooking(r.Context(), booking.ID)
	if err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{
			"status":         booking.Status,
			"paid_kes":       booking.PaidKes,
			"total_kes":      booking.TotalKes,
			"payment_status": "none",
		})
		return
	}

	httpx.JSON(w, http.StatusOK, map[string]any{
		"booking_status": booking.Status,
		"paid_kes":       booking.PaidKes,
		"total_kes":      booking.TotalKes,
		"payment_status": payment.Status,
		"result_code":    payment.ResultCode,
		"result_desc":    payment.ResultDesc,
		"mpesa_receipt":  payment.MpesaReceipt,
	})
}

func (h *Handler) CancelBooking(w http.ResponseWriter, r *http.Request) {
	ref := strings.TrimPrefix(r.URL.Path, "/account/bookings/")
	ref = strings.TrimSuffix(ref, "/cancel")

	user := auth.CurrentUser(r)
	if user == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	if !db.IsMemberCancellationEnabled(r.Context(), h.db.Queries) {
		phone := db.FormatSupportPhone(db.ReadSupportPhone(r.Context(), h.db.Queries))
		msg := "Online booking cancellation is currently unavailable. All payments are non-refundable. Please contact KSA admin"
		if phone != "" {
			msg += " on " + phone
		}
		msg += " quoting your booking reference."
		if h.engine != nil {
			h.renderAccountBookings(w, r, user, http.StatusForbidden, msg)
			return
		}
		http.Error(w, msg, http.StatusForbidden)
		return
	}

	var creditCreatedKes int32 = 0
	var eventTitle string

	err := h.db.WithTx(r.Context(), func(q *gen.Queries, tx pgx.Tx) error {
		// 1. Lock booking FOR UPDATE
		bookingRef, err := q.GetBookingByRef(r.Context(), ref)
		if err != nil {
			return err
		}
		if bookingRef.UserID != user.ID {
			return domainErr("You are not authorized to cancel this booking.")
		}

		booking, err := q.GetBookingForUpdate(r.Context(), bookingRef.ID)
		if err != nil {
			return err
		}
		eventTitle = bookingRef.EventTitle

		// 2. Allow cancelling ONLY from valid statuses
		if booking.Status != "confirmed" && booking.Status != "reserved" && booking.Status != "pending_payment" {
			return ErrBookingNotCancellable
		}

		if bookingRef.EventStartsAt.Before(time.Now()) {
			return domainErr("Cannot cancel an event that has already started.")
		}

		// 3. Evaluate 48-hour cancellation terms per Section 5
		hoursBefore := time.Until(bookingRef.EventStartsAt).Hours()
		now := time.Now()

		validityDays := 90
		if sVal, err := q.GetSetting(r.Context(), "credit_validity_days"); err == nil {
			var sStr string
			_ = json.Unmarshal(sVal, &sStr)
			if n, err := strconv.Atoi(sStr); err == nil && n > 0 {
				validityDays = n
			}
		}

		var tier string
		var cancelReason string

		if hoursBefore >= 48 {
			if db.IsCarryForwardEnabled(r.Context(), q) {
				// >= 48 hours notice: eligible for carry-forward credit per Section 5
				tier = "tier_transfer_carryforward"
				cancelReason = "Cancelled with 48h+ notice: carry-forward credit created per Section 5"

				if booking.PaidKes > 0 {
					expiryDate := now.AddDate(0, 0, validityDays)
					_, err = q.CreateCredit(r.Context(), gen.CreateCreditParams{
						UserID:          user.ID,
						SourceBookingID: pgtype.UUID{Bytes: booking.ID, Valid: true},
						AmountKes:       booking.PaidKes,
						RemainingKes:    booking.PaidKes,
						ExpiresAt:       expiryDate,
					})
					if err != nil {
						return fmt.Errorf("create credit: %w", err)
					}
					creditCreatedKes = booking.PaidKes
				}
			} else {
				tier = "tier_no_credit"
				cancelReason = "Cancelled with 48h+ notice: carry-forward credits disabled"
			}
		} else {
			// Late cancellation (< 48 hours): no credit and no cash refund per Section 5
			tier = "tier_late_forfeited"
			cancelReason = "Late cancellation within 48h: non-transferable and forfeited per Section 5"
		}

		// 4. Update booking status to cancelled (refund_due_kes is 0; credits are handled via the credits table)
		_, err = q.UpdateBookingStatus(r.Context(), gen.UpdateBookingStatusParams{
			ID:           booking.ID,
			Status:       "cancelled",
			CancelledBy:  pgtype.UUID{Bytes: user.ID, Valid: true},
			CancelReason: &cancelReason,
			RefundTier:   &tier,
			RefundDueKes: 0,
		})
		if err != nil {
			return fmt.Errorf("update booking status: %w", err)
		}

		// 5. Release seats held
		_, err = q.ReleaseSeats(r.Context(), gen.ReleaseSeatsParams{
			ID:        booking.EventID,
			SeatsHeld: int32(booking.Seats),
		})
		if err != nil {
			return fmt.Errorf("release seats: %w", err)
		}

		// 6. Release promo code use if applied
		if booking.PromoCodeID.Valid {
			_, err = q.ReleasePromo(r.Context(), booking.PromoCodeID.Bytes)
			if err != nil {
				return fmt.Errorf("release promo: %w", err)
			}
		}

		// 7. Void any issued tickets
		err = q.VoidTicketsForBooking(r.Context(), booking.ID)
		if err != nil {
			return fmt.Errorf("void tickets: %w", err)
		}

		// 8. Record audit log
		if h.audit != nil {
			err = h.audit.Log(r.Context(), &user.ID, user.Role, "booking_cancelled", "booking", booking.Reference, map[string]any{
				"status":   booking.Status,
				"paid_kes": booking.PaidKes,
			}, map[string]any{
				"status":         "cancelled",
				"tier":           tier,
				"credit_created": creditCreatedKes,
			}, httpx.ClientIP(r))
			if err != nil {
				return fmt.Errorf("audit log: %w", err)
			}
		}

		// 9. Send cancellation notification
		if h.notify != nil {
			phone := ""
			if user.Phone != nil {
				phone = *user.Phone
			}
			h.notify.SendBookingCancelled(r.Context(), user.ID, user.Email, phone, booking.Reference, eventTitle, creditCreatedKes)
		}

		return nil
	})

	if err != nil {
		var domErr *DomainError
		if errors.As(err, &domErr) {
			http.Error(w, domErr.Msg, http.StatusBadRequest)
			return
		}
		reqID := httpx.GetRequestID(r)
		if reqID == "" {
			reqID = uuid.NewString()
		}
		slog.ErrorContext(r.Context(), "cancel booking failed", "error", err, "request_id", reqID, "booking_ref", ref)
		http.Error(w, fmt.Sprintf("Failed to cancel booking. Please try again. (Request ID: %s)", reqID), http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, "/account", http.StatusSeeOther)
}

func (h *Handler) AccountBookings(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r)
	if user == nil {
		http.Redirect(w, r, "/login?next=/account", http.StatusSeeOther)
		return
	}
	h.renderAccountBookings(w, r, user, http.StatusOK, "")
}

func (h *Handler) renderAccountBookings(w http.ResponseWriter, r *http.Request, user *httpx.UserContext, status int, errMsg string) {
	bookings, err := h.db.Queries.ListBookingsByUser(r.Context(), user.ID)
	if err != nil {
		http.Error(w, "Failed to load bookings", http.StatusInternalServerError)
		return
	}

	carryForwardEnabled := db.IsCarryForwardEnabled(r.Context(), h.db.Queries)
	memberCancellationEnabled := db.IsMemberCancellationEnabled(r.Context(), h.db.Queries)

	var credits []gen.ListUserCreditsRow
	var totalCreditBalance int32 = 0
	if carryForwardEnabled {
		loadedCredits, err := h.db.Queries.ListUserCredits(r.Context(), user.ID)
		if err == nil {
			credits = loadedCredits
			for _, c := range credits {
				if c.Status == "active" {
					totalCreditBalance += c.RemainingKes
				}
			}
		}
	}

	now := h.nowTime()
	verifyingBookings := make(map[string]bool)
	expiredHoldBookings := make(map[string]bool)
	pastBookingLabels := make(map[string]string)
	var activeBookings []gen.ListBookingsByUserRow
	var pastBookings []gen.ListBookingsByUserRow
	for _, b := range bookings {
		switch b.Status {
		case "confirmed":
			allUsed := b.ActiveTicketCount > 0 && b.UsedTicketCount == b.ActiveTicketCount
			eventEnded := db.HasEventEnded(gen.Event{StartsAt: b.EventStartsAt, EndsAt: b.EventEndsAt}, now)
			if allUsed {
				pastBookingLabels[b.Reference] = "Attended"
				pastBookings = append(pastBookings, b)
			} else if eventEnded {
				pastBookingLabels[b.Reference] = "Event ended"
				pastBookings = append(pastBookings, b)
			} else {
				activeBookings = append(activeBookings, b)
			}
		case "reserved", "pending_payment":
			if b.Status == "pending_payment" {
				if _, blockErr := h.db.Queries.GetBlockingPaymentForBooking(r.Context(), b.ID); blockErr == nil {
					verifyingBookings[b.Reference] = true
				} else if b.ExpiresAt.Valid && !b.ExpiresAt.Time.After(now) {
					expiredHoldBookings[b.Reference] = true
				}
			}
			activeBookings = append(activeBookings, b)
		default:
			pastBookings = append(pastBookings, b)
		}
	}

	h.engine.RenderStatus(w, r, status, "account/index", web.PageData{
		Title: "My Account | Kisumu Social Adventures",
		Error: errMsg,
		Data: map[string]any{
			"Bookings":                  bookings,
			"ActiveBookings":            activeBookings,
			"PastBookings":              pastBookings,
			"PastBookingLabels":         pastBookingLabels,
			"VerifyingBookings":         verifyingBookings,
			"ExpiredHoldBookings":       expiredHoldBookings,
			"Credits":                   credits,
			"TotalCreditBalance":        totalCreditBalance,
			"CarryForwardEnabled":       carryForwardEnabled,
			"MemberCancellationEnabled": memberCancellationEnabled,
		},
	})
}

// RetryUpdatePaymentPending attempts to update the payment row to pending with retries
// so transient database hiccups after Daraja accepts an STK push do not orphan the payment.
func RetryUpdatePaymentPending(ctx context.Context, updateFn func(context.Context) (gen.Payment, error), maxAttempts int, delay time.Duration) (gen.Payment, error) {
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		dbCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		res, err := updateFn(dbCtx)
		cancel()
		if err == nil {
			return res, nil
		}
		lastErr = err
		slog.Warn("failed to update payment pending after STK push, retrying",
			"attempt", attempt,
			"max_attempts", maxAttempts,
			"error", err,
		)
		if attempt < maxAttempts {
			time.Sleep(delay)
		}
	}
	return gen.Payment{}, fmt.Errorf("update payment pending failed after %d attempts: %w", maxAttempts, lastErr)
}

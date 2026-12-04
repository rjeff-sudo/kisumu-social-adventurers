package support

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

type Handler struct {
	q      *gen.Queries
	engine *web.Engine
}

func NewHandler(q *gen.Queries, engine *web.Engine) *Handler {
	return &Handler{
		q:      q,
		engine: engine,
	}
}

var faqSeatReplacer = strings.NewReplacer("Seats", "Slots", "seats", "slots", "Seat", "Slot", "seat", "slot")

func (h *Handler) Support(w http.ResponseWriter, r *http.Request) {
	faqs, err := h.q.ListPublishedFaqs(r.Context())
	if err != nil {
		faqs = []gen.Faq{}
	}
	for i := range faqs {
		faqs[i].Question = faqSeatReplacer.Replace(faqs[i].Question)
		faqs[i].Answer = faqSeatReplacer.Replace(faqs[i].Answer)
	}

	h.engine.Render(w, r, "support", web.PageData{
		Title:     "Support & FAQ | Kisumu Social Adventures",
		ActiveNav: "support",
		Data: map[string]any{
			"Faqs": faqs,
		},
	})
}

func (h *Handler) SubmitPaymentIssue(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	if r.FormValue("website") != "" {
		http.Redirect(w, r, "/support", http.StatusSeeOther)
		return
	}

	receipt := strings.ToUpper(strings.TrimSpace(r.FormValue("mpesa_receipt")))
	rawPhone := strings.TrimSpace(r.FormValue("phone"))
	amountStr := strings.TrimSpace(r.FormValue("amount"))
	bookingRef := strings.ToUpper(strings.TrimSpace(r.FormValue("booking_ref")))
	email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
	note := strings.TrimSpace(r.FormValue("note"))

	amount, err := strconv.Atoi(amountStr)
	if err != nil || amount <= 0 {
		faqs, _ := h.q.ListPublishedFaqs(r.Context())
		h.engine.Render(w, r, "support", web.PageData{
			Title: "Support",
			Error: "Please enter a valid payment amount.",
			Data:  map[string]any{"Faqs": faqs},
		})
		return
	}

	phone, err := auth.NormalizePhone(rawPhone)
	if err != nil {
		faqs, _ := h.q.ListPublishedFaqs(r.Context())
		h.engine.Render(w, r, "support", web.PageData{
			Title: "Support",
			Error: "Please enter a valid Kenyan phone number.",
			Data:  map[string]any{"Faqs": faqs},
		})
		return
	}

	ipStr := httpx.ClientIP(r)
	ua := r.UserAgent()
	user := auth.CurrentUser(r)

	var userUUID pgtype.UUID
	if user != nil {
		userUUID = pgtype.UUID{Bytes: user.ID, Valid: true}
	}

	var contactEmail *string
	if email != "" {
		contactEmail = &email
	}

	params := gen.CreatePaymentIssueParams{
		UserID:           userUUID,
		ContactEmail:     contactEmail,
		Phone:            phone,
		MpesaReceipt:     receipt,
		AmountKes:        int32(amount),
		BookingReference: &bookingRef,
		Note:             &note,
		Ip:               httpx.ParseIP(ipStr),
		UserAgent:        &ua,
	}

	issue, err := h.q.CreatePaymentIssue(r.Context(), params)
	if err != nil {
		faqs, _ := h.q.ListPublishedFaqs(r.Context())
		h.engine.Render(w, r, "support", web.PageData{
			Title: "Support",
			Error: "Could not submit report. You may have already submitted this receipt.",
			Data:  map[string]any{"Faqs": faqs},
		})
		return
	}

	// Try auto-matching receipt
	if match, err := h.q.FindMatchingPaymentForIssue(r.Context(), &receipt); err == nil {
		if match.Status == "succeeded" {
			_, _ = h.q.ResolvePaymentIssue(r.Context(), gen.ResolvePaymentIssueParams{
				ID:               issue.ID,
				Status:           "auto_closed",
				MatchedPaymentID: pgtype.UUID{Bytes: match.ID, Valid: true},
				ResolvedBy:       pgtype.UUID{Valid: false},
				ResolutionNote:   strPtr("Auto-matched to confirmed booking"),
			})
		}
	}

	faqs, _ := h.q.ListPublishedFaqs(r.Context())
	h.engine.Render(w, r, "support", web.PageData{
		Title:   "Support",
		Success: "Payment issue report submitted successfully! Reference: " + issue.Ref + ". We will review and email you shortly.",
		Data:    map[string]any{"Faqs": faqs},
	})
}

func (h *Handler) Newsletter(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
	if strings.Contains(email, "@") {
		hash := sha256.Sum256([]byte(email + "-unsub"))
		hashHex := hex.EncodeToString(hash[:])
		ipStr := httpx.ClientIP(r)

		_, _ = h.q.AddNewsletterSubscriber(r.Context(), gen.AddNewsletterSubscriberParams{
			Email:           email,
			ConsentIp:       httpx.ParseIP(ipStr),
			Source:          "footer",
			UnsubscribeHash: hashHex,
		})
	}
	http.Redirect(w, r, "/?subscribed=1#newsletter", http.StatusSeeOther)
}

func (h *Handler) About(w http.ResponseWriter, r *http.Request) {
	h.engine.Render(w, r, "static", web.PageData{
		Title: "About Us | Kisumu Social Adventures",
		Data: map[string]string{
			"Headline": "About Kisumu Social Adventures",
			"Content": `Kisumu Social Adventures is an outdoor community founded in Kisumu, Kenya.
We bring together locals, expatriates, and travelers who want to explore Western Kenya through lake cruises, rock climbing, safaris, and nature excursions.
Our outings are designed to be safe, social, transparently priced, and easily bookable with M-Pesa.`,
		},
	})
}

func (h *Handler) Terms(w http.ResponseWriter, r *http.Request) {
	h.engine.Render(w, r, "terms", web.PageData{
		Title: "Membership Terms & Conditions | Kisumu Social Adventures",
	})
}

func (h *Handler) Privacy(w http.ResponseWriter, r *http.Request) {
	h.engine.Render(w, r, "static", web.PageData{
		Title: "Privacy Policy | Kisumu Social Adventures",
		Data: map[string]string{
			"Headline": "Privacy Policy",
			"Content": `We collect your name, email, and phone number solely for account administration, ticket verification, and M-Pesa payment validation in compliance with the Kenya Data Protection Act, 2019.
We never sell or disclose your personal details to third-party advertisers. Photos taken at club events are published in our member gallery with consent and can be removed upon request.`,
		},
	})
}

func strPtr(s string) *string {
	return &s
}

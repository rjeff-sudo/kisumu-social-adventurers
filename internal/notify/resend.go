package notify

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
)

const (
	maxQRAttachmentBytes    = 64 * 1024
	maxTotalAttachmentBytes = 1024 * 1024
)

// EmailSender delivers an email notification.
type EmailSender interface {
	SendEmail(ctx context.Context, n gen.Notification) error
}

// ResendClient delivers emails via the Resend HTTP API using net/http only.
type ResendClient struct {
	apiKey     string
	from       string
	baseURL    string
	httpClient *http.Client
}

// NewResendClient constructs a Resend client with standard defaults.
func NewResendClient(apiKey, from string) *ResendClient {
	return &ResendClient{
		apiKey:  apiKey,
		from:    from,
		baseURL: "https://api.resend.com",
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

// SetBaseURL overrides the base URL (useful for httptest servers).
func (c *ResendClient) SetBaseURL(url string) {
	c.baseURL = strings.TrimRight(url, "/")
}

// SetHTTPClient overrides the http.Client (useful for timeout tests).
func (c *ResendClient) SetHTTPClient(client *http.Client) {
	c.httpClient = client
}

type resendAttachment struct {
	Filename  string `json:"filename"`
	Content   string `json:"content"`
	ContentID string `json:"content_id,omitempty"`
}

type resendRequest struct {
	From        string             `json:"from"`
	To          []string           `json:"to"`
	Subject     string             `json:"subject"`
	HTML        string             `json:"html,omitempty"`
	Text        string             `json:"text,omitempty"`
	Attachments []resendAttachment `json:"attachments,omitempty"`
}

// SendEmail delivers a notification via Resend.
func (c *ResendClient) SendEmail(ctx context.Context, n gen.Notification) error {
	if c.apiKey == "" {
		return errors.New("resend API key is not configured")
	}
	if n.ToAddress == "" {
		return errors.New("recipient address is empty")
	}

	subject, htmlBody, textBody, attachments, err := renderNotificationEmail(n.Kind, n.Payload)
	if err != nil {
		return fmt.Errorf("render notification email: %w", err)
	}

	reqPayload := resendRequest{
		From:        c.from,
		To:          []string{n.ToAddress},
		Subject:     subject,
		HTML:        htmlBody,
		Text:        textBody,
		Attachments: attachments,
	}

	jsonBytes, err := json.Marshal(reqPayload)
	if err != nil {
		return fmt.Errorf("marshal resend payload: %w", err)
	}

	endpoint := c.baseURL + "/emails"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(jsonBytes))
	if err != nil {
		return fmt.Errorf("create resend request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")
	// Deliver idempotency key based on notification ID to guarantee no duplicates on retries
	req.Header.Set("Idempotency-Key", fmt.Sprintf("ksa-notification-%d", n.ID))

	client := c.httpClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("resend request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		sanitizedBody := strings.TrimSpace(string(body))
		// Never leak API key in error messages
		if c.apiKey != "" {
			sanitizedBody = strings.ReplaceAll(sanitizedBody, c.apiKey, "[REDACTED]")
		}
		return fmt.Errorf("resend API error (%d): %s", resp.StatusCode, sanitizedBody)
	}

	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

func formatKESCommas(amount int64) string {
	s := fmt.Sprintf("%d", amount)
	neg := ""
	if strings.HasPrefix(s, "-") {
		neg = "-"
		s = s[1:]
	}
	n := len(s)
	if n <= 3 {
		return neg + s
	}
	var res []byte
	rem := n % 3
	if rem > 0 {
		res = append(res, s[:rem]...)
		if rem < n {
			res = append(res, ',')
		}
	}
	for i := rem; i < n; i += 3 {
		res = append(res, s[i:i+3]...)
		if i+3 < n {
			res = append(res, ',')
		}
	}
	return neg + string(res)
}

// RenderBookingConfirmedEmailForPreview renders a booking_confirmed email payload
// for local dev inspection without sending any real email.
func RenderBookingConfirmedEmailForPreview(payload map[string]any) (subject, textBody, htmlBody string, err error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", "", "", err
	}
	subject, htmlBody, textBody, _, err = renderNotificationEmail("booking_confirmed", raw)
	return subject, textBody, htmlBody, err
}

// renderNotificationEmail formats subject, HTML, plain-text body, and inline attachments for a notification.
func renderNotificationEmail(kind string, payloadRaw []byte) (subject, htmlBody, textBody string, attachments []resendAttachment, err error) {
	var p map[string]any
	if len(payloadRaw) > 0 {
		_ = json.Unmarshal(payloadRaw, &p)
	}
	if p == nil {
		p = make(map[string]any)
	}

	getStr := func(k string) string {
		if val, ok := p[k].(string); ok {
			return val
		}
		return ""
	}
	getInt := func(k string) int64 {
		switch v := p[k].(type) {
		case float64:
			return int64(v)
		case int:
			return int64(v)
		case int32:
			return int64(v)
		case int64:
			return v
		}
		return 0
	}

	switch kind {
	case "booking_confirmed":
		ref := getStr("reference")
		title := getStr("event_title")
		eventDate := getStr("event_date")
		venue := getStr("venue")
		meetingPoint := getStr("meeting_point")
		holderName := strings.TrimSpace(getStr("holder_name"))
		supportPhone := strings.TrimSpace(getStr("support_phone"))
		seats := getInt("seats")
		total := getInt("total_kes")
		ticketsURL := getStr("tickets_url")

		firstName := "there"
		if fields := strings.Fields(holderName); len(fields) > 0 {
			firstName = fields[0]
		}
		if holderName == "" {
			holderName = "Member"
		}

		var ticketNos []string
		type qrSlot struct {
			seatNo   int64
			cid      string
			filename string
		}
		var qrSlots []qrSlot

		if rawTickets, ok := p["tickets"].([]any); ok && len(rawTickets) > 0 {
			safeRef := strings.Map(func(r rune) rune {
				if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' {
					return r
				}
				return '-'
			}, ref)
			if safeRef == "" {
				safeRef = "booking"
			}
			totalAttachBytes := 0
			for _, item := range rawTickets {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				seatNo := int64(1)
				switch v := m["seat_no"].(type) {
				case float64:
					if v > 0 {
						seatNo = int64(v)
					}
				case int:
					if v > 0 {
						seatNo = int64(v)
					}
				case int16:
					if v > 0 {
						seatNo = int64(v)
					}
				}
				ticketNos = append(ticketNos, fmt.Sprintf("%s-%d", ref, seatNo))

				code, _ := m["code"].(string)
				if code == "" {
					continue
				}
				pngBytes, qrErr := qrcode.Encode(code, qrcode.Medium, 256)
				if qrErr != nil {
					return "", "", "", nil, fmt.Errorf("encode ticket qr seat %d: %w", seatNo, qrErr)
				}
				if len(pngBytes) > maxQRAttachmentBytes {
					return "", "", "", nil, fmt.Errorf("qr attachment for seat %d exceeds %d byte cap", seatNo, maxQRAttachmentBytes)
				}
				if totalAttachBytes+len(pngBytes) > maxTotalAttachmentBytes {
					return "", "", "", nil, fmt.Errorf("total email attachments exceed %d byte cap", maxTotalAttachmentBytes)
				}
				totalAttachBytes += len(pngBytes)

				cid := fmt.Sprintf("ticket-%s-seat-%d", safeRef, seatNo)
				filename := fmt.Sprintf("ticket-%s-seat-%d.png", safeRef, seatNo)
				attachments = append(attachments, resendAttachment{
					Filename:  filename,
					Content:   base64.StdEncoding.EncodeToString(pngBytes),
					ContentID: cid,
				})
				qrSlots = append(qrSlots, qrSlot{seatNo: seatNo, cid: cid, filename: filename})
			}
		}
		if len(ticketNos) == 0 && seats > 0 {
			for i := int64(1); i <= seats; i++ {
				ticketNos = append(ticketNos, fmt.Sprintf("%s-%d", ref, i))
			}
		}
		ticketNosStr := strings.Join(ticketNos, ", ")
		amountFormatted := formatKESCommas(total)

		subject = fmt.Sprintf("You're in! Your Event Pass for %s - %s", title, ref)

		var textBuf strings.Builder
		fmt.Fprintf(&textBuf, "Hi %s,\n\n", firstName)
		fmt.Fprintf(&textBuf, "Your spot for %s with Kisumu Social Adventures is confirmed! Grab your gear and get ready. Here is everything you need for the day:\n\n", title)
		textBuf.WriteString("EVENT & MEETUP DETAILS\n")
		fmt.Fprintf(&textBuf, "- Event: %s\n", title)
		if eventDate != "" {
			fmt.Fprintf(&textBuf, "- Date & Time: %s\n", eventDate)
		}
		if venue != "" {
			fmt.Fprintf(&textBuf, "- Venue: %s\n", venue)
		}
		if meetingPoint != "" {
			fmt.Fprintf(&textBuf, "- Meeting Point: %s (Please arrive 15 minutes early for departure/check-in)\n", meetingPoint)
		}
		textBuf.WriteString("\nPASS & PAYMENT SUMMARY\n")
		fmt.Fprintf(&textBuf, "- Ticket Holder: %s\n", holderName)
		fmt.Fprintf(&textBuf, "- Slots: %d\n", seats)
		fmt.Fprintf(&textBuf, "- Ticket No.: %s\n", ticketNosStr)
		fmt.Fprintf(&textBuf, "- Amount Paid: KSh %s via M-Pesa\n", amountFormatted)
		textBuf.WriteString("- Status: PAID - VALID\n\n")
		textBuf.WriteString("YOUR GATE PASS\n")
		textBuf.WriteString("Your QR pass is attached to this email. Please have it ready on your phone at the gate or meeting point. Tip: screenshot your pass now so you can open it offline.\n")
		for _, qs := range qrSlots {
			fmt.Fprintf(&textBuf, "\nSlot %d: QR ticket attached (%s)\n", qs.seatNo, qs.filename)
		}
		if ticketsURL != "" {
			fmt.Fprintf(&textBuf, "\nView on the website:\n%s\n", ticketsURL)
		}
		if supportPhone != "" {
			fmt.Fprintf(&textBuf, "\nQuestions before we head out? Reply to this email or call/WhatsApp us on %s.\n", supportPhone)
		} else {
			textBuf.WriteString("\nQuestions before we head out? Reply to this email.\n")
		}
		textBuf.WriteString("\nSee you there,\nKisumu Social Adventures Team\n@kisumusocialadventures | Kisumu, Kenya")

		var htmlBuf strings.Builder
		htmlBuf.WriteString(`<div style="margin:0;padding:24px 12px;background-color:#F7F4EA;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,Helvetica,Arial,sans-serif;color:#1B2420;">`)
		htmlBuf.WriteString(`<div style="max-width:600px;margin:0 auto;background-color:#FFFFFF;border:1px solid #DDD8C6;border-radius:16px;overflow:hidden;">`)
		htmlBuf.WriteString(`<div style="background-color:#3E5A2E;color:#FFFFFF;padding:20px 24px;">`)
		htmlBuf.WriteString(`<div style="font-size:11px;font-weight:700;letter-spacing:0.12em;text-transform:uppercase;color:#EEF3E8;">Kisumu Social Adventures</div>`)
		fmt.Fprintf(&htmlBuf, `<h1 style="margin:6px 0 0 0;font-size:20px;line-height:1.3;color:#FFFFFF;">You're in! Your Event Pass for %s</h1>`, html.EscapeString(title))
		htmlBuf.WriteString(`</div>`)
		htmlBuf.WriteString(`<div style="padding:24px;font-size:14px;line-height:1.6;color:#1B2420;">`)
		fmt.Fprintf(&htmlBuf, `<p style="margin:0 0 14px 0;">Hi %s,</p>`, html.EscapeString(firstName))
		fmt.Fprintf(&htmlBuf, `<p style="margin:0 0 18px 0;">Your spot for <strong>%s</strong> with Kisumu Social Adventures is confirmed! Grab your gear and get ready. Here is everything you need for the day:</p>`, html.EscapeString(title))

		htmlBuf.WriteString(`<div style="background-color:#FAF5EA;border:1px solid #DDD8C6;border-radius:12px;padding:16px;margin-bottom:16px;">`)
		htmlBuf.WriteString(`<div style="font-size:11px;font-weight:700;letter-spacing:0.08em;text-transform:uppercase;color:#3E5A2E;margin-bottom:8px;">EVENT &amp; MEETUP DETAILS</div>`)
		fmt.Fprintf(&htmlBuf, `<p style="margin:4px 0;"><strong>Event:</strong> %s</p>`, html.EscapeString(title))
		if eventDate != "" {
			fmt.Fprintf(&htmlBuf, `<p style="margin:4px 0;"><strong>Date &amp; Time:</strong> %s</p>`, html.EscapeString(eventDate))
		}
		if venue != "" {
			fmt.Fprintf(&htmlBuf, `<p style="margin:4px 0;"><strong>Venue:</strong> %s</p>`, html.EscapeString(venue))
		}
		if meetingPoint != "" {
			fmt.Fprintf(&htmlBuf, `<p style="margin:4px 0;"><strong>Meeting Point:</strong> %s (Please arrive 15 minutes early for departure/check-in)</p>`, html.EscapeString(meetingPoint))
		}
		htmlBuf.WriteString(`</div>`)

		htmlBuf.WriteString(`<div style="background-color:#FAF5EA;border:1px solid #DDD8C6;border-radius:12px;padding:16px;margin-bottom:16px;">`)
		htmlBuf.WriteString(`<div style="font-size:11px;font-weight:700;letter-spacing:0.08em;text-transform:uppercase;color:#3E5A2E;margin-bottom:8px;">PASS &amp; PAYMENT SUMMARY</div>`)
		fmt.Fprintf(&htmlBuf, `<p style="margin:4px 0;"><strong>Ticket Holder:</strong> %s</p>`, html.EscapeString(holderName))
		fmt.Fprintf(&htmlBuf, `<p style="margin:4px 0;"><strong>Slots:</strong> %d</p>`, seats)
		fmt.Fprintf(&htmlBuf, `<p style="margin:4px 0;"><strong>Ticket No.:</strong> %s</p>`, html.EscapeString(ticketNosStr))
		fmt.Fprintf(&htmlBuf, `<p style="margin:4px 0;"><strong>Amount Paid:</strong> KSh %s via M-Pesa</p>`, html.EscapeString(amountFormatted))
		htmlBuf.WriteString(`<p style="margin:4px 0;"><strong>Status:</strong> <span style="color:#B91C1C;font-weight:700;">PAID - VALID</span></p>`)
		htmlBuf.WriteString(`</div>`)

		htmlBuf.WriteString(`<div style="margin-bottom:16px;">`)
		htmlBuf.WriteString(`<div style="font-size:11px;font-weight:700;letter-spacing:0.08em;text-transform:uppercase;color:#3E5A2E;margin-bottom:6px;">YOUR GATE PASS</div>`)
		htmlBuf.WriteString(`<p style="margin:0 0 12px 0;">Your QR pass is attached to this email. Please have it ready on your phone at the gate or meeting point. Tip: screenshot your pass now so you can open it offline.</p>`)
		for _, qs := range qrSlots {
			fmt.Fprintf(&htmlBuf, `<div style="margin:12px 0;padding:12px;border:1px solid #DDD8C6;border-radius:12px;background-color:#FFFFFF;"><p style="margin:0 0 8px 0;font-weight:700;">Slot %d (%s-%d)</p><img src="cid:%s" alt="Ticket QR Code Slot %d" width="200" height="200" style="display:block;" /></div>`, qs.seatNo, html.EscapeString(ref), qs.seatNo, html.EscapeString(qs.cid), qs.seatNo)
		}
		htmlBuf.WriteString(`</div>`)

		if ticketsURL != "" {
			fmt.Fprintf(&htmlBuf, `<p style="margin:0 0 16px 0;"><a href="%s" style="display:inline-block;padding:10px 18px;background-color:#3E5A2E;color:#FFFFFF;text-decoration:none;border-radius:10px;font-weight:600;font-size:13px;">View on the website</a></p>`, html.EscapeString(ticketsURL))
		}
		if supportPhone != "" {
			fmt.Fprintf(&htmlBuf, `<p style="margin:0 0 16px 0;color:#5B6660;font-size:13px;">Questions before we head out? Reply to this email or call/WhatsApp us on <strong>%s</strong>.</p>`, html.EscapeString(supportPhone))
		} else {
			htmlBuf.WriteString(`<p style="margin:0 0 16px 0;color:#5B6660;font-size:13px;">Questions before we head out? Reply to this email.</p>`)
		}
		htmlBuf.WriteString(`<p style="margin:0;color:#1B2420;font-size:13px;">See you there,<br><strong>Kisumu Social Adventures Team</strong><br><span style="color:#5B6660;font-size:12px;">@kisumusocialadventures | Kisumu, Kenya</span></p>`)
		htmlBuf.WriteString(`</div></div></div>`)

		textBody = textBuf.String()
		htmlBody = htmlBuf.String()

	case "booking_cancelled":
		ref := getStr("reference")
		title := getStr("event_title")
		refund := getInt("refund_kes")
		supportPhone := getStr("support_phone")
		contact := "KSA admin"
		if supportPhone != "" {
			contact += " on " + supportPhone
		}

		subject = fmt.Sprintf("Booking Cancelled: %s (%s)", title, ref)
		if refund > 0 {
			textBody = fmt.Sprintf(
				"Hello,\n\nYour booking (%s) for %s has been cancelled.\n\nRefund / Credit: KES %d\n\nIf you have any questions, please contact %s quoting your booking reference.",
				ref, title, refund, contact,
			)
			htmlBody = fmt.Sprintf(
				"<p>Hello,</p><p>Your booking (<strong>%s</strong>) for <strong>%s</strong> has been cancelled.</p><p>Refund / Credit: KES %d</p><p>If you have any questions, please contact %s quoting your booking reference.</p><p>Kisumu Social Adventures</p>",
				html.EscapeString(ref), html.EscapeString(title), refund, html.EscapeString(contact),
			)
		} else {
			textBody = fmt.Sprintf(
				"Hello,\n\nYour booking (%s) for %s has been cancelled.\n\nAll payments are non-refundable. If you need assistance, please contact %s quoting your booking reference.",
				ref, title, contact,
			)
			htmlBody = fmt.Sprintf(
				"<p>Hello,</p><p>Your booking (<strong>%s</strong>) for <strong>%s</strong> has been cancelled.</p><p>All payments are non-refundable. If you need assistance, please contact %s quoting your booking reference.</p><p>Kisumu Social Adventures</p>",
				html.EscapeString(ref), html.EscapeString(title), html.EscapeString(contact),
			)
		}

	case "event_postponed":
		ref := getStr("reference")
		title := getStr("event_title")
		newDate := getStr("new_date")
		note := getStr("note")

		subject = fmt.Sprintf("Important: Event Rescheduled - %s", title)
		textBody = fmt.Sprintf(
			"Hello,\n\nThe event %s (Ref: %s) has been rescheduled to %s.\n\n%s\n\nYour booking remains completely valid for the new date.",
			title, ref, newDate, note,
		)
		htmlBody = fmt.Sprintf(
			"<p>Hello,</p><p>The event <strong>%s</strong> (Ref: %s) has been rescheduled to <strong>%s</strong>.</p><p>%s</p><p>Your booking remains completely valid for the new date.</p><p>Kisumu Social Adventures</p>",
			html.EscapeString(title), html.EscapeString(ref), html.EscapeString(newDate), html.EscapeString(note),
		)

	case "instalment_received":
		ref := getStr("reference")
		title := getStr("event_title")
		paid := getInt("paid_kes")
		rem := getInt("remaining_kes")
		deadline := getStr("balance_due_at")
		warning := getStr("forfeit_warning")

		subject = fmt.Sprintf("Instalment Deposit Received: %s (%s)", title, ref)
		textBody = fmt.Sprintf(
			"Hello,\n\nWe received your deposit of KES %d for %s (Ref: %s).\nRemaining Balance: KES %d\nDue Date: %s\n\n%s",
			paid, title, ref, rem, deadline, warning,
		)
		htmlBody = fmt.Sprintf(
			"<p>Hello,</p><p>We received your deposit of <strong>KES %d</strong> for <strong>%s</strong> (Ref: %s).</p><p><strong>Remaining Balance:</strong> KES %d<br><strong>Due Date:</strong> %s</p><p>%s</p><p>Kisumu Social Adventures</p>",
			paid, html.EscapeString(title), html.EscapeString(ref), rem, html.EscapeString(deadline), html.EscapeString(warning),
		)

	case "instalment_reminder":
		ref := getStr("reference")
		title := getStr("event_title")
		rem := getInt("remaining_kes")
		deadline := getStr("balance_due_at")
		warning := getStr("forfeit_warning")

		subject = fmt.Sprintf("Action Required: Balance Due for %s (%s)", title, ref)
		textBody = fmt.Sprintf(
			"Hello,\n\nThis is a reminder that the remaining balance of KES %d for %s (Ref: %s) is due by %s.\n\n%s",
			rem, title, ref, deadline, warning,
		)
		htmlBody = fmt.Sprintf(
			"<p>Hello,</p><p>This is a reminder that the remaining balance of <strong>KES %d</strong> for <strong>%s</strong> (Ref: %s) is due by <strong>%s</strong>.</p><p>%s</p><p>Kisumu Social Adventures</p>",
			rem, html.EscapeString(title), html.EscapeString(ref), html.EscapeString(deadline), html.EscapeString(warning),
		)

	case "booking_forfeited":
		title := getStr("event_title")
		msg := getStr("message")

		subject = fmt.Sprintf("Reservation Forfeited: %s", title)
		textBody = fmt.Sprintf("Hello,\n\n%s\n\nKisumu Social Adventures", msg)
		htmlBody = fmt.Sprintf("<p>Hello,</p><p>%s</p><p>Kisumu Social Adventures</p>", html.EscapeString(msg))

	case "credit_expiring_soon":
		msg := getStr("message")
		subject = "Reminder: Carry-Forward Credit Expiring Soon"
		textBody = fmt.Sprintf("Hello,\n\n%s\n\nKisumu Social Adventures", msg)
		htmlBody = fmt.Sprintf("<p>Hello,</p><p>%s</p><p>Kisumu Social Adventures</p>", html.EscapeString(msg))

	case "password_reset":
		resetURL := getStr("reset_url")
		subject = "Reset Your Password - Kisumu Social Adventures"
		textBody = fmt.Sprintf("Hello,\n\nUse the link below to reset your password:\n%s\n\nIf you did not request this, you can ignore this email.", resetURL)
		htmlBody = fmt.Sprintf("<p>Hello,</p><p>Use the link below to reset your password:</p><p><a href=\"%s\">Reset Password</a></p><p>If you did not request this, you can safely ignore this email.</p>", html.EscapeString(resetURL))

	case "password_changed":
		msg := getStr("message")
		if msg == "" {
			msg = "Your password was changed."
		}
		subject = "Your Password Was Changed - Kisumu Social Adventures"
		textBody = fmt.Sprintf("Hello,\n\n%s\n\nKisumu Social Adventures", msg)
		htmlBody = fmt.Sprintf("<p>Hello,</p><p>%s</p><p>Kisumu Social Adventures</p>", html.EscapeString(msg))

	case "verify_email":
		verifyURL := getStr("verify_url")
		firstName := getStr("first_name")
		supportPhone := getStr("support_phone")
		greetingText := "Hi there,"
		greetingHTML := "Hi there,"
		if firstName != "" {
			greetingText = fmt.Sprintf("Hi %s,", firstName)
			greetingHTML = fmt.Sprintf("Hi %s,", html.EscapeString(firstName))
		}
		helpText := "If you need help, reply to this email."
		helpHTML := "If you need help, reply to this email."
		if supportPhone != "" {
			helpText = fmt.Sprintf("Need help? Contact us on %s.", supportPhone)
			helpHTML = fmt.Sprintf("Need help? Contact us on %s.", html.EscapeString(supportPhone))
		}
		subject = "Verify Your Email - Kisumu Social Adventures"
		textBody = fmt.Sprintf(
			"%s\n\nPlease verify your email address using the link below:\n%s\n\nThis link expires in 48 hours.\nIf you did not create this account you can ignore this email.\n\n%s\n\nKisumu Social Adventures",
			greetingText, verifyURL, helpText,
		)
		htmlBody = fmt.Sprintf(
			"<p>%s</p><p>Please verify your email address so you receive your tickets and event updates.</p>"+
				"<p><a href=\"%s\" style=\"display:inline-block;padding:10px 18px;background:#166534;color:#ffffff;text-decoration:none;border-radius:8px;font-weight:bold;\">Confirm my email</a></p>"+
				"<p>This link expires in 48 hours.</p>"+
				"<p>If you did not create this account you can ignore this email.</p>"+
				"<p>%s</p><p>Kisumu Social Adventures</p>",
			greetingHTML, html.EscapeString(verifyURL), helpHTML,
		)

	case "role_changed_target":
		fullName := getStr("full_name")
		newRole := getStr("new_role")
		greetingText := "Hello,"
		greetingHTML := "Hello,"
		if fullName != "" {
			greetingText = fmt.Sprintf("Hi %s,", fullName)
			greetingHTML = fmt.Sprintf("Hi %s,", html.EscapeString(fullName))
		}
		subject = "Your Role Was Updated - Kisumu Social Adventures"
		textBody = fmt.Sprintf(
			"%s\n\nYour role on Kisumu Social Adventures was changed to %s by an administrator.\n\nIf you did not expect this change, please contact KSA support immediately.\n\nKisumu Social Adventures",
			greetingText, newRole,
		)
		htmlBody = fmt.Sprintf(
			"<p>%s</p><p>Your role on Kisumu Social Adventures was changed to <strong>%s</strong> by an administrator.</p><p>If you did not expect this change, please contact KSA support immediately.</p><p>Kisumu Social Adventures</p>",
			greetingHTML, html.EscapeString(newRole),
		)

	case "role_changed_admin":
		targetName := getStr("target_name")
		newRole := getStr("new_role")
		changedBy := getStr("changed_by_name")
		subject = "Admin Notice: Member Role Changed - Kisumu Social Adventures"
		textBody = fmt.Sprintf(
			"Hello,\n\nRole change: %s is now %s, changed by %s.\n\nKisumu Social Adventures",
			targetName, newRole, changedBy,
		)
		htmlBody = fmt.Sprintf(
			"<p>Hello,</p><p>Role change: <strong>%s</strong> is now <strong>%s</strong>, changed by <strong>%s</strong>.</p><p>Kisumu Social Adventures</p>",
			html.EscapeString(targetName), html.EscapeString(newRole), html.EscapeString(changedBy),
		)

	case "event_reminder":
		title := getStr("event_title")
		firstName := getStr("first_name")
		if firstName == "" {
			firstName = "there"
		}
		eventDate := getStr("event_date")
		venue := getStr("venue")
		meetingPoint := getStr("meeting_point")
		ticketsURL := getStr("tickets_url")
		supportPhone := getStr("support_phone")

		var ticketList []string
		if rawList, ok := p["ticket_nos"].([]any); ok {
			for _, item := range rawList {
				if s, ok := item.(string); ok && s != "" {
					ticketList = append(ticketList, s)
				}
			}
		}
		ticketsStr := strings.Join(ticketList, ", ")
		if ticketsStr == "" {
			ticketsStr = getStr("reference")
		}

		helpText := "Need help? Reply to this email."
		helpHTML := "Need help? Reply to this email."
		if supportPhone != "" {
			helpText = fmt.Sprintf("Need help? Reply to this email or call/WhatsApp %s.", supportPhone)
			helpHTML = fmt.Sprintf("Need help? Reply to this email or call/WhatsApp %s.", html.EscapeString(supportPhone))
		}

		subject = fmt.Sprintf("Reminder: %s is coming up", title)
		textBody = fmt.Sprintf(
			"Hi %s,\n\nYour event %s is coming up!\n\nDate & Time: %s\nVenue: %s\nMeeting Point: %s\nTicket Numbers: %s\n\nOpen your tickets: %s\n\n%s\n\nKisumu Social Adventures",
			firstName, title, eventDate, venue, meetingPoint, ticketsStr, ticketsURL, helpText,
		)
		htmlBody = fmt.Sprintf(
			"<p>Hi %s,</p><p>Your event <strong>%s</strong> is coming up!</p>"+
				"<p><strong>Date &amp; Time:</strong> %s<br>"+
				"<strong>Venue:</strong> %s<br>"+
				"<strong>Meeting Point:</strong> %s<br>"+
				"<strong>Ticket Numbers:</strong> %s</p>"+
				"<p><a href=\"%s\" style=\"display:inline-block;padding:10px 18px;background:#166534;color:#ffffff;text-decoration:none;border-radius:8px;font-weight:bold;\">Open your tickets</a></p>"+
				"<p>%s</p><p>Kisumu Social Adventures</p>",
			html.EscapeString(firstName),
			html.EscapeString(title),
			html.EscapeString(eventDate),
			html.EscapeString(venue),
			html.EscapeString(meetingPoint),
			html.EscapeString(ticketsStr),
			html.EscapeString(ticketsURL),
			helpHTML,
		)

	default:
		msg := getStr("message")
		if msg == "" {
			msg = string(payloadRaw)
		}
		subject = fmt.Sprintf("Notification: %s", kind)
		textBody = fmt.Sprintf("Hello,\n\n%s\n\nKisumu Social Adventures", msg)
		htmlBody = fmt.Sprintf("<p>Hello,</p><p>%s</p><p>Kisumu Social Adventures</p>", html.EscapeString(msg))
	}

	return subject, htmlBody, textBody, attachments, nil
}

// RenderEventReminderEmailForPreview renders the event_reminder email for the dev-only CLI preview.
func RenderEventReminderEmailForPreview(payload map[string]any) (subject, textBody, htmlBody string, err error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", "", "", err
	}
	sub, h, t, _, err := renderNotificationEmail("event_reminder", raw)
	return sub, t, h, err
}

// RenderVerifyEmailForPreview renders the verify_email template for the dev-only CLI preview.
func RenderVerifyEmailForPreview(payload map[string]any) (subject, textBody, htmlBody string, err error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", "", "", err
	}
	sub, h, t, _, err := renderNotificationEmail("verify_email", raw)
	return sub, t, h, err
}

// RenderRoleChangedEmailForPreview renders the role_changed_target or role_changed_admin template for dev preview.
func RenderRoleChangedEmailForPreview(kind string, payload map[string]any) (subject, textBody, htmlBody string, err error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", "", "", err
	}
	sub, h, t, _, err := renderNotificationEmail(kind, raw)
	return sub, t, h, err
}

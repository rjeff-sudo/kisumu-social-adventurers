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
		meetingPoint := getStr("meeting_point")
		seats := getInt("seats")
		total := getInt("total_kes")
		ticketsURL := getStr("tickets_url")

		subject = fmt.Sprintf("Booking Confirmed: %s (%s)", title, ref)

		var textBuf strings.Builder
		fmt.Fprintf(&textBuf, "Hello,\n\nYour booking for %s is confirmed!\n\nReference: %s\nEvent: %s\n", title, ref, title)
		if eventDate != "" {
			fmt.Fprintf(&textBuf, "Date: %s\n", eventDate)
		}
		if meetingPoint != "" {
			fmt.Fprintf(&textBuf, "Meeting Point: %s\n", meetingPoint)
		}
		fmt.Fprintf(&textBuf, "Slots Reserved: %d\nTotal Paid: KES %d\n", seats, total)

		var htmlBuf strings.Builder
		fmt.Fprintf(&htmlBuf, "<p>Hello,</p><p>Your booking for <strong>%s</strong> is confirmed!</p>", html.EscapeString(title))
		fmt.Fprintf(&htmlBuf, "<p><strong>Reference:</strong> %s<br><strong>Event:</strong> %s<br>", html.EscapeString(ref), html.EscapeString(title))
		if eventDate != "" {
			fmt.Fprintf(&htmlBuf, "<strong>Date:</strong> %s<br>", html.EscapeString(eventDate))
		}
		if meetingPoint != "" {
			fmt.Fprintf(&htmlBuf, "<strong>Meeting Point:</strong> %s<br>", html.EscapeString(meetingPoint))
		}
		fmt.Fprintf(&htmlBuf, "<strong>Slots:</strong> %d<br><strong>Total Paid:</strong> KES %d</p>", seats, total)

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
				code, _ := m["code"].(string)
				if code == "" {
					continue
				}
				seatNo := int64(1)
				if f, ok := m["seat_no"].(float64); ok && f > 0 {
					seatNo = int64(f)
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

				fmt.Fprintf(&textBuf, "\nSlot %d: QR ticket attached (%s)\n", seatNo, filename)
				fmt.Fprintf(&htmlBuf, "<div style=\"margin:16px 0;padding:12px;border:1px solid #e2e8f0;border-radius:12px;\"><p style=\"margin:0 0 8px 0;\"><strong>Slot %d</strong></p><img src=\"cid:%s\" alt=\"Ticket QR Code Slot %d\" width=\"200\" height=\"200\" style=\"display:block;\" /></div>", seatNo, html.EscapeString(cid), seatNo)
			}
		}

		if ticketsURL != "" {
			fmt.Fprintf(&textBuf, "\nView on the website:\n%s\n", ticketsURL)
			fmt.Fprintf(&htmlBuf, "<p><a href=\"%s\">View on the website</a></p>", html.EscapeString(ticketsURL))
		}
		textBuf.WriteString("\nThank you for choosing Kisumu Social Adventures!")
		htmlBuf.WriteString("<p>Kisumu Social Adventures</p>")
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
		subject = "Verify Your Email - Kisumu Social Adventures"
		textBody = fmt.Sprintf("Hello,\n\nPlease verify your email address:\n%s\n", verifyURL)
		htmlBody = fmt.Sprintf("<p>Hello,</p><p><a href=\"%s\">Verify Email Address</a></p>", html.EscapeString(verifyURL))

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

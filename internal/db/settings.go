package db

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
)

// ReadBoolSetting reads a boolean setting from Postgres, returning defaultVal on any error.
func ReadBoolSetting(ctx context.Context, q *gen.Queries, key string, defaultVal bool) bool {
	if q == nil {
		return defaultVal
	}
	raw, err := q.GetSetting(ctx, key)
	if err != nil {
		return defaultVal
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return b
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if parsed, err := strconv.ParseBool(strings.TrimSpace(s)); err == nil {
			return parsed
		}
	}
	return defaultVal
}

// ReadStringSetting reads a string setting from Postgres, returning defaultVal on any error.
func ReadStringSetting(ctx context.Context, q *gen.Queries, key, defaultVal string) string {
	if q == nil {
		return defaultVal
	}
	raw, err := q.GetSetting(ctx, key)
	if err != nil {
		return defaultVal
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.TrimSpace(s)
	}
	var num int64
	if err := json.Unmarshal(raw, &num); err == nil {
		return strconv.FormatInt(num, 10)
	}
	return defaultVal
}

// IsMemberCancellationEnabled reports whether members can self-cancel bookings.
// Defaults to false on any error.
func IsMemberCancellationEnabled(ctx context.Context, q *gen.Queries) bool {
	return ReadBoolSetting(ctx, q, "member_cancellation_enabled", false)
}

// IsCarryForwardEnabled reports whether carry-forward credits are enabled.
// Defaults to false on any error.
func IsCarryForwardEnabled(ctx context.Context, q *gen.Queries) bool {
	return ReadBoolSetting(ctx, q, "carry_forward_enabled", false)
}

// ReadSupportPhone reads the admin support phone number (e.g. "254714434805").
// Defaults to "" on any error.
func ReadSupportPhone(ctx context.Context, q *gen.Queries) string {
	return ReadStringSetting(ctx, q, "support_phone", "")
}

// FormatSupportPhone formats a Kenyan support phone like "254714434805" as "0714 434 805".
func FormatSupportPhone(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.TrimPrefix(s, "+")
	if strings.HasPrefix(s, "254") && len(s) == 12 {
		s = "0" + s[3:]
	}
	if len(s) == 10 && strings.HasPrefix(s, "0") {
		return s[:4] + " " + s[4:7] + " " + s[7:]
	}
	return raw
}

// WhatsAppPhoneDigits converts a phone string into digits-only international format
// suitable for wa.me links (stripping +, spaces, dashes; converting leading 0 to 254).
func WhatsAppPhoneDigits(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	digits := b.String()
	if digits == "" {
		return ""
	}
	if strings.HasPrefix(digits, "0") && len(digits) > 1 {
		digits = "254" + digits[1:]
	}
	return digits
}

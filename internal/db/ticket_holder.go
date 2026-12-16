package db

import "strings"

// ResolveSlotHolderName returns the custom holder name for 1-based seatNo when set
// and non-empty, otherwise falling back to the booking owner's name.
func ResolveSlotHolderName(slotNames []string, seatNo int16, fallback string) string {
	idx := int(seatNo) - 1
	if idx >= 0 && idx < len(slotNames) {
		if trimmed := strings.TrimSpace(slotNames[idx]); trimmed != "" {
			return trimmed
		}
	}
	return strings.TrimSpace(fallback)
}

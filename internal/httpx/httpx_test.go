package httpx

import (
	"testing"
	"time"
)

func TestParseIP(t *testing.T) {
	tests := []struct {
		input string
		valid bool
	}{
		{"127.0.0.1", true},
		{"192.168.1.100", true},
		{"::1", true},
		{"2001:db8::1", true},
		{"invalid-ip", false},
		{"", false},
	}

	for _, tc := range tests {
		got := ParseIP(tc.input)
		if tc.valid && got == nil {
			t.Errorf("ParseIP(%q) expected valid netip.Addr, got nil", tc.input)
		}
		if !tc.valid && got != nil {
			t.Errorf("ParseIP(%q) expected nil, got %v", tc.input, got)
		}
	}
}

func TestMemoryRateLimiter(t *testing.T) {
	rl := NewMemoryRateLimiter()
	key := "test_ip"

	// 5 requests allowed in 1 second window
	for i := 0; i < 5; i++ {
		if !rl.Allow(key, 5, time.Second) {
			t.Errorf("request %d should have been allowed", i+1)
		}
	}

	// 6th request should be rejected
	if rl.Allow(key, 5, time.Second) {
		t.Errorf("6th request should have been rejected")
	}
}

package auth

import (
	"errors"
	"strings"
	"testing"
)

func TestValidatePasswordBounds(t *testing.T) {
	if err := ValidatePassword(strings.Repeat("a", MinPasswordLength-1)); !errors.Is(err, ErrPasswordTooShort) {
		t.Errorf("expected ErrPasswordTooShort for length %d, got %v", MinPasswordLength-1, err)
	}
	if err := ValidatePassword(strings.Repeat("a", MinPasswordLength)); err != nil {
		t.Errorf("expected valid min length %d, got %v", MinPasswordLength, err)
	}
	if err := ValidatePassword(strings.Repeat("a", MaxPasswordLength)); err != nil {
		t.Errorf("expected valid max length %d, got %v", MaxPasswordLength, err)
	}
	if _, err := HashPassword(strings.Repeat("a", MaxPasswordLength+1)); !errors.Is(err, ErrPasswordTooLong) {
		t.Errorf("expected ErrPasswordTooLong for length %d, got %v", MaxPasswordLength+1, err)
	}
}

func TestHashAndCheckPassword(t *testing.T) {
	password := "Member1234!"
	hash, err := HashPassword(password)
	if err != nil {
		t.Fatalf("HashPassword failed: %v", err)
	}

	match, err := CheckPassword(password, hash)
	if err != nil {
		t.Fatalf("CheckPassword failed with error: %v", err)
	}
	if !match {
		t.Fatalf("CheckPassword returned false for matching password")
	}

	wrongMatch, _ := CheckPassword("WrongPassword!", hash)
	if wrongMatch {
		t.Fatalf("CheckPassword returned true for wrong password")
	}
}

func TestNormalizePhone(t *testing.T) {
	tests := []struct {
		input    string
		expected string
		wantErr  bool
	}{
		{"0712345678", "254712345678", false},
		{"+254712345678", "254712345678", false},
		{"254712345678", "254712345678", false},
		{"0112345678", "254112345678", false},
		{"12345", "", true},
		{"+15551234567", "", true},
	}

	for _, tc := range tests {
		got, err := NormalizePhone(tc.input)
		if tc.wantErr {
			if err == nil {
				t.Errorf("NormalizePhone(%q) expected error, got nil", tc.input)
			}
		} else {
			if err != nil {
				t.Errorf("NormalizePhone(%q) unexpected error: %v", tc.input, err)
			}
			if got != tc.expected {
				t.Errorf("NormalizePhone(%q) = %q, want %q", tc.input, got, tc.expected)
			}
		}
	}
}

func TestSanitizeReturnPath(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"/tickets/KSA-ABC123", "/tickets/KSA-ABC123"},
		{"/account", "/account"},
		{"/book/lake-cruise?plan=instalment", "/book/lake-cruise?plan=instalment"},
		{"https://evil.com/tickets/KSA-ABC123", ""},
		{"http://evil.com", ""},
		{"//evil.com/tickets", ""},
		{`/\evil.com`, ""},
		{"javascript:alert(1)", ""},
		{"", ""},
	}
	for _, tc := range tests {
		if got := SanitizeReturnPath(tc.input); got != tc.want {
			t.Errorf("SanitizeReturnPath(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

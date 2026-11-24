package auth

import (
	"testing"
)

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

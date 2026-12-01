package testutil_test

import (
	"regexp"
	"testing"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
)

func TestGeneratorsAreUniqueAndValid(t *testing.T) {
	phoneRe := regexp.MustCompile(`^254[17][0-9]{8}$`)
	localPhoneRe := regexp.MustCompile(`^0[17][0-9]{8}$`)
	slugRe := regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	refRe := regexp.MustCompile(`^KSA-[A-HJ-NP-Z2-9]{6}$`)
	rcptRe := regexp.MustCompile(`^[A-Z0-9]{10}$`)

	seenPhones := make(map[string]struct{}, 1000)
	seenLocalPhones := make(map[string]struct{}, 1000)
	seenEmails := make(map[string]struct{}, 1000)
	seenSlugs := make(map[string]struct{}, 1000)
	seenRefs := make(map[string]struct{}, 1000)
	seenRcpts := make(map[string]struct{}, 1000)
	seenIPs := make(map[string]struct{}, 1000)

	for i := 0; i < 1000; i++ {
		p := testutil.NextPhone()
		if !phoneRe.MatchString(p) {
			t.Fatalf("invalid phone %q", p)
		}
		if _, dup := seenPhones[p]; dup {
			t.Fatalf("duplicate phone %q", p)
		}
		seenPhones[p] = struct{}{}

		lp := testutil.NextLocalPhone()
		if !localPhoneRe.MatchString(lp) {
			t.Fatalf("invalid local phone %q", lp)
		}
		if _, dup := seenLocalPhones[lp]; dup {
			t.Fatalf("duplicate local phone %q", lp)
		}
		seenLocalPhones[lp] = struct{}{}

		e := testutil.NextEmail("User-Test!")
		if _, dup := seenEmails[e]; dup {
			t.Fatalf("duplicate email %q", e)
		}
		seenEmails[e] = struct{}{}

		s := testutil.NextSlug("My Event")
		if !slugRe.MatchString(s) {
			t.Fatalf("invalid slug %q", s)
		}
		if _, dup := seenSlugs[s]; dup {
			t.Fatalf("duplicate slug %q", s)
		}
		seenSlugs[s] = struct{}{}

		r := testutil.NextBookingRef()
		if !refRe.MatchString(r) {
			t.Fatalf("invalid booking ref %q", r)
		}
		if _, dup := seenRefs[r]; dup {
			t.Fatalf("duplicate booking ref %q", r)
		}
		seenRefs[r] = struct{}{}

		rcpt := testutil.NextReceipt10()
		if !rcptRe.MatchString(rcpt) {
			t.Fatalf("invalid receipt %q", rcpt)
		}
		if _, dup := seenRcpts[rcpt]; dup {
			t.Fatalf("duplicate receipt %q", rcpt)
		}
		seenRcpts[rcpt] = struct{}{}

		ip := testutil.NextIP()
		if _, dup := seenIPs[ip]; dup {
			t.Fatalf("duplicate IP %q", ip)
		}
		seenIPs[ip] = struct{}{}
	}
}

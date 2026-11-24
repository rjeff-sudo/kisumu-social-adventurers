package booking

import (
	"regexp"
	"testing"
)

func TestGenerateReference(t *testing.T) {
	refRegex := regexp.MustCompile(`^KSA-[A-HJ-NP-Z2-9]{6}$`)

	seen := make(map[string]bool)
	for i := 0; i < 100; i++ {
		ref, err := GenerateReference()
		if err != nil {
			t.Fatalf("GenerateReference failed: %v", err)
		}
		if !refRegex.MatchString(ref) {
			t.Errorf("GenerateReference() = %s, does not match expected pattern ^KSA-[A-HJ-NP-Z2-9]{6}$", ref)
		}
		if seen[ref] {
			t.Errorf("Duplicate reference generated: %s", ref)
		}
		seen[ref] = true
	}
}

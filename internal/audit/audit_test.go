package audit

import (
	"testing"
)

func TestAuditServiceInitialization(t *testing.T) {
	svc := NewService(nil)
	if svc == nil {
		t.Fatal("expected non-nil Audit Service")
	}
}

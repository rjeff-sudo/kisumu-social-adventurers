package notify

import (
	"testing"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
)

func TestNotifyServiceInitialization(t *testing.T) {
	cfg := &config.Config{
		AppBaseURL: "http://localhost:8080",
		EmailFrom:  "no-reply@kisumusocialadventurers.co.ke",
	}
	svc := NewService(nil, cfg)
	if svc == nil {
		t.Fatal("expected non-nil Notify Service")
	}
}

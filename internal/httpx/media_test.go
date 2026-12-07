package httpx_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
)

func TestSafeMediaHandler(t *testing.T) {
	uploadDir := t.TempDir()
	publicDir := filepath.Join(uploadDir, "public")
	galleryDir := filepath.Join(publicDir, "gallery")
	if err := os.MkdirAll(galleryDir, 0o755); err != nil {
		t.Fatalf("mkdir gallery: %v", err)
	}
	if err := os.WriteFile(filepath.Join(uploadDir, "secret.txt"), []byte("top-secret"), 0o644); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	if err := os.WriteFile(filepath.Join(galleryDir, "sample.png"), []byte("png-bytes"), 0o644); err != nil {
		t.Fatalf("write sample: %v", err)
	}

	h := http.StripPrefix("/media/", httpx.SafeMediaHandler(publicDir))

	// 1. Valid file served with nosniff
	recOK := httptest.NewRecorder()
	h.ServeHTTP(recOK, httptest.NewRequest("GET", "/media/gallery/sample.png", nil))
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid media file, got %d", recOK.Code)
	}
	if got := recOK.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("expected X-Content-Type-Options=nosniff, got %q", got)
	}
	if recOK.Body.String() != "png-bytes" {
		t.Errorf("unexpected body: %q", recOK.Body.String())
	}

	// 2. Directory listing refused (404)
	for _, dirPath := range []string{"/media/", "/media/gallery", "/media/gallery/"} {
		recDir := httptest.NewRecorder()
		h.ServeHTTP(recDir, httptest.NewRequest("GET", dirPath, nil))
		if recDir.Code != http.StatusNotFound {
			t.Errorf("directory %q expected 404, got %d", dirPath, recDir.Code)
		}
	}

	// 3. Path traversal refused (404)
	for _, trav := range []string{
		"/media/../secret.txt",
		"/media/gallery/../../secret.txt",
		"/media/..\\secret.txt",
	} {
		recTrav := httptest.NewRecorder()
		h.ServeHTTP(recTrav, httptest.NewRequest("GET", trav, nil))
		if recTrav.Code != http.StatusNotFound {
			t.Errorf("traversal %q expected 404, got %d", trav, recTrav.Code)
		}
	}
}

func TestCSRF_BodySizeLimitsBeforeFormParsing(t *testing.T) {
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	handler := httpx.CSRF(false)(okHandler)

	// Get a CSRF cookie first.
	recGet := httptest.NewRecorder()
	handler.ServeHTTP(recGet, httptest.NewRequest("GET", "/", nil))
	var csrfCookie *http.Cookie
	for _, c := range recGet.Result().Cookies() {
		if c.Name == "ksa_csrf" {
			csrfCookie = c
		}
	}
	if csrfCookie == nil {
		t.Fatal("expected ksa_csrf cookie")
	}

	// 1. Normal POST > 1 MB rejected with 413 before CSRF parsing.
	bigBody := bytes.Repeat([]byte("a"), (1<<20)+1024)
	reqBig := httptest.NewRequest("POST", "/support/payment-issue", bytes.NewReader(bigBody))
	reqBig.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqBig.AddCookie(csrfCookie)
	recBig := httptest.NewRecorder()
	handler.ServeHTTP(recBig, reqBig)
	if recBig.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("normal POST >1MB expected 413, got %d", recBig.Code)
	}

	// 2. Unauthenticated POST to admin upload route > 1 MB still rejected with 413.
	reqAnonUpload := httptest.NewRequest("POST", "/admin/lodges", bytes.NewReader(bigBody))
	reqAnonUpload.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqAnonUpload.AddCookie(csrfCookie)
	recAnonUpload := httptest.NewRecorder()
	handler.ServeHTTP(recAnonUpload, reqAnonUpload)
	if recAnonUpload.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("unauthenticated admin upload POST >1MB expected 413, got %d", recAnonUpload.Code)
	}

	// 3. Authenticated admin POST to /admin/lodges with 2 MB body is allowed (within 32 MB).
	twoMBBody := "csrf_token=" + csrfCookie.Value + "&name=" + strings.Repeat("x", 2<<20)
	reqAdminUpload := httptest.NewRequest("POST", "/admin/lodges", strings.NewReader(twoMBBody))
	reqAdminUpload.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqAdminUpload.AddCookie(csrfCookie)
	reqAdminUpload = reqAdminUpload.WithContext(context.WithValue(reqAdminUpload.Context(), httpx.UserKey, &httpx.UserContext{
		ID:   uuid.New(),
		Role: "admin",
	}))
	recAdminUpload := httptest.NewRecorder()
	handler.ServeHTTP(recAdminUpload, reqAdminUpload)
	if recAdminUpload.Code != http.StatusOK {
		t.Errorf("authenticated admin upload POST 2MB expected 200, got %d (%s)", recAdminUpload.Code, recAdminUpload.Body.String())
	}
}


func TestSecurityHeaders_CSPReportOnlyCloudflare(t *testing.T) {
	handler := httpx.SecurityHeaders(true)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	csp := rec.Header().Get("Content-Security-Policy-Report-Only")
	if csp == "" {
		t.Fatal("expected Content-Security-Policy-Report-Only header")
	}
	if rec.Header().Get("Content-Security-Policy") != "" {
		t.Errorf("CSP must remain report-only, not enforcing")
	}
	if !strings.Contains(csp, "script-src 'self' 'unsafe-inline' https://static.cloudflareinsights.com") {
		t.Errorf("CSP script-src missing cloudflareinsights: %q", csp)
	}
	if !strings.Contains(csp, "connect-src 'self' https://cloudflareinsights.com") {
		t.Errorf("CSP connect-src missing cloudflareinsights: %q", csp)
	}
}

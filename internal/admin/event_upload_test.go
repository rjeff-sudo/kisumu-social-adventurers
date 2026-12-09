package admin_test

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/admin"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/events"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
)

func makeEventMultipartReq(t *testing.T, fields map[string]string, fileField, filename string, fileData []byte, u gen.User) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatalf("write field %s: %v", k, err)
		}
	}
	if fileField != "" && filename != "" {
		fw, err := mw.CreateFormFile(fileField, filename)
		if err != nil {
			t.Fatalf("create form file: %v", err)
		}
		if _, err := fw.Write(fileData); err != nil {
			t.Fatalf("write file data: %v", err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	req := httptest.NewRequest("POST", "/admin/events", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req.WithContext(context.WithValue(req.Context(), httpx.UserKey, &httpx.UserContext{
		ID: u.ID, Role: u.Role, Email: u.Email, FullName: u.FullName,
	}))
}

func TestEventCoverImageUpload_ValidationPresetAndServe(t *testing.T) {
	database := testutil.ConnectTestDB(t)
	ctx := context.Background()
	engine := getTestWebEngine(t)
	uploadDir := t.TempDir()
	h := admin.NewHandler(database, engine, audit.NewService(database.Queries), nil, nil)
	h.SetMediaDir(filepath.Join(uploadDir, "public"))

	mkUser := func(role, prefix string) gen.User {
		p := testutil.NextPhone()
		u, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
			Email: testutil.NextEmail(prefix), PasswordHash: "hash", FullName: "Upload Tester",
			Phone: &p, Role: role, TermsAcceptedAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("create %s: %v", role, err)
		}
		return u
	}
	adminUser := mkUser("admin", "evupadm")
	memberUser := mkUser("member", "evupmem")

	baseFields := func(slug string) map[string]string {
		return map[string]string{
			"title":         "Upload Test Event",
			"slug":          slug,
			"category":      "social",
			"price_kes":     "1500",
			"capacity":      "20",
			"starts_at":     time.Now().Add(48 * time.Hour).Format("2006-01-02T15:04"),
			"location_name": "Dunga",
			"meeting_point": "Pier",
			"status":        "published",
			"cover_key":     "lake-cruise.jpg",
			"cover_alt":     "Custom event cover",
		}
	}

	// 1. Non-admin refused via RequireRole("admin")
	protected := auth.RequireRole("admin")(http.HandlerFunc(h.CreateEvent))
	recMem := httptest.NewRecorder()
	protected.ServeHTTP(recMem, makeEventMultipartReq(t, baseFields(testutil.NextSlug("up-mem")), "cover_image", "ok.png", makeValidPNGBytes(t), memberUser))
	if recMem.Code != http.StatusForbidden {
		t.Errorf("expected 403 for member, got %d", recMem.Code)
	}

	// 2. Non-image refused
	recTxt := httptest.NewRecorder()
	h.CreateEvent(recTxt, makeEventMultipartReq(t, baseFields(testutil.NextSlug("up-txt")), "cover_image", "notes.txt", []byte("plain text"), adminUser))
	if recTxt.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for non-image, got %d", recTxt.Code)
	}

	// 3. Wrong content type with image extension refused
	recFake := httptest.NewRecorder()
	h.CreateEvent(recFake, makeEventMultipartReq(t, baseFields(testutil.NextSlug("up-fake")), "cover_image", "evil.jpg", []byte("<html><script>alert(1)</script></html>"), adminUser))
	if recFake.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for disguised HTML, got %d", recFake.Code)
	}

	// 4. Oversized (> 5 MB) refused
	oversized := append(makeValidPNGBytes(t), bytes.Repeat([]byte("A"), 5*1024*1024+100)...)
	recBig := httptest.NewRecorder()
	h.CreateEvent(recBig, makeEventMultipartReq(t, baseFields(testutil.NextSlug("up-big")), "cover_image", "huge.png", oversized, adminUser))
	if recBig.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for oversized image, got %d", recBig.Code)
	}

	// 5. Valid upload accepted, overrides preset, stored under UPLOAD_DIR/public/events, rendered as /media/events/...
	okSlug := testutil.NextSlug("up-ok")
	recOK := httptest.NewRecorder()
	h.CreateEvent(recOK, makeEventMultipartReq(t, baseFields(okSlug), "cover_image", "cover.png", makeValidPNGBytes(t), adminUser))
	if recOK.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 for valid upload, got %d: %s", recOK.Code, recOK.Body.String())
	}
	ev, err := database.Queries.GetEventBySlug(ctx, okSlug)
	if err != nil {
		t.Fatalf("fetch uploaded event: %v", err)
	}
	if ev.CoverKey == nil || !strings.HasPrefix(*ev.CoverKey, "events/") {
		t.Fatalf("expected CoverKey starting with 'events/', got %v", ev.CoverKey)
	}
	if ev.CoverAlt != "Custom event cover" {
		t.Errorf("expected CoverAlt 'Custom event cover', got %q", ev.CoverAlt)
	}
	diskFile := filepath.Join(uploadDir, "public", *ev.CoverKey)
	if _, err := os.Stat(diskFile); err != nil {
		t.Errorf("expected uploaded file at %s: %v", diskFile, err)
	}

	// Public event detail & events list resolve /media/events/...
	evHandler := events.NewHandler(database.Queries, engine)
	recDet := httptest.NewRecorder()
	evHandler.EventDetail(recDet, httptest.NewRequest("GET", "/events/"+okSlug, nil))
	if !strings.Contains(recDet.Body.String(), `src="/media/`+*ev.CoverKey+`"`) {
		t.Errorf("event detail should render /media/%s", *ev.CoverKey)
	}

	// 6. Preset still works when no file is uploaded
	presetSlug := testutil.NextSlug("up-preset")
	form := url.Values{}
	for k, v := range baseFields(presetSlug) {
		form.Set(k, v)
	}
	reqPreset := httptest.NewRequest("POST", "/admin/events", strings.NewReader(form.Encode()))
	reqPreset.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqPreset = reqPreset.WithContext(context.WithValue(reqPreset.Context(), httpx.UserKey, &httpx.UserContext{
		ID: adminUser.ID, Role: "admin", Email: adminUser.Email,
	}))
	recPreset := httptest.NewRecorder()
	h.CreateEvent(recPreset, reqPreset)
	if recPreset.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 for preset, got %d", recPreset.Code)
	}
	presetEv, _ := database.Queries.GetEventBySlug(ctx, presetSlug)
	if presetEv.CoverKey == nil || *presetEv.CoverKey != "lake-cruise.jpg" {
		t.Errorf("expected preset CoverKey 'lake-cruise.jpg', got %v", presetEv.CoverKey)
	}
}

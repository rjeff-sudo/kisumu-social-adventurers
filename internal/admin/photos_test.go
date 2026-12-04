package admin_test

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/admin"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
)

func makeValidPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 12, 10))
	img.Set(1, 1, color.RGBA{R: 62, G: 90, B: 46, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func makeMultipartPhotoReq(t *testing.T, urlPath, fieldName, filename string, data []byte, u gen.User) *http.Request {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	part, err := w.CreateFormFile(fieldName, filename)
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatalf("write part: %v", err)
	}
	_ = w.Close()

	req := httptest.NewRequest("POST", urlPath, &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	return withAdminCtx(req, u)
}

func TestAdminEventPhotos_UploadDeleteSecurityAndSingleAlbum(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()
	engine := getTestWebEngine(t)
	auditSvc := audit.NewService(database.Queries)
	h := admin.NewHandler(database, engine, auditSvc, nil, nil)
	mediaDir := t.TempDir()
	h.SetMediaDir(mediaDir)

	adminUser := createTestAdminUser(ctx, t, database)
	phone := testutil.NextPhone()
	memberUser, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: testutil.NextEmail("photomem"), PasswordHash: "hash", FullName: "Member",
		Phone: &phone, Role: "member", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create member: %v", err)
	}

	ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "Past Safari Album", Slug: testutil.NextSlug("past-safari"), Category: "safari",
		StartsAt: time.Now().Add(-72 * time.Hour), PriceKes: 2000, Capacity: 20, Status: "published",
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	// 1. Non-admin refused by RequireRole("admin")
	protected := auth.RequireRole("admin")(http.HandlerFunc(h.ShowEventPhotos))
	memberReq := httptest.NewRequest("GET", fmt.Sprintf("/admin/events/%s/photos", ev.ID), nil)
	memberReq = memberReq.WithContext(context.WithValue(memberReq.Context(), httpx.UserKey, &httpx.UserContext{
		ID: memberUser.ID, Role: "member", Email: memberUser.Email,
	}))
	memberRec := httptest.NewRecorder()
	protected.ServeHTTP(memberRec, memberReq)
	if memberRec.Code != http.StatusForbidden {
		t.Errorf("expected 403 Forbidden for non-admin, got %d", memberRec.Code)
	}

	// 2. Opening Manage Photos twice creates only ONE album
	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		h.ShowEventPhotos(rec, withAdminCtx(httptest.NewRequest("GET", fmt.Sprintf("/admin/events/%s/photos", ev.ID), nil), adminUser))
		if rec.Code != http.StatusOK {
			t.Fatalf("ShowEventPhotos attempt %d returned %d: %s", i+1, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `href="/admin/attention"`) {
			t.Errorf("expected shared admin tabs on Manage Photos page")
		}
	}
	var albumCount int
	if err := database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM albums WHERE event_id = $1", ev.ID).Scan(&albumCount); err != nil || albumCount != 1 {
		t.Fatalf("expected exactly 1 album for event, got %d (err=%v)", albumCount, err)
	}

	// 3. Non-image refused
	recTxt := httptest.NewRecorder()
	h.UploadEventPhotos(recTxt, makeMultipartPhotoReq(t, fmt.Sprintf("/admin/events/%s/photos", ev.ID), "photos", "notes.txt", []byte("hello world plain text"), adminUser))
	if recTxt.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for plain text file, got %d", recTxt.Code)
	}

	// 4. Wrong content type disguised with .jpg extension refused
	recFakeJpg := httptest.NewRecorder()
	h.UploadEventPhotos(recFakeJpg, makeMultipartPhotoReq(t, fmt.Sprintf("/admin/events/%s/photos", ev.ID), "photos", "evil.jpg", []byte("<html><script>alert(1)</script></html>"), adminUser))
	if recFakeJpg.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for disguised .jpg file, got %d", recFakeJpg.Code)
	}

	// 5. Oversized (> 5 MB) refused
	oversized := bytes.Repeat([]byte("A"), (5<<20)+10)
	recBig := httptest.NewRecorder()
	h.UploadEventPhotos(recBig, makeMultipartPhotoReq(t, fmt.Sprintf("/admin/events/%s/photos", ev.ID), "photos", "huge.png", oversized, adminUser))
	if recBig.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for oversized file, got %d", recBig.Code)
	}

	// 6. Valid PNG upload succeeds, writes file under mediaDir/gallery/, audits, and shows thumbnail
	pngData := makeValidPNGBytes(t)
	recOk := httptest.NewRecorder()
	h.UploadEventPhotos(recOk, makeMultipartPhotoReq(t, fmt.Sprintf("/admin/events/%s/photos", ev.ID), "photos", "client-name.png", pngData, adminUser))
	if recOk.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect on valid upload, got %d: %s", recOk.Code, recOk.Body.String())
	}

	var photoID, fileKey string
	if err := database.Pool.QueryRow(ctx, "SELECT p.id::text, p.file_key FROM photos p JOIN albums a ON p.album_id = a.id WHERE a.event_id = $1", ev.ID).Scan(&photoID, &fileKey); err != nil {
		t.Fatalf("query uploaded photo: %v", err)
	}
	if strings.Contains(fileKey, "client-name") {
		t.Errorf("expected random server-side filename, got %q", fileKey)
	}
	diskFile := filepath.Join(mediaDir, filepath.FromSlash(fileKey))
	if _, err := os.Stat(diskFile); err != nil {
		t.Errorf("expected uploaded file at %s: %v", diskFile, err)
	}

	// 7. Delete photo removes DB row and disk file
	recDel := httptest.NewRecorder()
	h.DeleteEventPhoto(recDel, withAdminCtx(httptest.NewRequest("POST", fmt.Sprintf("/admin/events/%s/photos/%s/delete", ev.ID, photoID), nil), adminUser))
	if recDel.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on delete, got %d: %s", recDel.Code, recDel.Body.String())
	}
	if _, err := os.Stat(diskFile); !os.IsNotExist(err) {
		t.Errorf("expected disk file removed after delete, err=%v", err)
	}
	var upAudit, delAudit int
	_ = database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM audit_log WHERE action = 'photo_uploaded' AND entity_id = $1", photoID).Scan(&upAudit)
	_ = database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM audit_log WHERE action = 'photo_deleted' AND entity_id = $1", photoID).Scan(&delAudit)
	if upAudit != 1 || delAudit != 1 {
		t.Errorf("expected 1 upload and 1 delete audit log, got upload=%d delete=%d", upAudit, delAudit)
	}
}

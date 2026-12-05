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

	"github.com/jackc/pgx/v5/pgtype"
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
	mediaDir := filepath.Join(t.TempDir(), "public")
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

	// 2. Opening Manage Photos on GET must NOT create or publish an album
	recGetPhotos := httptest.NewRecorder()
	h.ShowEventPhotos(recGetPhotos, withAdminCtx(httptest.NewRequest("GET", fmt.Sprintf("/admin/events/%s/photos", ev.ID), nil), adminUser))
	if recGetPhotos.Code != http.StatusOK {
		t.Fatalf("ShowEventPhotos returned %d: %s", recGetPhotos.Code, recGetPhotos.Body.String())
	}
	if !strings.Contains(recGetPhotos.Body.String(), `href="/admin/attention"`) {
		t.Errorf("expected shared admin tabs on Manage Photos page")
	}
	var albumCount int
	if err := database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM albums WHERE event_id = $1", ev.ID).Scan(&albumCount); err != nil || albumCount != 0 {
		t.Fatalf("expected 0 albums before first upload, got %d (err=%v)", albumCount, err)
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


func makeVP8XWebP(width, height int) []byte {
	// 30-byte minimal RIFF/WEBP/VP8X header (width-1, height-1 stored as 24-bit LE)
	b := make([]byte, 30)
	copy(b[0:4], "RIFF")
	b[4] = 22
	copy(b[8:12], "WEBP")
	copy(b[12:16], "VP8X")
	b[16] = 10
	wMinus1 := width - 1
	hMinus1 := height - 1
	b[24] = byte(wMinus1)
	b[25] = byte(wMinus1 >> 8)
	b[26] = byte(wMinus1 >> 16)
	b[27] = byte(hMinus1)
	b[28] = byte(hMinus1 >> 8)
	b[29] = byte(hMinus1 >> 16)
	return b
}

func TestAdminEventPhotos_VP8XPrecedence_40MP_And_MediaURL(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()
	engine := getTestWebEngine(t)
	auditSvc := audit.NewService(database.Queries)
	h := admin.NewHandler(database, engine, auditSvc, nil, nil)
	uploadRoot := t.TempDir()
	h.SetMediaDir(filepath.Join(uploadRoot, "public"))

	adminUser := createTestAdminUser(ctx, t, database)
	ev, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
		Title: "WebP VP8X Event", Slug: testutil.NextSlug("webp-vp8x"), Category: "safari",
		StartsAt: time.Now().Add(-48 * time.Hour), PriceKes: 2000, Capacity: 20, Status: "published",
	})
	if err != nil {
		t.Fatalf("create event: %v", err)
	}

	// 1. Over 40 MP (7000 x 6000 = 42 MP) VP8X WebP must be rejected.
	tooBig := makeVP8XWebP(7000, 6000)
	recBig := httptest.NewRecorder()
	h.UploadEventPhotos(recBig, makeMultipartPhotoReq(t, fmt.Sprintf("/admin/events/%s/photos", ev.ID), "photos", "huge.webp", tooBig, adminUser))
	if recBig.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for >40MP WebP, got %d", recBig.Code)
	}

	// 2. Valid 512x256 VP8X WebP must parse exact dimensions (512, not 256 from + vs | precedence).
	validWebP := makeVP8XWebP(512, 256)
	recOK := httptest.NewRecorder()
	h.UploadEventPhotos(recOK, makeMultipartPhotoReq(t, fmt.Sprintf("/admin/events/%s/photos", ev.ID), "photos", "ok.webp", validWebP, adminUser))
	if recOK.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 for valid 512x256 WebP, got %d (%s)", recOK.Code, recOK.Body.String())
	}

	album, err := database.Queries.GetAlbumByEventIDAny(ctx, pgtype.UUID{Bytes: ev.ID, Valid: true})
	if err != nil {
		t.Fatalf("expected album created on first upload: %v", err)
	}
	photos, err := database.Queries.ListPhotosForAlbumAdmin(ctx, album.ID)
	if err != nil || len(photos) != 1 {
		t.Fatalf("expected 1 photo, got %d (err=%v)", len(photos), err)
	}
	if photos[0].Width != 512 || photos[0].Height != 256 {
		t.Errorf("VP8X dimensions = %dx%d, want 512x256", photos[0].Width, photos[0].Height)
	}
	if _, err := os.Stat(filepath.Join(uploadRoot, "public", filepath.FromSlash(photos[0].FileKey))); err != nil {
		t.Errorf("expected uploaded file under UPLOAD_DIR/public/: %v", err)
	}

	// 3. Manage Photos page resolves uploaded file_key to /media/...
	recShow := httptest.NewRecorder()
	h.ShowEventPhotos(recShow, withAdminCtx(httptest.NewRequest("GET", fmt.Sprintf("/admin/events/%s/photos", ev.ID), nil), adminUser))
	if !strings.Contains(recShow.Body.String(), `src="/media/`+photos[0].FileKey+`"`) {
		t.Errorf("expected /media/%s in ShowEventPhotos HTML", photos[0].FileKey)
	}
}

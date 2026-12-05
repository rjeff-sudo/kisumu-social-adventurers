package admin

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

const (
	maxPhotoBytes       = 5 << 20  // 5 MB per file
	maxPhotosPerUpload  = 20
	maxTotalUploadBytes = 32 << 20 // 32 MB total request body cap
	maxImagePixels      = 40_000_000
)

func (h *Handler) resolvedMediaDir() string {
	if h.mediaDir != "" {
		return h.mediaDir
	}
	d := filepath.Join("internal", "web", "static", "media")
	if _, err := os.Stat(d); err == nil {
		return d
	}
	return filepath.Join("..", "web", "static", "media")
}

func (h *Handler) parseEventIDFromPhotosPath(path string) (uuid.UUID, error) {
	trimmed := strings.TrimPrefix(path, "/admin/events/")
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) < 2 || parts[1] != "photos" {
		return uuid.Nil, fmt.Errorf("invalid path")
	}
	return uuid.Parse(parts[0])
}

func (h *Handler) ensureEventAlbum(ctx context.Context, event gen.Event) (gen.Album, error) {
	evUUID := pgtype.UUID{Bytes: event.ID, Valid: true}
	var out gen.Album
	err := h.db.WithTx(ctx, func(q *gen.Queries, tx pgx.Tx) error {
		// Serialize album creation per event by locking the event row.
		if _, err := q.GetEventForUpdate(ctx, event.ID); err != nil {
			return err
		}
		existing, err := q.GetAlbumByEventIDAny(ctx, evUUID)
		if err == nil {
			out = existing
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("lookup event album: %w", err)
		}

		baseSlug := event.Slug + "-photos"
		slug := baseSlug
		for i := 2; i <= 50; i++ {
			if _, err := q.GetAlbumBySlug(ctx, slug); errors.Is(err, pgx.ErrNoRows) {
				// Also check unpublished albums for slug collision.
				var taken bool
				_ = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM albums WHERE slug = $1)", slug).Scan(&taken)
				if !taken {
					break
				}
			}
			slug = fmt.Sprintf("%s-%d", baseSlug, i)
		}

		created, err := q.CreateAlbum(ctx, gen.CreateAlbumParams{
			Slug:        slug,
			Title:       event.Title,
			AlbumDate:   pgtype.Date{Time: event.StartsAt, Valid: true},
			EventID:     evUUID,
			IsPublished: true,
		})
		if err != nil {
			return fmt.Errorf("create album: %w", err)
		}
		out = created
		return nil
	})
	return out, err
}

func (h *Handler) ShowEventPhotos(w http.ResponseWriter, r *http.Request) {
	eventID, err := h.parseEventIDFromPhotosPath(r.URL.Path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	event, err := h.db.Queries.GetEventByID(r.Context(), eventID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	album, err := h.db.Queries.GetAlbumByEventIDAny(r.Context(), pgtype.UUID{Bytes: event.ID, Valid: true})
	var photos []gen.Photo
	if err == nil {
		photos, err = h.db.Queries.ListPhotosForAlbumAdmin(r.Context(), album.ID)
		if err != nil {
			photos = []gen.Photo{}
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		h.respondDomainOrInternalError(w, r, err, "Could not load event photo album")
		return
	}

	h.renderAdmin(w, r, "admin/event_photos", web.PageData{
		Title:     fmt.Sprintf("Manage Photos: %s | Admin", event.Title),
		ActiveNav: "admin_events",
		Success:   strings.TrimSpace(r.URL.Query().Get("success")),
		Error:     strings.TrimSpace(r.URL.Query().Get("error")),
		Data: map[string]any{
			"Event":         event,
			"Album":         album,
			"Photos":        photos,
			"ConfirmDelete": strings.TrimSpace(r.URL.Query().Get("confirm_delete")),
		},
	})
}

// inspectUploadedImage validates the actual file header bytes (never trusting client filename or Content-Type)
// and returns the canonical extension (".jpg", ".png", or ".webp") plus image dimensions.
func inspectUploadedImage(data []byte) (ext string, width, height int, err error) {
	if len(data) == 0 {
		return "", 0, 0, domainErr("empty image file")
	}
	if len(data) > maxPhotoBytes {
		return "", 0, 0, domainErr("each image must be 5 MB or smaller")
	}
	headLen := len(data)
	if headLen > 512 {
		headLen = 512
	}
	mime := http.DetectContentType(data[:headLen])
	switch mime {
	case "image/jpeg":
		cfg, _, decErr := image.DecodeConfig(bytes.NewReader(data))
		if decErr != nil || cfg.Width <= 0 || cfg.Height <= 0 {
			return "", 0, 0, domainErr("invalid JPEG image file")
		}
		if int64(cfg.Width)*int64(cfg.Height) > maxImagePixels {
			return "", 0, 0, domainErr("image resolution exceeds 40 megapixels")
		}
		return ".jpg", cfg.Width, cfg.Height, nil
	case "image/png":
		cfg, _, decErr := image.DecodeConfig(bytes.NewReader(data))
		if decErr != nil || cfg.Width <= 0 || cfg.Height <= 0 {
			return "", 0, 0, domainErr("invalid PNG image file")
		}
		if int64(cfg.Width)*int64(cfg.Height) > maxImagePixels {
			return "", 0, 0, domainErr("image resolution exceeds 40 megapixels")
		}
		return ".png", cfg.Width, cfg.Height, nil
	case "image/webp":
		w, h, ok := parseWebPDimensions(data)
		if !ok {
			return "", 0, 0, domainErr("invalid WebP image file")
		}
		if int64(w)*int64(h) > maxImagePixels {
			return "", 0, 0, domainErr("image resolution exceeds 40 megapixels")
		}
		return ".webp", w, h, nil
	default:
		return "", 0, 0, domainErr("unsupported file type %q: only JPEG, PNG, and WebP images are allowed", mime)
	}
}

func parseWebPDimensions(data []byte) (int, int, bool) {
	if len(data) < 30 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return 0, 0, false
	}
	chunk := string(data[12:16])
	switch chunk {
	case "VP8X":
		w := 1 + (int(data[24]) | (int(data[25]) << 8) | (int(data[26]) << 16))
		h := 1 + (int(data[27]) | (int(data[28]) << 8) | (int(data[29]) << 16))
		return w, h, w > 0 && h > 0
	case "VP8 ":
		if string(data[23:26]) != "\x9d\x01\x2a" {
			return 0, 0, false
		}
		w := int(binary.LittleEndian.Uint16(data[26:28])) & 0x3fff
		h := int(binary.LittleEndian.Uint16(data[28:30])) & 0x3fff
		return w, h, w > 0 && h > 0
	case "VP8L":
		if data[20] != 0x2f {
			return 0, 0, false
		}
		b := binary.LittleEndian.Uint32(data[21:25])
		w := int(b&0x3fff) + 1
		h := int((b>>14)&0x3fff) + 1
		return w, h, w > 0 && h > 0
	default:
		return 0, 0, false
	}
}

func randomHexFilename(ext string) (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]) + ext, nil
}

// saveValidatedUploadedImage validates fh (JPEG/PNG/WebP only via real header bytes, <= 5 MB),
// generates a random hex filename, writes it under <mediaDir>/<subdir>/, and returns
// (fileKey, diskPath, width, height, err).
func (h *Handler) saveValidatedUploadedImage(fh *multipart.FileHeader, subdir string) (fileKey, diskPath string, width, height int, err error) {
	if fh.Size > maxPhotoBytes {
		return "", "", 0, 0, domainErr("each image must be 5 MB or smaller")
	}
	f, err := fh.Open()
	if err != nil {
		return "", "", 0, 0, fmt.Errorf("open uploaded file: %w", err)
	}
	data, readErr := io.ReadAll(io.LimitReader(f, maxPhotoBytes+1))
	_ = f.Close()
	if readErr != nil {
		return "", "", 0, 0, fmt.Errorf("read uploaded file: %w", readErr)
	}

	ext, width, height, valErr := inspectUploadedImage(data)
	if valErr != nil {
		return "", "", 0, 0, valErr
	}

	targetDir := filepath.Join(h.resolvedMediaDir(), subdir)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return "", "", 0, 0, fmt.Errorf("prepare media directory: %w", err)
	}

	filename, err := randomHexFilename(ext)
	if err != nil {
		return "", "", 0, 0, fmt.Errorf("generate filename: %w", err)
	}
	diskPath = filepath.Join(targetDir, filename)
	if err := os.WriteFile(diskPath, data, 0o644); err != nil {
		return "", "", 0, 0, fmt.Errorf("save image: %w", err)
	}
	return subdir + "/" + filename, diskPath, width, height, nil
}

func (h *Handler) UploadEventPhotos(w http.ResponseWriter, r *http.Request) {
	eventID, err := h.parseEventIDFromPhotosPath(r.URL.Path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	adminUser := auth.CurrentUser(r)
	if adminUser == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	event, err := h.db.Queries.GetEventByID(r.Context(), eventID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	album, err := h.ensureEventAlbum(r.Context(), event)
	if err != nil {
		h.respondDomainOrInternalError(w, r, err, "Could not prepare event photo album")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxTotalUploadBytes)
	if err := r.ParseMultipartForm(maxTotalUploadBytes); err != nil {
		h.respondDomainOrInternalError(w, r, domainErr("upload too large or invalid multipart form (max 5 MB per file)"), "Invalid upload")
		return
	}

	files := r.MultipartForm.File["photos"]
	if len(files) == 0 {
		h.respondDomainOrInternalError(w, r, domainErr("please select at least one image to upload"), "No files selected")
		return
	}
	if len(files) > maxPhotosPerUpload {
		h.respondDomainOrInternalError(w, r, domainErr("too many files in one upload (maximum %d)", maxPhotosPerUpload), "Too many files")
		return
	}

	clientIP := httpx.ClientIP(r)
	altText := strings.TrimSpace(r.FormValue("alt_text"))
	if altText == "" {
		altText = event.Title
	}

	uploadedCount := 0
	for _, fh := range files {
		fileKey, diskPath, width, height, upErr := h.saveValidatedUploadedImage(fh, "gallery")
		if upErr != nil {
			h.respondDomainOrInternalError(w, r, upErr, "Invalid image upload")
			return
		}
		photo, err := h.db.Queries.CreatePhoto(r.Context(), gen.CreatePhotoParams{
			AlbumID:    album.ID,
			FileKey:    fileKey,
			Width:      int32(width),
			Height:     int32(height),
			AltText:    altText,
			FocalX:     50,
			FocalY:     50,
			SortOrder:  0,
			IsHidden:   false,
			UploadedBy: pgtype.UUID{Bytes: adminUser.ID, Valid: true},
		})
		if err != nil {
			_ = os.Remove(diskPath)
			h.respondDomainOrInternalError(w, r, err, "Failed to save photo record")
			return
		}

		if !album.CoverPhotoID.Valid {
			_ = h.db.Queries.UpdateAlbumCover(r.Context(), gen.UpdateAlbumCoverParams{
				ID:           album.ID,
				CoverPhotoID: pgtype.UUID{Bytes: photo.ID, Valid: true},
			})
			album.CoverPhotoID = pgtype.UUID{Bytes: photo.ID, Valid: true}
		}

		if h.audit != nil {
			_ = h.audit.Log(r.Context(), &adminUser.ID, adminUser.Email, "photo_uploaded", "photo", photo.ID.String(), nil, map[string]any{
				"album_id": album.ID.String(),
				"event_id": event.ID.String(),
				"file_key": fileKey,
			}, clientIP)
		}
		uploadedCount++
	}

	http.Redirect(w, r, fmt.Sprintf("/admin/events/%s/photos?success=Uploaded+%d+photo(s)", event.ID, uploadedCount), http.StatusSeeOther)
}

func (h *Handler) DeleteEventPhoto(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/admin/events/")
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) != 4 || parts[1] != "photos" || parts[3] != "delete" {
		http.NotFound(w, r)
		return
	}
	eventID, err := uuid.Parse(parts[0])
	if err != nil {
		http.NotFound(w, r)
		return
	}
	photoID, err := uuid.Parse(parts[2])
	if err != nil {
		http.NotFound(w, r)
		return
	}
	adminUser := auth.CurrentUser(r)
	if adminUser == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	event, err := h.db.Queries.GetEventByID(r.Context(), eventID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	album, err := h.db.Queries.GetAlbumByEventIDAny(r.Context(), pgtype.UUID{Bytes: event.ID, Valid: true})
	if err != nil {
		http.NotFound(w, r)
		return
	}
	photo, err := h.db.Queries.GetPhotoByID(r.Context(), photoID)
	if err != nil || photo.AlbumID != album.ID {
		http.NotFound(w, r)
		return
	}

	if err := h.db.Queries.DeletePhotoByID(r.Context(), gen.DeletePhotoByIDParams{
		ID:      photo.ID,
		AlbumID: album.ID,
	}); err != nil {
		h.respondDomainOrInternalError(w, r, err, "Could not delete photo")
		return
	}

	if strings.HasPrefix(photo.FileKey, "gallery/") {
		_ = os.Remove(filepath.Join(h.resolvedMediaDir(), filepath.FromSlash(photo.FileKey)))
	}

	if h.audit != nil {
		_ = h.audit.Log(r.Context(), &adminUser.ID, adminUser.Email, "photo_deleted", "photo", photo.ID.String(), map[string]any{
			"album_id": album.ID.String(),
			"event_id": event.ID.String(),
			"file_key": photo.FileKey,
		}, nil, httpx.ClientIP(r))
	}

	http.Redirect(w, r, fmt.Sprintf("/admin/events/%s/photos?success=Photo+deleted", event.ID), http.StatusSeeOther)
}

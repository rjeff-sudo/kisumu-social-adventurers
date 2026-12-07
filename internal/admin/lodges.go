package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

func slugifyLodgeName(raw string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if unicode.IsSpace(r) || r == '-' || r == '_' || r == '/' || r == '.' {
			if b.Len() > 0 && !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		return "lodge"
	}
	return s
}

func (h *Handler) uniqueLodgeSlug(ctx context.Context, base string, excludeID *uuid.UUID) string {
	candidate := base
	for i := 2; i <= 100; i++ {
		existing, err := h.db.Queries.GetLodgeBySlug(ctx, candidate)
		if errors.Is(err, pgx.ErrNoRows) {
			return candidate
		}
		if err == nil && excludeID != nil && existing.ID == *excludeID {
			return candidate
		}
		candidate = fmt.Sprintf("%s-%d", base, i)
	}
	return fmt.Sprintf("%s-%s", base, uuid.New().String()[:6])
}

func parseLodgeAmenities(raw string) []string {
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		for _, part := range strings.Split(line, ",") {
			if s := strings.TrimSpace(part); s != "" {
				out = append(out, s)
			}
		}
	}
	if out == nil {
		return []string{}
	}
	return out
}

func parseLodgeID(path, prefix string) (uuid.UUID, error) {
	trimmed := strings.TrimPrefix(path, prefix)
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		return uuid.Nil, fmt.Errorf("missing lodge id")
	}
	return uuid.Parse(parts[0])
}

func (h *Handler) ListLodges(w http.ResponseWriter, r *http.Request) {
	lodges, err := h.db.Queries.ListLodgesAdmin(r.Context())
	if err != nil {
		h.respondError(w, r, http.StatusInternalServerError, "Failed to load lodges", err)
		return
	}

	h.renderAdmin(w, r, "admin/lodges", web.PageData{
		Title:     "Lodges & Campsites | Admin",
		ActiveNav: "admin_lodges",
		Success:   strings.TrimSpace(r.URL.Query().Get("success")),
		Error:     strings.TrimSpace(r.URL.Query().Get("error")),
		Data: map[string]any{
			"Lodges": lodges,
		},
	})
}

func (h *Handler) ShowNewLodgeForm(w http.ResponseWriter, r *http.Request) {
	h.renderAdmin(w, r, "admin/lodge_form", web.PageData{
		Title:     "Add Lodge | Admin",
		ActiveNav: "admin_lodges",
		Data: map[string]any{
			"IsNew": true,
			"Lodge": gen.Lodge{
				IsActive: true,
				FocalX:   50,
				FocalY:   50,
			},
		},
	})
}

func (h *Handler) ShowEditLodgeForm(w http.ResponseWriter, r *http.Request) {
	id, err := parseLodgeID(r.URL.Path, "/admin/lodges/")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	lodge, err := h.db.Queries.GetLodgeByID(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	h.renderAdmin(w, r, "admin/lodge_form", web.PageData{
		Title:     "Edit Lodge | Admin",
		ActiveNav: "admin_lodges",
		Data: map[string]any{
			"IsNew": false,
			"Lodge": lodge,
		},
	})
}

func (h *Handler) CreateLodge(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxTotalUploadBytes)
	if err := r.ParseMultipartForm(maxTotalUploadBytes); err != nil {
		h.respondDomainOrInternalError(w, r, domainErr("invalid form submission or upload too large (max 5 MB image)"), "Invalid lodge form")
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	location := strings.TrimSpace(r.FormValue("location"))
	description := strings.TrimSpace(r.FormValue("description"))
	amenities := parseLodgeAmenities(r.FormValue("amenities"))
	imageAlt := strings.TrimSpace(r.FormValue("image_alt"))
	isFeatured := r.FormValue("is_featured") == "true" || r.FormValue("is_featured") == "on"
	isActive := r.FormValue("is_active") == "true" || r.FormValue("is_active") == "on"

	if name == "" {
		h.respondDomainOrInternalError(w, r, domainErr("lodge name is required"), "Missing name")
		return
	}
	if location == "" {
		h.respondDomainOrInternalError(w, r, domainErr("lodge location is required"), "Missing location")
		return
	}

	var priceFromKes *int32
	if rawPrice := strings.TrimSpace(r.FormValue("price_from_kes")); rawPrice != "" {
		p, err := strconv.Atoi(rawPrice)
		if err != nil || p < 0 {
			h.respondDomainOrInternalError(w, r, domainErr("price from KES must be a whole number >= 0"), "Invalid price")
			return
		}
		p32 := int32(p)
		priceFromKes = &p32
	}

	sortOrder := int32(0)
	if rawSort := strings.TrimSpace(r.FormValue("sort_order")); rawSort != "" {
		so, err := strconv.Atoi(rawSort)
		if err != nil {
			h.respondDomainOrInternalError(w, r, domainErr("sort order must be a whole number"), "Invalid sort order")
			return
		}
		sortOrder = int32(so)
	}

	rawSlug := strings.TrimSpace(r.FormValue("slug"))
	if rawSlug == "" {
		rawSlug = name
	}
	slug := h.uniqueLodgeSlug(r.Context(), slugifyLodgeName(rawSlug), nil)

	var imageKeyPtr *string
	var savedDiskPath string
	if _, fh, err := r.FormFile("image"); err == nil && fh != nil {
		fileKey, diskPath, _, _, upErr := h.saveValidatedUploadedImage(fh, "lodges")
		if upErr != nil {
			h.respondDomainOrInternalError(w, r, upErr, "Invalid lodge image")
			return
		}
		imageKeyPtr = &fileKey
		savedDiskPath = diskPath
	} else if err != nil && !errors.Is(err, http.ErrMissingFile) {
		h.respondDomainOrInternalError(w, r, domainErr("failed to read uploaded image"), "Invalid image")
		return
	}

	if imageAlt == "" {
		imageAlt = name
	}

	lodge, err := h.db.Queries.CreateLodge(r.Context(), gen.CreateLodgeParams{
		Slug:         slug,
		Name:         name,
		Location:     location,
		Description:  description,
		Amenities:    amenities,
		PriceFromKes: priceFromKes,
		ImageKey:     imageKeyPtr,
		ImageAlt:     imageAlt,
		FocalX:       50,
		FocalY:       50,
		IsFeatured:   isFeatured,
		IsActive:     isActive,
		SortOrder:    sortOrder,
	})
	if err != nil {
		if savedDiskPath != "" {
			_ = os.Remove(savedDiskPath)
		}
		h.respondDomainOrInternalError(w, r, err, "Failed to create lodge")
		return
	}

	if h.audit != nil {
		var uid *uuid.UUID
		if u := auth.CurrentUser(r); u != nil {
			uid = &u.ID
		}
		_ = h.audit.Log(r.Context(), uid, "admin", "create_lodge", "lodge", lodge.ID.String(), nil, map[string]any{
			"name": lodge.Name, "slug": lodge.Slug, "is_active": lodge.IsActive,
		}, httpx.ClientIP(r))
	}

	http.Redirect(w, r, "/admin/lodges?success=Lodge+created", http.StatusSeeOther)
}

func (h *Handler) UpdateLodge(w http.ResponseWriter, r *http.Request) {
	id, err := parseLodgeID(r.URL.Path, "/admin/lodges/")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	existing, err := h.db.Queries.GetLodgeByID(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxTotalUploadBytes)
	if err := r.ParseMultipartForm(maxTotalUploadBytes); err != nil {
		h.respondDomainOrInternalError(w, r, domainErr("invalid form submission or upload too large (max 5 MB image)"), "Invalid lodge form")
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	location := strings.TrimSpace(r.FormValue("location"))
	description := strings.TrimSpace(r.FormValue("description"))
	amenities := parseLodgeAmenities(r.FormValue("amenities"))
	imageAlt := strings.TrimSpace(r.FormValue("image_alt"))
	isFeatured := r.FormValue("is_featured") == "true" || r.FormValue("is_featured") == "on"
	isActive := r.FormValue("is_active") == "true" || r.FormValue("is_active") == "on"

	if name == "" {
		h.respondDomainOrInternalError(w, r, domainErr("lodge name is required"), "Missing name")
		return
	}
	if location == "" {
		h.respondDomainOrInternalError(w, r, domainErr("lodge location is required"), "Missing location")
		return
	}

	var priceFromKes *int32
	if rawPrice := strings.TrimSpace(r.FormValue("price_from_kes")); rawPrice != "" {
		p, err := strconv.Atoi(rawPrice)
		if err != nil || p < 0 {
			h.respondDomainOrInternalError(w, r, domainErr("price from KES must be a whole number >= 0"), "Invalid price")
			return
		}
		p32 := int32(p)
		priceFromKes = &p32
	}

	sortOrder := int32(0)
	if rawSort := strings.TrimSpace(r.FormValue("sort_order")); rawSort != "" {
		so, err := strconv.Atoi(rawSort)
		if err != nil {
			h.respondDomainOrInternalError(w, r, domainErr("sort order must be a whole number"), "Invalid sort order")
			return
		}
		sortOrder = int32(so)
	}

	rawSlug := strings.TrimSpace(r.FormValue("slug"))
	if rawSlug == "" {
		rawSlug = name
	}
	slug := h.uniqueLodgeSlug(r.Context(), slugifyLodgeName(rawSlug), &existing.ID)

	imageKeyPtr := existing.ImageKey
	var savedDiskPath string
	if _, fh, err := r.FormFile("image"); err == nil && fh != nil {
		fileKey, diskPath, _, _, upErr := h.saveValidatedUploadedImage(fh, "lodges")
		if upErr != nil {
			h.respondDomainOrInternalError(w, r, upErr, "Invalid lodge image")
			return
		}
		imageKeyPtr = &fileKey
		savedDiskPath = diskPath
	} else if err != nil && !errors.Is(err, http.ErrMissingFile) {
		h.respondDomainOrInternalError(w, r, domainErr("failed to read uploaded image"), "Invalid image")
		return
	}

	if imageAlt == "" {
		imageAlt = name
	}

	updated, err := h.db.Queries.UpdateLodge(r.Context(), gen.UpdateLodgeParams{
		ID:           existing.ID,
		Slug:         slug,
		Name:         name,
		Location:     location,
		Description:  description,
		Amenities:    amenities,
		PriceFromKes: priceFromKes,
		ImageKey:     imageKeyPtr,
		ImageAlt:     imageAlt,
		FocalX:       existing.FocalX,
		FocalY:       existing.FocalY,
		IsFeatured:   isFeatured,
		IsActive:     isActive,
		SortOrder:    sortOrder,
	})
	if err != nil {
		if savedDiskPath != "" {
			_ = os.Remove(savedDiskPath)
		}
		h.respondDomainOrInternalError(w, r, err, "Failed to update lodge")
		return
	}

	if h.audit != nil {
		var uid *uuid.UUID
		if u := auth.CurrentUser(r); u != nil {
			uid = &u.ID
		}
		_ = h.audit.Log(r.Context(), uid, "admin", "update_lodge", "lodge", updated.ID.String(), map[string]any{
			"name": existing.Name, "is_active": existing.IsActive,
		}, map[string]any{
			"name": updated.Name, "slug": updated.Slug, "is_active": updated.IsActive,
		}, httpx.ClientIP(r))
	}

	http.Redirect(w, r, "/admin/lodges?success=Lodge+updated", http.StatusSeeOther)
}

func (h *Handler) ToggleLodgeActive(w http.ResponseWriter, r *http.Request) {
	id, err := parseLodgeID(r.URL.Path, "/admin/lodges/")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	existing, err := h.db.Queries.GetLodgeByID(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	updated, err := h.db.Queries.ToggleLodgeActive(r.Context(), id)
	if err != nil {
		h.respondDomainOrInternalError(w, r, err, "Failed to update lodge visibility")
		return
	}

	if h.audit != nil {
		var uid *uuid.UUID
		if u := auth.CurrentUser(r); u != nil {
			uid = &u.ID
		}
		_ = h.audit.Log(r.Context(), uid, "admin", "toggle_lodge_active", "lodge", updated.ID.String(), map[string]any{
			"is_active": existing.IsActive,
		}, map[string]any{
			"is_active": updated.IsActive,
		}, httpx.ClientIP(r))
	}

	msg := "Lodge+hidden"
	if updated.IsActive {
		msg = "Lodge+shown"
	}
	http.Redirect(w, r, "/admin/lodges?success="+msg, http.StatusSeeOther)
}

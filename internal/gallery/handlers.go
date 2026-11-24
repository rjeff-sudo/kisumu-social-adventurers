package gallery

import (
	"net/http"
	"strings"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

type Handler struct {
	q      *gen.Queries
	engine *web.Engine
}

func NewHandler(q *gen.Queries, engine *web.Engine) *Handler {
	return &Handler{
		q:      q,
		engine: engine,
	}
}

func (h *Handler) ListAlbums(w http.ResponseWriter, r *http.Request) {
	albums, err := h.q.ListPublishedAlbums(r.Context())
	if err != nil {
		http.Error(w, "Failed to load albums", http.StatusInternalServerError)
		return
	}

	h.engine.Render(w, r, "gallery", web.PageData{
		Title:     "Photo Albums | Kisumu Social Adventures",
		ActiveNav: "gallery",
		Data: map[string]any{
			"Albums": albums,
		},
	})
}

func (h *Handler) AlbumDetail(w http.ResponseWriter, r *http.Request) {
	slug := strings.TrimPrefix(r.URL.Path, "/gallery/")
	if slug == "" {
		http.NotFound(w, r)
		return
	}

	album, err := h.q.GetAlbumBySlug(r.Context(), slug)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	photos, err := h.q.ListPhotosForAlbum(r.Context(), album.ID)
	if err != nil {
		http.Error(w, "Failed to load photos", http.StatusInternalServerError)
		return
	}

	h.engine.Render(w, r, "album", web.PageData{
		Title:     album.Title + " | Kisumu Social Adventures",
		ActiveNav: "gallery",
		Data: map[string]any{
			"Album":  album,
			"Photos": photos,
		},
	})
}

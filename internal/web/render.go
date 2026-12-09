package web

import (
	"bytes"
	"context"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
)

type Engine struct {
	templates          map[string]*template.Template
	isDev              bool
	dir                string
	supportPhoneLoader func(context.Context) string
}

// SetSupportPhoneLoader configures a callback used to populate PageData.SupportPhone
// from the settings table on every render.
func (e *Engine) SetSupportPhoneLoader(fn func(context.Context) string) {
	e.supportPhoneLoader = fn
}

func NewEngine(templateDir string, isDev bool) (*Engine, error) {
	e := &Engine{
		templates: make(map[string]*template.Template),
		isDev:     isDev,
		dir:       templateDir,
	}

	if err := e.loadTemplates(); err != nil {
		return nil, err
	}
	return e, nil
}

func nairobiLoc() *time.Location {
	loc, err := time.LoadLocation("Africa/Nairobi")
	if err != nil {
		return time.FixedZone("EAT", 3*3600)
	}
	return loc
}

func extractTime(v any) (time.Time, bool) {
	switch val := v.(type) {
	case time.Time:
		return val, !val.IsZero()
	case *time.Time:
		if val == nil {
			return time.Time{}, false
		}
		return *val, !val.IsZero()
	case pgtype.Timestamptz:
		if !val.Valid {
			return time.Time{}, false
		}
		return val.Time, true
	case pgtype.Date:
		if !val.Valid {
			return time.Time{}, false
		}
		return val.Time, true
	default:
		return time.Time{}, false
	}
}

func funcMap() template.FuncMap {
	return template.FuncMap{
		"formatDate": func(v any) string {
			t, ok := extractTime(v)
			if !ok {
				return ""
			}
			return t.In(nairobiLoc()).Format("Mon 02 Jan 2006, 3:04 PM")
		},
		"formatDateShort": func(v any) string {
			t, ok := extractTime(v)
			if !ok {
				return ""
			}
			return t.In(nairobiLoc()).Format("02 Jan 2006")
		},
		"formatTicketDate": func(v any) string {
			t, ok := extractTime(v)
			if !ok {
				return ""
			}
			return strings.ToUpper(t.In(nairobiLoc()).Format("Mon 02 Jan 2006"))
		},
		"formatEventTimeRange": func(startV, endV any) string {
			start, ok := extractTime(startV)
			if !ok {
				return ""
			}
			loc := nairobiLoc()
			sN := start.In(loc)
			end, okEnd := extractTime(endV)
			if !okEnd {
				return sN.Format("3:04 PM")
			}
			eN := end.In(loc)
			if sN.Year() == eN.Year() && sN.Month() == eN.Month() && sN.Day() == eN.Day() {
				return sN.Format("3:04 PM") + " - " + eN.Format("3:04 PM")
			}
			return sN.Format("3:04 PM") + " - " + eN.Format("3:04 PM (02 Jan)")
		},
		"formatMoney": func(v any) string {
			var amount int64
			switch val := v.(type) {
			case int:
				amount = int64(val)
			case *int:
				if val == nil {
					return ""
				}
				amount = int64(*val)
			case int16:
				amount = int64(val)
			case *int16:
				if val == nil {
					return ""
				}
				amount = int64(*val)
			case int32:
				amount = int64(val)
			case *int32:
				if val == nil {
					return ""
				}
				amount = int64(*val)
			case int64:
				amount = val
			case *int64:
				if val == nil {
					return ""
				}
				amount = *val
			default:
				return ""
			}
			// e.g. 3500 -> "3,500"
			s := fmt.Sprintf("%d", amount)
			neg := ""
			if strings.HasPrefix(s, "-") {
				neg = "-"
				s = s[1:]
			}
			n := len(s)
			if n <= 3 {
				return neg + s
			}
			var res []byte
			rem := n % 3
			if rem > 0 {
				res = append(res, s[:rem]...)
				if rem < n {
					res = append(res, ',')
				}
			}
			for i := rem; i < n; i += 3 {
				res = append(res, s[i:i+3]...)
				if i+3 < n {
					res = append(res, ',')
				}
			}
			return neg + string(res)
		},
		"sub": func(a, b int32) int32 {
			return a - b
		},
		"mul": func(a, b int32) int32 {
			return a * b
		},
		"hasPrefix":          strings.HasPrefix,
		"deref": func(p *string) string {
			if p == nil {
				return ""
			}
			return *p
		},
		"lower":              strings.ToLower,
		"title":              strings.Title,
		"formatSupportPhone": db.FormatSupportPhone,
		"waPhoneDigits":      db.WhatsAppPhoneDigits,
		"mediaURL": func(key any) string {
			var s string
			switch v := key.(type) {
			case string:
				s = v
			case *string:
				if v != nil {
					s = *v
				}
			}
			s = strings.TrimSpace(s)
			if s == "" {
				return ""
			}
			if strings.HasPrefix(s, "/") {
				return s
			}
			if strings.HasPrefix(s, "gallery/") || strings.HasPrefix(s, "lodges/") || strings.HasPrefix(s, "events/") {
				return "/media/" + s
			}
			return "/static/media/" + s
		},
		"isEventClosed": func(ev gen.Event) bool {
			return db.IsEventClosed(ev, time.Now())
		},
		"isEventStarted": func(ev gen.Event) bool {
			return db.HasEventStarted(ev, time.Now())
		},
		"isEventEnded": func(ev gen.Event) bool {
			return db.HasEventEnded(ev, time.Now())
		},
		"eventState": func(ev gen.Event) string {
			return db.EventLifecycleState(ev, time.Now())
		},
		"eventEndsAt": func(ev gen.Event) time.Time {
			return db.EventEndsAt(ev)
		},
		"ticketState": func(ticket gen.Ticket, booking gen.GetBookingByRefRow) string {
			return db.TicketState(
				ticket,
				gen.Booking{Status: booking.Status},
				gen.Event{StartsAt: booking.EventStartsAt, EndsAt: booking.EventEndsAt},
				time.Now(),
			)
		},
		"formatTimeNairobi": func(t time.Time) string {
			loc, err := time.LoadLocation("Africa/Nairobi")
			if err != nil {
				loc = time.FixedZone("EAT", 3*3600)
			}
			return t.In(loc).Format("02 Jan 2006 3:04 PM")
		},
		"isEventSoldOut": func(ev gen.Event) bool {
			_, reason := db.EventClosedStatus(ev, time.Now())
			return reason == "sold_out"
		},
	}
}

func (e *Engine) loadTemplates() error {
	baseFile := filepath.Join(e.dir, "layouts", "base.html")
	if _, err := os.Stat(baseFile); err != nil {
		return fmt.Errorf("base layout not found: %w", err)
	}

	partials, err := filepath.Glob(filepath.Join(e.dir, "partials", "*.html"))
	if err != nil {
		return err
	}

	pagesDir := filepath.Join(e.dir, "pages")
	err = filepath.WalkDir(pagesDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".html") {
			return nil
		}

		rel, err := filepath.Rel(pagesDir, path)
		if err != nil {
			return err
		}
		pageKey := strings.TrimSuffix(rel, ".html")

		files := []string{baseFile, path}
		files = append(files, partials...)

		tmpl, err := template.New(filepath.Base(path)).Funcs(funcMap()).ParseFiles(files...)
		if err != nil {
			return fmt.Errorf("parse template %s: %w", pageKey, err)
		}

		e.templates[pageKey] = tmpl
		return nil
	})

	return err
}

type PageData struct {
	Title          string
	ActiveNav      string
	CurrentUser    *httpx.UserContext
	CSRFToken      string
	Error          string
	Success        string
	Flash          string
	Data           any
	Year           int
	SupportPhone   string
	AttentionCount int64
}

func (e *Engine) Render(w http.ResponseWriter, r *http.Request, pageKey string, data PageData) {
	e.RenderStatus(w, r, http.StatusOK, pageKey, data)
}

// RenderStatus renders a page using the site layout with an explicit HTTP status code.
func (e *Engine) RenderStatus(w http.ResponseWriter, r *http.Request, status int, pageKey string, data PageData) {
	if e.isDev {
		_ = e.loadTemplates()
	}

	tmpl, ok := e.templates[pageKey]
	if !ok {
		http.Error(w, fmt.Sprintf("Template not found: %s", pageKey), http.StatusInternalServerError)
		return
	}

	if data.CurrentUser == nil {
		data.CurrentUser = httpx.CurrentUser(r)
	}
	if data.CSRFToken == "" {
		data.CSRFToken = httpx.GetCSRFToken(r)
	}
	if data.Year == 0 {
		data.Year = time.Now().Year()
	}
	if data.SupportPhone == "" && e.supportPhoneLoader != nil {
		data.SupportPhone = e.supportPhoneLoader(r.Context())
	}

	buf := new(bytes.Buffer)
	if err := tmpl.ExecuteTemplate(buf, "base", data); err != nil {
		reqID := httpx.GetRequestID(r)
		slog.ErrorContext(r.Context(), "template render error", "page", pageKey, "error", err, "request_id", reqID)
		http.Error(w, fmt.Sprintf("Something went wrong loading this page. (Request ID: %s)", reqID), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	_, _ = buf.WriteTo(w)
}

// RenderError renders a styled error page using the normal site layout (never a blank page).
func (e *Engine) RenderError(w http.ResponseWriter, r *http.Request, status int, title, message string) {
	e.RenderStatus(w, r, status, "error", PageData{
		Title: title,
		Data: map[string]any{
			"Message": message,
		},
	})
}

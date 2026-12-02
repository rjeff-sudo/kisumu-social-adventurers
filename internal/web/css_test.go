package web

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var (
	reClassAttr = regexp.MustCompile(`class="([^"]*)"`)
	reGoTmplTag = regexp.MustCompile(`(?s)\{\{.*?\}\}`)
)

// escapeTailwindClass converts a Tailwind utility class name into its CSS selector form
// as emitted by Tailwind CSS v3 (escaping :, /, ., [, ], %, etc.).
func escapeTailwindClass(cls string) string {
	var b strings.Builder
	b.Grow(len(cls) + 4)
	b.WriteByte('.')
	for i := 0; i < len(cls); i++ {
		c := cls[i]
		switch c {
		case ':', '/', '.', '[', ']', '%', ',', '(', ')', '#', '!', '@', '&', '*', '+', '=', '~', '>', '<', '?':
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func TestAppCSSContainsAllTemplateClasses(t *testing.T) {
	cssBytes, err := os.ReadFile(filepath.Join("static", "css", "app.css"))
	if err != nil {
		t.Fatalf("read static/css/app.css: %v", err)
	}
	css := string(cssBytes)

	// Marker classes and pre-existing JS hooks / undefined theme shades that Tailwind v3
	// intentionally does not emit CSS rules for.
	ignored := map[string]bool{
		"group":                  true,
		"peer":                   true,
		"card-cd-text":           true, // JS selector hook
		"event-card-countdown":   true, // JS selector hook
		"event-countdown-banner": true, // JS selector hook
		"prose":                  true, // typography plugin not enabled
		"bg-lake-50":             true, // lake.50 not in tailwind.config.js
		"bg-primary-100":         true, // primary.100 not in tailwind.config.js
		"border-primary-200":     true, // primary.200 not in tailwind.config.js
		"border-primary-500/40":  true, // primary.500 not in tailwind.config.js
		"border-primary-600":     true, // primary.600 not in tailwind.config.js
		"hover:bg-primary-900":   true, // primary.900 not in tailwind.config.js
		"hover:text-danger":      true, // danger not in tailwind.config.js
		"border-current/20":      true, // currentColor opacity not supported in Tailwind v3
	}

	used := make(map[string]string) // class -> first template file
	err = filepath.WalkDir("templates", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".html") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		stripped := reGoTmplTag.ReplaceAllString(string(raw), " ")
		for _, m := range reClassAttr.FindAllStringSubmatch(stripped, -1) {
			for _, tok := range strings.Fields(m[1]) {
				if ignored[tok] {
					continue
				}
				// Skip tokens that look like Go template fragments if any remained.
				if strings.ContainsAny(tok, "{}$") {
					continue
				}
				if _, exists := used[tok]; !exists {
					used[tok] = path
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk templates: %v", err)
	}

	if len(used) == 0 {
		t.Fatalf("no classes found in templates/")
	}

	var missing []string
	for cls, src := range used {
		sel := escapeTailwindClass(cls)
		if !strings.Contains(css, sel) {
			missing = append(missing, cls+" (in "+src+")")
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("app.css is missing %d classes used in templates (run `make css` to rebuild):\n  %s",
			len(missing), strings.Join(missing, "\n  "))
	}
}

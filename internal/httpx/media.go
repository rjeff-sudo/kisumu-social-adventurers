package httpx

import (
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// SafeMediaHandler serves uploaded public media files from rootDir without directory listing,
// preventing path traversal and setting X-Content-Type-Options: nosniff.
func SafeMediaHandler(rootDir string) http.Handler {
	absRoot, rootErr := filepath.Abs(rootDir)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if rootErr != nil {
			http.NotFound(w, r)
			return
		}

		raw := r.URL.Path
		if strings.ContainsRune(raw, 0) || strings.Contains(raw, "\\") {
			http.NotFound(w, r)
			return
		}
		for _, seg := range strings.Split(raw, "/") {
			if seg == ".." {
				http.NotFound(w, r)
				return
			}
		}

		cleaned := strings.TrimPrefix(path.Clean("/"+raw), "/")
		if cleaned == "" || cleaned == "." {
			http.NotFound(w, r)
			return
		}

		target := filepath.Join(absRoot, filepath.FromSlash(cleaned))
		absTarget, err := filepath.Abs(target)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if !strings.HasPrefix(absTarget, absRoot+string(filepath.Separator)) {
			http.NotFound(w, r)
			return
		}

		info, err := os.Stat(absTarget)
		if err != nil || info.IsDir() || !info.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}

		f, err := os.Open(absTarget)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer func() { _ = f.Close() }()

		w.Header().Set("X-Content-Type-Options", "nosniff")
		http.ServeContent(w, r, info.Name(), info.ModTime(), f)
	})
}

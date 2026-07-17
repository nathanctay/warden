package ui

import (
	"embed"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed all:static
var staticRoot embed.FS

// Mount composes the JSON API under /cases and the case viewer elsewhere.
// /cases and /cases/ both reach api (trailing-slash distinction is preserved).
func Mount(api http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/cases", api)
	mux.Handle("/cases/", api)
	mux.Handle("/", Handler())
	return mux
}

// Handler serves the read-only case viewer at / and /assets/*.
// Unknown paths (including missing assets) return 404, never index.html.
func Handler() http.Handler {
	assets, err := fs.Sub(staticRoot, "static")
	if err != nil {
		panic("ui: static subfs: " + err.Error())
	}
	fileServer := http.FileServer(http.FS(assets))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setSecurityHeaders(w)

		switch {
		case r.URL.Path == "/":
			serveIndex(w, r)
		case strings.HasPrefix(r.URL.Path, "/assets/"):
			serveAsset(w, r, assets, fileServer)
		default:
			http.NotFound(w, r)
		}
	})
}

func serveIndex(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}

	f, err := staticRoot.Open("static/index.html")
	if err != nil {
		http.Error(w, "index unavailable", http.StatusInternalServerError)
		return
	}
	defer f.Close()
	_, _ = io.Copy(w, f)
}

func serveAsset(w http.ResponseWriter, r *http.Request, assets fs.FS, fileServer http.Handler) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Reject directory URLs and path tricks; only regular files under /assets/.
	clean := path.Clean(r.URL.Path)
	if clean != r.URL.Path || strings.HasSuffix(clean, "/") {
		http.NotFound(w, r)
		return
	}
	rel := strings.TrimPrefix(clean, "/")
	info, err := fs.Stat(assets, rel)
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Cache-Control", "no-cache")
	fileServer.ServeHTTP(w, r)
}

func setSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", strings.Join([]string{
		"default-src 'self'",
		"base-uri 'self'",
		"form-action 'self'",
		"frame-ancestors 'none'",
		"script-src 'self'",
		"style-src 'self'",
		"img-src 'self'",
		"font-src 'self'",
		"connect-src 'self'",
	}, "; "))
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "DENY")
}

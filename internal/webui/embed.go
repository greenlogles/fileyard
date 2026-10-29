// Package webui serves the compiled React application from the binary.
package webui

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

// dist is populated at build time by the Docker web stage or `make web`. The
// directory is created empty by the test stage so this compiles without a UI
// build, which keeps `go test ./...` usable on its own.
//
//go:embed all:dist
var dist embed.FS

// robotsTxt turns away every crawler. It is served from here rather than from
// web/public so it exists even when the UI was not built into the binary, and
// because without it /robots.txt falls through to index.html and answers 200
// with HTML, which crawlers read as "no rules".
const robotsTxt = "User-agent: *\nDisallow: /\n"

// Handler serves the SPA: real files are served directly, and every other path
// falls through to index.html so client-side routes survive a page reload.
func Handler() http.Handler {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "web UI was not built into this binary", http.StatusNotImplemented)
		})
	}
	fileServer := http.FileServer(http.FS(sub))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			_, _ = w.Write([]byte(robotsTxt))
			return
		}

		p := strings.TrimPrefix(r.URL.Path, "/")
		if p == "" {
			p = "index.html"
		}

		f, err := sub.Open(p)
		if err != nil {
			// Unknown path: hand it to the SPA router rather than 404ing, or a
			// reload on /spaces/abc/files would break.
			serveIndex(w, r, sub)
			return
		}
		stat, serr := f.Stat()
		f.Close()
		if serr != nil || stat.IsDir() {
			serveIndex(w, r, sub)
			return
		}

		// Vite emits content-hashed asset names, so those are immutable. Anything
		// else, index.html above all, must revalidate or a deploy would leave
		// clients on a stale shell pointing at assets that no longer exist.
		if strings.HasPrefix(p, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		fileServer.ServeHTTP(w, r)
	})
}

func serveIndex(w http.ResponseWriter, r *http.Request, sub fs.FS) {
	data, err := fs.ReadFile(sub, "index.html")
	if err != nil {
		http.Error(w, "web UI was not built into this binary", http.StatusNotImplemented)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Write(data)
}

package api

import (
	"bytes"
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

// notBuiltPage is served when the binary was built without the web UI.
const notBuiltPage = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Arilbox</title></head>
<body><h1>Arilbox</h1><p>The web UI is not built into this binary.
Run <code>cd web &amp;&amp; npm ci &amp;&amp; npm run build</code> and rebuild arilboxd.
The REST API is available under <code>/api/v1</code>.</p></body></html>
`

// serveUI serves the embedded single-page app for every non-API path.
// Existing files are served as they are; anything else gets index.html (the
// app uses hash routes, so this mainly covers "/"). Hashed build assets
// are cached for a year; everything else is no-store.
func (s *Server) serveUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		s.writeError(w, r, errMethodNotAllowed)
		return
	}
	if s.ui == nil {
		s.writeNotBuilt(w)
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "" {
		name = "index.html"
	}
	if st, err := fs.Stat(s.ui, name); err != nil || st.IsDir() || strings.HasPrefix(path.Base(name), ".") {
		name = "index.html"
	}
	data, err := fs.ReadFile(s.ui, name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) && name == "index.html" {
			s.writeNotBuilt(w)
			return
		}
		s.writeError(w, r, err)
		return
	}
	if strings.HasPrefix(name, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	// Embedded files have no modification time; ETag-less is fine for the
	// app shell (no-store) and the immutable hashed assets.
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}

func (s *Server) writeNotBuilt(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(notBuiltPage))
}

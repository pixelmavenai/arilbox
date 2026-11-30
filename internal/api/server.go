// Package api implements the Arilbox REST API (SPEC §7) on net/http.
package api

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/pixelmavenai/arilbox/internal/hostinfo"
)

// HostReader reports static host facts.
type HostReader interface {
	Read(ctx context.Context) (hostinfo.Info, error)
}

// Options configures a Server.
type Options struct {
	Logger  *slog.Logger
	Host    HostReader
	Version string // platform version reported by GET /host
}

// Server is the HTTP handler for the whole API.
type Server struct {
	log     *slog.Logger
	host    HostReader
	version string
	mux     *http.ServeMux
	handler http.Handler
}

// New builds a Server with all routes and middleware installed.
func New(opts Options) *Server {
	s := &Server{
		log:     opts.Logger,
		host:    opts.Host,
		version: opts.Version,
		mux:     http.NewServeMux(),
	}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	s.routes()
	s.handler = s.withRequestID(s.withLogging(s.withRecover(s.withSecurityHeaders(http.HandlerFunc(s.dispatch)))))
	return s
}

// routes registers all endpoints.
//
// M1: there is no authentication yet. /health and /host are open to anyone
// who can reach the listener; M3 puts everything except login and first-run
// setup behind sessions (SPEC §12).
func (s *Server) routes() {
	s.mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/v1/host", s.handleHost)
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

// dispatch routes the request through the mux, turning the mux's plain-text
// 404 and 405 responses into the standard JSON error body.
func (s *Server) dispatch(w http.ResponseWriter, r *http.Request) {
	h, pattern := s.mux.Handler(r)
	if pattern != "" {
		s.mux.ServeHTTP(w, r)
		return
	}
	cw := &captureWriter{header: make(http.Header)}
	h.ServeHTTP(cw, r)
	switch cw.status {
	case http.StatusNotFound:
		s.writeError(w, r, errNotFound)
	case http.StatusMethodNotAllowed:
		if allow := cw.header.Get("Allow"); allow != "" {
			w.Header().Set("Allow", allow)
		}
		s.writeError(w, r, errMethodNotAllowed)
	default:
		// Redirects from path cleaning and anything else: pass through as-is.
		for k, v := range cw.header {
			w.Header()[k] = v
		}
		w.WriteHeader(cw.status)
		_, _ = w.Write(cw.body)
	}
}

// captureWriter records a response instead of sending it.
type captureWriter struct {
	header http.Header
	status int
	body   []byte
}

func (c *captureWriter) Header() http.Header { return c.header }

func (c *captureWriter) WriteHeader(status int) {
	if c.status == 0 {
		c.status = status
	}
}

func (c *captureWriter) Write(b []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	c.body = append(c.body, b...)
	return len(b), nil
}

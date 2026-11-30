// Package api implements the Arilbox REST API (SPEC §7) on net/http.
package api

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/pixelmavenai/arilbox/internal/containers"
	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/hostinfo"
	"github.com/pixelmavenai/arilbox/internal/jobs"
)

// HostReader reports host facts and capabilities.
type HostReader interface {
	Read(ctx context.Context) (hostinfo.Info, error)
	Capabilities(ctx context.Context) (hostinfo.Capabilities, error)
}

// ContainerService is what the container endpoints need.
type ContainerService interface {
	List(ctx context.Context) ([]containers.Container, error)
	Get(ctx context.Context, name core.ContainerName) (containers.Container, error)
	Create(ctx context.Context, req containers.CreateRequest) (string, error)
	Start(ctx context.Context, name core.ContainerName) (string, error)
	Stop(ctx context.Context, name core.ContainerName, timeout time.Duration) (string, error)
	Restart(ctx context.Context, name core.ContainerName) (string, error)
	Delete(ctx context.Context, name core.ContainerName, force bool) (string, error)
}

// JobService is what the job endpoints need.
type JobService interface {
	List(ctx context.Context, limit int) ([]jobs.Job, error)
	Get(ctx context.Context, id string) (jobs.Job, error)
	Follow(ctx context.Context, id string, afterSeq int64, fn func(jobs.Event) error) error
}

// Options configures a Server. Containers and Jobs may be nil (their routes
// are then not registered).
type Options struct {
	Logger     *slog.Logger
	Host       HostReader
	Containers ContainerService
	Jobs       JobService
	Version    string // platform version reported by GET /host
	// SSEHeartbeat is the interval of keep-alive comments on event streams
	// (default 15s).
	SSEHeartbeat time.Duration
}

// Server is the HTTP handler for the whole API.
type Server struct {
	log          *slog.Logger
	host         HostReader
	containers   ContainerService
	jobs         JobService
	version      string
	sseHeartbeat time.Duration
	mux          *http.ServeMux
	handler      http.Handler
}

// New builds a Server with all routes and middleware installed.
func New(opts Options) *Server {
	s := &Server{
		log:          opts.Logger,
		host:         opts.Host,
		containers:   opts.Containers,
		jobs:         opts.Jobs,
		version:      opts.Version,
		sseHeartbeat: opts.SSEHeartbeat,
		mux:          http.NewServeMux(),
	}
	if s.sseHeartbeat <= 0 {
		s.sseHeartbeat = 15 * time.Second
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
// M1-M2: there is no authentication yet; anyone who can reach the listener
// can use the API (the dev config binds to loopback). Mutating endpoints
// already require the CSRF header. M3 puts everything except /health, login
// and first-run setup behind sessions (SPEC §12).
func (s *Server) routes() {
	s.mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/v1/host", s.handleHost)
	s.mux.HandleFunc("GET /api/v1/host/capabilities", s.handleCapabilities)

	if s.containers != nil {
		s.mux.HandleFunc("GET /api/v1/containers", s.handleContainerList)
		s.mux.HandleFunc("POST /api/v1/containers", s.mutating(s.handleContainerCreate))
		s.mux.HandleFunc("GET /api/v1/containers/{name}", s.handleContainerGet)
		s.mux.HandleFunc("DELETE /api/v1/containers/{name}", s.mutating(s.handleContainerDelete))
		s.mux.HandleFunc("POST /api/v1/containers/{name}/start", s.mutating(s.handleContainerStart))
		s.mux.HandleFunc("POST /api/v1/containers/{name}/stop", s.mutating(s.handleContainerStop))
		s.mux.HandleFunc("POST /api/v1/containers/{name}/restart", s.mutating(s.handleContainerRestart))
	}
	if s.jobs != nil {
		s.mux.HandleFunc("GET /api/v1/jobs", s.handleJobList)
		s.mux.HandleFunc("GET /api/v1/jobs/{id}", s.handleJobGet)
		s.mux.HandleFunc("GET /api/v1/jobs/{id}/events", s.handleJobEvents)
	}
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

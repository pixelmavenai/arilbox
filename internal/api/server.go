// Package api implements the Arilbox REST API (SPEC §7) on net/http.
package api

import (
	"context"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/auth"
	"github.com/pixelmavenai/arilbox/internal/catalog"
	"github.com/pixelmavenai/arilbox/internal/containers"
	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/hostinfo"
	"github.com/pixelmavenai/arilbox/internal/jobs"
	"github.com/pixelmavenai/arilbox/internal/storage"
)

// HostReader reports host facts and capabilities.
type HostReader interface {
	Read(ctx context.Context) (hostinfo.Info, error)
	Capabilities(ctx context.Context) (hostinfo.Capabilities, error)
	Stats(ctx context.Context, interval time.Duration) (hostinfo.Stats, error)
}

// GPUReader lists the host's GPUs.
type GPUReader interface {
	GPUs(ctx context.Context) ([]hostinfo.GPU, error)
}

// ContainerService is what the container endpoints need.
type ContainerService interface {
	List(ctx context.Context) ([]containers.Container, error)
	Get(ctx context.Context, name core.ContainerName) (containers.Container, error)
	Create(ctx context.Context, req containers.CreateRequest) (string, error)
	Start(ctx context.Context, name core.ContainerName) (string, error)
	Stop(ctx context.Context, name core.ContainerName, timeout time.Duration) (string, error)
	Restart(ctx context.Context, name core.ContainerName) (string, error)
	Delete(ctx context.Context, name core.ContainerName, force, keepVolumes bool) (string, error)
	Update(ctx context.Context, name core.ContainerName, req containers.UpdateRequest) (string, error)
	Snapshots(ctx context.Context, name core.ContainerName) ([]storage.Snapshot, error)
	CreateSnapshot(ctx context.Context, name core.ContainerName, snap core.SnapshotName, includeVolumes bool) (string, error)
	DeleteSnapshot(ctx context.Context, name core.ContainerName, snap core.SnapshotName) (string, error)
	RestoreSnapshot(ctx context.Context, name core.ContainerName, snap core.SnapshotName, discardNewer bool) (string, error)
	Console(ctx context.Context, name core.ContainerName, size arilxc.TermSize) (arilxc.Console, error)
	Log(ctx context.Context, name core.ContainerName, n int) ([]string, error)
}

// AppService is what the app endpoints need.
type AppService interface {
	Install(ctx context.Context, req catalog.InstallRequest) (string, error)
	Update(ctx context.Context, name core.ContainerName) (string, error)
	Uninstall(ctx context.Context, name core.ContainerName, keepData bool) (string, error)
	List(ctx context.Context) ([]catalog.App, error)
}

// JobService is what the job endpoints need.
type JobService interface {
	List(ctx context.Context, limit int) ([]jobs.Job, error)
	Get(ctx context.Context, id string) (jobs.Job, error)
	Follow(ctx context.Context, id string, afterSeq int64, fn func(jobs.Event) error) error
}

// Options configures a Server. Containers and Jobs may be nil (their routes
// are then not registered). Without Auth every protected route answers 401.
type Options struct {
	Logger     *slog.Logger
	Host       HostReader
	Containers ContainerService
	Jobs       JobService
	Auth       AuthService
	Audit      Auditor       // nil: no audit records (tests only)
	Limiter    *auth.Limiter // nil: a default limiter
	UI         fs.FS         // built web UI (web.Dist()); nil serves a "not built" page
	Storage    StorageReader // pool usage; nil: GET /storage is not registered
	GPUs       GPUReader     // nil: GET /host/gpus lists none
	// Catalog returns the current app catalog; Apps manages installed apps.
	// Both nil: the catalog and app routes are not registered.
	Catalog func() *catalog.Catalog
	Apps    AppService
	Metrics MetricsReader // nil: the metrics routes are not registered
	Version string        // platform version reported by GET /host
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
	auth         AuthService
	audit        Auditor
	limiter      *auth.Limiter
	ui           fs.FS
	storage      StorageReader
	gpus         GPUReader
	catalog      func() *catalog.Catalog
	apps         AppService
	metrics      MetricsReader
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
		auth:         opts.Auth,
		audit:        opts.Audit,
		limiter:      opts.Limiter,
		ui:           opts.UI,
		storage:      opts.Storage,
		gpus:         opts.GPUs,
		catalog:      opts.Catalog,
		apps:         opts.Apps,
		metrics:      opts.Metrics,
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
	if s.limiter == nil {
		s.limiter = auth.NewLimiter(nil)
	}
	s.routes()
	s.handler = s.withRequestID(s.withLogging(s.withRecover(s.withSecurityHeaders(http.HandlerFunc(s.dispatch)))))
	return s
}

// routes registers all endpoints. Everything except health, first-run setup
// and login needs a session (SPEC §12); mutating routes also need the CSRF
// header and are audited.
func (s *Server) routes() {
	s.mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	if s.auth != nil {
		s.mux.HandleFunc("GET /api/v1/setup", s.handleSetupStatus)
		s.mux.HandleFunc("POST /api/v1/setup", s.csrf(s.handleSetup))
		s.mux.HandleFunc("POST /api/v1/auth/login", s.csrf(s.handleLogin))
		s.mux.HandleFunc("POST /api/v1/auth/logout", s.sessionMutating("auth.logout", s.handleLogout))
		s.mux.HandleFunc("GET /api/v1/auth/me", s.protected(s.handleMe))
		s.mux.HandleFunc("POST /api/v1/auth/password", s.sessionMutating("auth.password", s.handlePassword))
		s.mux.HandleFunc("GET /api/v1/auth/tokens", s.protected(s.sessionOnly(s.handleTokenList)))
		s.mux.HandleFunc("POST /api/v1/auth/tokens", s.sessionMutating("auth.token_create", s.handleTokenCreate))
		s.mux.HandleFunc("DELETE /api/v1/auth/tokens/{id}", s.sessionMutating("auth.token_delete", s.handleTokenDelete))
		s.mux.HandleFunc("GET /api/v1/auth/totp", s.protected(s.sessionOnly(s.handleTOTPStatus)))
		s.mux.HandleFunc("POST /api/v1/auth/totp/setup", s.sessionMutating("auth.totp_setup", s.handleTOTPSetup))
		s.mux.HandleFunc("POST /api/v1/auth/totp/enable", s.sessionMutating("auth.totp_enable", s.handleTOTPEnable))
		s.mux.HandleFunc("POST /api/v1/auth/totp/disable", s.sessionMutating("auth.totp_disable", s.handleTOTPDisable))
		s.mux.HandleFunc("POST /api/v1/auth/totp/recovery-codes", s.sessionMutating("auth.totp_recovery_codes", s.handleTOTPRecoveryCodes))
	}
	s.mux.HandleFunc("GET /api/v1/host", s.protected(s.handleHost))
	s.mux.HandleFunc("GET /api/v1/host/capabilities", s.protected(s.handleCapabilities))
	s.mux.HandleFunc("GET /api/v1/host/stats", s.protected(s.handleStats))
	s.mux.HandleFunc("GET /api/v1/host/gpus", s.protected(s.handleGPUs))

	if s.containers != nil {
		s.mux.HandleFunc("GET /api/v1/containers", s.protected(s.handleContainerList))
		s.mux.HandleFunc("POST /api/v1/containers", s.mutating("container.create", s.handleContainerCreate))
		s.mux.HandleFunc("GET /api/v1/containers/{name}", s.protected(s.handleContainerGet))
		s.mux.HandleFunc("DELETE /api/v1/containers/{name}", s.mutating("container.delete", s.handleContainerDelete))
		s.mux.HandleFunc("POST /api/v1/containers/{name}/start", s.mutating("container.start", s.handleContainerStart))
		s.mux.HandleFunc("POST /api/v1/containers/{name}/stop", s.mutating("container.stop", s.handleContainerStop))
		s.mux.HandleFunc("POST /api/v1/containers/{name}/restart", s.mutating("container.restart", s.handleContainerRestart))
		// Audited inside the handler (a WebSocket cannot carry the CSRF header).
		s.mux.HandleFunc("GET /api/v1/containers/{name}/console", s.protected(s.handleContainerConsole))
		s.mux.HandleFunc("GET /api/v1/containers/{name}/log", s.protected(s.handleContainerLog))
		s.mux.HandleFunc("PATCH /api/v1/containers/{name}", s.mutating("container.update", s.handleContainerUpdate))
		s.mux.HandleFunc("GET /api/v1/containers/{name}/snapshots", s.protected(s.handleSnapshotList))
		s.mux.HandleFunc("POST /api/v1/containers/{name}/snapshots", s.mutating("container.snapshot", s.handleSnapshotCreate))
		s.mux.HandleFunc("POST /api/v1/containers/{name}/snapshots/{snap}/restore", s.mutating("container.restore", s.handleSnapshotRestore))
		s.mux.HandleFunc("DELETE /api/v1/containers/{name}/snapshots/{snap}", s.mutating("container.snapshot_delete", s.handleSnapshotDelete))
	}
	if s.metrics != nil {
		s.mux.HandleFunc("GET /api/v1/host/metrics", s.protected(s.handleHostMetrics))
		if s.containers != nil {
			s.mux.HandleFunc("GET /api/v1/containers/{name}/metrics", s.protected(s.handleContainerMetrics))
		}
	}
	if s.storage != nil {
		s.mux.HandleFunc("GET /api/v1/storage", s.protected(s.handleStorage))
	}
	if s.catalog != nil && s.apps != nil {
		s.mux.HandleFunc("GET /api/v1/catalog", s.protected(s.handleCatalogList))
		s.mux.HandleFunc("GET /api/v1/catalog/{app_id}", s.protected(s.handleCatalogGet))
		s.mux.HandleFunc("GET /api/v1/catalog/{app_id}/icon", s.protected(s.handleCatalogIcon))
		s.mux.HandleFunc("GET /api/v1/apps", s.protected(s.handleAppList))
		s.mux.HandleFunc("POST /api/v1/apps", s.mutating("app.install", s.handleAppInstall))
		s.mux.HandleFunc("POST /api/v1/apps/{name}/update", s.mutating("app.update", s.handleAppUpdate))
		s.mux.HandleFunc("DELETE /api/v1/apps/{name}", s.mutating("app.uninstall", s.handleAppUninstall))
	}
	if s.jobs != nil {
		s.mux.HandleFunc("GET /api/v1/jobs", s.protected(s.handleJobList))
		s.mux.HandleFunc("GET /api/v1/jobs/{id}", s.protected(s.handleJobGet))
		s.mux.HandleFunc("GET /api/v1/jobs/{id}/events", s.protected(s.handleJobEvents))
	}
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

// dispatch routes the request through the mux, turning the mux's plain-text
// 404 and 405 responses into the standard JSON error body.
func (s *Server) dispatch(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api" && !strings.HasPrefix(r.URL.Path, "/api/") {
		s.serveUI(w, r)
		return
	}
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

// Command arilboxd is the Arilbox daemon. It loads the configuration, makes
// sure a TLS certificate exists, and serves the REST API over HTTPS until it
// receives SIGINT or SIGTERM.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"github.com/pixelmavenai/arilbox/internal/api"
	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/arilxc/lxcgo"
	"github.com/pixelmavenai/arilbox/internal/audit"
	"github.com/pixelmavenai/arilbox/internal/auth"
	"github.com/pixelmavenai/arilbox/internal/catalog"
	"github.com/pixelmavenai/arilbox/internal/containers"
	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/db"
	"github.com/pixelmavenai/arilbox/internal/execx"
	"github.com/pixelmavenai/arilbox/internal/hostinfo"
	"github.com/pixelmavenai/arilbox/internal/jobs"
	"github.com/pixelmavenai/arilbox/internal/metrics"
	"github.com/pixelmavenai/arilbox/internal/netx"
	"github.com/pixelmavenai/arilbox/internal/secrets"
	"github.com/pixelmavenai/arilbox/internal/storage"
	"github.com/pixelmavenai/arilbox/internal/tlsx"
	"github.com/pixelmavenai/arilbox/web"
)

const (
	defaultConfigPath = "/etc/arilbox/config.toml"
	shutdownTimeout   = 10 * time.Second
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stderr)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "arilboxd:", err)
		os.Exit(1)
	}
}

// run parses flags, sets up logging and serves until ctx is cancelled. The
// command "reset-2fa" instead turns two-factor authentication off.
func run(ctx context.Context, args []string, stderr io.Writer) error {
	if len(args) > 0 && args[0] == "reset-2fa" {
		return runReset2FA(ctx, args[1:], stderr)
	}
	fs := flag.NewFlagSet("arilboxd", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", defaultConfigPath, "path to config.toml")
	logLevel := fs.String("log-level", "info", "log level: debug, info, warn or error")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(*logLevel)); err != nil {
		return fmt.Errorf("invalid --log-level %q", *logLevel)
	}
	log := slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: level}))

	cfg, err := core.LoadConfig(*configPath)
	if err != nil {
		return err
	}
	version := buildVersion()
	log.Info("starting arilboxd", slog.String("version", version), slog.String("config", *configPath))

	created, err := tlsx.EnsureCert(ctx, cfg.Server.TLSCert, cfg.Server.TLSKey, certHosts(cfg.Server.Bind))
	if err != nil {
		return fmt.Errorf("tls certificate: %w", err)
	}
	if created {
		log.Info("generated self-signed TLS certificate", slog.String("cert", cfg.Server.TLSCert))
	}
	tlsCfg, err := tlsx.ServerConfig(cfg.Server.TLSCert, cfg.Server.TLSKey)
	if err != nil {
		return err
	}

	return runDaemon(ctx, log, cfg, version, tlsCfg)
}

// runDaemon wires the components and runs until ctx is cancelled:
// database → stale jobs recovered → storage roots → network → dnsmasq →
// job runner → HTTPS API. Shutdown runs in reverse: the API stops taking
// requests, running jobs are cancelled and compensated, dnsmasq exits.
func runDaemon(ctx context.Context, log *slog.Logger, cfg *core.Config, version string, tlsCfg *tls.Config) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	if err := prepareDataDir(cfg.Paths.DataDir); err != nil {
		return err
	}
	conn, err := db.Open(ctx, filepath.Join(cfg.Paths.DataDir, "arilbox.db"))
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	// zfs is optional: without it ZFS pools are reported unavailable, and the
	// daemon still starts so the web UI can say so.
	required := []execx.Program{execx.Nft, execx.Dnsmasq}
	paths, err := execx.Resolve(required, []execx.Program{execx.Zfs, execx.NvidiaSMI})
	if err != nil {
		return err
	}
	run := execx.NewReal(paths)

	// Volumes are mounted below <data_dir>/volumes, outside /var/lib/lxc.
	store := storage.New(run, cfg.Storage, storage.WithVolumesDir(filepath.Join(cfg.Paths.DataDir, "volumes")))
	// An unusable pool doesn't stop the daemon: it is shown as unavailable
	// with the reason, and nothing can be created on it (SPEC §6.1).
	if err := store.EnsureRoots(ctx); err != nil {
		log.Error("storage pool unavailable", slog.Any("error", err))
	}
	if len(cfg.Storage) == 0 {
		log.Warn("no storage pool is configured; containers cannot be created until one is added to the config")
	}

	netCfg, err := netx.ParseConfig(cfg.Network.Bridge, cfg.Network.Subnet, "arilbox", cfg.Paths.DataDir)
	if err != nil {
		return err
	}
	network := netx.NewManager(netCfg, run, log)
	if err := network.Setup(ctx); err != nil {
		return fmt.Errorf("network: %w", err)
	}

	backend, err := lxcgo.New(lxcgo.Options{
		LogDir: filepath.Join(cfg.Paths.LogDir, "lxc"),
		Bridge: cfg.Network.Bridge,
		Logger: log,
	})
	if err != nil {
		return err
	}

	// Compensations get 5 minutes each: an app update's rollback stops,
	// rolls back and restarts the container.
	runner := jobs.NewRunner(jobs.NewSQLStore(conn), jobs.Options{Logger: log, CompensateTimeout: 5 * time.Minute})
	if n, err := runner.Recover(ctx); err != nil {
		return fmt.Errorf("recover jobs: %w", err)
	} else if n > 0 {
		log.Warn("marked jobs from the previous run as failed", slog.Int("count", n))
	}
	runner.Start(ctx)
	defer runner.Wait() // after cancel: running jobs finish their compensation

	host := hostinfo.NewReader()
	svc := containers.New(containers.Options{
		Backend:        backend,
		Storage:        store,
		Jobs:           runner,
		Store:          containers.NewStore(conn),
		Bridge:         cfg.Network.Bridge,
		DefaultStorage: cfg.Defaults.Storage,
		DefaultTpl:     arilxc.Template{Distro: cfg.Defaults.Template.Distro, Release: cfg.Defaults.Template.Release},
		RootfsPath:     backend.RootfsPath,
		PrepareRootfs: func(name core.ContainerName) error {
			return os.MkdirAll(backend.RootfsPath(name), 0o755)
		},
		GPUAvailable: func(ctx context.Context) bool {
			c, err := host.Capabilities(ctx)
			return err == nil && c.NVIDIA
		},
		Logger: log,
	})

	// Autostart containers once per host boot, now that bridge, storage and
	// job runner are ready (SPEC §5.3). A daemon restart leaves alone what a
	// user stopped.
	first, err := containers.FirstStartSinceBoot(bootIDPath, filepath.Join(cfg.Paths.DataDir, "last-boot-id"))
	if err != nil {
		log.Warn("cannot tell whether the host was rebooted; starting autostart containers", slog.Any("error", err))
	}
	if first {
		res, err := svc.StartAutostart(ctx)
		if err != nil {
			log.Error("autostart", slog.Any("error", err))
		}
		log.Info("autostart after host boot", slog.Any("started", res.Started), slog.Any("skipped", res.Skipped))
	}

	// The app catalog (SPEC §11.5). Invalid apps are logged and left out.
	appCatalog, err := catalog.Load(os.DirFS(cfg.Paths.CatalogDir))
	if err != nil {
		log.Warn("some catalog apps are invalid and were left out", slog.String("dir", cfg.Paths.CatalogDir), slog.Any("error", err))
	}
	log.Info("app catalog loaded", slog.String("dir", cfg.Paths.CatalogDir), slog.Int("apps", len(appCatalog.List())))
	secretKey, err := secrets.LoadOrCreateKey(filepath.Join(cfg.Paths.DataDir, "secret.key"))
	if err != nil {
		return err
	}
	sealer, err := secrets.NewSealer(secretKey)
	if err != nil {
		return err
	}
	apps := catalog.NewApps(catalog.Options{
		Catalog:    func() *catalog.Catalog { return appCatalog },
		Containers: svc, Backend: backend, Storage: store, Jobs: runner,
		Store: catalog.NewStore(conn), Sealer: sealer, Pool: cfg.Defaults.Storage, Logger: log,
		GPUAvailable: func(ctx context.Context) bool {
			c, err := host.Capabilities(ctx)
			return err == nil && c.NVIDIA
		},
		Capacity: func(ctx context.Context, pool string) (uint64, uint64, error) {
			info, err := host.Read(ctx)
			if err != nil {
				return 0, 0, err
			}
			usage, err := store.Usage(ctx)
			if err != nil {
				return 0, 0, err
			}
			if pool == "" {
				return 0, 0, fmt.Errorf("%w: no storage pool is configured (see /etc/arilbox/config.toml)", storage.ErrPoolUnavailable)
			}
			if err := store.CanHostContainers(pool); err != nil {
				return 0, 0, err
			}
			for _, u := range usage {
				if u.Name == pool {
					return info.MemoryTotalBytes, u.AvailableBytes, nil
				}
			}
			return info.MemoryTotalBytes, 0, fmt.Errorf("%w: %q", storage.ErrPoolNotFound, pool)
		},
	})

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", cfg.Server.Bind)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.Server.Bind, err)
	}
	authn, err := auth.New(ctx, conn, auth.Options{Sealer: sealer})
	if err != nil {
		return err
	}
	if tok := authn.SetupToken(); tok != "" {
		// SPEC §12: the one-time setup URL goes to the journal. The token is
		// in the fragment, so browsers never send it to the server or in a
		// Referer; it is only valid until the admin account exists.
		log.Warn("first-run setup needed: open the setup URL in a browser",
			slog.String("setup_url", setupURL(cfg.Server.Bind, tok)))
	}
	metricsStore := metrics.NewStore(conn)
	gpus := hostinfo.GPUQuery{Run: run}
	var gpuSource metrics.GPUSource // nil without an NVIDIA GPU: no GPU graphs, no nvidia-smi calls
	if caps, err := host.Capabilities(ctx); err == nil && caps.NVIDIA {
		gpuSource = gpus
	}
	sampler := metrics.NewSampler(metrics.Options{
		Host: host, GPUs: gpuSource, Containers: runningStats{svc}, Store: metricsStore,
		Log: log.With(slog.String("component", "metrics")),
	})
	handler := api.New(api.Options{
		Logger: log, Host: host, Containers: svc, Jobs: runner, Metrics: metricsStore,
		Auth: authn, Audit: audit.New(conn, nil), UI: web.Dist(), Storage: store, Version: version,
		GPUs:    gpus,
		Catalog: func() *catalog.Catalog { return appCatalog }, Apps: apps,
	})

	// Two long-running parts; the first to fail stops the other.
	var wg sync.WaitGroup
	var dhcpErr error
	wg.Go(func() {
		dhcpErr = network.RunDHCP(ctx, run)
		cancel()
	})
	wg.Go(func() { sampler.Run(ctx) })
	// The listener is open, so systemd may consider the service started
	// (Type=notify); then tell it when shutdown begins.
	if err := sdNotify("READY=1"); err != nil {
		log.Warn("systemd notification failed", slog.Any("error", err))
	}
	wg.Go(func() {
		<-ctx.Done()
		_ = sdNotify("STOPPING=1")
	})
	serveErr := serve(ctx, log, ln, tlsCfg, handler)
	cancel()
	wg.Wait()
	return errors.Join(serveErr, dhcpErr)
}

// serve runs an HTTPS server on ln until ctx is cancelled, then shuts down
// gracefully. It always closes ln. Request contexts derive from ctx, so open
// event streams end when ctx is cancelled.
func serve(ctx context.Context, log *slog.Logger, ln net.Listener, tlsCfg *tls.Config, h http.Handler) error {
	srv := &http.Server{
		Handler:           h,
		TLSConfig:         tlsCfg,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		// WriteTimeout is left at 0 so SSE job streams (M2) can stay open;
		// handlers bound their own work with the request context.
		IdleTimeout: 120 * time.Second,
		ErrorLog:    slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		BaseContext: func(net.Listener) context.Context { return ctx },
	}

	errCh := make(chan error, 1)
	go func() { errCh <- srv.ServeTLS(ln, "", "") }()
	log.Info("listening", slog.String("addr", ln.Addr().String()), slog.String("scheme", "https"))

	select {
	case err := <-errCh:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}

	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	shutdownErr := srv.Shutdown(shutdownCtx)
	if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}
	if shutdownErr != nil {
		return fmt.Errorf("shutdown: %w", shutdownErr)
	}
	log.Info("stopped")
	return nil
}

// certHosts returns the names and addresses the self-signed certificate covers:
// the hostname, localhost, loopback addresses and a specific bind address.
func certHosts(bind string) []string {
	var hosts []string
	if h, err := os.Hostname(); err == nil && h != "" {
		hosts = append(hosts, h)
	}
	hosts = append(hosts, "localhost", "127.0.0.1", "::1")
	if host, _, err := net.SplitHostPort(bind); err == nil {
		if ip := net.ParseIP(host); ip != nil && !ip.IsUnspecified() && !ip.IsLoopback() {
			hosts = append(hosts, ip.String())
		}
	}
	return hosts
}

// setupURL builds the first-run setup link for the bind address. An
// unspecified address (0.0.0.0, ::) is replaced by the hostname.
func setupURL(bind, token string) string {
	host, port, err := net.SplitHostPort(bind)
	if err != nil {
		host, port = "localhost", "8443"
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "localhost"
		if h, err := os.Hostname(); err == nil && h != "" {
			host = h
		}
	}
	return "https://" + net.JoinHostPort(host, port) + "/#/setup?token=" + token
}

// buildVersion reports the module version stamped by the Go toolchain (a tag,
// or a pseudo-version with "+dirty" for modified checkouts). For builds
// without VCS stamping it falls back to the short VCS revision, if any.
// packageVersion is set by scripts/build-deb.sh for development packages
// (-X main.packageVersion=1.1.0~dev+…), so the binary reports the same
// version as its package instead of Go's pseudo-version (v1.0.1-0.…). It
// is only ever written by the linker.
var packageVersion string

func buildVersion() string {
	if packageVersion != "" {
		return "v" + packageVersion
	}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	if v := bi.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	for _, s := range bi.Settings {
		if s.Key == "vcs.revision" && s.Value != "" {
			return "devel+" + s.Value[:min(12, len(s.Value))]
		}
	}
	return "devel"
}

// bootIDPath holds the kernel's random ID of the current boot.
const bootIDPath = "/proc/sys/kernel/random/boot_id"

// dataDirMode lets other users (dnsmasq, after dropping privileges) traverse
// data_dir to reach their own subdirectory, without listing it.
const dataDirMode fs.FileMode = 0o711

// prepareDataDir creates data_dir with dataDirMode, or adds the missing
// traverse bits to an existing one. Files inside guard themselves: the
// database is 0600 and the dnsmasq directory 0750.
func prepareDataDir(dir string) error {
	if err := os.MkdirAll(dir, dataDirMode); err != nil {
		return fmt.Errorf("create data dir: %w", err)
	}
	st, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("data dir: %w", err)
	}
	if !st.IsDir() {
		return fmt.Errorf("data dir %s is not a directory", dir)
	}
	if perm := st.Mode().Perm(); perm&dataDirMode != dataDirMode {
		if err := os.Chmod(dir, perm|dataDirMode); err != nil {
			return fmt.Errorf("chmod data dir: %w", err)
		}
	}
	return nil
}

// runningStats lists the CPU and memory counters of running managed
// containers for the metrics sampler.
type runningStats struct{ svc *containers.Service }

func (r runningStats) ContainerStats(ctx context.Context) ([]metrics.ContainerStat, error) {
	list, err := r.svc.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]metrics.ContainerStat, 0, len(list))
	for _, c := range list {
		if c.State == arilxc.StateRunning || c.State == arilxc.StateFrozen {
			out = append(out, metrics.ContainerStat{Name: c.Name, CPUUsageNs: c.CPUUsageNs, MemoryBytes: c.MemoryBytes})
		}
	}
	return out, nil
}

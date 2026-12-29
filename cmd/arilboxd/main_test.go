package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pixelmavenai/arilbox/internal/api"
	"github.com/pixelmavenai/arilbox/internal/db"
	"github.com/pixelmavenai/arilbox/internal/hostinfo"
	"github.com/pixelmavenai/arilbox/internal/tlsx"
)

func TestServeHTTPSAndShutdown(t *testing.T) {
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	ctx := context.Background()
	if _, err := tlsx.EnsureCert(ctx, cert, key, []string{"localhost", "127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	tlsCfg, err := tlsx.ServerConfig(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	h := api.New(api.Options{Logger: log, Host: hostinfo.NewReader(), Version: "test"})

	srvCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- serve(srvCtx, log, ln, tlsCfg, h) }()
	// stop cancels the server and waits for serve to return (bounded by
	// shutdownTimeout inside serve). Safe to call more than once.
	stop := sync.OnceValue(func() error {
		cancel()
		return <-done
	})
	t.Cleanup(func() { _ = stop() })

	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // self-signed test cert
		},
	}
	base := "https://" + ln.Addr().String()

	resp, err := client.Get(base + "/api/v1/health")
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"status":"ok"`) {
		t.Fatalf("health = %d, body %s", resp.StatusCode, body)
	}
	if resp.TLS == nil || resp.TLS.Version < tls.VersionTLS12 {
		t.Fatalf("connection not TLS 1.2+: %+v", resp.TLS)
	}
	// Without a session, host info is refused.
	resp, err = client.Get(base + "/api/v1/host")
	if err != nil {
		t.Fatalf("GET /host: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("GET /host without session = %d, want 401", resp.StatusCode)
	}

	// Plain HTTP must not be served.
	plain := &http.Client{Timeout: 5 * time.Second}
	if resp, err := plain.Get("http://" + ln.Addr().String() + "/api/v1/health"); err == nil {
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Error("plain HTTP request succeeded")
		}
	}

	// TLS 1.1 clients are rejected.
	old := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS11}, // testing rejection
	}}
	if resp, err := old.Get(base + "/api/v1/health"); err == nil {
		_ = resp.Body.Close()
		t.Error("TLS 1.1 handshake succeeded")
	}

	if err := stop(); err != nil {
		t.Fatalf("serve returned %v after cancel, want nil", err)
	}
	if !strings.Contains(logs.String(), `"msg":"stopped"`) {
		t.Errorf("missing shutdown log; logs:\n%s", logs.String())
	}
}

func TestRunFlagAndConfigErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"bad log level", []string{"--log-level", "loud"}, "invalid --log-level"},
		{"missing config", []string{"--config", filepath.Join(t.TempDir(), "nope.toml")}, "read config"},
		{"unknown flag", []string{"--nope"}, "flag provided but not defined"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stderr bytes.Buffer
			err := run(context.Background(), tt.args, &stderr)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("run error = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestCertHosts(t *testing.T) {
	tests := []struct {
		bind    string
		extra   string
		noExtra bool
	}{
		{bind: "0.0.0.0:8443", noExtra: true},
		{bind: "127.0.0.1:8443", noExtra: true},
		{bind: "192.168.1.10:8443", extra: "192.168.1.10"},
		{bind: "[2001:db8::1]:8443", extra: "2001:db8::1"},
	}
	for _, tt := range tests {
		t.Run(tt.bind, func(t *testing.T) {
			got := certHosts(tt.bind)
			for _, want := range []string{"localhost", "127.0.0.1", "::1"} {
				if !slices.Contains(got, want) {
					t.Errorf("certHosts(%q) = %v, missing %q", tt.bind, got, want)
				}
			}
			if tt.noExtra && slices.Contains(got, "0.0.0.0") {
				t.Errorf("unspecified address included: %v", got)
			}
			if tt.extra != "" && !slices.Contains(got, tt.extra) {
				t.Errorf("certHosts(%q) = %v, missing %q", tt.bind, got, tt.extra)
			}
		})
	}
}

func TestPrepareDataDir(t *testing.T) {
	t.Run("creates with 0711", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "data")
		if err := prepareDataDir(dir); err != nil {
			t.Fatal(err)
		}
		if st, _ := os.Stat(dir); st.Mode().Perm() != 0o711 {
			t.Errorf("mode = %v, want 0711", st.Mode().Perm())
		}
	})
	t.Run("adds traverse bits to 0700", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "data")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := prepareDataDir(dir); err != nil {
			t.Fatal(err)
		}
		if st, _ := os.Stat(dir); st.Mode().Perm() != 0o711 {
			t.Errorf("mode = %v, want 0711", st.Mode().Perm())
		}
	})
	t.Run("keeps a looser mode", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "data")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := prepareDataDir(dir); err != nil {
			t.Fatal(err)
		}
		if st, _ := os.Stat(dir); st.Mode().Perm() != 0o755 {
			t.Errorf("mode = %v, want 0755", st.Mode().Perm())
		}
	})
}

func TestSetupURL(t *testing.T) {
	host, _ := os.Hostname()
	for bind, want := range map[string]string{
		"127.0.0.1:8443":  "https://127.0.0.1:8443/#/setup?token=T",
		"[::1]:9443":      "https://[::1]:9443/#/setup?token=T",
		"0.0.0.0:8443":    "https://" + host + ":8443/#/setup?token=T",
		":8443":           "https://" + host + ":8443/#/setup?token=T",
		"server.lan:8443": "https://server.lan:8443/#/setup?token=T",
	} {
		if got := setupURL(bind, "T"); got != want {
			t.Errorf("setupURL(%q) = %q, want %q", bind, got, want)
		}
	}
}

func TestReset2FA(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(cfgPath, []byte("[paths]\ndata_dir = \""+dir+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Open(ctx, filepath.Join(dir, "arilbox.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO users (username, password_hash, created_at, updated_at, totp_secret)
		VALUES ('admin', 'x', '2026-12-29T00:00:00.000000000Z', '2026-12-29T00:00:00.000000000Z', 'sealed:v1:abc')`); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()

	var out bytes.Buffer
	if err := run(ctx, []string{"reset-2fa", "--config", cfgPath}, &out); err != nil {
		t.Fatalf("reset-2fa: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "is off") {
		t.Errorf("output = %q", out.String())
	}
	conn, err = db.Open(ctx, filepath.Join(dir, "arilbox.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	var on int
	var action string
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE totp_secret IS NOT NULL`).Scan(&on); err != nil || on != 0 {
		t.Errorf("users with 2FA after reset: %d, %v", on, err)
	}
	if err := conn.QueryRowContext(ctx, `SELECT action FROM audit_log ORDER BY id DESC LIMIT 1`).Scan(&action); err != nil || action != "auth.totp_reset" {
		t.Errorf("audit action = %q, %v", action, err)
	}
	out.Reset()
	if err := run(ctx, []string{"reset-2fa", "--config", cfgPath}, &out); err != nil || !strings.Contains(out.String(), "was not on") {
		t.Errorf("second reset: %v, %q", err, out.String())
	}
	if err := run(ctx, []string{"reset-2fa", "extra"}, &out); err == nil {
		t.Error("reset-2fa with an argument succeeded")
	}
}

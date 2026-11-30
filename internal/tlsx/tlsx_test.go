package tlsx

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestEnsureCertCreatesAndLoads(t *testing.T) {
	dir := t.TempDir()
	cert := filepath.Join(dir, "tls", "cert.pem")
	key := filepath.Join(dir, "tls", "key.pem")
	ctx := context.Background()

	created, err := EnsureCert(ctx, cert, key, []string{"devbox", "localhost", "127.0.0.1", "::1"})
	if err != nil || !created {
		t.Fatalf("EnsureCert = %v, %v; want true, nil", created, err)
	}

	st, err := os.Stat(key)
	if err != nil {
		t.Fatal(err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Errorf("key mode = %o, want 600", perm)
	}

	cfg, err := ServerConfig(cert, key)
	if err != nil {
		t.Fatalf("ServerConfig: %v", err)
	}
	if cfg.MinVersion != tls.VersionTLS12 {
		t.Errorf("MinVersion = %x, want TLS 1.2", cfg.MinVersion)
	}
	leaf, err := x509.ParseCertificate(cfg.Certificates[0].Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(leaf.DNSNames, []string{"devbox", "localhost"}) {
		t.Errorf("DNSNames = %v", leaf.DNSNames)
	}
	if len(leaf.IPAddresses) != 2 || !leaf.IPAddresses[0].Equal(net.ParseIP("127.0.0.1")) {
		t.Errorf("IPAddresses = %v", leaf.IPAddresses)
	}
	if err := leaf.VerifyHostname("localhost"); err != nil {
		t.Errorf("VerifyHostname(localhost): %v", err)
	}
	if leaf.IsCA {
		t.Error("generated certificate must not be a CA")
	}
}

func TestEnsureCertKeepsExisting(t *testing.T) {
	dir := t.TempDir()
	cert := filepath.Join(dir, "cert.pem")
	key := filepath.Join(dir, "key.pem")
	ctx := context.Background()
	if _, err := EnsureCert(ctx, cert, key, []string{"localhost"}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(cert)

	created, err := EnsureCert(ctx, cert, key, []string{"other"})
	if err != nil || created {
		t.Fatalf("second EnsureCert = %v, %v; want false, nil", created, err)
	}
	after, _ := os.ReadFile(cert)
	if string(before) != string(after) {
		t.Error("existing certificate was overwritten")
	}
}

func TestEnsureCertPartialPair(t *testing.T) {
	tests := []struct {
		name  string
		write string
	}{
		{"only cert", "cert.pem"},
		{"only key", "key.pem"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, tt.write), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := EnsureCert(context.Background(),
				filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"), nil)
			if !errors.Is(err, ErrPartialKeyPair) {
				t.Fatalf("error = %v, want ErrPartialKeyPair", err)
			}
			if b, _ := os.ReadFile(filepath.Join(dir, tt.write)); string(b) != "x" {
				t.Error("existing file was modified")
			}
		})
	}
}

func TestEnsureCertCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dir := t.TempDir()
	_, err := EnsureCert(ctx, filepath.Join(dir, "c"), filepath.Join(dir, "k"), nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

func TestServerConfigMissing(t *testing.T) {
	dir := t.TempDir()
	if _, err := ServerConfig(filepath.Join(dir, "c"), filepath.Join(dir, "k")); err == nil {
		t.Fatal("ServerConfig with missing files succeeded")
	}
}

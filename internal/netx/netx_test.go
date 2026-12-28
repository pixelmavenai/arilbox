package netx

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/pixelmavenai/arilbox/internal/execx"
)

func mustConfig(t *testing.T, subnet string) Config {
	t.Helper()
	c, err := ParseConfig("arilbox0", subnet, "arilbox", "/var/lib/arilbox")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestParseConfigRejects(t *testing.T) {
	tests := []struct{ name, bridge, subnet, table, dir string }{
		{"bridge injection", "br0;x", "10.88.0.1/24", "arilbox", "/d"},
		{"bridge too long", "abcdefghijklmnop", "10.88.0.1/24", "arilbox", "/d"},
		{"table with brace", "arilbox0", "10.88.0.1/24", "a}b", "/d"},
		{"table with space", "arilbox0", "10.88.0.1/24", "a b", "/d"},
		{"ipv6", "arilbox0", "fd00::1/64", "arilbox", "/d"},
		{"prefix too small", "arilbox0", "10.88.0.1/31", "arilbox", "/d"},
		{"network address", "arilbox0", "10.88.0.0/24", "arilbox", "/d"},
		{"broadcast address", "arilbox0", "10.88.0.255/24", "arilbox", "/d"},
		{"garbage", "arilbox0", "nope", "arilbox", "/d"},
		{"relative dir", "arilbox0", "10.88.0.1/24", "arilbox", "rel"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := ParseConfig(tt.bridge, tt.subnet, tt.table, tt.dir); !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("error = %v, want ErrInvalidConfig", err)
			}
		})
	}
}

func TestDHCPRange(t *testing.T) {
	tests := []struct{ subnet, first, last string }{
		{"10.88.0.1/24", "10.88.0.2", "10.88.0.254"},
		{"10.88.0.254/24", "10.88.0.1", "10.88.0.253"},
		{"192.168.50.1/30", "192.168.50.2", "192.168.50.2"},
		{"10.0.0.1/16", "10.0.0.2", "10.0.255.254"},
	}
	for _, tt := range tests {
		t.Run(tt.subnet, func(t *testing.T) {
			first, last := mustConfig(t, tt.subnet).DHCPRange()
			if first.String() != tt.first || last.String() != tt.last {
				t.Errorf("range = %s-%s, want %s-%s", first, last, tt.first, tt.last)
			}
		})
	}
}

func TestNftRuleset(t *testing.T) {
	want := `table ip arilbox
delete table ip arilbox
table ip arilbox {
	chain postrouting {
		type nat hook postrouting priority srcnat; policy accept;
		ip saddr 10.88.0.0/24 ip daddr != 10.88.0.0/24 masquerade
	}
}
`
	c := mustConfig(t, "10.88.0.1/24")
	if diff := cmp.Diff(want, c.NftRuleset()); diff != "" {
		t.Errorf("ruleset (-want +got):\n%s", diff)
	}
	spec := c.NftApplySpec()
	if spec.Program != execx.Nft || !cmp.Equal(spec.Args, []string{"-f", "-"}) || string(spec.Stdin) != want {
		t.Errorf("apply spec = %+v", spec)
	}
	if del := c.NftDeleteSpec(); !cmp.Equal(del.Args, []string{"delete", "table", "ip", "arilbox"}) {
		t.Errorf("delete args = %v", del.Args)
	}
}

func TestDnsmasqArgs(t *testing.T) {
	want := []string{
		"--keep-in-foreground",
		"--conf-file=/dev/null",
		"--log-facility=-",
		"--pid-file=",
		"--user=dnsmasq",
		"--strict-order",
		"--bind-interfaces",
		"--except-interface=lo",
		"--interface=arilbox0",
		"--listen-address=10.88.0.1",
		"--dhcp-range=10.88.0.2,10.88.0.254,255.255.255.0,1h",
		"--dhcp-no-override",
		"--dhcp-authoritative",
		"--dhcp-leasefile=/var/lib/arilbox/dnsmasq/arilbox0.leases",
	}
	c := mustConfig(t, "10.88.0.1/24")
	if diff := cmp.Diff(want, c.DnsmasqArgs()); diff != "" {
		t.Errorf("args (-want +got):\n%s", diff)
	}
	// The identifying args are among the real ones, or no leftover could match.
	for _, k := range c.DnsmasqIdentity() {
		if !slices.Contains(want, k) {
			t.Errorf("identity arg %q is not a dnsmasq arg", k)
		}
	}
}

func TestEnableForwarding(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "net", "ipv4", "ip_forward")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := mustConfig(t, "10.88.0.1/24")
	cfg.ProcSys = dir
	m := NewManager(cfg, execx.NewRecorder(nil), nil)
	if err := m.enableForwarding(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != "1\n" {
		t.Errorf("ip_forward = %q", b)
	}
	if err := m.enableForwarding(); err != nil {
		t.Errorf("second call: %v", err)
	}
}

func TestSetupStopsOnCancelledContext(t *testing.T) {
	rec := execx.NewRecorder(nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := NewManager(mustConfig(t, "10.88.0.1/24"), rec, nil).Setup(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if len(rec.Specs()) != 0 {
		t.Error("commands ran after cancel")
	}
}

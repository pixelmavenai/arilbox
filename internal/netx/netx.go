// Package netx manages the Arilbox bridge network (SPEC §9): the Linux
// bridge with its gateway address (via netlink), IPv4 forwarding, one nftables
// table with the NAT rule, and dnsmasq for DHCP and DNS on the bridge.
//
// Everything is idempotent and left in place on daemon shutdown (running
// containers keep their network). Nothing outside the configured bridge and
// nftables table is touched.
package netx

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/vishvananda/netlink"

	"github.com/pixelmavenai/arilbox/internal/execx"
)

// Errors returned by netx.
var (
	// ErrInvalidConfig means a network setting failed validation.
	ErrInvalidConfig = errors.New("invalid network configuration")
	// ErrNotBridge means an interface with the bridge's name exists but is
	// not a bridge; Arilbox will not take it over.
	ErrNotBridge = errors.New("interface exists and is not a bridge")
)

var (
	bridgeNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,14}$`)
	tableNameRe  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
)

// Config describes the managed network.
type Config struct {
	Bridge  string       // e.g. "arilbox0"
	Gateway netip.Prefix // bridge address with prefix, e.g. 10.88.0.1/24
	Table   string       // nftables table (family ip), e.g. "arilbox"
	DataDir string       // for the dnsmasq lease file
	// ProcSys is the /proc/sys root (tests override it). Default "/proc/sys".
	ProcSys string
}

// ParseConfig validates bridge, subnet (gateway/prefix) and table.
func ParseConfig(bridge, subnet, table, dataDir string) (Config, error) {
	if !bridgeNameRe.MatchString(bridge) {
		return Config{}, fmt.Errorf("%w: bridge %q", ErrInvalidConfig, bridge)
	}
	if !tableNameRe.MatchString(table) {
		return Config{}, fmt.Errorf("%w: nftables table %q", ErrInvalidConfig, table)
	}
	gw, err := netip.ParsePrefix(subnet)
	if err != nil {
		return Config{}, fmt.Errorf("%w: subnet %q: %w", ErrInvalidConfig, subnet, err)
	}
	if !gw.Addr().Is4() || gw.Bits() < 8 || gw.Bits() > 30 {
		return Config{}, fmt.Errorf("%w: subnet %q must be IPv4 with prefix /8 to /30", ErrInvalidConfig, subnet)
	}
	if gw.Addr() == gw.Masked().Addr() || gw.Addr() == lastAddr(gw) {
		return Config{}, fmt.Errorf("%w: subnet %q: gateway must be a host address", ErrInvalidConfig, subnet)
	}
	if !filepath.IsAbs(dataDir) {
		return Config{}, fmt.Errorf("%w: data dir must be absolute", ErrInvalidConfig)
	}
	return Config{Bridge: bridge, Gateway: gw, Table: table, DataDir: filepath.Clean(dataDir), ProcSys: "/proc/sys"}, nil
}

// lastAddr returns the broadcast address of p.
func lastAddr(p netip.Prefix) netip.Addr {
	a := p.Masked().Addr().As4()
	host := uint32(1)<<(32-p.Bits()) - 1
	v := uint32(a[0])<<24 | uint32(a[1])<<16 | uint32(a[2])<<8 | uint32(a[3])
	v |= host
	return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
}

// DHCPRange returns the first and last addresses handed out: every host
// address of the subnet except the gateway's side below it.
func (c Config) DHCPRange() (first, last netip.Addr) {
	first = c.Gateway.Addr().Next()
	last = lastAddr(c.Gateway).Prev()
	if c.Gateway.Addr() == last { // gateway at the top: hand out below it
		first = c.Gateway.Masked().Addr().Next()
		last = c.Gateway.Addr().Prev()
	}
	return first, last
}

// LeaseFile is where dnsmasq keeps its DHCP leases.
func (c Config) LeaseFile() string {
	return filepath.Join(c.DataDir, "dnsmasq", c.Bridge+".leases")
}

// NftRuleset renders the complete nftables table. Loading it with `nft -f -`
// replaces the table atomically: the first line creates it if missing so the
// delete always succeeds.
func (c Config) NftRuleset() string {
	subnet := c.Gateway.Masked().String()
	return strings.Join([]string{
		"table ip " + c.Table,
		"delete table ip " + c.Table,
		"table ip " + c.Table + " {",
		"\tchain postrouting {",
		"\t\ttype nat hook postrouting priority srcnat; policy accept;",
		"\t\tip saddr " + subnet + " ip daddr != " + subnet + " masquerade",
		"\t}",
		"}",
		"",
	}, "\n")
}

// NftApplySpec loads NftRuleset.
func (c Config) NftApplySpec() execx.Spec {
	return execx.Spec{Program: execx.Nft, Args: []string{"-f", "-"}, Stdin: []byte(c.NftRuleset()), Timeout: 15 * time.Second}
}

// NftDeleteSpec removes the table (tests only; the daemon leaves it).
func (c Config) NftDeleteSpec() execx.Spec {
	return execx.Spec{Program: execx.Nft, Args: []string{"delete", "table", "ip", c.Table}, Timeout: 15 * time.Second}
}

// DnsmasqArgs returns the dnsmasq command line: foreground, no config files,
// bound only to the bridge, DHCP over the subnet, leases in DataDir.
func (c Config) DnsmasqArgs() []string {
	first, last := c.DHCPRange()
	mask := net.IP(net.CIDRMask(c.Gateway.Bits(), 32)).String()
	return []string{
		"--keep-in-foreground",
		"--conf-file=/dev/null",
		"--log-facility=-",
		"--pid-file=",
		"--user=" + DnsmasqUser,
		"--strict-order",
		"--bind-interfaces",
		"--except-interface=lo",
		"--interface=" + c.Bridge,
		"--listen-address=" + c.Gateway.Addr().String(),
		"--dhcp-range=" + first.String() + "," + last.String() + "," + mask + ",1h",
		"--dhcp-no-override",
		"--dhcp-authoritative",
		"--dhcp-leasefile=" + c.LeaseFile(),
	}
}

// DnsmasqIdentity returns the DnsmasqArgs that identify our dnsmasq for the
// bridge: a running dnsmasq with all of them is a leftover of ours.
func (c Config) DnsmasqIdentity() []string {
	return []string{
		"--keep-in-foreground",
		"--interface=" + c.Bridge,
		"--listen-address=" + c.Gateway.Addr().String(),
	}
}

// Manager applies a Config to the host.
type Manager struct {
	cfg Config
	run execx.Runner
	log *slog.Logger
}

// NewManager returns a Manager.
func NewManager(cfg Config, run execx.Runner, log *slog.Logger) *Manager {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Manager{cfg: cfg, run: run, log: log}
}

// Config returns the managed configuration.
func (m *Manager) Config() Config { return m.cfg }

// Setup creates the bridge and its address, enables IPv4 forwarding and
// loads the NAT table. Safe to call repeatedly.
func (m *Manager) Setup(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.ensureBridge(); err != nil {
		return err
	}
	if err := m.enableForwarding(); err != nil {
		return err
	}
	if _, err := m.run.Run(ctx, m.cfg.NftApplySpec()); err != nil {
		return fmt.Errorf("load nftables table %s: %w", m.cfg.Table, err)
	}
	if err := prepareLeaseDir(m.cfg.LeaseFile()); err != nil {
		return err
	}
	m.log.InfoContext(ctx, "network ready", slog.String("bridge", m.cfg.Bridge),
		slog.String("gateway", m.cfg.Gateway.String()), slog.String("nft_table", m.cfg.Table))
	return nil
}

func (m *Manager) ensureBridge() error {
	link, err := netlink.LinkByName(m.cfg.Bridge)
	var notFound netlink.LinkNotFoundError
	switch {
	case errors.As(err, &notFound):
		br := &netlink.Bridge{LinkAttrs: netlink.LinkAttrs{Name: m.cfg.Bridge}}
		if err := netlink.LinkAdd(br); err != nil {
			return fmt.Errorf("create bridge %s: %w", m.cfg.Bridge, err)
		}
		if link, err = netlink.LinkByName(m.cfg.Bridge); err != nil {
			return fmt.Errorf("find bridge %s: %w", m.cfg.Bridge, err)
		}
		m.log.Info("created bridge", slog.String("bridge", m.cfg.Bridge))
	case err != nil:
		return fmt.Errorf("find bridge %s: %w", m.cfg.Bridge, err)
	case link.Type() != "bridge":
		return fmt.Errorf("%w: %s is %s", ErrNotBridge, m.cfg.Bridge, link.Type())
	}

	addrs, err := netlink.AddrList(link, netlink.FAMILY_V4)
	if err != nil {
		return fmt.Errorf("list addresses of %s: %w", m.cfg.Bridge, err)
	}
	want := &net.IPNet{IP: net.IP(m.cfg.Gateway.Addr().AsSlice()), Mask: net.CIDRMask(m.cfg.Gateway.Bits(), 32)}
	has := false
	for _, a := range addrs {
		if a.IPNet != nil && a.IP.Equal(want.IP) && a.Mask.String() == want.Mask.String() {
			has = true
		}
	}
	if !has {
		if err := netlink.AddrAdd(link, &netlink.Addr{IPNet: want}); err != nil {
			return fmt.Errorf("add %s to %s: %w", m.cfg.Gateway, m.cfg.Bridge, err)
		}
	}
	if err := netlink.LinkSetUp(link); err != nil {
		return fmt.Errorf("bring up %s: %w", m.cfg.Bridge, err)
	}
	return nil
}

func (m *Manager) enableForwarding() error {
	path := filepath.Join(m.cfg.ProcSys, "net", "ipv4", "ip_forward")
	cur, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read ip_forward: %w", err)
	}
	if strings.TrimSpace(string(cur)) == "1" {
		return nil
	}
	if err := os.WriteFile(path, []byte("1\n"), 0o644); err != nil {
		return fmt.Errorf("enable ip_forward: %w", err)
	}
	m.log.Info("enabled IPv4 forwarding")
	return nil
}

// RunDHCP runs dnsmasq for the bridge until ctx is cancelled, restarting it
// if it exits. Call it after Setup.
func (m *Manager) RunDHCP(ctx context.Context, real *execx.Real) error {
	// A leftover dnsmasq for our bridge is ours even if, say, its lease file
	// differs; Debian's (lxcbr0) or a system dnsmasq never matches.
	return execx.NewSupervisor(real, execx.Dnsmasq, m.cfg.DnsmasqArgs(), m.log).
		IdentifyBy(m.cfg.DnsmasqIdentity()...).Run(ctx)
}

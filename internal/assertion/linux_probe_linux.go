package assertion

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// LinuxTools comes from trusted local configuration. Each binary path must
// be absolute. Commands use fixed arguments and typed target values.
type LinuxTools struct {
	NSEnter string
	IP      string
	Ping    string
}

// LinuxProbe runs fixed IPv4 probes in an enrolled Linux network namespace.
// The open descriptor keeps its identity stable if a name is reused.
type LinuxProbe struct {
	namespace *os.File
	identity  string
	tools     LinuxTools
}

func NewLinuxProbe(namespace *os.File, tools LinuxTools) (*LinuxProbe, error) {
	if namespace == nil || !filepath.IsAbs(tools.NSEnter) || !filepath.IsAbs(tools.IP) || !filepath.IsAbs(tools.Ping) {
		return nil, ErrEnrollment
	}
	fd, err := unix.FcntlInt(namespace.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, ErrEnrollment
	}
	var namespaceStat unix.Stat_t
	kind, err := unix.IoctlRetInt(fd, unix.NS_GET_NSTYPE)
	if err != nil || kind != unix.CLONE_NEWNET || unix.Fstat(fd, &namespaceStat) != nil {
		_ = unix.Close(fd)
		return nil, ErrEnrollment
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil || len(bytes.TrimSpace(boot)) == 0 {
		_ = unix.Close(fd)
		return nil, ErrEnrollment
	}
	return &LinuxProbe{namespace: os.NewFile(uintptr(fd), "probe-network-namespace"), tools: tools,
		identity: fmt.Sprintf("%s:%d:%d", bytes.TrimSpace(boot), namespaceStat.Dev, namespaceStat.Ino)}, nil
}

func (p *LinuxProbe) Identity() string { return p.identity }
func (p *LinuxProbe) Close() error     { return p.namespace.Close() }

func (p *LinuxProbe) Probe(ctx context.Context, target Target) (Presence, error) {
	if !target.valid() {
		return "", ErrProbe
	}
	switch target.Kind {
	case Reachability, Management:
		return p.reach(ctx, target.Address)
	case Route:
		return p.route(ctx, target)
	case Neighbor:
		return p.neighbor(ctx, target)
	default:
		return "", ErrProbe
	}
}

var pingSummary = regexp.MustCompile(`(?m)^1 packets transmitted, ([01]) received[, ]`)

func (p *LinuxProbe) reach(ctx context.Context, address netip.Addr) (Presence, error) {
	body, status, err := p.run(ctx, p.tools.Ping, "-n", "-4", "-q", "-c", "1", "-W", "1", address.String())
	if err != nil {
		return "", err
	}
	fields := pingSummary.FindSubmatch(body)
	if len(fields) == 2 {
		switch {
		case status == 0 && string(fields[1]) == "1":
			return Present, nil
		case status == 1 && string(fields[1]) == "0":
			return Absent, nil
		}
	}
	return "", ErrProbe
}

func (p *LinuxProbe) route(ctx context.Context, target Target) (Presence, error) {
	body, status, err := p.run(ctx, p.tools.IP, "-4", "-json", "route", "show", "table", "main", "exact", target.Prefix.String())
	if err != nil {
		return "", err
	}
	var routes []struct {
		Destination string            `json:"dst"`
		Device      string            `json:"dev"`
		Gateway     string            `json:"gateway"`
		Type        string            `json:"type"`
		Multipath   []json.RawMessage `json:"nexthops"`
	}
	if status != 0 || jsonv2.Unmarshal(body, &routes) != nil || routes == nil {
		return "", ErrProbe
	}
	present := false
	for _, route := range routes {
		if !sameRoutePrefix(route.Destination, target.Prefix) {
			return "", ErrProbe
		}
		if route.Type != "" && route.Type != "unicast" {
			continue
		}
		if len(route.Multipath) > 0 {
			return "", ErrProbe
		}
		if (target.Interface == "" || target.Interface == route.Device) &&
			(!target.Gateway.IsValid() || target.Gateway.String() == route.Gateway) {
			present = true
		}
	}
	if present {
		return Present, nil
	}
	return Absent, nil
}

func sameRoutePrefix(value string, prefix netip.Prefix) bool {
	if value == "default" {
		return prefix.Bits() == 0
	}
	if address, err := netip.ParseAddr(value); err == nil {
		return prefix.Bits() == 32 && prefix.Addr() == address
	}
	parsed, err := netip.ParsePrefix(value)
	return err == nil && parsed == prefix
}

func (p *LinuxProbe) neighbor(ctx context.Context, target Target) (Presence, error) {
	body, status, err := p.run(ctx, p.tools.IP, "-4", "-json", "neighbor", "show", "to", target.Address.String(), "dev", target.Interface)
	if err != nil {
		return "", err
	}
	var neighbors []struct {
		Destination string   `json:"dst"`
		Device      string   `json:"dev"`
		LinkAddress string   `json:"lladdr"`
		State       []string `json:"state"`
	}
	if status != 0 || jsonv2.Unmarshal(body, &neighbors) != nil || neighbors == nil || len(neighbors) > 1 {
		return "", ErrProbe
	}
	if len(neighbors) == 0 {
		return Absent, nil
	}
	entry := neighbors[0]
	if entry.Destination != target.Address.String() || (entry.Device != "" && entry.Device != target.Interface) || len(entry.State) != 1 {
		return "", ErrProbe
	}
	switch entry.State[0] {
	case "FAILED", "INCOMPLETE":
		return Absent, nil
	case "REACHABLE", "STALE", "DELAY", "PROBE", "PERMANENT":
		if address, err := net.ParseMAC(entry.LinkAddress); err == nil && len(address) == 6 {
			return Present, nil
		}
	}
	return "", ErrProbe
}

func (p *LinuxProbe) run(ctx context.Context, tool string, args ...string) ([]byte, int, error) {
	argv := append([]string{"--net=/proc/self/fd/3", "--", tool}, args...)
	cmd := exec.CommandContext(ctx, p.tools.NSEnter, argv...)
	cmd.Env = []string{"LC_ALL=C"}
	cmd.ExtraFiles = []*os.File{p.namespace}
	cmd.WaitDelay = time.Second
	var stdout, stderr probeReply
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, 0, ctx.Err()
	}
	if stdout.overflow || stderr.overflow || strings.TrimSpace(stderr.buffer.String()) != "" {
		return nil, 0, ErrProbe
	}
	if err == nil {
		return stdout.buffer.Bytes(), 0, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return stdout.buffer.Bytes(), 1, nil
	}
	return nil, 0, ErrProbe
}

type probeReply struct {
	buffer   bytes.Buffer
	overflow bool
}

func (r *probeReply) Write(data []byte) (int, error) {
	const maxReply = 256 << 10
	if len(data) > maxReply-r.buffer.Len() {
		r.overflow = true
		return 0, ErrProbe
	}
	return r.buffer.Write(data)
}

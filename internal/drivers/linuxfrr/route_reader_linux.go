package linuxfrr

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"golang.org/x/sys/unix"
)

// LocalFRRTarget is trusted lab enrollment. Prefixes bind logical route IDs to
// exact IPv4 destinations in the default routing context.
type LocalFRRTarget struct {
	Device          intent.CanonicalDevice
	Fingerprint     string
	SocketDirectory string
	DaemonDirectory string
	DaemonUID       uint32
	Prefixes        map[intent.ResourceID]netip.Prefix
}

type frrEndpoint struct {
	socket     string
	executable os.FileInfo
	uid        uint32
}

type LocalStaticRouteOpener struct {
	target      driver.Target
	fingerprint string
	mgmtd       frrEndpoint
	zebra       frrEndpoint
	prefixes    map[intent.ResourceID]netip.Prefix
	bindings    map[intent.NativeInterface]intent.InterfaceBinding
}

func NewLocalStaticRouteOpener(enrollment LocalFRRTarget) (*LocalStaticRouteOpener, error) {
	device := enrollment.Device
	if device.Driver != ID || device.ID.Kind != intent.DeviceKind || enrollment.Fingerprint == "" ||
		!filepath.IsAbs(enrollment.SocketDirectory) || !filepath.IsAbs(enrollment.DaemonDirectory) ||
		len(enrollment.Prefixes) == 0 {
		return nil, discovery.ErrInvalidEnrollment
	}
	opener := &LocalStaticRouteOpener{
		target: driver.Target{Device: device.ID, Capability: routeDiscovery}, fingerprint: enrollment.Fingerprint,
		prefixes: make(map[intent.ResourceID]netip.Prefix, len(enrollment.Prefixes)),
		bindings: make(map[intent.NativeInterface]intent.InterfaceBinding, len(device.Interfaces)),
	}
	seen := make(map[netip.Prefix]bool, len(enrollment.Prefixes))
	for id, prefix := range enrollment.Prefixes {
		if id.Workspace != device.ID.Workspace || id.Kind != intent.StaticRouteKind || !id.Name.Valid() ||
			(id.Scope != "" && !id.Scope.Valid()) || !validIPv4Prefix(prefix) || seen[prefix] {
			return nil, discovery.ErrInvalidEnrollment
		}
		seen[prefix] = true
		opener.prefixes[id] = prefix
	}
	for _, binding := range device.Interfaces {
		if _, exists := opener.bindings[binding.Native]; exists || !binding.Name.Valid() ||
			!interfaceName.MatchString(string(binding.Native)) {
			return nil, discovery.ErrInvalidEnrollment
		}
		opener.bindings[binding.Native] = binding
	}
	for name, endpoint := range map[string]*frrEndpoint{"mgmtd": &opener.mgmtd, "zebra": &opener.zebra} {
		executable, err := os.Stat(filepath.Join(enrollment.DaemonDirectory, name))
		if err != nil || !executable.Mode().IsRegular() {
			return nil, discovery.ErrInvalidEnrollment
		}
		*endpoint = frrEndpoint{
			socket: filepath.Join(enrollment.SocketDirectory, name+".vty"), executable: executable, uid: enrollment.DaemonUID,
		}
	}
	return opener, nil
}

func (o *LocalStaticRouteOpener) Target() driver.Target { return o.target }

func (o *LocalStaticRouteOpener) OpenReadOnly(ctx context.Context, target driver.Target) (discovery.ReadSession, error) {
	if target != o.target {
		return nil, discovery.ErrDenied
	}
	session, err := o.openVerifiedSession(ctx)
	if err != nil {
		return nil, err
	}
	return session, nil
}

func (o *LocalStaticRouteOpener) openVerifiedSession(ctx context.Context) (*localStaticRouteSession, error) {
	fingerprint, err := NamespaceFingerprint()
	if err != nil {
		return nil, err
	}
	if fingerprint != o.fingerprint {
		return nil, discovery.ErrIdentityMismatch
	}
	mgmtd, err := o.mgmtd.connect(ctx, fingerprint)
	if err != nil {
		return nil, err
	}
	zebra, err := o.zebra.connect(ctx, fingerprint)
	if err != nil {
		_ = mgmtd.connection.Close()
		return nil, err
	}
	session := &localStaticRouteSession{opener: o, mgmtd: mgmtd, zebra: zebra, ctx: ctx}
	session.stop = context.AfterFunc(ctx, func() { session.closeSockets() })
	return session, nil
}

type localStaticRouteSession struct {
	opener *LocalStaticRouteOpener
	mgmtd  *frrVTY
	zebra  *frrVTY
	ctx    context.Context
	stop   func() bool
}

func (s *localStaticRouteSession) Identity(ctx context.Context) (discovery.Identity, error) {
	if err := ctx.Err(); err != nil {
		return discovery.Identity{}, err
	}
	if err := s.ctx.Err(); err != nil {
		return discovery.Identity{}, err
	}
	return discovery.Identity{Fingerprint: s.opener.fingerprint, Platform: Platform, OSRelease: Release}, nil
}

func (s *localStaticRouteSession) ReadResource(ctx context.Context, id intent.ResourceID, fields []intent.ManagedField) ([]byte, error) {
	prefix, bound := s.opener.prefixes[id]
	if !bound || len(fields) == 0 {
		return nil, discovery.ErrDenied
	}
	for _, field := range fields {
		switch field {
		case "destination", "nextHop", "egress", "routingContext":
		default:
			return nil, discovery.ErrDenied
		}
	}
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	reply, empty, err := s.runningRoute(ctx, prefix, false)
	if err != nil {
		return nil, err
	}
	if empty {
		rib, status, err := s.zebra.query(ctx, "show ip route "+prefix.String()+" json")
		if err != nil {
			return nil, err
		}
		reply.State, err = routeInRIB(rib, prefix, status)
		if err != nil {
			return nil, err
		}
	}
	output, err := json.Marshal(reply)
	if err != nil {
		return nil, discovery.ErrInvalidObservation
	}
	return output, nil
}

func (s *localStaticRouteSession) runningRoute(ctx context.Context, prefix netip.Prefix, configuring bool) (routeReading, bool, error) {
	const routePath = "/frr-routing:routing/control-plane-protocols/" +
		"control-plane-protocol[type='frr-staticd:staticd'][name='staticd'][vrf='default']/" +
		"frr-staticd:staticd/route-list[prefix='%s'][src-prefix='::/0'][afi-safi='" + ipv4Unicast + "']"
	command := "show mgmt get-data " + fmt.Sprintf(routePath, prefix) + " datastore running only-config with-defaults all json"
	if configuring {
		command = "do " + command
	}
	config, status, err := s.mgmtd.query(ctx, command)
	if err != nil {
		return routeReading{}, false, err
	}
	if status != 0 {
		return routeReading{}, false, discovery.ErrReadFailed
	}
	return decodeConfiguredRoute(config, prefix, s.opener.bindings)
}

func (s *localStaticRouteSession) Close() error {
	s.stop()
	s.closeSockets()
	return nil
}

func (s *localStaticRouteSession) closeSockets() {
	_ = s.mgmtd.connection.Close()
	_ = s.zebra.connection.Close()
}

func (e frrEndpoint) connect(ctx context.Context, fingerprint string) (*frrVTY, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", e.socket)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, discovery.ErrReadFailed
	}
	socket := conn.(*net.UnixConn)
	if !e.matchesPeer(socket, fingerprint) {
		_ = socket.Close()
		return nil, discovery.ErrIdentityMismatch
	}
	vty := &frrVTY{connection: socket}
	version, status, err := vty.query(ctx, "show version")
	if err != nil || status != 0 || !strings.HasPrefix(string(version), "FRRouting 10.5.1 (") {
		_ = socket.Close()
		if err != nil {
			return nil, err
		}
		return nil, discovery.ErrIdentityMismatch
	}
	return vty, nil
}

func (e frrEndpoint) matchesPeer(connection *net.UnixConn, fingerprint string) bool {
	raw, err := connection.SyscallConn()
	if err != nil {
		return false
	}
	var credentials *unix.Ucred
	if err := raw.Control(func(fd uintptr) {
		credentials, _ = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil || credentials == nil || credentials.Uid != e.uid || credentials.Pid <= 0 {
		return false
	}
	proc := fmt.Sprintf("/proc/%d", credentials.Pid)
	executable, err := os.Stat(proc + "/exe")
	if err != nil || !os.SameFile(executable, e.executable) {
		return false
	}
	namespace, err := namespaceFingerprint(proc + "/ns/net")
	return err == nil && namespace == fingerprint
}

type frrVTY struct {
	connection net.Conn
	mu         sync.Mutex
}

func (v *frrVTY) query(ctx context.Context, command string) ([]byte, byte, error) {
	stop := context.AfterFunc(ctx, func() { _ = v.connection.Close() })
	defer stop()
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	output, status, err := v.exchange(command)
	if ctx.Err() != nil {
		return nil, 0, ctx.Err()
	}
	return output, status, err
}

func (v *frrVTY) exchange(command string) ([]byte, byte, error) {
	if _, err := io.WriteString(v.connection, command+"\x00"); err != nil {
		return nil, 0, discovery.ErrReadFailed
	}
	// FRR terminates replies with three NUL bytes followed by a status byte.
	const maxReply = 1 << 20
	reader := bufio.NewReader(io.LimitReader(v.connection, maxReply+4))
	reply, err := reader.ReadBytes(0)
	if len(reply) > maxReply+1 {
		_ = v.connection.Close()
		return nil, 0, discovery.ErrInvalidObservation
	}
	var trailer [3]byte
	if err != nil {
		_ = v.connection.Close()
		return nil, 0, discovery.ErrReadFailed
	}
	if _, err := io.ReadFull(reader, trailer[:]); err != nil {
		_ = v.connection.Close()
		return nil, 0, discovery.ErrReadFailed
	}
	if trailer[0] != 0 || trailer[1] != 0 {
		_ = v.connection.Close()
		return nil, 0, discovery.ErrInvalidObservation
	}
	return reply[:len(reply)-1], trailer[2], nil
}

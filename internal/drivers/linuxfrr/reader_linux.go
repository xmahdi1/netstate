package linuxfrr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"golang.org/x/sys/unix"
)

// LocalInterfaceOpener binds one inventory target to the enrolled Linux
// network namespace and a trusted absolute ip executable path.
type LocalInterfaceOpener struct {
	target      driver.Target
	fingerprint string
	ipPath      string
	bindings    map[intent.ResourceID]intent.NativeInterface
}

func NewLocalInterfaceOpener(device intent.CanonicalDevice, fingerprint, ipPath string) (*LocalInterfaceOpener, error) {
	if device.Driver != ID || device.ID.Kind != intent.DeviceKind || fingerprint == "" || !filepath.IsAbs(ipPath) {
		return nil, discovery.ErrInvalidEnrollment
	}
	bindings := make(map[intent.ResourceID]intent.NativeInterface, len(device.Interfaces))
	for _, binding := range device.Interfaces {
		resource := intent.ResourceID{Workspace: device.ID.Workspace, ResourceRef: intent.ResourceRef{
			Kind: intent.InterfaceKind, Scope: device.ID.Scope, Name: binding.Name,
		}}
		if _, exists := bindings[resource]; exists {
			return nil, discovery.ErrInvalidEnrollment
		}
		bindings[resource] = binding.Native
	}
	return &LocalInterfaceOpener{
		target:      driver.Target{Device: device.ID, Capability: interfaceDiscovery},
		fingerprint: fingerprint, ipPath: ipPath, bindings: bindings,
	}, nil
}

func (o *LocalInterfaceOpener) Target() driver.Target { return o.target }

// NamespaceFingerprint identifies the current network namespace for enrollment.
// The Linux boot ID prevents reuse across boots.
func NamespaceFingerprint() (string, error) {
	return namespaceFingerprint("/proc/thread-self/ns/net")
}

func namespaceFingerprint(path string) (string, error) {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", discovery.ErrReadFailed
	}
	var namespace unix.Stat_t
	if err := unix.Stat(path, &namespace); err != nil {
		return "", discovery.ErrReadFailed
	}
	return fmt.Sprintf("%s:%d:%d", strings.TrimSpace(string(boot)), namespace.Dev, namespace.Ino), nil
}

func (o *LocalInterfaceOpener) OpenReadOnly(ctx context.Context, target driver.Target) (discovery.ReadSession, error) {
	if target != o.target {
		return nil, discovery.ErrDenied
	}
	if err := o.checkRelease(ctx); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	return &localInterfaceSession{opener: o, ctx: ctx, cancel: cancel}, nil
}

func (o *LocalInterfaceOpener) checkRelease(ctx context.Context) error {
	version, err := o.read(ctx, "-Version")
	if err != nil {
		return err
	}
	var kernel unix.Utsname
	if err := unix.Uname(&kernel); err != nil {
		return discovery.ErrReadFailed
	}
	tool, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(string(version)), "ip utility, iproute2-"), ",")
	release := driver.OSRelease(unix.ByteSliceToString(kernel.Release[:]) + "+iproute2-" + tool)
	if release != interfaceRelease {
		return discovery.ErrIdentityMismatch
	}
	return nil
}

func (o *LocalInterfaceOpener) read(ctx context.Context, args ...string) ([]byte, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	fingerprint, err := NamespaceFingerprint()
	if err != nil {
		return nil, err
	}
	if fingerprint != o.fingerprint {
		return nil, discovery.ErrIdentityMismatch
	}
	cmd := exec.CommandContext(ctx, o.ipPath, args...)
	cmd.Env = []string{"LC_ALL=C"}
	var output limitedReply
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, discovery.ErrInvalidObservation) {
			return nil, discovery.ErrInvalidObservation
		}
		return nil, discovery.ErrReadFailed
	}
	return output.buffer.Bytes(), nil
}

type localInterfaceSession struct {
	opener *LocalInterfaceOpener
	ctx    context.Context
	cancel context.CancelFunc
}

func (s *localInterfaceSession) Identity(ctx context.Context) (discovery.Identity, error) {
	if err := ctx.Err(); err != nil {
		return discovery.Identity{}, err
	}
	if err := s.ctx.Err(); err != nil {
		return discovery.Identity{}, err
	}
	return discovery.Identity{Fingerprint: s.opener.fingerprint, Platform: interfacePlatform, OSRelease: interfaceRelease}, nil
}

func (s *localInterfaceSession) ReadResource(ctx context.Context, id intent.ResourceID, fields []intent.ManagedField) ([]byte, error) {
	binding, exists := s.opener.bindings[id]
	if !exists || !interfaceName.MatchString(string(binding)) {
		return nil, discovery.ErrDenied
	}
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	object := "link"
	if slices.Contains(fields, "ipv4") {
		object = "address"
	}
	data, err := s.opener.read(ctx, "-json", object, "show", "dev", string(binding))
	if err != nil {
		return nil, err
	}
	record, err := decodeInterface(data)
	if err != nil || record.Name != string(binding) {
		return nil, discovery.ErrInvalidObservation
	}
	return data, nil
}

func (s *localInterfaceSession) Close() error {
	s.cancel()
	return nil
}

type limitedReply struct{ buffer bytes.Buffer }

func (r *limitedReply) Write(data []byte) (int, error) {
	const maxReply = 1 << 20
	if len(data) > maxReply-r.buffer.Len() {
		return 0, discovery.ErrInvalidObservation
	}
	return r.buffer.Write(data)
}

package mixedlab

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/drivers/linuxfrr"
	"github.com/xmahdi1/netstate/internal/drivers/srlinux"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/preflight"
	"github.com/xmahdi1/netstate/internal/transport"
)

const (
	mixedOperator = "isolated-lab-operator"
	// Native gNMI reads of both interfaces use several RPCs in the emulated guest.
	mixedRPCDeadline = 45 * time.Second
)

var srlManagement = netip.MustParseAddrPort("198.18.0.1:57400")

type labWriter interface {
	driver.Planner
	driver.Executor
	Target() driver.Target
}

type labDriver struct {
	driver.Driver
	driver.Renderer
	driver.Observer
	driver.Executor
	apply driver.Capability
}

func (d labDriver) Capabilities() driver.Capabilities {
	caps := d.Driver.Capabilities()
	caps.Entries = append(caps.Entries, d.apply)
	return caps
}

type labTarget struct {
	field       planner.Field
	fingerprint string
	read        driver.Target
	scope       []intent.ManagedResourceFields
	reader      *discovery.Service
	writer      labWriter
}

type mixedLab struct {
	directory string
	desired   intent.CanonicalWorkspace
	registry  driver.Registry
	targets   map[intent.ResourceID]*labTarget
}

func openMixedLab(t *testing.T) *mixedLab {
	t.Helper()
	current, err := os.Stat("/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	namespace, err := os.Stat("/run/netns/mixed-linux")
	if err != nil || !os.SameFile(current, namespace) {
		t.Fatal("run only in the mixed-linux namespace of the isolated guest")
	}
	initial, err := os.Stat("/proc/1/ns/net")
	if err != nil || os.SameFile(current, initial) {
		t.Fatal("run only in a separate guest network namespace")
	}
	desired, err := intent.LoadCanonicalWorkspace("/lab/intent/scoped-apply.yaml")
	if err != nil || len(desired.Devices) != 2 || len(desired.Management.Ownership) != 2 {
		t.Fatalf("mixed lab scope: %v", err)
	}
	lab := &mixedLab{directory: "/lab", desired: desired, targets: make(map[intent.ResourceID]*labTarget)}
	var qualified []driver.Driver
	for _, device := range desired.Devices {
		var scope intent.ManagedResourceFields
		for _, current := range desired.Management.Ownership {
			if current.Device == device.ID {
				scope = current
			}
		}
		if scope.Resource.Name != "transit" || len(scope.Fields) != 1 || scope.Fields[0] != "adminState" {
			t.Fatalf("unexpected scope for %s", device.ID.Name)
		}
		factory, target := lab.enroll(t, device, scope)
		qualified = append(qualified, factory)
		lab.targets[device.ID] = target
	}
	lab.registry, err = driver.NewRegistry(qualified...)
	if err != nil {
		t.Fatal(err)
	}
	return lab
}

func (l *mixedLab) enroll(t *testing.T, device intent.CanonicalDevice, writeScope intent.ManagedResourceFields) (driver.Driver, *labTarget) {
	t.Helper()
	target := &labTarget{field: planner.Field{Device: device.ID, Resource: writeScope.Resource, Name: "adminState"}}
	lan := writeScope.Resource
	lan.Name = "lan"
	target.scope = []intent.ManagedResourceFields{
		{Device: device.ID, Resource: writeScope.Resource, Fields: []intent.ManagedField{"adminState", "ipv4"}},
		{Device: device.ID, Resource: lan, Fields: []intent.ManagedField{"adminState", "ipv4"}},
	}
	var opener discovery.Opener
	var factory driver.Driver
	switch device.Driver {
	case linuxfrr.ID:
		fingerprint, err := linuxfrr.NamespaceFingerprint()
		if err != nil {
			t.Fatal(err)
		}
		local, err := linuxfrr.NewLocalInterfaceOpener(device, fingerprint, "/lab/ip")
		if err != nil {
			t.Fatal(err)
		}
		writer, err := linuxfrr.NewLocalInterfaceWriter(t.Context(), local, []intent.ManagedResourceFields{writeScope},
			func(ctx context.Context, _ driver.WritePrecondition) error { return l.checkManagement(ctx) })
		if err != nil {
			t.Fatal(err)
		}
		opener, target.read, target.writer, target.fingerprint = local, local.Target(), writer, fingerprint
		factory = linuxfrr.Driver{}
	case srlinux.ID:
		verifier, read, write := l.transport(t, device.ID)
		device.CredentialRef = read.CredentialRef
		remote, err := srlinux.NewInterfaceOpener(device, verifier, read)
		if err != nil {
			t.Fatal(err)
		}
		writer, err := srlinux.NewInterfaceWriter(remote, write, []intent.ManagedResourceFields{writeScope}, true)
		if err != nil {
			t.Fatal(err)
		}
		opener, target.read, target.writer, target.fingerprint = remote, writer.Target(), writer, read.Fingerprint
		target.read.Capability.Operation = driver.OperationDiscover
		factory = srlinux.Driver{}
	default:
		t.Fatalf("unexpected lab driver %s", device.Driver)
	}
	wrapper := labDriver{Driver: factory, Renderer: factory.(driver.Renderer), Observer: factory.(driver.Observer), Executor: target.writer,
		apply: driver.Capability{CapabilityRequest: target.writer.Target().Capability,
			Evidence: driver.EvidenceLab, EvidenceRef: "labs/mixed/README.md"}}
	registry, err := driver.NewRegistry(wrapper)
	if err != nil {
		t.Fatal(err)
	}
	target.reader, err = discovery.New(registry, []intent.CanonicalDevice{device}, []discovery.Enrollment{{
		Target: target.read, Fingerprint: target.fingerprint, Scope: target.scope,
	}}, opener, mixedRPCDeadline)
	if err != nil {
		t.Fatal(err)
	}
	return wrapper, target
}

type mixedSecrets map[intent.CredentialRef]transport.Secret

func (m mixedSecrets) Resolve(_ context.Context, ref intent.CredentialRef) (transport.Secret, error) {
	value, ok := m[ref]
	if !ok {
		return transport.Secret{}, transport.ErrUnauthorized
	}
	return value, nil
}

func (l *mixedLab) transport(t *testing.T, device intent.ResourceID) (*transport.Verifier, transport.GNMIAuthentication, transport.GNMIWriteAuthentication) {
	t.Helper()
	readFile := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(l.directory, name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	certificate := readFile("server.pem")
	root := x509.NewCertPool()
	block, _ := pem.Decode(certificate)
	if block == nil || !root.AppendCertsFromPEM(certificate) {
		t.Fatal("expected the isolated server certificate")
	}
	read := transport.GNMIAuthentication{User: "netstate-read", CredentialRef: "secret://lab/srlinux",
		Fingerprint: fmt.Sprintf("sha256:%x", sha256.Sum256(block.Bytes))}
	write := transport.GNMIWriteAuthentication{ReadAccount: read, User: "netstate-write", CredentialRef: "secret://lab/srlinux-write"}
	secrets := mixedSecrets{read.CredentialRef: transport.NewSecret(strings.TrimSpace(string(readFile("reader.pass")))),
		write.CredentialRef: transport.NewSecret(strings.TrimSpace(string(readFile("writer.pass"))))}
	verifier, err := transport.NewVerifier(nil, []transport.TLSEnrollment{{
		Endpoint: transport.Endpoint{Device: device, Address: srlManagement}, ServerName: "srl-test", Roots: root,
	}}, secrets, mixedRPCDeadline)
	if err != nil {
		t.Fatal(err)
	}
	return verifier, read, write
}

func (l *mixedLab) checkManagement(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, "/lab/ip", "-json", "route", "get", srlManagement.Addr().String())
	out, err := cmd.Output()
	var routes []struct {
		Device string `json:"dev"`
	}
	if err != nil || json.Unmarshal(out, &routes) != nil || len(routes) != 1 || routes[0].Device != "client0" {
		return preflight.ErrUnsafe
	}
	return nil
}

func (l *mixedLab) Authorize(ctx context.Context, req preflight.Authorization) error {
	target := l.targets[req.Field.Device]
	if target == nil || req.Field != target.field || req.Kind != driver.ChangeUpdate || req.Capability != target.writer.Target().Capability ||
		req.Actor != mixedOperator || req.ApprovedBy != mixedOperator || (req.Action != preflight.ApproveAction && req.Action != preflight.ApplyAction) {
		return preflight.ErrAuthorization
	}
	return ctx.Err()
}

func (l *mixedLab) CheckWrite(ctx context.Context, req preflight.WriteCheck) (preflight.WriteEvidence, error) {
	target := l.targets[req.Target.Device]
	if target == nil || req.Field != target.field || req.Target != target.writer.Target() || req.Fingerprint != target.fingerprint {
		return preflight.WriteEvidence{}, preflight.ErrIdentity
	}
	if err := l.checkManagement(ctx); err != nil {
		return preflight.WriteEvidence{}, err
	}
	return preflight.WriteEvidence{Target: req.Target, Fingerprint: req.Fingerprint,
		ManagementImpact: planner.ManagementPathUnaffected, RecoveryReady: true}, nil
}

func (l *mixedLab) Discover(ctx context.Context, req driver.ObservationRequest) (driver.Observation, error) {
	target := l.targets[req.Target.Device]
	if target == nil {
		return driver.Observation{}, discovery.ErrDenied
	}
	return target.reader.Discover(ctx, req)
}

func (l *mixedLab) CheckStep(ctx context.Context, step driver.WritePrecondition) error {
	target := l.targets[step.Request.Target.Device]
	if target == nil || step.Request.Operation.Resource != target.field.Resource || step.Field != target.field.Name {
		return preflight.ErrUnsafe
	}
	if _, err := l.CheckWrite(ctx, preflight.WriteCheck{Target: step.Request.Target, Field: target.field, Fingerprint: step.Fingerprint}); err != nil {
		return err
	}
	if local, ok := target.writer.(*linuxfrr.LocalInterfaceWriter); ok {
		return local.CheckStep(ctx, step)
	}
	observation, err := l.Discover(ctx, driver.ObservationRequest{Target: target.read, Scope: []intent.ManagedResourceFields{{
		Device: target.field.Device, Resource: target.field.Resource, Fields: []intent.ManagedField{target.field.Name},
	}}})
	if err != nil || !observation.Complete || len(observation.Fields) != 1 {
		return errors.Join(preflight.ErrObservation, err)
	}
	value, known := planner.KnownValue(target.field, observation.Fields[0])
	if !known || !bytes.Equal(value, step.Baseline) {
		return preflight.ErrObservation
	}
	return nil
}

func (l *mixedLab) Execute(ctx context.Context, req driver.OperationRequest) (driver.MutationResult, error) {
	target := l.targets[req.Target.Device]
	if target == nil || req.Operation.Resource != target.field.Resource {
		return driver.MutationResult{Outcome: driver.OutcomeNotApplied}, preflight.ErrAuthorization
	}
	return target.writer.Execute(ctx, req)
}

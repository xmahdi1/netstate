package linuxfrr

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
)

func TestFRRStaticRouteWriteContract(t *testing.T) {
	writer, err := NewLocalStaticRouteWriter(&LocalStaticRouteOpener{
		target: routeRequest(staticRouteID).Target, prefixes: map[intent.ResourceID]netip.Prefix{staticRouteID: staticRoutePrefix},
		bindings: map[intent.NativeInterface]intent.InterfaceBinding{"transit": staticRouteBinding},
	}, []intent.ResourceID{staticRouteID})
	if err != nil {
		t.Fatal(err)
	}
	hop := staticRouteHop{Gateway: netip.MustParseAddr("203.0.113.2"), Egress: staticRouteBinding}
	for _, test := range []struct {
		kind          driver.ChangeKind
		before, after *staticRouteHop
	}{
		{driver.ChangeCreate, nil, &hop},
		{driver.ChangeUpdate, &hop, &staticRouteHop{Gateway: netip.MustParseAddr("203.0.113.6"), Egress: staticRouteBinding}},
		{driver.ChangeDelete, &hop, nil},
	} {
		op := planTestRoute(t, writer, staticRouteID, staticRoutePrefix, test.kind, test.before, test.after)
		parsed, err := writer.parse(op)
		if err != nil || parsed.kind() != test.kind {
			t.Fatalf("plan for %s: %+v, %v", test.kind, parsed, err)
		}
	}
	for _, invalid := range []struct {
		resource intent.ResourceID
		kind     string
		payload  string
		want     error
	}{
		{intent.ResourceID{}, changeFRRRoute, "{}", discovery.ErrDenied},
		{staticRouteID, "configure-terminal", "{}", driver.ErrUnsupportedFeature},
		{staticRouteID, changeFRRRoute, "{\"prefix\":\"198.51.100.0/24\",\"after\":{\"gateway\":\"203.0.113.2\",\"egress\":{\"name\":\"uplink\",\"native\":\"transit\\nend\"}}}", driver.ErrUnsupportedFeature},
		{staticRouteID, changeFRRRoute, "{\"prefix\":\"198.51.101.0/24\",\"after\":{\"gateway\":\"203.0.113.2\",\"egress\":{\"name\":\"uplink\",\"native\":\"transit\"}}}", driver.ErrUnsupportedFeature},
		{staticRouteID, changeFRRRoute, "{\"prefix\":\"198.51.100.0/24\",\"vrf\":\"other\"}", driver.ErrUnsupportedFeature},
	} {
		request := driver.OperationRequest{Target: writer.Target(),
			Operation: driver.NativeOperation{Resource: invalid.resource, Kind: invalid.kind, Payload: json.RawMessage(invalid.payload)}}
		result, err := writer.Execute(t.Context(), request)
		if !errors.Is(err, invalid.want) || result.Outcome != driver.OutcomeNotApplied {
			t.Fatalf("invalid operation returned %+v, %v", result, err)
		}
	}
}

func TestFRRStaticRouteWriteRejectsUnconfirmedNativeReply(t *testing.T) {
	for _, test := range []struct {
		name      string
		status    byte
		message   string
		readback  string
		want      driver.MutationOutcome
		loseReply bool
	}{
		{"verified", 0, "", configuredRoute, driver.OutcomeApplied, false},
		{"rejected", 1, "% route rejected", "{}", driver.OutcomeNotApplied, false},
		{"unexpected warning", 0, "% pending", configuredRoute, driver.OutcomeUnknown, false},
		{"lost reply", 0, "", "", driver.OutcomeUnknown, true},
		{"success without readback", 0, "", "{}", driver.OutcomeUnknown, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			client, server := net.Pipe()
			defer client.Close()
			defer server.Close()
			done := make(chan error, 1)
			go func() {
				defer server.Close()
				buffer := bufio.NewReader(server)
				command, err := buffer.ReadString(0)
				if err != nil || command != "ip route 198.51.100.0/24 203.0.113.2 transit\x00" {
					done <- errors.New("unexpected route request")
					return
				}
				if test.loseReply {
					done <- nil
					return
				}
				if _, err := server.Write(append([]byte(test.message), 0, 0, 0, test.status)); err != nil {
					done <- err
					return
				}
				if line, err := buffer.ReadString(0); err != nil || !strings.HasPrefix(line, "do show mgmt get-data ") {
					done <- errors.New("expected an exact route readback")
					return
				}
				_, err = io.WriteString(server, test.readback+"\x00\x00\x00\x00")
				done <- err
			}()
			session := &localStaticRouteSession{mgmtd: &frrVTY{connection: client}, opener: &LocalStaticRouteOpener{
				bindings: map[intent.NativeInterface]intent.InterfaceBinding{"transit": staticRouteBinding},
			}}
			hop := staticRouteHop{Gateway: netip.MustParseAddr("203.0.113.2"), Egress: staticRouteBinding}
			store, err := state.Open(ctx, filepath.Join(t.TempDir(), "state"), staticRouteID.Workspace)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			request := driver.OperationRequest{Target: driver.Target{Device: interfaceDevice, Capability: routeApply},
				Operation: driver.NativeOperation{Resource: staticRouteID, Kind: changeFRRRoute, Payload: json.RawMessage("{}")}}
			var wantErr error
			if test.want != driver.OutcomeApplied {
				wantErr = ErrRouteWrite
			}
			journalTestRoute(t, store, func(context.Context, driver.OperationRequest) (driver.MutationResult, error) {
				return applyFRRRoute(ctx, session, staticRoutePrefix, nil, &hop)
			}, request, wantErr, routeStatus(test.want))
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestFRRStaticRouteApplyLab(t *testing.T) {
	socketDir := os.Getenv("NETSTATE_FRR_APPLY_SOCKET_DIR")
	if socketDir == "" {
		t.Skip("run with the isolated open lab apply mode")
	}
	namespace, err := os.Readlink("/proc/thread-self/ns/net")
	if outer := os.Getenv("NETSTATE_FRR_APPLY_OUTER_NET"); err != nil || outer == "" || outer == namespace || socketDir != "/run/frr/router-a" {
		t.Fatalf("expected a disposable FRRouting router: %v", err)
	}
	daemon, err := exec.LookPath("mgmtd")
	if err != nil {
		t.Fatal(err)
	}
	frr, err := user.Lookup("frr")
	if err != nil {
		t.Fatal(err)
	}
	uid, err := strconv.ParseUint(frr.Uid, 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	fingerprint, err := NamespaceFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	resource := staticRouteID
	resource.Name = "write-fixture"
	prefix := netip.MustParsePrefix("198.51.102.0/24")
	target := LocalFRRTarget{
		Device:      intent.CanonicalDevice{ID: interfaceDevice, Driver: ID, Interfaces: []intent.InterfaceBinding{staticRouteBinding}},
		Fingerprint: fingerprint, SocketDirectory: socketDir, DaemonDirectory: filepath.Dir(daemon), DaemonUID: uint32(uid),
		Prefixes: map[intent.ResourceID]netip.Prefix{resource: prefix, staticRouteID: staticRoutePrefix},
	}
	opener, err := NewLocalStaticRouteOpener(target)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := NewLocalStaticRouteWriter(opener, []intent.ResourceID{resource})
	if err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(t.Context(), filepath.Join(t.TempDir(), "state"), resource.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	first := staticRouteHop{Gateway: netip.MustParseAddr("203.0.113.2"), Egress: staticRouteBinding}
	second := staticRouteHop{Gateway: netip.MustParseAddr("203.0.113.6"), Egress: staticRouteBinding}
	assertRoute := func(hop *staticRouteHop) {
		t.Helper()
		config := nativeRead(t, "vtysh", "--vty_socket", socketDir, "-c", "show running-config")
		if !strings.Contains(config, "ip route 198.51.100.0/24 203.0.113.2 transit\n") {
			t.Fatal("unrelated route changed")
		}
		if hop == nil {
			if strings.Contains(config, "ip route "+prefix.String()+" ") {
				t.Fatal("netstate route still present in running config")
			}
		} else if !strings.Contains(config, "ip route "+prefix.String()+" "+hop.Gateway.String()+" transit\n") ||
			strings.Count(config, "ip route "+prefix.String()+" ") != 1 {
			t.Fatalf("running config lacks route via %s", hop.Gateway)
		}
		deadline := time.Now().Add(4 * time.Second)
		for {
			data := nativeRead(t, "ip", "-4", "-json", "route", "show", "exact", prefix.String())
			var routes []struct {
				Gateway   string            `json:"gateway"`
				Device    string            `json:"dev"`
				Multipath []json.RawMessage `json:"nexthops"`
			}
			if err := json.Unmarshal([]byte(data), &routes); err != nil {
				t.Fatal(err)
			}
			if (hop == nil && len(routes) == 0) || (hop != nil && len(routes) == 1 &&
				routes[0].Gateway == hop.Gateway.String() && routes[0].Device == "transit" && len(routes[0].Multipath) == 0) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("unexpected kernel route: %s", data)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	assertRoute(nil)
	create := planTestRoute(t, writer, resource, prefix, driver.ChangeCreate, nil, &first)
	journalTestRoute(t, store, writer.Execute, create, nil, state.OperationApplied)
	assertRoute(&first)
	journalTestRoute(t, store, writer.Execute, create, ErrRouteChanged, state.OperationNotApplied)
	assertRoute(&first)

	update := planTestRoute(t, writer, resource, prefix, driver.ChangeUpdate, &first, &second)
	journalTestRoute(t, store, writer.Execute, update, nil, state.OperationApplied)
	assertRoute(&second)

	target.DaemonUID++
	wrongPeer, err := NewLocalStaticRouteOpener(target)
	if err != nil {
		t.Fatal(err)
	}
	untrusted, err := NewLocalStaticRouteWriter(wrongPeer, []intent.ResourceID{resource})
	if err != nil {
		t.Fatal(err)
	}
	remove := planTestRoute(t, writer, resource, prefix, driver.ChangeDelete, &second, nil)
	journalTestRoute(t, store, untrusted.Execute, remove, discovery.ErrIdentityMismatch, state.OperationNotApplied)
	assertRoute(&second)
	journalTestRoute(t, store, writer.Execute, remove, nil, state.OperationApplied)
	assertRoute(nil)
}

func planTestRoute(t *testing.T, writer *LocalStaticRouteWriter, resource intent.ResourceID, prefix netip.Prefix, kind driver.ChangeKind,
	before, after *staticRouteHop) driver.OperationRequest {
	t.Helper()
	fields := func(hop *staticRouteHop) []driver.ObservedField {
		value := routeReading{State: intent.ObservationAbsent, Prefix: prefix}
		if hop != nil {
			value.State, value.Gateway, value.Egress = intent.ObservationPresent, hop.Gateway, &hop.Egress
		}
		var result []driver.ObservedField
		for _, name := range routeFields {
			field, err := value.field(writer.Target().Device, resource, name)
			if err != nil {
				t.Fatal(err)
			}
			result = append(result, field)
		}
		return result
	}
	ops, err := writer.Plan(t.Context(), driver.PlanRequest{Target: writer.Target(), Resource: resource, Change: kind,
		Before: fields(before), After: fields(after)})
	if err != nil || len(ops) != 1 {
		t.Fatalf("route plan %s: %+v, %v", kind, ops, err)
	}
	return driver.OperationRequest{Target: writer.Target(), Operation: ops[0]}
}

func journalTestRoute(t *testing.T, store *state.Store, write func(context.Context, driver.OperationRequest) (driver.MutationResult, error), request driver.OperationRequest,
	wantErr error, want state.OperationStatus) {
	t.Helper()
	// The disposable lab authorizes the full route fixture above. Production
	// approval and scheduling of all fields together belongs to caller integration.
	ctx := t.Context()
	digest := sha256.Sum256(request.Operation.Payload)
	if err := store.Update(ctx, func(w *state.Write) error {
		return w.RecordPlan(state.Plan{Digest: digest, CreatedAt: time.Now()})
	}); err != nil && !errors.Is(err, state.ErrConflict) {
		t.Fatal(err)
	}
	run, err := store.BeginExecution(ctx, digest)
	if err != nil {
		t.Fatal(err)
	}
	if err := run.Prepare(ctx, []state.OperationIntent{{
		Device: request.Target.Device, Resource: request.Operation.Resource, Digest: digest,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := run.StartOperation(ctx, 0, digest); err != nil {
		t.Fatal(err)
	}
	result, observed := write(ctx, request)
	status := routeStatus(result.Outcome)
	if err := run.RecordOutcome(ctx, 0, status); err != nil {
		t.Fatal(err)
	}
	if status != want || !errors.Is(observed, wantErr) {
		t.Fatalf("route operation recorded %s, error %v, want %s and %v", status, observed, want, wantErr)
	}
	if status == state.OperationUnknown || status == state.OperationPartial {
		if err := run.Interrupt(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := store.BeginExecution(ctx, digest); !errors.Is(err, state.ErrExecutionLocked) {
			t.Fatalf("uncertain operation allowed another run: %v", err)
		}
	} else {
		if err := run.Finish(ctx); err != nil {
			t.Fatal(err)
		}
	}
	journal, err := store.ExecutionJournal(ctx, run.ID())
	if err != nil || len(journal.Operations) != 1 || journal.Operations[0].Status != want {
		t.Fatalf("unexpected route journal: %+v, %v", journal, err)
	}
}

func routeStatus(outcome driver.MutationOutcome) state.OperationStatus {
	switch outcome {
	case driver.OutcomeApplied:
		return state.OperationApplied
	case driver.OutcomeNotApplied:
		return state.OperationNotApplied
	case driver.OutcomePartial:
		return state.OperationPartial
	default:
		return state.OperationUnknown
	}
}

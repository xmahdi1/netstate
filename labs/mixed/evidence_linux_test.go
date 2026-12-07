package mixedlab

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/assertion"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/state"
)

type mixedEvidence struct {
	InitialChanges           int                                   `json:"initialChanges"`
	Journal                  map[intent.Name]state.OperationStatus `json:"journal"`
	UnmanagedFieldsPreserved int                                   `json:"unmanagedFieldsPreserved"`
	Before                   map[intent.Name]probeEvidence         `json:"before"`
	After                    map[intent.Name]probeEvidence         `json:"after"`
	RemainingChanges         int                                   `json:"remainingChanges"`
	RemainingBlockers        int                                   `json:"remainingBlockers"`
}

type probeEvidence struct {
	Status   assertion.Status   `json:"status"`
	Presence assertion.Presence `json:"presence"`
}

func writeMixedEvidence(t *testing.T, path string, evidence mixedEvidence) {
	t.Helper()
	data, err := json.MarshalIndent(evidence, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	t.Logf("mixed apply results\n%s", data)
}

func (l *mixedLab) capture(t *testing.T, store *state.Store, keys state.SnapshotKeyProvider, adopt bool) ([]int64, map[planner.Field]string) {
	t.Helper()
	ctx := t.Context()
	var ids []int64
	unmanaged := make(map[planner.Field]string)
	for _, device := range l.desired.Devices {
		target := l.targets[device.ID]
		observation, err := l.Discover(ctx, driver.ObservationRequest{Target: target.read, Scope: target.scope})
		if err != nil || !observation.Complete || len(observation.Fields) != 4 {
			t.Fatalf("incomplete %s observation: %+v, %v", device.ID.Name, observation.Fields, err)
		}
		for _, observed := range observation.Fields {
			field := planner.Field{Device: device.ID, Resource: observed.Resource, Name: observed.Field}
			value, known := planner.KnownValue(field, observed)
			if !known || value == nil {
				t.Fatalf("unknown %s %s.%s", field.Device.Name, field.Resource.Name, field.Name)
			}
			if field != target.field {
				unmanaged[field] = string(value)
			}
		}
		id, err := store.SaveDiscoveredObservation(ctx, observation, keys)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		if adopt {
			plan, err := store.ProposeAdoption(ctx, id, []intent.ManagedResourceFields{{
				Device: device.ID, Resource: target.field.Resource, Fields: []intent.ManagedField{target.field.Name},
			}}, keys)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Adopt(ctx, plan, state.AdoptionApproval{PlanDigest: plan.Digest,
				ApprovedAt: time.Now().UTC(), ApprovedBy: mixedOperator}, keys); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(unmanaged) != 6 {
		t.Fatalf("expected six independent fields, read %d", len(unmanaged))
	}
	return ids, unmanaged
}

func (l *mixedLab) planTargets(t *testing.T, store *state.Store, ids []int64) []planner.PlanTarget {
	t.Helper()
	var targets []planner.PlanTarget
	for i, device := range l.desired.Devices {
		snapshot, err := store.Snapshot(t.Context(), ids[i])
		if err != nil || snapshot.Device != device.ID {
			t.Fatalf("snapshot for %s: %v", device.ID.Name, err)
		}
		profile, err := json.Marshal(l.targets[device.ID].writer.Target().Capability)
		if err != nil {
			t.Fatal(err)
		}
		targets = append(targets, planner.PlanTarget{Device: device.ID, Driver: device.Driver,
			DriverDigest: sha256.Sum256([]byte(device.Driver)), CapabilityDigest: sha256.Sum256(profile),
			Snapshots: []planner.PlanSnapshot{planner.SnapshotBinding(ids[i], snapshot)}})
	}
	return targets
}

func (l *mixedLab) traffic(t *testing.T, forwarding bool) map[intent.Name]probeEvidence {
	t.Helper()
	tools := assertion.LinuxTools{NSEnter: "/lab/nsenter", IP: "/lab/ip", Ping: "/lab/ping"}
	clientA := assertion.Target{Kind: assertion.Reachability, Address: netip.MustParseAddr("198.51.100.10")}
	clientB := assertion.Target{Kind: assertion.Reachability, Address: netip.MustParseAddr("192.0.2.10")}
	localA := assertion.Target{Kind: assertion.Reachability, Address: netip.MustParseAddr("198.51.100.1")}
	localB := assertion.Target{Kind: assertion.Reachability, Address: netip.MustParseAddr("192.0.2.1")}
	management := assertion.Target{Kind: assertion.Management, Address: srlManagement.Addr()}
	entries := []assertion.Enrollment{
		{Source: "mixed-a", Targets: []assertion.Target{clientA, clientB, localA}},
		{Source: "mixed-b", Targets: []assertion.Target{clientB, clientA, localB}},
		{Source: "mixed-linux", Targets: []assertion.Target{management}},
	}
	for i := range entries {
		file, err := os.Open("/run/netns/" + string(entries[i].Source))
		if err != nil {
			t.Fatal(err)
		}
		probe, err := assertion.NewLinuxProbe(file, tools)
		_ = file.Close()
		if err != nil {
			t.Fatal(err)
		}
		defer probe.Close()
		entries[i].Prober = probe
	}
	engine, err := assertion.New(entries, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	targets := []assertion.Assertion{
		{Name: "linux-gateway", Request: assertion.Request{Source: "mixed-a", Target: localA}, Expect: assertion.Present},
		{Name: "srlinux-gateway", Request: assertion.Request{Source: "mixed-b", Target: localB}, Expect: assertion.Present},
		{Name: "management-link", Request: assertion.Request{Source: "mixed-linux", Target: management}, Expect: assertion.Present},
		{Name: "linux-to-srlinux", Request: assertion.Request{Source: "mixed-a", Target: clientB}, Expect: assertion.Present},
		{Name: "srlinux-to-linux", Request: assertion.Request{Source: "mixed-b", Target: clientA}, Expect: assertion.Present},
	}
	if !forwarding {
		targets[3].Expect = assertion.Absent
		targets[3].Controls = &assertion.Controls{SourceDestination: localA.Address, DestinationSource: "mixed-b"}
		targets[4].Expect = assertion.Absent
		targets[4].Controls = &assertion.Controls{SourceDestination: localB.Address, DestinationSource: "mixed-a"}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	for {
		report := engine.Verify(ctx, targets)
		if report.Passed() {
			passed := make(map[intent.Name]probeEvidence, len(report))
			for _, result := range report {
				passed[result.Name] = probeEvidence{Status: result.Status, Presence: result.Observation.Presence}
			}
			return passed
		}
		select {
		case <-ctx.Done():
			t.Fatalf("traffic did not match forwarding=%t: %+v", forwarding, report)
		case <-time.After(time.Second):
		}
	}
}

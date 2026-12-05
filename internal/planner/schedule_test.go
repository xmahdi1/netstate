package planner

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

func scheduleField(kind intent.Kind, name intent.Name, field intent.ManagedField) Field {
	return Field{
		Device:   intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.DeviceKind, Name: "edge"}},
		Resource: intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: kind, Name: name}},
		Name:     field,
	}
}

func accessValue(t *testing.T, segment intent.ResourceID) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(intent.CanonicalSwitching{Mode: intent.SwitchAccess, AccessSegment: &segment})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestScheduleCreatesBeforeAttachAndDetachesBeforeDelete(t *testing.T) {
	port := scheduleField(intent.InterfaceKind, "port", "switching")
	old := scheduleField(intent.SegmentKind, "old", "vlanId")
	new := scheduleField(intent.SegmentKind, "new", "vlanId")
	note := scheduleField(intent.InterfaceKind, "note", "description")
	changes := []Change{
		{Field: old, Kind: driver.ChangeDelete, Before: json.RawMessage("10")},
		{Field: port, Kind: driver.ChangeUpdate, Before: accessValue(t, old.Resource), After: accessValue(t, new.Resource)},
		{Field: new, Kind: driver.ChangeCreate, After: json.RawMessage("20")},
		{Field: note, Kind: driver.ChangeCreate, After: json.RawMessage(`"maintenance"`)},
	}
	request := ScheduleRequest{
		Diff: DiffResult{Changes: changes},
		Evidence: map[Field]ChangeEvidence{
			port: {ManagementImpact: ManagementPathUnaffected},
			old:  {ManagementImpact: ManagementPathUnaffected, ReferencesChecked: true},
			new:  {ManagementImpact: ManagementPathUnaffected},
		},
		Dependencies: []Dependency{{Prerequisite: new, Dependent: port}, {Prerequisite: new, Dependent: port}},
	}
	result, err := ScheduleChanges(request)
	if err != nil || len(result.Blockers) != 0 {
		t.Fatalf("schedule = %+v, %v", result, err)
	}
	wantFields := []Field{note, new, port, old}
	wantLevels := []RiskLevel{RiskLow, RiskMedium, RiskHigh, RiskHigh}
	wantReasons := []RiskReason{DescriptionOnly, AddsConfiguration, ChangesNetworkState, RemovesConfiguration}
	wantDependencies := [][]Field{nil, nil, {new}, {port}}
	if len(result.Changes) != len(wantFields) {
		t.Fatalf("expected %d operations, got %+v", len(wantFields), result.Changes)
	}
	for i, op := range result.Changes {
		if op.Field != wantFields[i] || op.Risk != wantLevels[i] || op.RiskReason != wantReasons[i] ||
			!slices.Equal(op.DependsOn, wantDependencies[i]) {
			t.Fatalf("step %d = %+v", i, op)
		}
	}
	slices.Reverse(changes)
	slices.Reverse(request.Dependencies)
	reordered, err := ScheduleChanges(request)
	if err != nil || !reflect.DeepEqual(reordered, result) {
		t.Fatalf("reversed input changed the result: %+v, %v", reordered, err)
	}
}

func TestScheduleOrdersRouteAfterEgressAddress(t *testing.T) {
	port := scheduleField(intent.InterfaceKind, "port", "ipv4")
	route := scheduleField(intent.StaticRouteKind, "remote", "egress")
	egress, err := json.Marshal(intent.CanonicalEndpoint{
		Device: port.Device, Interface: intent.InterfaceBinding{Name: port.Resource.Name, Native: "eth0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := ScheduleChanges(ScheduleRequest{
		Diff: DiffResult{Changes: []Change{
			{Field: route, Kind: driver.ChangeCreate, After: egress},
			{Field: port, Kind: driver.ChangeCreate, After: json.RawMessage(`{"addresses":["192.0.2.1/24"]}`)},
		}},
		Evidence: map[Field]ChangeEvidence{
			route: {ManagementImpact: ManagementPathUnaffected},
			port:  {ManagementImpact: ManagementPathUnaffected},
		},
	})
	if err != nil || len(result.Changes) != 2 || result.Changes[0].Field != port ||
		!slices.Equal(result.Changes[1].DependsOn, []Field{port}) {
		t.Fatalf("schedule = %+v, %v", result, err)
	}
}

func TestScheduleBlocksUnsafeChanges(t *testing.T) {
	port := scheduleField(intent.InterfaceKind, "management", "adminState")
	change := Change{Field: port, Kind: driver.ChangeUpdate, Before: json.RawMessage(`"up"`), After: json.RawMessage(`"down"`)}
	for _, tc := range []struct {
		name     string
		evidence ChangeEvidence
		want     BlockerCode
	}{
		{"known management path", ChangeEvidence{ManagementImpact: ManagementPathAffected}, ManagementPathRisk},
		{"unknown management path", ChangeEvidence{}, UnverifiedManagement},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := ScheduleChanges(ScheduleRequest{
				Diff:     DiffResult{Changes: []Change{change}},
				Evidence: map[Field]ChangeEvidence{port: tc.evidence},
			})
			want := []Blocker{{Field: port, Code: tc.want}}
			if err != nil || len(result.Changes) != 0 || !slices.Equal(result.Blockers, want) {
				t.Fatalf("schedule = %+v, %v, want %+v", result, err, want)
			}
		})
	}
}

func TestScheduleBlocksUnverifiedAndDanglingReferences(t *testing.T) {
	segment := scheduleField(intent.SegmentKind, "old", "vlanId")
	port := scheduleField(intent.InterfaceKind, "port", "switching")
	request := ScheduleRequest{
		Diff: DiffResult{Changes: []Change{
			{Field: segment, Kind: driver.ChangeDelete, Before: json.RawMessage("10")},
			{Field: port, Kind: driver.ChangeCreate, After: accessValue(t, segment.Resource)},
		}},
		Evidence: map[Field]ChangeEvidence{
			port:    {ManagementImpact: ManagementPathUnaffected},
			segment: {ManagementImpact: ManagementPathUnaffected},
		},
	}
	want := []Blocker{{Field: port, Code: ResourceStillInUse}, {Field: segment, Code: UnverifiedReferences}}
	result, err := ScheduleChanges(request)
	if err != nil || len(result.Changes) != 0 || !slices.Equal(result.Blockers, want) {
		t.Fatalf("schedule = %+v, %v, want %+v", result, err, want)
	}

	request.Evidence[segment] = ChangeEvidence{ManagementImpact: ManagementPathUnaffected, ReferencesChecked: true}
	result, err = ScheduleChanges(request)
	if err != nil || len(result.Changes) != 0 || !slices.Equal(result.Blockers, want[:1]) {
		t.Fatalf("verified references still lead to an unsafe plan: %+v, %v", result, err)
	}
}

func TestScheduleRejectsInvalidOrdering(t *testing.T) {
	port := scheduleField(intent.InterfaceKind, "port", "switching")
	segment := scheduleField(intent.SegmentKind, "new", "vlanId")
	diff := DiffResult{Changes: []Change{
		{Field: port, Kind: driver.ChangeCreate, After: accessValue(t, segment.Resource)},
		{Field: segment, Kind: driver.ChangeCreate, After: json.RawMessage("20")},
	}}
	for _, tc := range []struct {
		name string
		dep  Dependency
		want error
	}{
		{"cycle through inferred edge", Dependency{Prerequisite: port, Dependent: segment}, ErrDependencyCycle},
		{"self cycle", Dependency{Prerequisite: segment, Dependent: segment}, ErrDependencyCycle},
		{"dependency outside diff", Dependency{Prerequisite: Field{}, Dependent: segment}, ErrInvalidSchedule},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := ScheduleChanges(ScheduleRequest{Diff: diff, Dependencies: []Dependency{tc.dep}})
			if len(result.Changes) != 0 || !errors.Is(err, tc.want) {
				t.Fatalf("schedule = %+v, %v, want %v", result, err, tc.want)
			}
		})
	}
}

func TestSchedulePropagatesBlockedDiff(t *testing.T) {
	field := scheduleField(intent.InterfaceKind, "port", "ipv4")
	blockers := []Blocker{{Field: field, Code: ObservationUnknown}}
	result, err := ScheduleChanges(ScheduleRequest{Diff: DiffResult{Blockers: blockers}})
	if err != nil || len(result.Changes) != 0 || !slices.Equal(result.Blockers, blockers) {
		t.Fatalf("schedule = %+v, %v", result, err)
	}
}

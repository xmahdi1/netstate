package planner

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
)

func planFixture(t *testing.T) (PlanKey, PlanRequest) {
	t.Helper()
	description := scheduleField(intent.InterfaceKind, "port", "description")
	route := scheduleField(intent.StaticRouteKind, "old-lan", "destination")
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	schedule, err := ScheduleChanges(ScheduleRequest{
		Diff: DiffResult{Changes: []Change{
			{Field: description, Kind: driver.ChangeUpdate, Before: json.RawMessage(`"prior-secret-description"`), After: json.RawMessage(`"updated-secret-description"`)},
			{Field: route, Kind: driver.ChangeDelete, Before: json.RawMessage(`"192.0.2.0/24"`)},
		}},
		Evidence: map[Field]ChangeEvidence{route: {ManagementImpact: ManagementPathUnaffected}},
	})
	if err != nil || len(schedule.Changes) != 2 {
		t.Fatalf("schedule = %+v, %v", schedule, err)
	}
	snapshot := func(id int64, tag string) PlanSnapshot {
		return SnapshotBinding(id, state.Snapshot{
			Device: description.Device, Digest: state.Digest(contentDigest([]byte(tag))), CapturedAt: now.Add(-time.Minute),
		})
	}
	return PlanKey(contentDigest([]byte("test workspace commitment key"))), PlanRequest{
		Inputs: PlanInputs{
			Desired: intent.CanonicalWorkspace{
				APIVersion: intent.V1Alpha1, ID: intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.WorkspaceKind, Name: "lab"}},
				Devices: []intent.CanonicalDevice{{
					ID: description.Device, Driver: "fixture.plan", CredentialRef: "secret://lab/sensitive-reference",
				}},
				Management: intent.CanonicalManagement{Mode: intent.ModeScoped, Deletion: intent.DeletionExplicit},
			},
			EngineDigest: contentDigest([]byte("engine")),
			PolicyDigest: contentDigest([]byte("policy")),
			Targets: []PlanTarget{{
				Device: description.Device, Driver: "fixture.plan", DriverDigest: contentDigest([]byte("driver")),
				CapabilityDigest: contentDigest([]byte("capability")), Snapshots: []PlanSnapshot{snapshot(12, "second"), snapshot(6, "first")},
			}},
		},
		CreatedAt: now, ExpiresAt: now.Add(time.Hour), Schedule: schedule,
		Native: map[Field][]driver.NativeOperation{
			route: {{Kind: "delete-route", Resource: route.Resource, Payload: json.RawMessage(`{"prefix":"192.0.2.0/24","private":"payload-secret"}`), Preview: "preview-secret"}},
		},
	}
}

func createTestArtifact(t *testing.T, key PlanKey, request PlanRequest) PlanArtifact {
	t.Helper()
	artifact, err := NewPlanArtifact(key, request)
	if err != nil {
		t.Fatal(err)
	}
	return artifact
}

func TestArtifactStableDigestAndRedactedReview(t *testing.T) {
	key, request := planFixture(t)
	artifact := createTestArtifact(t, key, request)
	raw, err := json.MarshalIndent(artifact, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"prior-secret-description", "updated-secret-description", "sensitive-reference", "payload-secret", "preview-secret"} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatalf("artifact contains %q", secret)
		}
	}
	loaded, err := OpenPlanArtifact(raw, artifact.ID())
	if err != nil {
		t.Fatal(err)
	}
	review, err := loaded.Review()
	if err != nil || !review.PreviewOnly || len(review.Changes) != 2 {
		t.Fatalf("review = %+v, %v", review, err)
	}
	protected, deletion := review.Changes[0], review.Changes[1]
	if protected.ValueDigest == nil || protected.Before != nil || protected.After != nil {
		t.Fatalf("redaction is missing: %+v", protected)
	}
	if deletion.Kind != driver.ChangeDelete || string(deletion.Before) != `"192.0.2.0/24"` || len(deletion.Native) != 1 ||
		deletion.Native[0].Kind != "delete-route" || deletion.Native[0].PayloadDigest == (PlanDigest{}) {
		t.Fatalf("deletion preview = %+v", deletion)
	}
	review.Changes[1].Before[1] = 'x'
	again, err := loaded.Review()
	if err != nil || string(again.Changes[1].Before) != `"192.0.2.0/24"` {
		t.Fatal("review mutation changed the artifact")
	}

	target := &request.Inputs.Targets[0]
	target.Snapshots[0], target.Snapshots[1] = target.Snapshots[1], target.Snapshots[0]
	operations := request.Native[deletion.Field]
	operations[0].Payload = json.RawMessage(`{"private": "payload-secret", "prefix": "192.0.2.0/24"}`)
	if normalized := createTestArtifact(t, key, request); normalized.ID() != artifact.ID() {
		t.Fatal("snapshot or native JSON ordering changed the digest")
	}
	operations[0].Payload = json.RawMessage(`{"prefix":"198.51.100.0/24","private":"payload-secret"}`)
	if updated := createTestArtifact(t, key, request); updated.ID() == artifact.ID() {
		t.Fatal("different native action retained the same identity")
	}
}

func TestArtifactRejectsTamperingAndSubstitutedID(t *testing.T) {
	key, request := planFixture(t)
	artifact := createTestArtifact(t, key, request)
	data, err := json.Marshal(artifact)
	if err != nil {
		t.Fatal(err)
	}
	modified := bytes.ReplaceAll(data, []byte("192.0.2.0/24"), []byte("198.51.100.0/24"))
	if _, err := OpenPlanArtifact(modified, artifact.ID()); !errors.Is(err, ErrPlanMismatch) {
		t.Fatalf("modified plan returned %v", err)
	}
	request.Schedule.Changes[1].Before = json.RawMessage(`"198.51.100.0/24"`)
	replacement := createTestArtifact(t, key, request)
	data, err = json.Marshal(replacement)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenPlanArtifact(data, artifact.ID()); !errors.Is(err, ErrPlanMismatch) {
		t.Fatalf("replacement plan returned %v", err)
	}
}

func TestArtifactFreshness(t *testing.T) {
	key, request := planFixture(t)
	artifact := createTestArtifact(t, key, request)
	now := request.CreatedAt.Add(time.Minute)
	if err := artifact.CheckFreshness(now, key, request.Inputs); err != nil {
		t.Fatal(err)
	}
	if err := artifact.CheckFreshness(request.ExpiresAt, key, request.Inputs); !errors.Is(err, ErrStalePlan) {
		t.Fatalf("expired plan returned %v", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*PlanInputs)
	}{
		{"desired", func(in *PlanInputs) { in.Desired.Devices[0].CredentialRef = "secret://lab/new-reference" }},
		{"engine", func(in *PlanInputs) { in.EngineDigest = contentDigest([]byte("different engine")) }},
		{"policy", func(in *PlanInputs) { in.PolicyDigest = contentDigest([]byte("different policy")) }},
		{"driver", func(in *PlanInputs) { in.Targets[0].DriverDigest = contentDigest([]byte("different driver")) }},
		{"capability", func(in *PlanInputs) { in.Targets[0].CapabilityDigest = contentDigest([]byte("different capability")) }},
		{"observation", func(in *PlanInputs) { in.Targets[0].Snapshots[0].Digest = contentDigest([]byte("different snapshot")) }},
		{"scope", func(in *PlanInputs) { in.Targets = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, current := planFixture(t)
			tc.mutate(&current.Inputs)
			if err := artifact.CheckFreshness(now, key, current.Inputs); !errors.Is(err, ErrStalePlan) {
				t.Fatalf("changed %s returned %v", tc.name, err)
			}
		})
	}
}

func TestArtifactRejectsNativeActionOutsideTarget(t *testing.T) {
	key, request := planFixture(t)
	for _, operations := range request.Native {
		operations[0].Resource.Name = "other-lan"
	}
	if _, err := NewPlanArtifact(key, request); !errors.Is(err, ErrInvalidPlan) {
		t.Fatalf("out-of-scope operation returned %v", err)
	}
}

func TestArtifactRetainsBlockers(t *testing.T) {
	key, request := planFixture(t)
	request.Schedule = ScheduleResult{Blockers: []Blocker{{Field: request.Schedule.Changes[1].Field, Code: ObservationUnknown}}}
	request.Native = nil
	artifact := createTestArtifact(t, key, request)
	data, err := json.Marshal(artifact)
	if err != nil || !strings.Contains(string(data), string(ObservationUnknown)) {
		t.Fatalf("blocked artifact = %s, %v", data, err)
	}
	review, err := artifact.Review()
	if err != nil || len(review.Changes) != 0 || len(review.Blockers) != 1 {
		t.Fatalf("blocked review = %+v, %v", review, err)
	}
}

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
)

func testReviewDevice() intent.ResourceID {
	return intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.DeviceKind, Name: "edge"}}
}

func writeTestPlan(t *testing.T, expired bool) (string, string) {
	t.Helper()
	device := testReviewDevice()
	change := planner.Change{
		Field: planner.Field{Device: device, Resource: intent.ResourceID{
			Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.StaticRouteKind, Name: "old-lan"},
		}, Name: "destination"},
		Kind: driver.ChangeDelete, Before: json.RawMessage(`"192.0.2.0/24"`),
	}
	digest := planner.PlanDigest(sha256.Sum256([]byte("build fixture")))
	created := time.Now().Add(-time.Hour)
	expires := time.Now().Add(time.Hour)
	if expired {
		expires = time.Now().Add(-time.Minute)
	}
	artifact, err := planner.NewPlanArtifact(planner.PlanKey(digest), planner.PlanRequest{
		Inputs: planner.PlanInputs{
			Desired: intent.CanonicalWorkspace{
				APIVersion: intent.V1Alpha1, ID: intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.WorkspaceKind, Name: "lab"}},
				Devices:    []intent.CanonicalDevice{{ID: device, Driver: "fixture.review"}},
				Management: intent.CanonicalManagement{Mode: intent.ModeScoped},
			},
			EngineDigest: digest, PolicyDigest: digest,
			Targets: []planner.PlanTarget{{Device: device, Driver: "fixture.review", DriverDigest: digest, CapabilityDigest: digest}},
		},
		CreatedAt: created, ExpiresAt: expires,
		Schedule: planner.ScheduleResult{Changes: []planner.ScheduledChange{{
			Change: change, Risk: planner.RiskHigh, RiskReason: planner.RemovesConfiguration,
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(artifact)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	id := artifact.ID()
	return path, hex.EncodeToString(id[:])
}

func TestShowPlanFormats(t *testing.T) {
	path, id := writeTestPlan(t, false)
	for _, format := range []string{"human", "json"} {
		var stdout, stderr bytes.Buffer
		if status := run(t.Context(), app.New(version), []string{"show", "--format", format, "--id", id, path}, &stdout, &stderr); status != 0 {
			t.Fatalf("show failed: %s", stderr.String())
		}
		if format == "json" {
			var view app.PlanView
			if err := json.Unmarshal(stdout.Bytes(), &view); err != nil || len(view.Plan.Changes) != 1 ||
				view.Plan.Changes[0].Kind != driver.ChangeDelete || view.Expired {
				t.Fatalf("review = %+v, %v", view, err)
			}
		} else if !strings.Contains(stdout.String(), "delete edge StaticRoute/old-lan.destination") ||
			!strings.Contains(stdout.String(), `Before "192.0.2.0/24"`) {
			t.Fatalf("unexpected output %s", &stdout)
		}
	}
}

func TestShowPlanReportsExpiredAndChangedFiles(t *testing.T) {
	path, id := writeTestPlan(t, true)
	var stdout, stderr bytes.Buffer
	args := []string{"show", "--id", id, path}
	if status := run(t.Context(), app.New(version), args, &stdout, &stderr); status != 3 ||
		!strings.Contains(stdout.String(), "Create a fresh plan.") {
		t.Fatalf("expired plan = %d, %s, %s", status, &stdout, &stderr)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.ReplaceAll(data, []byte("192.0.2.0/24"), []byte("198.51.100.0/24"))
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if status := run(t.Context(), app.New(version), args, &stdout, &stderr); status != 3 || stdout.Len() != 0 ||
		!strings.Contains(stderr.String(), "Check the trusted ID and file") {
		t.Fatalf("tampered plan = %d, %s, %s", status, &stdout, &stderr)
	}
}

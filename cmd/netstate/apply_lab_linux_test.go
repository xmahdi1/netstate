package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/drivers/linuxfrr"
	"github.com/xmahdi1/netstate/internal/execution"
	"github.com/xmahdi1/netstate/internal/preflight"
	"github.com/xmahdi1/netstate/internal/state"
)

func TestLabApplyCLI(t *testing.T) {
	if os.Getenv("NETSTATE_TEST_CLI_LAB") != "1" {
		t.Skip("set NETSTATE_TEST_CLI_LAB=1 to run the isolated Linux CLI lab")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"recovery", "reconcile"} {
		t.Run(scenario, func(t *testing.T) {
			child := exec.CommandContext(ctx, "unshare", "--net", self, "-test.run=^TestLabApplyCLIChild$", "-test.v")
			child.Env = append(os.Environ(), "NETSTATE_TEST_CLI_LAB_CHILD="+scenario)
			output, err := child.CombinedOutput()
			if err != nil {
				t.Fatalf("isolated CLI lab failed: %v\n%s", err, output)
			}
			t.Logf("%s", output)
		})
	}
}

func TestLabApplyCLIChild(t *testing.T) {
	scenario := os.Getenv("NETSTATE_TEST_CLI_LAB_CHILD")
	if scenario != "recovery" && scenario != "reconcile" {
		t.Skip("run by the isolated CLI lab")
	}
	current, err := os.Stat("/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	initial, err := os.Stat("/proc/1/ns/net")
	if err != nil || os.SameFile(current, initial) {
		t.Fatalf("test requires a separate network namespace: %v", err)
	}
	ctx := t.Context()
	ip := func(args ...string) []byte {
		t.Helper()
		data, err := exec.CommandContext(ctx, "/usr/sbin/ip", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("ip %v: %v\n%s", args, err, data)
		}
		return data
	}
	ip("link", "add", "transit", "type", "veth", "peer", "name", "test-peer")
	ip("link", "set", "transit", "mtu", "1400", "up")
	ip("address", "add", "203.0.113.1/30", "dev", "transit")
	assertMTU := func(want int) {
		t.Helper()
		var links []struct{ MTU int }
		if err := json.Unmarshal(ip("-json", "link", "show", "dev", "transit"), &links); err != nil || len(links) != 1 || links[0].MTU != want {
			t.Fatalf("iproute2 MTU = %+v, want %d, error %v", links, want, err)
		}
	}
	root := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	manifest := `apiVersion: netstate.io/v1alpha1
kind: Workspace
metadata: {name: lab}
spec:
  sources: [network.yaml]
  management:
    adopt:
      - device: {name: edge}
        resource: {kind: Interface, name: transit}
        fields: [mtu]
`
	path := write("netstate.yaml", manifest)
	write("network.yaml", `apiVersion: netstate.io/v1alpha1
kind: Device
metadata: {name: edge}
spec:
  driver: linux.frr
  interfaces: {transit: transit}
---
apiVersion: netstate.io/v1alpha1
kind: InterfaceProfile
metadata: {name: transit}
spec:
  targets:
    - device: {name: edge}
      interface: transit
      mtu: 1450
`)
	fingerprint, err := linuxfrr.NamespaceFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	enrollment := write("enrollment.json", fmt.Sprintf(`{
  "apiVersion": "netstate.io/lab-enrollment/v1alpha1", "workspace": "lab", "target": {"name":"edge"},
  "fingerprint": %q, "feature": "interface", "resources": [{"name":"transit","fields":["mtu"]}]
}`, fingerprint))
	key := write("snapshot.key", strings.Repeat("k", 32))
	stateDir := filepath.Join(root, "state")
	workspace := []string{"-f", path, "--state-dir", stateDir, "--key-file", key}
	call := func(want int, command string, flags ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		args := append(append([]string{command}, workspace...), flags...)
		if status := run(ctx, app.New(version), args, &stdout, &stderr); status != want {
			t.Fatalf("%s returned %d, want %d\nstdout: %s\nstderr: %s", command, status, want, &stdout, &stderr)
		}
		return stdout.String()
	}
	call(exitSuccess, "discover", "--target", "edge", "--enrollment", enrollment)
	var adoption app.AdoptionView
	if err := json.Unmarshal([]byte(call(exitSuccess, "adopt", "--snapshot", "1", "--format", "json")), &adoption); err != nil {
		t.Fatal(err)
	}
	call(exitSuccess, "adopt", "--snapshot", "1", "--approve", fmt.Sprintf("%x", adoption.ID[:]))
	write("netstate.yaml", strings.Replace(manifest, "    adopt:", "    ownership:", 1))
	planFile := filepath.Join(root, "apply.json")
	var plan app.PlanView
	if err := json.Unmarshal([]byte(call(exitSuccess, "plan", "--for-apply", "--enrollment", enrollment, "--snapshot", "1",
		"--out", planFile, "--format", "json")), &plan); err != nil || plan.Plan.PreviewOnly {
		t.Fatalf("missing execution plan: %+v, %v", plan, err)
	}
	planID := fmt.Sprintf("%x", plan.ID[:])
	if scenario == "reconcile" {
		store, err := state.OpenExisting(ctx, stateDir, "lab")
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		digest := state.Digest(plan.ID)
		if err := store.Update(ctx, func(w *state.Write) error {
			return w.RecordPlan(state.Plan{Digest: digest, CreatedAt: plan.Plan.CreatedAt})
		}); err != nil {
			t.Fatal(err)
		}
		run, err := store.BeginExecution(ctx, digest)
		if err != nil {
			t.Fatal(err)
		}
		change := plan.Plan.Changes[0]
		op := state.OperationIntent{Device: change.Device, Resource: change.Resource, Digest: state.Digest(change.Native[0].PayloadDigest)}
		if err := run.Prepare(ctx, []state.OperationIntent{op}); err != nil {
			t.Fatal(err)
		}
		if err := run.StartOperation(ctx, 0, op.Digest); err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		runArgs := []string{"--run", fmt.Sprint(run.ID()), "--plan", planFile, "--enrollment", enrollment}
		call(exitUnauthorized, "reconcile", runArgs...)
		ip("link", "set", "transit", "mtu", "1430")
		confirmed := append(runArgs, "--confirm-settled")
		output := call(exitApplyUnknown, "reconcile", confirmed...)
		if !strings.Contains(output, "Interface/transit  unknown") || !strings.Contains(output, "Observed MTU 1430") {
			t.Fatalf("unmatched MTU did not preserve the uncertain outcome: %s", output)
		}
		assertMTU(1430)
		ip("link", "set", "transit", "mtu", "1450")
		output = call(exitSuccess, "reconcile", confirmed...)
		if !strings.Contains(output, "finished after interruption") || !strings.Contains(output, "Readback applied") {
			t.Fatalf("reconciliation did not preserve the verified result: %s", output)
		}
		assertMTU(1450)
		call(exitConflict, "apply", "--enrollment", enrollment, "--allow-lab-write", "--approve", planID, planFile)
		return
	}
	call(exitUnauthorized, "apply", "--enrollment", enrollment, "--approve", planID, planFile)
	call(exitConflict, "apply", "--enrollment", enrollment, "--allow-lab-write", "--approve", strings.Repeat("1", 64), planFile)
	previewFile := filepath.Join(root, "preview.json")
	var preview app.PlanView
	if err := json.Unmarshal([]byte(call(exitConflict, "plan", "--snapshot", "1", "--out", previewFile, "--format", "json")), &preview); err != nil ||
		!preview.Plan.PreviewOnly {
		t.Fatalf("expected the ordinary plan to remain a preview: %+v, %v", preview, err)
	}
	call(exitConflict, "apply", "--enrollment", enrollment, "--allow-lab-write", "--approve", fmt.Sprintf("%x", preview.ID[:]), previewFile)
	assertMTU(1400)
	ip("link", "add", "unrelated", "type", "dummy")
	call(exitConflict, "apply", "--enrollment", enrollment, "--allow-lab-write", "--approve", planID, planFile)
	assertMTU(1400)
	ip("link", "del", "unrelated")
	ip("link", "set", "transit", "mtu", "1420")
	call(exitConflict, "apply", "--enrollment", enrollment, "--allow-lab-write", "--approve", planID, planFile)
	assertMTU(1420)
	ip("link", "set", "transit", "mtu", "1400")
	var applied app.LabApplyView
	result := call(exitSuccess, "apply", "--enrollment", enrollment, "--allow-lab-write", "--approve", planID, "--format", "json", planFile)
	if err := json.Unmarshal([]byte(result), &applied); err != nil || applied.Run.ID == 0 || applied.Run.FinishedAt.IsZero() ||
		len(applied.Run.Operations) != 1 || applied.Run.Operations[0].Status != "applied" {
		t.Fatalf("apply result %s, error %v", result, err)
	}
	assertMTU(1450)
	verify := func(want int, planPath string) app.LabVerificationView {
		t.Helper()
		var report app.LabVerificationView
		output := call(want, "verify", "--run", fmt.Sprint(applied.Run.ID), "--plan", planPath, "--enrollment", enrollment, "--format", "json")
		if output != "" {
			if err := json.Unmarshal([]byte(output), &report); err != nil {
				t.Fatalf("verification result %q: %v", output, err)
			}
		}
		return report
	}
	if wrong := verify(exitConflict, previewFile); wrong.Status != "" {
		t.Fatalf("verification accepted an unrelated plan: %+v", wrong)
	}
	if passed := verify(exitSuccess, planFile); passed.Status != "pass" || passed.SnapshotID != 2 || string(passed.Observed) != "1450" {
		t.Fatalf("expected confirmed readback: %+v", passed)
	}
	ip("link", "set", "transit", "mtu", "1440")
	if failed := verify(exitApplyUnknown, planFile); failed.Status != "fail" || failed.SnapshotID != 3 || string(failed.Observed) != "1440" {
		t.Fatalf("expected the different MTU to fail verification: %+v", failed)
	}
	drift := call(exitSuccess, "drift", "--snapshot", "3")
	if !strings.Contains(drift, "Interface/transit.mtu external_drift") {
		t.Fatalf("failed verification replaced the baseline: %s", drift)
	}
	ip("link", "set", "transit", "mtu", "1450")
	ip("link", "add", "unrelated", "type", "dummy")
	if unknown := verify(exitApplyUnknown, planFile); unknown.Status != "unknown" || unknown.SnapshotID != 0 {
		t.Fatalf("changed isolation was treated as verified: %+v", unknown)
	}
	ip("link", "del", "unrelated")
	call(exitSuccess, "discover", "--target", "edge", "--enrollment", enrollment)
	replan := call(exitSuccess, "plan", "--for-apply", "--enrollment", enrollment, "--snapshot", "4", "--out", filepath.Join(root, "replan.json"))
	if !strings.Contains(replan, "No changes.") {
		t.Fatalf("replan did not converge: %s", replan)
	}
	replaceAdoptionText(t, filepath.Join(root, "network.yaml"), "mtu: 1450", "mtu: 1460")
	followup := call(exitSuccess, "plan", "--for-apply", "--enrollment", enrollment, "--snapshot", "4", "--out", filepath.Join(root, "followup.json"))
	if !strings.Contains(followup, "Before 1450\n  After 1460") {
		t.Fatalf("the confirmed value did not become the next baseline: %s", followup)
	}
	replaceAdoptionText(t, filepath.Join(root, "network.yaml"), "mtu: 1460", "mtu: 1450")
	recoveryFile := filepath.Join(root, "recovery.json")
	var recovery app.PlanView
	proposed := call(exitSuccess, "rollback", "--run", fmt.Sprint(applied.Run.ID), "--plan", planFile,
		"--enrollment", enrollment, "--snapshot", "4", "--out", recoveryFile, "--format", "json")
	if err := json.Unmarshal([]byte(proposed), &recovery); err != nil || recovery.Plan.Recovery == nil || recovery.ID == plan.ID ||
		recovery.Plan.Recovery.Run != applied.Run.ID || string(recovery.Plan.Changes[0].After) != "1400" {
		t.Fatalf("expected the inverse plan: %s, error %v", proposed, err)
	}
	assertMTU(1450)
	recoveryID := fmt.Sprintf("%x", recovery.ID[:])
	call(exitConflict, "apply", "--enrollment", enrollment, "--allow-lab-write", "--source-plan", planFile, "--approve", planID, recoveryFile)
	call(exitUnauthorized, "apply", "--enrollment", enrollment, "--allow-lab-write", "--approve", recoveryID, recoveryFile)
	assertMTU(1450)
	var restored app.LabApplyView
	output := call(exitRecovered, "apply", "--enrollment", enrollment, "--allow-lab-write", "--source-plan", planFile,
		"--approve", recoveryID, "--format", "json", recoveryFile)
	if err := json.Unmarshal([]byte(output), &restored); err != nil || restored.Run.RecoveryOf != applied.Run.ID || restored.Run.Recovery != "recovered" {
		t.Fatalf("missing verified recovery: %s, error %v", output, err)
	}
	assertMTU(1400)
	output = call(exitSuccess, "verify", "--run", fmt.Sprint(restored.Run.ID), "--plan", recoveryFile, "--enrollment", enrollment)
	if !strings.Contains(output, "Interface/transit.mtu  pass") || !strings.Contains(output, "Observed 1400") {
		t.Fatalf("restored MTU could not be verified: %s", output)
	}
}

func TestApplyExitCodes(t *testing.T) {
	for _, test := range []struct {
		err  error
		want int
	}{
		{preflight.ErrUnsafe, exitConflict},
		{execution.ErrNotApplied, exitApplyFailed},
		{execution.ErrReobserve, exitApplyUnknown},
		{preflight.ErrApproval, exitUnauthorized},
	} {
		if got := applyStatus(test.err); got != test.want {
			t.Errorf("%v mapped to %d, want %d", test.err, got, test.want)
		}
	}
}

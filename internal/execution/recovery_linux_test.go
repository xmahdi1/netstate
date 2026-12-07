package execution

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/preflight"
	"github.com/xmahdi1/netstate/internal/state"
)

func TestRecoverVerifiesBeforeReleasingWorkspace(t *testing.T) {
	for _, test := range []struct {
		name      string
		fault     string
		wantError error
	}{
		{name: "verified compensation"},
		{name: "native rejection", fault: "reject", wantError: ErrNotApplied},
		{name: "lost reply", fault: "lost", wantError: ErrReobserve},
		{name: "unconfirmed restoration", fault: "readback", wantError: preflight.ErrObservation},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := fixtureStore(t)
			_, originalApproval, original, _ := approvedFixture(t, store)
			req, field := recoveryFixture(t, store, originalApproval, original, "1500")
			recovery, err := PlanRecovery(t.Context(), store, req)
			if err != nil {
				t.Fatal(err)
			}
			readback, err := store.Observation(t.Context(), recovery.Inputs.Targets[0].Snapshots[0].ID, req.SnapshotKeys)
			if err != nil {
				t.Fatal(err)
			}
			d := &recoveryFixtureDevice{store: store, observation: readback, fault: test.fault}
			capability := readback.Capability
			write := capability
			write.Operation = driver.OperationApply
			caps := driver.Capabilities{Entries: []driver.Capability{
				{CapabilityRequest: capability, Evidence: driver.EvidenceLab, EvidenceRef: "read fixture"},
				{CapabilityRequest: write, Evidence: driver.EvidenceLab, EvidenceRef: "write fixture"},
			}}
			registry, err := driver.NewRegistry(fixtureDriver{capabilities: caps})
			if err != nil {
				t.Fatal(err)
			}
			gate, err := preflight.New(registry, &fixtureAuthorizer{}, d, 2*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			runner, err := New(gate, store, d, Options{})
			if err != nil {
				t.Fatal(err)
			}
			approval, err := gate.Approve(t.Context(), recovery.Artifact, preflight.ApprovalRequest{
				Actor: "owner", ConfirmedPlanID: recovery.Artifact.ID(), ExpiresAt: req.ExpiresAt, AllowHighRisk: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Update(t.Context(), func(w *state.Write) error {
				return w.RecordPlan(state.Plan{Digest: state.Digest(recovery.Artifact.ID()), CreatedAt: req.CreatedAt})
			}); err != nil {
				t.Fatal(err)
			}
			content, err := json.Marshal(recovery.Artifact)
			if err != nil {
				t.Fatal(err)
			}
			execute := preflight.Request{Actor: "operator", Artifact: content, Current: recovery.Inputs, Key: req.Key,
				SnapshotKeys: req.SnapshotKeys, Native: recovery.Native}
			result, err := runner.Recover(t.Context(), approval, execute)
			if !errors.Is(err, test.wantError) || (test.wantError != nil && !errors.Is(err, ErrManualRecovery)) {
				t.Fatalf("recovery returned %+v, %v", result, err)
			}
			journal, err := store.ExecutionJournal(t.Context(), result.Run)
			if err != nil || len(journal.Operations) != 1 || journal.RecoveryOf != req.SourceRun || result.SourceRun != req.SourceRun ||
				d.writes != 1 || journal.Operations[0].Resource != field.Resource || journal.Recovery != result.Status {
				t.Fatalf("recovery journal %+v, result %+v, writes %d, error %v", journal, result, d.writes, err)
			}
			source := assertStatuses(t, store, req.SourceRun, state.OperationApplied)
			if source.Recovery != "" || source.RecoveryOf != 0 {
				t.Fatalf("recovery changed the original run: %+v", source)
			}
			if test.wantError == nil {
				if result.Status != state.RecoveryRecovered || d.postReads != 1 || journal.FinishedAt.IsZero() {
					t.Fatalf("recovery succeeded without confirmed readback: %+v", result)
				}
				if _, err := runner.Recover(t.Context(), approval, execute); !errors.Is(err, state.ErrExecutionState) || d.writes != 1 {
					t.Fatalf("a completed recovery could be replayed: %v", err)
				}
				return
			}
			if result.Status != state.RecoveryNeedsIntervention || journal.InterruptedAt.IsZero() || !journal.FinishedAt.IsZero() {
				t.Fatalf("failed recovery did not retain the workspace lock: %+v", journal)
			}
			if _, err := runner.Recover(t.Context(), approval, execute); !errors.Is(err, state.ErrExecutionLocked) || d.writes != 1 {
				t.Fatalf("a failed recovery could be replayed: %v", err)
			}
			reconcile := ReconcileRequest{Run: result.Run, Artifact: content, Original: recovery.Inputs, Current: recovery.Inputs,
				Key: req.Key, SnapshotKeys: req.SnapshotKeys, SettledAt: journal.InterruptedAt}
			observed := d.observation
			observed.ObservedAt = time.Now().UTC()
			id := useReadback(t, store, &reconcile, observed)
			if err := ReconcileInterrupted(t.Context(), store, reconcile); err != nil {
				t.Fatal(err)
			}
			resolved := assertStatuses(t, store, result.Run, journal.Operations[0].Status)
			if resolved.FinishedAt.IsZero() || resolved.Recovery != state.RecoveryNeedsIntervention ||
				resolved.Operations[0].Readback != state.OperationNotApplied || resolved.Operations[0].ReadbackSnapshot != id {
				t.Fatalf("reconciliation misrepresented the failed recovery: %+v", resolved)
			}
			if _, err := runner.Recover(t.Context(), approval, execute); !errors.Is(err, state.ErrExecutionState) || d.writes != 1 {
				t.Fatalf("interrupted recovery replayed after readback: %v", err)
			}
		})
	}
}

func TestInterruptedSourceRequiresReconciliation(t *testing.T) {
	store := fixtureStore(t)
	_, approval, original, _ := approvedFixture(t, store)
	req, _ := recoveryFixture(t, store, approval, original, "1500")
	originalJournal, err := store.ExecutionJournal(t.Context(), req.SourceRun)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.BeginExecution(t.Context(), originalJournal.Plan)
	if err != nil {
		t.Fatal(err)
	}
	intent := originalJournal.Operations[0].OperationIntent
	if err := second.Prepare(t.Context(), []state.OperationIntent{intent}); err != nil {
		t.Fatal(err)
	}
	if err := second.StartOperation(t.Context(), 0, intent.Digest); err != nil {
		t.Fatal(err)
	}
	if err := second.Interrupt(t.Context()); err != nil {
		t.Fatal(err)
	}
	req.SourceRun = second.ID()
	if _, err := PlanRecovery(t.Context(), store, req); !errors.Is(err, ErrManualRecovery) {
		t.Fatalf("interrupted apply returned %v, want manual recovery", err)
	}
	assertStatuses(t, store, second.ID(), state.OperationUnknown)
}

type recoveryFixtureDevice struct {
	store       *state.Store
	observation driver.Observation
	fault       string
	writes      int
	postReads   int
}

func (d *recoveryFixtureDevice) Discover(ctx context.Context, req driver.ObservationRequest) (driver.Observation, error) {
	if req.Target.Device != d.observation.Device || req.Target.Capability != d.observation.Capability ||
		len(req.Scope) != 1 || !slices.Equal(req.Scope[0].Fields, []intent.ManagedField{"mtu"}) {
		return driver.Observation{}, errors.New("unexpected read scope")
	}
	if d.writes != 0 {
		d.postReads++
		if _, err := d.store.UnfinishedExecution(ctx); err != nil {
			return driver.Observation{}, errors.New("workspace lock was released before readback")
		}
	}
	reply := d.observation
	reply.ObservedAt = time.Now().UTC()
	return reply, nil
}

func (d *recoveryFixtureDevice) CheckWrite(_ context.Context, check preflight.WriteCheck) (preflight.WriteEvidence, error) {
	return preflight.WriteEvidence{Target: check.Target, Fingerprint: d.observation.Fingerprint,
		ManagementImpact: planner.ManagementPathUnaffected, RecoveryReady: true}, nil
}

func (d *recoveryFixtureDevice) CheckStep(_ context.Context, check driver.WritePrecondition) error {
	if check.Field != "mtu" || string(check.Baseline) != "1500" {
		return errors.New("wrong compensation precondition")
	}
	return nil
}

func (d *recoveryFixtureDevice) Execute(_ context.Context, request driver.OperationRequest) (driver.MutationResult, error) {
	d.writes++
	if string(request.Operation.Payload) != "{\"mtu\":1400}" {
		return driver.MutationResult{}, errors.New("unexpected compensation")
	}
	switch d.fault {
	case "reject":
		return driver.MutationResult{Outcome: driver.OutcomeNotApplied}, errors.New("native rejection")
	case "lost":
		return driver.MutationResult{}, errors.New("lost response")
	case "readback":
		return driver.MutationResult{Outcome: driver.OutcomeApplied}, nil
	default:
		d.observation.Fields[0].Value = json.RawMessage("1400")
		return driver.MutationResult{Outcome: driver.OutcomeApplied}, nil
	}
}

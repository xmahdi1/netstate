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
	"github.com/xmahdi1/netstate/internal/state"
)

func TestReconcileInterruptedApplyRequiresExactFreshReadback(t *testing.T) {
	for _, test := range []struct {
		name   string
		value  string
		mutate func(*ReconcileRequest, *driver.Observation)
		want   state.OperationStatus
	}{
		{name: "write took effect", value: "1500", want: state.OperationApplied},
		{name: "original value remains", value: "1400", want: state.OperationNotApplied},
		{name: "third value", value: "1600"},
		{name: "read before settlement", value: "1400", mutate: func(req *ReconcileRequest, observation *driver.Observation) {
			observation.ObservedAt = req.SettledAt
		}},
		{name: "wrong identity", value: "1500", mutate: func(_ *ReconcileRequest, observation *driver.Observation) {
			observation.Fingerprint = "other-device"
		}},
		{name: "incomplete read", value: "1500", mutate: func(_ *ReconcileRequest, observation *driver.Observation) {
			observation.Complete = false
			observation.Fields[0].State = intent.ObservationUnknown
			observation.Fields[0].Value = nil
		}},
		{name: "no settlement confirmed", value: "1500", mutate: func(req *ReconcileRequest, _ *driver.Observation) {
			req.SettledAt = time.Time{}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			store := fixtureStore(t)
			gate, approval, original, _ := approvedFixture(t, store)
			attempts := 0
			runner, err := New(gate, store, fixtureWriter{write: func(context.Context, driver.OperationRequest) (driver.MutationResult, error) {
				attempts++
				return driver.MutationResult{}, errors.New("reply lost")
			}}, Options{})
			if err != nil {
				t.Fatal(err)
			}
			run, err := runner.Apply(ctx, approval, original)
			if !errors.Is(err, ErrReobserve) || attempts != 1 {
				t.Fatalf("initial apply: run %d, attempts %d, %v", run, attempts, err)
			}
			journal := assertStatuses(t, store, run, state.OperationUnknown)
			req := ReconcileRequest{Run: run, Artifact: original.Artifact, Key: original.Key, SnapshotKeys: original.SnapshotKeys,
				Original: original.Current, Current: original.Current, SettledAt: journal.InterruptedAt}
			observation, err := store.Observation(ctx, original.Current.Targets[0].Snapshots[0].ID, req.SnapshotKeys)
			if err != nil {
				t.Fatal(err)
			}
			observation.ObservedAt = time.Now().UTC()
			observation.Fields[0].Value = json.RawMessage(test.value)
			if test.mutate != nil {
				test.mutate(&req, &observation)
			}
			snapshot := useReadback(t, store, &req, observation)
			err = ReconcileInterrupted(ctx, store, req)
			after := assertStatuses(t, store, run, state.OperationUnknown)
			if test.want == "" {
				if !errors.Is(err, ErrManualRecovery) || !after.FinishedAt.IsZero() || after.Operations[0] != journal.Operations[0] {
					t.Fatalf("uncertainty was cleared without evidence: %+v, %v", after, err)
				}
				if _, err := runner.Apply(ctx, approval, original); !errors.Is(err, state.ErrExecutionLocked) || attempts != 1 {
					t.Fatalf("uncertain operation retried: attempts %d, %v", attempts, err)
				}
				return
			}
			op := after.Operations[0]
			if err != nil || after.FinishedAt.IsZero() || op.Reconciled != test.want || op.Readback != test.want || op.ReadbackSnapshot != snapshot {
				t.Fatalf("readback not recorded and released: %+v, %v", after, err)
			}
			if _, err := runner.Apply(ctx, approval, original); !errors.Is(err, state.ErrExecutionState) || attempts != 1 {
				t.Fatalf("old plan replayed after reconciliation: attempts %d, %v", attempts, err)
			}
		})
	}
}

func useReadback(t *testing.T, store *state.Store, req *ReconcileRequest, observation driver.Observation) int64 {
	t.Helper()
	id, err := store.SaveObservation(t.Context(), observation, req.SnapshotKeys)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.Snapshot(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	req.Current.Targets = slices.Clone(req.Current.Targets)
	req.Current.Targets[0].Snapshots = []planner.PlanSnapshot{planner.SnapshotBinding(id, snapshot)}
	return id
}

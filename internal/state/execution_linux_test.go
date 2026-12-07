package state

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/intent"
)

func TestExecutionLockAndTransitions(t *testing.T) {
	dir := privateTestDirectory(t)
	store := openTestStore(t, dir)
	ctx := t.Context()
	plan := recordExecutionPlan(t, store)
	ops := executionIntents()

	type acquisition struct {
		run ExecutionRun
		err error
	}
	acquired := make(chan acquisition, 2)
	for range 2 {
		go func() {
			run, err := store.BeginExecution(ctx, plan)
			acquired <- acquisition{run, err}
		}()
	}
	first, second := <-acquired, <-acquired
	if first.err != nil {
		first, second = second, first
	}
	if first.err != nil || !errors.Is(second.err, ErrExecutionLocked) {
		t.Fatalf("concurrent acquisitions: %v and %v", first.err, second.err)
	}
	run := first.run
	wantJournalError(t, run.StartOperation(ctx, 0, ops[0].Digest), ErrExecutionState)

	invalid := ops[1]
	invalid.Device.Workspace = "other"
	wantJournalError(t, run.Prepare(ctx, []OperationIntent{ops[0], invalid}), ErrWorkspaceMismatch)
	journal, err := store.ExecutionJournal(ctx, run.ID())
	if err != nil || journal.Prepared || len(journal.Operations) != 0 {
		t.Fatalf("failed preparation left data: %+v, %v", journal, err)
	}
	wantJournalError(t, run.Prepare(ctx, ops), nil)
	wantJournalError(t, run.Prepare(ctx, ops), ErrExecutionState)
	wantJournalError(t, run.RecordOutcome(ctx, 0, OperationApplied), ErrExecutionState)
	wantJournalError(t, run.StartOperation(ctx, 0, ops[1].Digest), ErrExecutionState)
	wantJournalError(t, run.StartOperation(ctx, 0, ops[0].Digest), nil)
	wantJournalError(t, run.StartOperation(ctx, 0, ops[0].Digest), ErrExecutionState)
	wantJournalError(t, run.Finish(ctx), ErrExecutionState)
	wantJournalError(t, run.RecordOutcome(ctx, 0, OperationApplied), nil)
	wantJournalError(t, run.RecordOutcome(ctx, 0, OperationNotApplied), ErrExecutionState)
	wantJournalError(t, run.Finish(ctx), nil)
	next, err := store.BeginExecution(ctx, plan)
	if err != nil || next.ID() <= run.ID() {
		t.Fatalf("next run %d after %d: %v", next.ID(), run.ID(), err)
	}
	wantJournalError(t, run.StartOperation(ctx, 1, ops[1].Digest), ErrExecutionState)
	wantJournalError(t, next.Finish(ctx), nil)

	journal, err = store.ExecutionJournal(ctx, run.ID())
	if err != nil || journal.Plan != plan || !journal.Prepared || journal.FinishedAt.IsZero() || len(journal.Operations) != 3 {
		t.Fatalf("finished journal: %+v, %v", journal, err)
	}
	for i, op := range journal.Operations {
		if op.Position != i || op.OperationIntent != ops[i] || op.ResultAt.IsZero() {
			t.Fatalf("operation %d: %+v", i, op)
		}
	}
	if journal.Operations[0].Status != OperationApplied || journal.Operations[0].StartedAt.IsZero() ||
		journal.Operations[1].Status != OperationSkipped || !journal.Operations[1].StartedAt.IsZero() {
		t.Fatalf("unexpected operation outcomes: %+v", journal.Operations)
	}
	if _, err := store.UnfinishedExecution(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("finished runs still held the lock: %v", err)
	}
}

func TestUncertainResultRetainsLockAndOriginalOutcome(t *testing.T) {
	store := openTestStore(t, privateTestDirectory(t))
	ctx := t.Context()
	plan := recordExecutionPlan(t, store)
	run, err := store.BeginExecution(ctx, plan)
	wantJournalError(t, err, nil)
	ops := executionIntents()
	wantJournalError(t, run.Prepare(ctx, ops), nil)
	wantJournalError(t, run.StartOperation(ctx, 0, ops[0].Digest), nil)
	wantJournalError(t, run.StartOperation(ctx, 1, ops[1].Digest), nil)
	wantJournalError(t, run.RecordOutcome(ctx, 0, OperationPartial), nil)
	wantJournalError(t, run.StartOperation(ctx, 2, ops[2].Digest), ErrExecutionState)
	wantJournalError(t, run.RecordOutcome(ctx, 1, OperationNotApplied), nil)
	wantJournalError(t, run.Finish(ctx), ErrExecutionState)
	evidence := sha256.Sum256([]byte("verified fixture"))
	wantJournalError(t, store.ReconcileOperation(ctx, run.ID(), 0, OperationNotApplied, evidence), ErrExecutionState)
	wantJournalError(t, run.Interrupt(ctx), nil)
	wantJournalError(t, store.ReleaseInterrupted(ctx, run.ID()), ErrExecutionState)
	wantJournalError(t, store.ReconcileOperation(ctx, run.ID(), 0, OperationNotApplied, Digest{}), ErrInvalidRecord)
	wantJournalError(t, store.ReconcileOperation(ctx, run.ID(), 1, OperationNotApplied, evidence), ErrExecutionState)
	wantJournalError(t, store.ReconcileOperation(ctx, run.ID(), 0, OperationNotApplied, evidence), nil)
	wantJournalError(t, store.ReconcileOperation(ctx, run.ID(), 0, OperationApplied, evidence), ErrExecutionState)
	wantJournalError(t, run.StartOperation(ctx, 2, ops[2].Digest), ErrExecutionState)
	wantJournalError(t, store.ReleaseInterrupted(ctx, run.ID()), nil)
	journal, err := store.ExecutionJournal(ctx, run.ID())
	if err != nil || journal.InterruptedAt.IsZero() || journal.FinishedAt.IsZero() || len(journal.Operations) != 3 {
		t.Fatalf("reconciled journal: %+v, %v", journal, err)
	}
	op := journal.Operations[0]
	if op.Status != OperationPartial || op.Reconciled != OperationNotApplied || op.ReconciledAt.IsZero() || op.Evidence != evidence {
		t.Fatalf("reconciled outcome lost original record: %+v", op)
	}
}

func TestExecutionJournalSurvivesProcessCrash(t *testing.T) {
	dir := privateTestDirectory(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	executable, err := os.Executable()
	wantJournalError(t, err, nil)
	child := exec.CommandContext(ctx, executable, "-test.run=^TestExecutionCrashChild$")
	child.Env = append(os.Environ(), "NETSTATE_TEST_CRASH_DIR="+dir)
	output, err := child.StdoutPipe()
	wantJournalError(t, err, nil)
	input, err := child.StdinPipe()
	wantJournalError(t, err, nil)
	defer input.Close()
	child.Stderr = os.Stderr
	wantJournalError(t, child.Start(), nil)
	t.Cleanup(func() {
		child.Process.Kill()
		child.Wait()
	})
	line, err := bufio.NewReader(output).ReadString('\n')
	if err != nil || line != "journal ready\n" {
		t.Fatalf("child did not start its journal: %q, %v", line, err)
	}
	assertOpenError(t, dir, ErrBusy)
	wantJournalError(t, child.Process.Kill(), nil)
	if err := child.Wait(); err == nil {
		t.Fatal("expected the writer to be killed")
	}

	inspect, err := OpenReadOnly(ctx, dir, workspace)
	wantJournalError(t, err, nil)
	id, err := inspect.UnfinishedExecution(ctx)
	wantJournalError(t, err, nil)
	before, err := inspect.ExecutionJournal(ctx, id)
	wantJournalError(t, err, nil)
	if len(before.Operations) != 3 || !before.InterruptedAt.IsZero() || before.Operations[1].Status != OperationStarted {
		t.Fatalf("read-only open altered the unfinished run: %+v", before)
	}
	wantJournalError(t, inspect.Close(), nil)

	store := openTestStore(t, dir)
	after, err := store.ExecutionJournal(ctx, id)
	wantJournalError(t, err, nil)
	if len(after.Operations) != 3 || after.InterruptedAt.IsZero() || after.Operations[0].Status != OperationApplied ||
		after.Operations[1].Status != OperationUnknown || after.Operations[1].ResultAt.IsZero() ||
		!after.Operations[1].StartedAt.Equal(before.Operations[1].StartedAt) || after.Operations[2].Status != OperationPending {
		t.Fatalf("unexpected journal after restart: %+v", after)
	}
	_, err = store.BeginExecution(ctx, after.Plan)
	wantJournalError(t, err, ErrExecutionLocked)
	wantJournalError(t, store.ReleaseInterrupted(ctx, id), ErrExecutionState)
	wantJournalError(t, store.Close(), nil)

	store = openTestStore(t, dir)
	still, err := store.ExecutionJournal(ctx, id)
	wantJournalError(t, err, nil)
	if !still.InterruptedAt.Equal(after.InterruptedAt) || still.Operations[1] != after.Operations[1] {
		t.Fatalf("second restart rewrote the interruption: %+v", still)
	}
	observation := observedFixture()
	observation.Device = after.Operations[1].Device
	observation.ObservedAt = time.Now().UTC()
	observation.Complete = true
	observation.Fields = observation.Fields[:1]
	observation.Fields[0].Resource = after.Operations[1].Resource
	snapshot := saveFixture(t, store, observation)
	wantJournalError(t, store.ResolveInterrupted(ctx, id, after.InterruptedAt, nil), ErrExecutionState)
	wantJournalError(t, store.ResolveInterrupted(ctx, id, after.InterruptedAt,
		[]OperationReadback{{Position: 1, Snapshot: snapshot, Outcome: OperationApplied}}), nil)
	resolved, err := store.ExecutionJournal(ctx, id)
	wantJournalError(t, err, nil)
	if resolved.FinishedAt.IsZero() || resolved.Operations[1].Status != OperationUnknown ||
		resolved.Operations[1].ReadbackSnapshot != snapshot || resolved.Operations[2].Status != OperationSkipped {
		t.Fatalf("readback did not close the interrupted run: %+v", resolved)
	}
	_, err = store.BeginExecution(ctx, after.Plan)
	wantJournalError(t, err, ErrExecutionState)
	newPlan := sha256.Sum256([]byte("new plan after reconciliation"))
	wantJournalError(t, store.Update(ctx, func(w *Write) error {
		return w.RecordPlan(Plan{Digest: newPlan, CreatedAt: time.Now()})
	}), nil)
	next, err := store.BeginExecution(ctx, newPlan)
	if err != nil || next.ID() <= id {
		t.Fatalf("recovery did not allow a new writer: %d, %v", next.ID(), err)
	}
	wantJournalError(t, next.Finish(ctx), nil)
}

func TestExecutionCrashChild(t *testing.T) {
	dir := os.Getenv("NETSTATE_TEST_CRASH_DIR")
	if dir == "" {
		t.Skip("run by crash recovery test")
	}
	store := openTestStore(t, dir)
	ctx := t.Context()
	plan := recordExecutionPlan(t, store)
	run, err := store.BeginExecution(ctx, plan)
	wantJournalError(t, err, nil)
	ops := executionIntents()
	wantJournalError(t, run.Prepare(ctx, ops), nil)
	wantJournalError(t, run.StartOperation(ctx, 0, ops[0].Digest), nil)
	wantJournalError(t, run.RecordOutcome(ctx, 0, OperationApplied), nil)
	wantJournalError(t, run.StartOperation(ctx, 1, ops[1].Digest), nil)
	fmt.Println("journal ready")
	os.Stdin.Read(make([]byte, 1))
	t.Fatal("expected the process to be interrupted")
}

func recordExecutionPlan(t *testing.T, store *Store) Digest {
	t.Helper()
	digest := sha256.Sum256([]byte("execution plan"))
	err := store.Update(t.Context(), func(w *Write) error {
		return w.RecordPlan(Plan{Digest: digest, CreatedAt: time.Now()})
	})
	wantJournalError(t, err, nil)
	return digest
}

func executionIntents() []OperationIntent {
	return []OperationIntent{
		{resource(intent.DeviceKind, "edge"), resource(intent.InterfaceKind, "uplink"), sha256.Sum256([]byte("first change"))},
		{resource(intent.DeviceKind, "core"), resource(intent.InterfaceKind, "downlink"), sha256.Sum256([]byte("second change"))},
		{resource(intent.DeviceKind, "edge"), resource(intent.InterfaceKind, "access"), sha256.Sum256([]byte("third change"))},
	}
}

func wantJournalError(t *testing.T, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

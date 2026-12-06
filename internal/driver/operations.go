package driver

import (
	"context"
	"encoding/json"
	"time"

	"github.com/xmahdi1/netstate/internal/intent"
)

// Target identifies an operation's device and exact capability. The caller
// binds live requests to an authorized session and supplies a bounded context.
type Target struct {
	Device     intent.ResourceID
	Capability CapabilityRequest
}

// Observer reads normalized configuration within the requested scope. Unknown
// state must remain distinct from confirmed absence.
type Observer interface {
	Observe(context.Context, ObservationRequest, ObservationReader) (Observation, error)
}

// ObservationReader exposes native read data for resources in the authorized
// request. The discovery service binds target, fields, and context.
type ObservationReader interface {
	ReadResource(intent.ResourceID) ([]byte, error)
}

type ObservationRequest struct {
	Target Target
	Scope  []intent.ManagedResourceFields
}

// Complete describes coverage of the requested fields for this observation.
type Observation struct {
	Device      intent.ResourceID
	Fingerprint string
	ObservedAt  time.Time
	Capability  CapabilityRequest
	Complete    bool
	Fields      []ObservedField
}

type ObservedField struct {
	Resource intent.ResourceID
	Field    intent.ManagedField
	State    intent.ObservationState
	Value    json.RawMessage // Canonical field value, present only for known values.
}

// Planner translates a semantic change into native operations without opening
// a device connection. The core decides scope, ordering and approval.
type Planner interface {
	Plan(context.Context, PlanRequest) ([]NativeOperation, error)
}

type ChangeKind string

const (
	ChangeCreate ChangeKind = "create"
	ChangeUpdate ChangeKind = "update"
	ChangeDelete ChangeKind = "delete"
)

type PlanRequest struct {
	Target   Target
	Resource intent.ResourceID
	Change   ChangeKind
	Before   []ObservedField
	After    []ObservedField
}

// NativeOperation carries a driver-defined operation kind and structured
// payload. The driver validates the payload against its concrete Go type before
// use. Preview is display text and must never be executed.
type NativeOperation struct {
	Resource intent.ResourceID
	Kind     string
	Payload  json.RawMessage
	Preview  string
}

type OperationRequest struct {
	Target    Target
	Operation NativeOperation
}

// WritePrecondition carries the verified baseline for a native sequence.
// The adapter checks the current state expected at NativeIndex.
type WritePrecondition struct {
	Request            OperationRequest
	Field              intent.ManagedField
	NativeIndex        int
	Fingerprint        string
	Baseline           json.RawMessage // Nil for confirmed absence.
	ReferencesRequired bool
	HighRisk           bool
}

// Executor applies an approved operation. A lost response after a possible
// write is OutcomeUnknown and requires reconciliation before another attempt.
type Executor interface {
	Execute(context.Context, OperationRequest) (MutationResult, error)
}

type MutationOutcome uint8

const (
	OutcomeUnknown MutationOutcome = iota
	OutcomeNotApplied
	OutcomeApplied
	OutcomePartial
)

type MutationResult struct {
	Outcome MutationOutcome
}

// Verifier checks expected normalized fields through a read-only session.
type Verifier interface {
	Verify(context.Context, VerificationRequest) (Observation, error)
}

type VerificationRequest struct {
	Target   Target
	Expected []ObservedField
}

// Recoverer executes a separately approved native recovery operation. Each
// supported recovery path requires its own capability and evidence.
type Recoverer interface {
	Recover(context.Context, OperationRequest) (MutationResult, error)
}

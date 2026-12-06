// Package preflight checks an approved execution plan before a writer can use it.
package preflight

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/state"
)

var (
	ErrPreview       = errors.New("review preview has no execution authority")
	ErrApproval      = errors.New("explicit approval is missing, mismatched, or expired")
	ErrAuthorization = errors.New("actor is not authorized for the approved change scope")
	ErrCapability    = errors.New("the write or read capability is unavailable")
	ErrObservation   = errors.New("fresh observations do not match the reviewed baseline")
	ErrIdentity      = errors.New("verified target identity or transport does not match the approved plan")
	ErrUnsafe        = errors.New("management reachability, reference, or recovery evidence is missing")
)

type Action string

const (
	ApproveAction         Action = "approve"
	ApplyAction           Action = "apply"
	ApproveRecoveryAction Action = "approve-recovery"
	RecoverAction         Action = "recover"
)

type Authorization struct {
	Action     Action
	Actor      string
	ApprovedBy string
	PlanID     planner.PlanDigest
	Policy     planner.PlanDigest
	Field      planner.Field
	Kind       driver.ChangeKind
	Capability driver.CapabilityRequest
	Risk       planner.RiskLevel
	Recovery   planner.RecoveryBinding
}

// Authorizer is provided by the trusted application. Actor identities come
// from its authenticated request context, and its policy covers the exact scope.
type Authorizer interface {
	Authorize(context.Context, Authorization) error
}

type WriteCheck struct {
	Target      driver.Target
	Field       planner.Field
	Fingerprint string
	Risk        planner.RiskLevel
}

type WriteEvidence struct {
	Target            driver.Target
	Fingerprint       string
	ManagementImpact  planner.ManagementImpact
	ReferencesChecked bool
	RecoveryReady     bool
}

// Verifier is the trusted read-only preflight adapter. Discover uses verified
// enrollment. CheckWrite verifies the enrolled write channel and credential
// scope, then checks current management and recovery evidence without a mutation.
type Verifier interface {
	Discover(context.Context, driver.ObservationRequest) (driver.Observation, error)
	CheckWrite(context.Context, WriteCheck) (WriteEvidence, error)
}

type SnapshotStore interface {
	Snapshot(context.Context, int64) (state.Snapshot, error)
	Observation(context.Context, int64, state.SnapshotKeyProvider) (driver.Observation, error)
}

type Gate struct {
	registry   driver.Registry
	authorizer Authorizer
	verifier   Verifier
	timeout    time.Duration
	now        func() time.Time
}

func New(registry driver.Registry, authorizer Authorizer, verifier Verifier, timeout time.Duration) (*Gate, error) {
	if authorizer == nil || verifier == nil || timeout <= 0 {
		return nil, ErrUnsafe
	}
	return &Gate{registry: registry, authorizer: authorizer, verifier: verifier, timeout: timeout, now: time.Now}, nil
}

type ApprovalRequest struct {
	Actor           string
	ConfirmedPlanID planner.PlanDigest
	ExpiresAt       time.Time
	AllowHighRisk   bool
}

// Approval is a decision issued by this gate for exactly one plan and policy.
// It cannot be constructed from request JSON. Issuing it performs no device I/O.
type Approval struct {
	gate      *Gate
	planID    planner.PlanDigest
	policy    planner.PlanDigest
	actor     string
	issuedAt  time.Time
	expiresAt time.Time
	highRisk  bool
	recovery  planner.RecoveryBinding
}

func (a Approval) PlanID() planner.PlanDigest        { return a.planID }
func (a Approval) Recovery() planner.RecoveryBinding { return a.recovery }

func (g *Gate) Approve(ctx context.Context, artifact planner.PlanArtifact, request ApprovalRequest) (Approval, error) {
	review, err := artifact.Review()
	if err != nil {
		return Approval{}, err
	}
	if review.PreviewOnly {
		return Approval{}, ErrPreview
	}
	now := g.now()
	if !artifact.IssuedForExecution() || !validActor(request.Actor) || request.ConfirmedPlanID == (planner.PlanDigest{}) ||
		request.ConfirmedPlanID != artifact.ID() || now.Before(review.CreatedAt) ||
		!request.ExpiresAt.After(now) || request.ExpiresAt.After(review.ExpiresAt) {
		return Approval{}, ErrApproval
	}
	approval := Approval{gate: g, planID: artifact.ID(), policy: review.Binding.PolicyDigest, actor: request.Actor,
		issuedAt: now, expiresAt: request.ExpiresAt, highRisk: request.AllowHighRisk}
	if review.Recovery != nil {
		approval.recovery = *review.Recovery
	}
	if err := g.authorize(ctx, approval, request.Actor, review, ApproveAction); err != nil {
		return Approval{}, err
	}
	if !approval.validAt(g.now(), review) {
		return Approval{}, ErrApproval
	}
	return approval, nil
}

type Request struct {
	Actor        string
	Artifact     []byte
	Current      planner.PlanInputs
	Key          planner.PlanKey
	Store        SnapshotStore
	SnapshotKeys state.SnapshotKeyProvider
	Native       map[planner.Field][]driver.NativeOperation
}

type Prepared struct {
	planID     planner.PlanDigest
	checkedAt  time.Time
	validUntil time.Time
	approval   Approval
	actor      string
	steps      []Step
	restored   []baselineRead
}

func (p Prepared) PlanID() planner.PlanDigest { return p.planID }
func (p Prepared) ValidUntil() time.Time      { return p.validUntil }

func (p Prepared) Operations(now time.Time) ([]driver.OperationRequest, error) {
	steps, err := p.Schedule(now)
	if err != nil {
		return nil, err
	}
	operations := make([]driver.OperationRequest, len(steps))
	for i, step := range steps {
		operations[i] = step.Request
	}
	return operations, nil
}

// Step is one native operation in the approved schedule. Dependencies are
// indexes into the schedule, including the preceding operation in a native sequence.
type Step struct {
	Field              planner.Field
	Kind               driver.ChangeKind
	Risk               planner.RiskLevel
	NativeIndex        int
	Request            driver.OperationRequest
	Digest             planner.PlanDigest
	DependsOn          []int
	Fingerprint        string
	Baseline           json.RawMessage // Nil for confirmed absence before the native sequence.
	ReferencesRequired bool
	readCapability     driver.CapabilityRequest
}

func (p Prepared) Schedule(now time.Time) ([]Step, error) {
	if !p.validAt(now) {
		return nil, ErrApproval
	}
	steps := slices.Clone(p.steps)
	for i := range steps {
		steps[i].Request.Operation.Payload = bytes.Clone(steps[i].Request.Operation.Payload)
		steps[i].DependsOn = slices.Clone(steps[i].DependsOn)
		steps[i].Baseline = bytes.Clone(steps[i].Baseline)
	}
	return steps, nil
}

// AuthorizeStep checks both actors again just before dispatch.
func (p Prepared) AuthorizeStep(ctx context.Context, position int) error {
	if p.approval.gate == nil || !p.validAt(p.approval.gate.now()) || position < 0 || position >= len(p.steps) {
		return ErrApproval
	}
	step := p.steps[position]
	for _, action := range []Action{ApproveAction, ApplyAction} {
		actor := p.actor
		if action == ApproveAction {
			actor = p.approval.actor
		}
		if err := p.approval.authorize(ctx, actor, action, step.Field, step.Kind, step.Risk, step.Request.Target.Capability); err != nil {
			return err
		}
	}
	if !p.validAt(p.approval.gate.now()) {
		return ErrApproval
	}
	return ctx.Err()
}

func (p Prepared) validAt(now time.Time) bool {
	return p.approval.gate != nil && !now.Before(p.checkedAt) && now.Before(p.validUntil)
}

// Check revalidates the artifact, approval, authorization and device evidence.
// The caller holds its execution locks and rechecks applicable preconditions
// immediately before dispatch. This package never calls a driver executor.
func (g *Gate) Check(ctx context.Context, approval Approval, request Request) (Prepared, error) {
	if err := ctx.Err(); err != nil {
		return Prepared{}, err
	}
	started := g.now()
	if approval.gate != g || started.Before(approval.issuedAt) || !started.Before(approval.expiresAt) || !validActor(request.Actor) {
		return Prepared{}, ErrApproval
	}
	artifact, err := planner.OpenPlanArtifact(request.Artifact, approval.planID)
	if err != nil {
		return Prepared{}, err
	}
	review, err := artifact.Review()
	if err != nil {
		return Prepared{}, err
	}
	if review.PreviewOnly {
		return Prepared{}, ErrPreview
	}
	if !approval.validAt(started, review) {
		return Prepared{}, ErrApproval
	}
	if err := artifact.CheckFreshness(started, request.Key, request.Current); err != nil {
		return Prepared{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, min(g.timeout, approval.expiresAt.Sub(started)))
	defer cancel()
	if err := g.authorize(ctx, approval, approval.actor, review, ApproveAction); err != nil {
		return Prepared{}, err
	}
	if err := g.authorize(ctx, approval, request.Actor, review, ApplyAction); err != nil {
		return Prepared{}, err
	}
	steps, err := g.checkOperations(review, request)
	if err != nil {
		return Prepared{}, err
	}
	if err := g.checkEvidence(ctx, started, review, request, steps); err != nil {
		return Prepared{}, err
	}
	if err := g.authorize(ctx, approval, approval.actor, review, ApproveAction); err != nil {
		return Prepared{}, err
	}
	if err := g.authorize(ctx, approval, request.Actor, review, ApplyAction); err != nil {
		return Prepared{}, err
	}
	if err := ctx.Err(); err != nil {
		return Prepared{}, err
	}
	checked := g.now()
	if !approval.validAt(checked, review) {
		return Prepared{}, ErrApproval
	}
	result := Prepared{planID: artifact.ID(), checkedAt: checked, validUntil: approval.expiresAt, approval: approval, actor: request.Actor, steps: steps}
	if review.Recovery != nil {
		result.restored = recoveryReadbacks(review.Changes, steps)
	}
	return result, nil
}

func (a Approval) validAt(now time.Time, review planner.PlanReview) bool {
	if review.Recovery == nil && a.recovery.Run != 0 || review.Recovery != nil && a.recovery != *review.Recovery {
		return false
	}
	return a.policy == review.Binding.PolicyDigest && !now.Before(review.CreatedAt) &&
		!now.Before(a.issuedAt) && now.Before(a.expiresAt) && !a.expiresAt.After(review.ExpiresAt)
}

func (g *Gate) authorize(ctx context.Context, approval Approval, actor string, review planner.PlanReview, action Action) error {
	for _, change := range review.Changes {
		if err := approval.authorize(ctx, actor, action, change.Field, change.Kind, change.Risk, *change.Apply); err != nil {
			return err
		}
	}
	return nil
}

func (a Approval) authorize(ctx context.Context, actor string, action Action, field planner.Field, kind driver.ChangeKind, risk planner.RiskLevel, capability driver.CapabilityRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if (kind == driver.ChangeDelete || risk == planner.RiskHigh) && !a.highRisk {
		return ErrApproval
	}
	if a.recovery.Run != 0 {
		if action == ApproveAction {
			action = ApproveRecoveryAction
		} else {
			action = RecoverAction
		}
	}
	if err := a.gate.authorizer.Authorize(ctx, Authorization{
		Action: action, Actor: actor, ApprovedBy: a.actor, PlanID: a.planID,
		Policy: a.policy, Field: field, Kind: kind, Capability: capability, Risk: risk, Recovery: a.recovery,
	}); err != nil {
		return checkError(ctx, ErrAuthorization)
	}
	return nil
}

func (g *Gate) checkOperations(review planner.PlanReview, request Request) ([]Step, error) {
	if len(request.Native) != len(review.Changes) {
		return nil, planner.ErrPlanMismatch
	}
	drivers := make(map[intent.ResourceID]intent.DriverRef, len(review.Binding.Targets))
	for _, target := range review.Binding.Targets {
		drivers[target.Device] = target.Driver
	}
	lastSteps := make(map[planner.Field]int, len(review.Changes))
	var steps []Step
	for _, change := range review.Changes {
		implementation, err := g.registry.Lookup(drivers[change.Device])
		if err != nil || implementation.Capabilities().Require(*change.Apply) != nil {
			return nil, ErrCapability
		}
		checked, err := planner.CheckNativeOperations(request.Key, change, request.Native[change.Field])
		if err != nil {
			return nil, err
		}
		var prerequisites []int
		for _, field := range change.DependsOn {
			prerequisites = append(prerequisites, lastSteps[field])
		}
		for i, operation := range checked {
			steps = append(steps, Step{
				Field: change.Field, Kind: change.Kind, Risk: change.Risk, NativeIndex: i, Request: operation,
				Digest: change.Native[i].PayloadDigest, DependsOn: prerequisites, ReferencesRequired: change.NeedsReferenceCheck(),
			})
			prerequisites = []int{len(steps) - 1}
		}
		lastSteps[change.Field] = len(steps) - 1
	}
	return steps, nil
}

func validActor(actor string) bool {
	return actor != "" && strings.TrimSpace(actor) == actor && strings.IndexFunc(actor, unicode.IsControl) < 0
}

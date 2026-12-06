package planner

import (
	"bytes"
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
)

const planVersion = "netstate.io/plan/v1alpha1"
const executionPlanVersion = "netstate.io/execution-plan/v1alpha1"
const recoveryPlanVersion = "netstate.io/recovery-plan/v1alpha1"
const maxPlanSize = 16 << 20

var (
	ErrInvalidPlan  = errors.New("invalid plan artifact")
	ErrPlanMismatch = errors.New("plan digest does not match the reviewed artifact")
	ErrStalePlan    = errors.New("plan inputs changed or the plan expired")
)

// PlanDigest is a SHA-256 digest encoded as lowercase hex in an artifact.
type PlanDigest [sha256.Size]byte

func (digest PlanDigest) MarshalText() ([]byte, error) {
	return hex.AppendEncode(nil, digest[:]), nil
}

func (digest *PlanDigest) UnmarshalText(text []byte) error {
	if len(text) != hex.EncodedLen(len(digest)) {
		return ErrInvalidPlan
	}
	_, err := hex.Decode(digest[:], text)
	return err
}

type PlanSnapshot struct {
	ID         int64             `json:"id"`
	Device     intent.ResourceID `json:"device"`
	Digest     PlanDigest        `json:"digest"`
	CapturedAt time.Time         `json:"capturedAt"`
}

type PlanTarget struct {
	Device           intent.ResourceID `json:"device"`
	Driver           intent.DriverRef  `json:"driver"`
	DriverDigest     PlanDigest        `json:"driverDigest"`
	CapabilityDigest PlanDigest        `json:"capabilityDigest"`
	Snapshots        []PlanSnapshot    `json:"snapshots"`
}

// PlanInputs identifies the trusted inputs current at the time of the preview.
// Callers resolve driver and capability digests and load snapshot metadata
// from their authorized state before building or checking a plan.
type PlanInputs struct {
	Desired      intent.CanonicalWorkspace
	EngineDigest PlanDigest
	PolicyDigest PlanDigest
	Targets      []PlanTarget
}

// PlanKey is a dedicated high-entropy workspace key. It is never serialized.
// Keyed commitments bind free text and native payloads without exposing them
// or publishing an unkeyed hash of potentially sensitive values.
type PlanKey [32]byte

type PlanRequest struct {
	Inputs    PlanInputs
	CreatedAt time.Time
	ExpiresAt time.Time
	Schedule  ScheduleResult
	Native    map[Field][]driver.NativeOperation
	Proposals []Change
}

type PlanBinding struct {
	Workspace     intent.ResourceID     `json:"workspace"`
	Mode          intent.ManagementMode `json:"mode"`
	DesiredDigest PlanDigest            `json:"desiredDigest"`
	EngineDigest  PlanDigest            `json:"engineDigest"`
	PolicyDigest  PlanDigest            `json:"policyDigest"`
	Targets       []PlanTarget          `json:"targets"`
}

// NativeAction previews a structured operation. The payload commitment binds
// the exact action without treating display text as an executable command.
type NativeAction struct {
	Kind          intent.Name       `json:"kind"`
	Resource      intent.ResourceID `json:"resource"`
	PayloadDigest PlanDigest        `json:"payloadDigest"`
}

type PlanChange struct {
	ScheduledChange
	ValueDigest *PlanDigest               `json:"redactedValueDigest,omitempty"`
	Native      []NativeAction            `json:"native,omitempty"`
	Apply       *driver.CapabilityRequest `json:"applyCapability,omitempty"`
}

type PlanProposal struct {
	Change
	ValueDigest *PlanDigest `json:"redactedValueDigest,omitempty"`
}

type PlanReview struct {
	APIVersion  string           `json:"apiVersion"`
	Binding     PlanBinding      `json:"binding"`
	CreatedAt   time.Time        `json:"createdAt"`
	ExpiresAt   time.Time        `json:"expiresAt"`
	PreviewOnly bool             `json:"previewOnly"`
	Changes     []PlanChange     `json:"changes"`
	Proposals   []PlanProposal   `json:"proposals,omitempty"`
	Blockers    []Blocker        `json:"blockers"`
	Recovery    *RecoveryBinding `json:"recovery,omitempty"`
}

type planFile struct {
	ID   PlanDigest      `json:"id"`
	Plan json.RawMessage `json:"plan"`
}

// PlanArtifact stores canonical bytes. Accessors return fresh copies so
// callers cannot mutate the reviewed plan after its digest was computed.
type PlanArtifact struct {
	id              PlanDigest
	data            []byte
	issuedExecution bool
}

func NewPlanArtifact(key PlanKey, request PlanRequest) (PlanArtifact, error) {
	return newPlanArtifact(key, request, nil, nil)
}

func newPlanArtifact(key PlanKey, request PlanRequest, apply map[Field]driver.CapabilityRequest, recovery *RecoveryBinding) (PlanArtifact, error) {
	binding, err := bindPlanInputs(key, request.Inputs)
	if err != nil {
		return PlanArtifact{}, err
	}
	if request.CreatedAt.IsZero() || !request.ExpiresAt.After(request.CreatedAt) ||
		len(request.Schedule.Blockers) != 0 && len(request.Schedule.Changes) != 0 ||
		len(request.Proposals) != 0 && len(request.Schedule.Blockers) == 0 {
		return PlanArtifact{}, ErrInvalidPlan
	}
	for _, target := range binding.Targets {
		for _, snapshot := range target.Snapshots {
			if snapshot.CapturedAt.After(request.CreatedAt) {
				return PlanArtifact{}, ErrInvalidPlan
			}
		}
	}
	changes, err := planChanges(key, binding, request.Schedule.Changes, request.Native)
	if err != nil {
		return PlanArtifact{}, err
	}
	proposals, err := planProposals(key, binding, request.Proposals)
	if err != nil {
		return PlanArtifact{}, err
	}
	blockers := slices.Clone(request.Schedule.Blockers)
	for _, blocker := range blockers {
		if !planFieldAllowed(binding, blocker.Field) || !validBlocker(blocker.Code) {
			return PlanArtifact{}, ErrInvalidPlan
		}
	}
	slices.SortFunc(blockers, func(a, b Blocker) int {
		if order := compareField(a.Field, b.Field); order != 0 {
			return order
		}
		return cmp.Compare(a.Code, b.Code)
	})
	review := PlanReview{
		APIVersion: planVersion, Binding: binding, CreatedAt: request.CreatedAt.UTC(),
		ExpiresAt: request.ExpiresAt.UTC(), PreviewOnly: true, Changes: changes, Proposals: proposals, Blockers: blockers, Recovery: recovery,
	}
	if apply != nil {
		if err := bindExecution(&review, request.Inputs.Desired, apply); err != nil {
			return PlanArtifact{}, err
		}
	}
	data, err := canonicalPlanJSON(review)
	if err != nil {
		return PlanArtifact{}, err
	}
	return PlanArtifact{id: contentDigest(data), data: data, issuedExecution: apply != nil}, nil
}

func (artifact PlanArtifact) ID() PlanDigest {
	return artifact.id
}

// IssuedForExecution identifies an artifact produced by the trusted builder
// in this process. Opening a file verifies its ID but cannot issue a plan.
func (artifact PlanArtifact) IssuedForExecution() bool {
	return artifact.issuedExecution
}

func (artifact PlanArtifact) MarshalJSON() ([]byte, error) {
	if len(artifact.data) == 0 {
		return nil, ErrInvalidPlan
	}
	return json.Marshal(planFile{ID: artifact.id, Plan: artifact.data})
}

func (artifact PlanArtifact) Review() (PlanReview, error) {
	var review PlanReview
	if err := jsonv2.Unmarshal(artifact.data, &review, jsonv2.RejectUnknownMembers(true)); err != nil {
		return PlanReview{}, ErrInvalidPlan
	}
	switch review.APIVersion {
	case planVersion:
		if !review.PreviewOnly || review.Recovery != nil || slices.ContainsFunc(review.Changes, func(change PlanChange) bool { return change.Apply != nil }) {
			return PlanReview{}, ErrInvalidPlan
		}
	case executionPlanVersion, recoveryPlanVersion:
		if review.PreviewOnly || (review.APIVersion == recoveryPlanVersion) != (review.Recovery != nil) || !validExecutionReview(review) {
			return PlanReview{}, ErrInvalidPlan
		}
	default:
		return PlanReview{}, ErrInvalidPlan
	}
	return review, nil
}

// ReadPlanArtifact bounds input before verifying the file's contents.
func ReadPlanArtifact(reader io.Reader, expected PlanDigest) (PlanArtifact, error) {
	data, err := io.ReadAll(io.LimitReader(reader, maxPlanSize+(1<<10)+1))
	if err != nil {
		return PlanArtifact{}, err
	}
	return OpenPlanArtifact(data, expected)
}

// OpenPlanArtifact checks the serialized plan against a digest obtained from
// trusted state or the review decision. The file's ID alone conveys no trust.
func OpenPlanArtifact(data []byte, expected PlanDigest) (PlanArtifact, error) {
	var file planFile
	if len(data) > maxPlanSize+(1<<10) || jsonv2.Unmarshal(data, &file, jsonv2.RejectUnknownMembers(true)) != nil {
		return PlanArtifact{}, ErrInvalidPlan
	}
	if file.ID != expected {
		return PlanArtifact{}, ErrPlanMismatch
	}
	payload := jsontext.Value(file.Plan)
	if len(payload) > maxPlanSize || payload.Canonicalize(jsontext.CanonicalizeRawInts(false), jsontext.CanonicalizeRawFloats(false)) != nil {
		return PlanArtifact{}, ErrInvalidPlan
	}
	if contentDigest(payload) != expected {
		return PlanArtifact{}, ErrPlanMismatch
	}
	artifact := PlanArtifact{id: expected, data: payload}
	if _, err := artifact.Review(); err != nil {
		return PlanArtifact{}, err
	}
	return artifact, nil
}

// CheckFreshness compares the exact reviewed inputs against trusted current
// inputs. Passing this check does not authorize applying a preview.
func (artifact PlanArtifact) CheckFreshness(now time.Time, key PlanKey, current PlanInputs) error {
	review, err := artifact.Review()
	if err != nil {
		return err
	}
	if now.Before(review.CreatedAt) || !now.Before(review.ExpiresAt) {
		return ErrStalePlan
	}
	return matchPlanInputs(key, current, review.Binding)
}

// CheckInputs checks archival inputs for a source plan. Authorization to
// dispatch still requires CheckFreshness on the exact new plan.
func (artifact PlanArtifact) CheckInputs(key PlanKey, current PlanInputs) error {
	review, err := artifact.Review()
	if err != nil {
		return err
	}
	return matchPlanInputs(key, current, review.Binding)
}

func matchPlanInputs(key PlanKey, current PlanInputs, reviewed PlanBinding) error {
	binding, err := bindPlanInputs(key, current)
	if err != nil {
		return ErrStalePlan
	}
	expected, err := canonicalPlanJSON(reviewed)
	if err != nil {
		return err
	}
	actual, err := canonicalPlanJSON(binding)
	if err != nil || !bytes.Equal(expected, actual) {
		return ErrStalePlan
	}
	return nil
}

func bindPlanInputs(key PlanKey, inputs PlanInputs) (PlanBinding, error) {
	workspace, mode := inputs.Desired.ID, inputs.Desired.Management.Mode
	if key == (PlanKey{}) || inputs.Desired.APIVersion != intent.V1Alpha1 ||
		!workspace.Name.Valid() || !validResource(workspace, workspace.Name, intent.WorkspaceKind) ||
		(mode != intent.ModeScoped && mode != intent.ModeAuthoritative) ||
		inputs.EngineDigest == (PlanDigest{}) || inputs.PolicyDigest == (PlanDigest{}) || len(inputs.Targets) == 0 {
		return PlanBinding{}, ErrInvalidPlan
	}
	inventory := make(map[intent.ResourceID]intent.DriverRef, len(inputs.Desired.Devices))
	for _, device := range inputs.Desired.Devices {
		if _, exists := inventory[device.ID]; exists {
			return PlanBinding{}, ErrInvalidPlan
		}
		inventory[device.ID] = device.Driver
	}
	targets := slices.Clone(inputs.Targets)
	slices.SortFunc(targets, func(a, b PlanTarget) int { return compareResource(a.Device, b.Device) })
	snapshots := make(map[int64]bool)
	for i, target := range targets {
		if !validResource(target.Device, workspace.Name, intent.DeviceKind) ||
			target.Driver == "" || target.Driver != inventory[target.Device] ||
			target.DriverDigest == (PlanDigest{}) || target.CapabilityDigest == (PlanDigest{}) ||
			i > 0 && targets[i-1].Device == target.Device {
			return PlanBinding{}, ErrInvalidPlan
		}
		target.Snapshots = slices.Clone(target.Snapshots)
		slices.SortFunc(target.Snapshots, func(a, b PlanSnapshot) int { return cmp.Compare(a.ID, b.ID) })
		for j, snapshot := range target.Snapshots {
			if snapshot.ID <= 0 || snapshots[snapshot.ID] || snapshot.Device != target.Device ||
				snapshot.Digest == (PlanDigest{}) || snapshot.CapturedAt.IsZero() {
				return PlanBinding{}, ErrInvalidPlan
			}
			snapshots[snapshot.ID] = true
			target.Snapshots[j].CapturedAt = snapshot.CapturedAt.UTC()
		}
		targets[i] = target
	}
	desired, err := canonicalPlanJSON(inputs.Desired)
	if err != nil {
		return PlanBinding{}, err
	}
	defer clear(desired)
	return PlanBinding{
		Workspace: workspace, Mode: mode, DesiredDigest: commitPlanValue(key, "desired", desired),
		EngineDigest: inputs.EngineDigest, PolicyDigest: inputs.PolicyDigest, Targets: targets,
	}, nil
}

func planChanges(key PlanKey, binding PlanBinding, schedule []ScheduledChange, operations map[Field][]driver.NativeOperation) ([]PlanChange, error) {
	seen := make(map[Field]bool, len(schedule))
	changes := make([]PlanChange, 0, len(schedule))
	for _, step := range schedule {
		change, ok := normalizeChange(binding.Workspace.Name, step.Change)
		if !ok || seen[step.Field] || !planFieldAllowed(binding, step.Field) || !validRisk(step) {
			return nil, ErrInvalidPlan
		}
		step.Change = change
		step.DependsOn = slices.Clone(step.DependsOn)
		slices.SortFunc(step.DependsOn, compareField)
		for i, prerequisite := range step.DependsOn {
			if !seen[prerequisite] || i > 0 && prerequisite == step.DependsOn[i-1] {
				return nil, ErrInvalidPlan
			}
		}
		seen[step.Field] = true
		public, digest, err := redactPlanChange(key, change)
		if err != nil {
			return nil, err
		}
		step.Change = public
		entry := PlanChange{ScheduledChange: step, ValueDigest: digest}
		for _, operation := range operations[step.Field] {
			action, err := summarizeNative(key, step.Field, operation)
			if err != nil {
				return nil, err
			}
			entry.Native = append(entry.Native, action)
		}
		changes = append(changes, entry)
	}
	for field := range operations {
		if !seen[field] {
			return nil, ErrInvalidPlan
		}
	}
	return changes, nil
}

func planProposals(key PlanKey, binding PlanBinding, candidates []Change) ([]PlanProposal, error) {
	changes := slices.Clone(candidates)
	slices.SortFunc(changes, func(a, b Change) int { return compareField(a.Field, b.Field) })
	proposals := make([]PlanProposal, 0, len(changes))
	for i, candidate := range changes {
		change, ok := normalizeChange(binding.Workspace.Name, candidate)
		if !ok || !planFieldAllowed(binding, candidate.Field) || (i > 0 && changes[i-1].Field == candidate.Field) {
			return nil, ErrInvalidPlan
		}
		public, digest, err := redactPlanChange(key, change)
		if err != nil {
			return nil, err
		}
		proposals = append(proposals, PlanProposal{Change: public, ValueDigest: digest})
	}
	return proposals, nil
}

func redactPlanChange(key PlanKey, change Change) (Change, *PlanDigest, error) {
	if !privateReviewField(change.Name) {
		return change, nil, nil
	}
	content, err := canonicalPlanJSON(change)
	if err != nil {
		return Change{}, nil, err
	}
	digest := commitPlanValue(key, "redacted-change", content)
	clear(content)
	change.Before, change.After = nil, nil
	return change, &digest, nil
}

func summarizeNative(key PlanKey, field Field, operation driver.NativeOperation) (NativeAction, error) {
	kind := intent.Name(operation.Kind)
	if !kind.Valid() || operation.Resource != field.Resource || len(operation.Payload) == 0 {
		return NativeAction{}, ErrInvalidPlan
	}
	content, err := canonicalPlanJSON(struct {
		Field   Field           `json:"field"`
		Kind    intent.Name     `json:"kind"`
		Payload json.RawMessage `json:"payload"`
	}{Field: field, Kind: kind, Payload: operation.Payload})
	if err != nil {
		return NativeAction{}, err
	}
	defer clear(content)
	return NativeAction{
		Kind: kind, Resource: operation.Resource, PayloadDigest: commitPlanValue(key, "native-operation", content),
	}, nil
}

func planFieldAllowed(binding PlanBinding, field Field) bool {
	return slices.ContainsFunc(binding.Targets, func(target PlanTarget) bool { return target.Device == field.Device }) &&
		validResource(field.Resource, binding.Workspace.Name, field.Resource.Kind) &&
		intent.SupportsManagedField(field.Resource.Kind, field.Name) &&
		(field.Resource.Kind != intent.InterfaceKind || field.Resource.Scope == field.Device.Scope)
}

func validRisk(step ScheduledChange) bool {
	risk, reason, blocker := assessRisk(step.Change, ChangeEvidence{
		ManagementImpact: ManagementPathUnaffected, ReferencesChecked: true,
	})
	return blocker == "" && risk == step.Risk && reason == step.RiskReason
}

func validBlocker(code BlockerCode) bool {
	switch code {
	case ObservationUnknown, InvalidObservation, IdentityMismatch, OwnershipRequired, BaselineMissing,
		ExternalDrift, UnverifiedCapability, ManagementPathRisk, UnverifiedManagement, UnverifiedReferences, ResourceStillInUse:
		return true
	default:
		return false
	}
}

func canonicalPlanJSON(value any) ([]byte, error) {
	data, err := jsonv2.Marshal(value)
	if err != nil || len(data) > maxPlanSize {
		return nil, ErrInvalidPlan
	}
	canonical := jsontext.Value(data)
	if err := canonical.Canonicalize(jsontext.CanonicalizeRawInts(false), jsontext.CanonicalizeRawFloats(false)); err != nil {
		return nil, ErrInvalidPlan
	}
	return canonical, nil
}

func contentDigest(data []byte) PlanDigest {
	return PlanDigest(sha256.Sum256(data))
}

func commitPlanValue(key PlanKey, purpose string, data []byte) PlanDigest {
	defer clear(key[:])
	mac := hmac.New(sha256.New, key[:])
	_, _ = mac.Write([]byte("netstate/plan/v1/" + purpose + "\x00"))
	_, _ = mac.Write(data)
	var digest PlanDigest
	mac.Sum(digest[:0])
	return digest
}

// SnapshotBinding references a saved observation by its encrypted payload
// checksum. Only observations used in the plan belong in the binding.
func SnapshotBinding(id int64, snapshot state.Snapshot) PlanSnapshot {
	return PlanSnapshot{ID: id, Device: snapshot.Device, Digest: PlanDigest(snapshot.Digest), CapturedAt: snapshot.CapturedAt}
}

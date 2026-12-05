package planner

import (
	"bytes"
	"container/heap"
	"encoding/json"
	"errors"
	"slices"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

var (
	ErrInvalidSchedule = errors.New("invalid change or ordering constraint")
	ErrDependencyCycle = errors.New("changes contain a dependency cycle")
)

type Dependency struct {
	Prerequisite Field `json:"prerequisite"`
	Dependent    Field `json:"dependent"`
}

type ManagementImpact uint8

const (
	ManagementImpactUnknown ManagementImpact = iota
	ManagementPathUnaffected
	ManagementPathAffected
)

// ChangeEvidence comes from the caller's trusted network observations. The
// zero value grants no evidence about reachability or remaining references.
type ChangeEvidence struct {
	ManagementImpact ManagementImpact
	// ReferencesChecked means unchanged references were checked and every
	// required detachment appears in the diff.
	ReferencesChecked bool
}

type ScheduleRequest struct {
	Diff         DiffResult
	Dependencies []Dependency
	Evidence     map[Field]ChangeEvidence
}

type RiskLevel string

const (
	RiskLow    RiskLevel = "low"
	RiskMedium RiskLevel = "medium"
	RiskHigh   RiskLevel = "high"
)

type RiskReason string

const (
	DescriptionOnly      RiskReason  = "description_only"
	AddsConfiguration    RiskReason  = "adds_configuration"
	ChangesNetworkState  RiskReason  = "changes_network_state"
	RemovesConfiguration RiskReason  = "removes_configuration"
	ManagementPathRisk   BlockerCode = "management_path_affected"
	UnverifiedManagement BlockerCode = "management_path_unknown"
	UnverifiedReferences BlockerCode = "references_unverified"
	ResourceStillInUse   BlockerCode = "resource_still_referenced"
)

type ScheduledChange struct {
	Change
	DependsOn  []Field    `json:"dependsOn,omitempty"`
	Risk       RiskLevel  `json:"risk"`
	RiskReason RiskReason `json:"riskReason"`
}

type ScheduleResult struct {
	Changes  []ScheduledChange `json:"changes"`
	Blockers []Blocker         `json:"blockers"`
}

// ScheduleChanges orders a semantic diff without opening a device session.
// A blocked diff or an unsafe transition yields no schedule.
func ScheduleChanges(request ScheduleRequest) (ScheduleResult, error) {
	if len(request.Diff.Blockers) != 0 {
		return ScheduleResult{Changes: []ScheduledChange{}, Blockers: slices.Clone(request.Diff.Blockers)}, nil
	}
	changes := slices.Clone(request.Diff.Changes)
	slices.SortFunc(changes, func(a, b Change) int { return compareField(a.Field, b.Field) })
	index := make(map[Field]int, len(changes))
	for position, change := range changes {
		if _, exists := index[change.Field]; exists {
			return ScheduleResult{}, ErrInvalidSchedule
		}
		normalized, ok := normalizeChange(changes[0].Device.Workspace, change)
		if !ok {
			return ScheduleResult{}, ErrInvalidSchedule
		}
		changes[position] = normalized
		index[change.Field] = position
	}
	for field, evidence := range request.Evidence {
		if _, exists := index[field]; !exists || evidence.ManagementImpact > ManagementPathAffected {
			return ScheduleResult{}, ErrInvalidSchedule
		}
	}
	graph := make([]scheduleNode, len(changes))
	for _, edge := range request.Dependencies {
		prerequisite, foundPrerequisite := index[edge.Prerequisite]
		dependent, foundDependent := index[edge.Dependent]
		if !foundPrerequisite || !foundDependent {
			return ScheduleResult{}, ErrInvalidSchedule
		}
		addDependency(graph, prerequisite, dependent)
	}

	result := ScheduleResult{Changes: []ScheduledChange{}, Blockers: []Blocker{}}
	for position, change := range changes {
		evidence := request.Evidence[change.Field]
		risk, reason, blocker := assessRisk(change, evidence)
		graph[position].change = ScheduledChange{Change: change, Risk: risk, RiskReason: reason}
		if blocker != "" {
			result.Blockers = append(result.Blockers, Blocker{Field: change.Field, Code: blocker})
		}
		if err := linkReferences(graph, index, changes, position, &result.Blockers); err != nil {
			return ScheduleResult{}, err
		}
	}
	order, err := topologicalOrder(graph)
	if err != nil {
		return ScheduleResult{}, err
	}
	if len(result.Blockers) != 0 {
		return result, nil
	}
	for _, position := range order {
		node := graph[position]
		for prerequisite := range node.prerequisites {
			node.change.DependsOn = append(node.change.DependsOn, changes[prerequisite].Field)
		}
		slices.SortFunc(node.change.DependsOn, compareField)
		result.Changes = append(result.Changes, node.change)
	}
	return result, nil
}

func normalizeChange(workspace intent.Name, change Change) (Change, bool) {
	if !workspace.Valid() || !validResource(change.Device, workspace, intent.DeviceKind) ||
		!validResource(change.Resource, workspace, change.Resource.Kind) ||
		!intent.SupportsManagedField(change.Resource.Kind, change.Name) ||
		(change.Resource.Kind == intent.InterfaceKind && change.Resource.Scope != change.Device.Scope) {
		return Change{}, false
	}
	var ok bool
	if change.Before != nil {
		change.Before, ok = normalizeValue(change.Field, change.Before)
		if !ok {
			return Change{}, false
		}
	}
	if change.After != nil {
		change.After, ok = normalizeValue(change.Field, change.After)
		if !ok {
			return Change{}, false
		}
	}
	switch change.Kind {
	case driver.ChangeCreate:
		return change, change.Before == nil && change.After != nil
	case driver.ChangeUpdate:
		return change, change.Before != nil && change.After != nil && !bytes.Equal(change.Before, change.After)
	case driver.ChangeDelete:
		return change, change.Before != nil && change.After == nil
	default:
		return Change{}, false
	}
}

func assessRisk(change Change, evidence ChangeEvidence) (RiskLevel, RiskReason, BlockerCode) {
	switch {
	case evidence.ManagementImpact == ManagementPathAffected:
		return "", "", ManagementPathRisk
	case change.Name == "description" && change.Kind != driver.ChangeDelete:
		return RiskLow, DescriptionOnly, ""
	case evidence.ManagementImpact != ManagementPathUnaffected:
		return "", "", UnverifiedManagement
	case requiresReferenceCheck(change) && !evidence.ReferencesChecked:
		return "", "", UnverifiedReferences
	case change.Kind == driver.ChangeDelete:
		return RiskHigh, RemovesConfiguration, ""
	case change.Kind == driver.ChangeCreate:
		return RiskMedium, AddsConfiguration, ""
	default:
		return RiskHigh, ChangesNetworkState, ""
	}
}

func requiresReferenceCheck(change Change) bool {
	return change.Kind != driver.ChangeCreate && (change.Name == "ipv4" || change.Name == "vlanId")
}

func linkReferences(graph []scheduleNode, index map[Field]int, changes []Change, position int, blockers *[]Blocker) error {
	change := changes[position]
	before, err := referencedFields(change.Field, change.Before)
	if err != nil {
		return err
	}
	after, err := referencedFields(change.Field, change.After)
	if err != nil {
		return err
	}
	for _, field := range after {
		target, found := index[field]
		if !found {
			continue
		}
		reference := changes[target]
		if reference.Kind == driver.ChangeDelete ||
			(reference.Name == "vlanId" && reference.Kind == driver.ChangeUpdate && slices.Contains(before, field)) {
			*blockers = append(*blockers, Blocker{Field: change.Field, Code: ResourceStillInUse})
			break
		}
		addDependency(graph, target, position)
	}
	for _, field := range before {
		if target, found := index[field]; found && !slices.Contains(after, field) && requiresReferenceCheck(changes[target]) {
			addDependency(graph, position, target)
		}
	}
	return nil
}

func referencedFields(field Field, value json.RawMessage) ([]Field, error) {
	if value == nil {
		return nil, nil
	}
	switch field.Name {
	case "switching":
		var switching intent.CanonicalSwitching
		if err := json.Unmarshal(value, &switching); err != nil {
			return nil, err
		}
		if switching.AccessSegment != nil {
			return []Field{{Device: field.Device, Resource: *switching.AccessSegment, Name: "vlanId"}}, nil
		}
		segments := make([]Field, 0, len(switching.AllowedSegments))
		for _, segment := range switching.AllowedSegments {
			segments = append(segments, Field{Device: field.Device, Resource: segment, Name: "vlanId"})
		}
		return segments, nil
	case "egress":
		var endpoint intent.CanonicalEndpoint
		if err := json.Unmarshal(value, &endpoint); err != nil {
			return nil, err
		}
		resource := intent.ResourceID{Workspace: field.Device.Workspace, ResourceRef: intent.ResourceRef{
			Kind: intent.InterfaceKind, Scope: field.Device.Scope, Name: endpoint.Interface.Name,
		}}
		return []Field{{Device: field.Device, Resource: resource, Name: "ipv4"}}, nil
	default:
		return nil, nil
	}
}

type scheduleNode struct {
	change        ScheduledChange
	prerequisites map[int]bool
	dependents    []int
}

func addDependency(graph []scheduleNode, prerequisite, dependent int) {
	node := &graph[dependent]
	if node.prerequisites == nil {
		node.prerequisites = make(map[int]bool)
	}
	if !node.prerequisites[prerequisite] {
		node.prerequisites[prerequisite] = true
		graph[prerequisite].dependents = append(graph[prerequisite].dependents, dependent)
	}
}

func topologicalOrder(graph []scheduleNode) ([]int, error) {
	remaining := make([]int, len(graph))
	ready := make(readyQueue, 0, len(graph))
	for position, node := range graph {
		remaining[position] = len(node.prerequisites)
		if remaining[position] == 0 {
			ready = append(ready, position)
		}
	}
	heap.Init(&ready)
	order := make([]int, 0, len(graph))
	for ready.Len() > 0 {
		position := heap.Pop(&ready).(int)
		order = append(order, position)
		for _, dependent := range graph[position].dependents {
			remaining[dependent]--
			if remaining[dependent] == 0 {
				heap.Push(&ready, dependent)
			}
		}
	}
	if len(order) != len(graph) {
		return nil, ErrDependencyCycle
	}
	return order, nil
}

type readyQueue []int

func (q readyQueue) Len() int           { return len(q) }
func (q readyQueue) Less(i, j int) bool { return q[i] < q[j] }
func (q readyQueue) Swap(i, j int)      { q[i], q[j] = q[j], q[i] }
func (q *readyQueue) Push(value any)    { *q = append(*q, value.(int)) }
func (q *readyQueue) Pop() any {
	last := len(*q) - 1
	value := (*q)[last]
	*q = (*q)[:last]
	return value
}

// Package assertion verifies network behavior from explicitly enrolled sources.
package assertion

import (
	"context"
	"errors"
	"net/netip"
	"regexp"
	"time"

	"github.com/xmahdi1/netstate/internal/intent"
)

var (
	ErrEnrollment = errors.New("invalid or duplicate probe enrollment")
	ErrProbe      = errors.New("probe could not establish an observation")
)

type Kind string

const (
	Reachability Kind = "reachability"
	Management   Kind = "management-reachability"
	Route        Kind = "route"
	Neighbor     Kind = "neighbor"
)

type Presence string

const (
	Present Presence = "present"
	Absent  Presence = "absent"
)

type Status string

const (
	Pass    Status = "pass"
	Fail    Status = "fail"
	Unknown Status = "unknown"
	Skipped Status = "skipped"
)

type Reason string

const (
	InvalidAssertion Reason = "invalid_assertion"
	NotAuthorized    Reason = "probe_not_authorized"
	ControlsFailed   Reason = "reachability_controls_failed"
	ProbeTimeout     Reason = "probe_timeout"
	ProbeFailed      Reason = "probe_failed"
	ProbeCanceled    Reason = "probe_canceled"
)

// Target is an exact probe authorization. A route can include the expected
// gateway and interface. A neighbor always identifies its interface.
type Target struct {
	Kind      Kind
	Address   netip.Addr
	Prefix    netip.Prefix
	Gateway   netip.Addr
	Interface string
}

type Request struct {
	Source intent.Name
	Target Target
}

// Controls verify that the source can reach a known listener and that the
// requested destination responds from a different enrolled vantage point.
type Controls struct {
	SourceDestination netip.Addr
	DestinationSource intent.Name
}

type Assertion struct {
	Name     intent.Name
	Request  Request
	Expect   Presence
	Optional bool
	Controls *Controls
}

type Observation struct {
	Request
	Identity string
	At       time.Time
	Presence Presence
	Reason   Reason
}

type Result struct {
	Assertion
	Observation Observation
	Controls    []Observation
	Status      Status
}

type Report []Result

func (r Report) Passed() bool {
	if len(r) == 0 {
		return false
	}
	for _, result := range r {
		if !result.Optional && result.Status != Pass {
			return false
		}
	}
	return true
}

// Prober is a trusted adapter bound to one vantage point. Its identity must
// identify the actual probe context even when that context is ephemeral.
type Prober interface {
	Identity() string
	Probe(context.Context, Target) (Presence, error)
}

type Enrollment struct {
	Source  intent.Name
	Prober  Prober
	Targets []Target
}

type Engine struct {
	sources map[intent.Name]vantage
	timeout time.Duration
}

type vantage struct {
	prober   Prober
	identity string
	targets  map[Target]bool
}

func New(entries []Enrollment, timeout time.Duration) (*Engine, error) {
	if len(entries) == 0 || timeout <= 0 {
		return nil, ErrEnrollment
	}
	engine := &Engine{sources: make(map[intent.Name]vantage, len(entries)), timeout: timeout}
	for _, entry := range entries {
		if !entry.Source.Valid() || entry.Prober == nil || len(entry.Targets) == 0 {
			return nil, ErrEnrollment
		}
		identity := entry.Prober.Identity()
		if identity == "" || engine.sources[entry.Source].prober != nil {
			return nil, ErrEnrollment
		}
		probe := vantage{prober: entry.Prober, identity: identity, targets: make(map[Target]bool, len(entry.Targets))}
		for _, target := range entry.Targets {
			if !target.valid() || probe.targets[target] {
				return nil, ErrEnrollment
			}
			probe.targets[target] = true
		}
		engine.sources[entry.Source] = probe
	}
	return engine, nil
}

// Verify runs bounded probes in assertion order. Any failed control makes a
// negative reachability assertion unknown.
func (e *Engine) Verify(ctx context.Context, assertions []Assertion) Report {
	report := make(Report, 0, len(assertions))
	for _, assertion := range assertions {
		report = append(report, e.verify(ctx, assertion))
	}
	return report
}

func (e *Engine) verify(ctx context.Context, assertion Assertion) Result {
	main := assertion.Request
	result := Result{Assertion: assertion, Observation: Observation{Request: main, At: time.Now().UTC()}, Status: Unknown}
	if err := ctx.Err(); err != nil {
		result.Status, result.Observation.Reason = Skipped, stoppedProbe(err)
		return result
	}
	if !assertion.Name.Valid() || !main.Target.valid() || (assertion.Expect != Present && assertion.Expect != Absent) {
		result.Observation.Reason = InvalidAssertion
		return result
	}
	if !e.authorized(main) {
		result.Observation.Reason = NotAuthorized
		return result
	}
	negative := assertion.Expect == Absent && main.Target.Kind == Reachability
	if negative {
		controls, ok := e.controls(assertion)
		if !ok {
			result.Observation.Reason = InvalidAssertion
			return result
		}
		for _, control := range controls {
			if !e.authorized(control) {
				result.Observation.Reason = NotAuthorized
				return result
			}
		}
		for _, control := range controls {
			result.Controls = append(result.Controls, e.observe(ctx, control))
		}
		for _, control := range result.Controls {
			if control.Presence != Present {
				result.Observation.Reason = ControlsFailed
				return result
			}
		}
	} else if assertion.Controls != nil || (main.Target.Kind == Management && assertion.Expect != Present) {
		result.Observation.Reason = InvalidAssertion
		return result
	}
	result.Observation = e.observe(ctx, main)
	switch result.Observation.Presence {
	case assertion.Expect:
		result.Status = Pass
	case Present, Absent:
		result.Status = Fail
	}
	return result
}

func (e *Engine) controls(a Assertion) ([]Request, bool) {
	c := a.Controls
	if c == nil || !validAddress(c.SourceDestination) || c.SourceDestination == a.Request.Target.Address ||
		!c.DestinationSource.Valid() || c.DestinationSource == a.Request.Source ||
		e.sources[c.DestinationSource].identity == e.sources[a.Request.Source].identity {
		return nil, false
	}
	return []Request{
		{Source: a.Request.Source, Target: Target{Kind: Reachability, Address: c.SourceDestination}},
		{Source: c.DestinationSource, Target: a.Request.Target},
	}, true
}

func (e *Engine) authorized(request Request) bool {
	v := e.sources[request.Source]
	return v.targets[request.Target] && v.prober.Identity() == v.identity
}

func (e *Engine) observe(ctx context.Context, request Request) Observation {
	v := e.sources[request.Source]
	result := Observation{Request: request, Identity: v.identity, At: time.Now().UTC()}
	// Authorization is rechecked at dispatch in case a source was replaced.
	if !e.authorized(request) {
		result.Reason = NotAuthorized
		return result
	}
	if err := ctx.Err(); err != nil {
		result.Reason = stoppedProbe(err)
		return result
	}
	ctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()
	presence, err := v.prober.Probe(ctx, request.Target)
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		result.Reason = ProbeTimeout
	case errors.Is(ctx.Err(), context.Canceled), errors.Is(err, context.Canceled):
		result.Reason = ProbeCanceled
	case err != nil || (presence != Present && presence != Absent):
		result.Reason = ProbeFailed
	default:
		result.Presence = presence
	}
	return result
}

func stoppedProbe(err error) Reason {
	if errors.Is(err, context.DeadlineExceeded) {
		return ProbeTimeout
	}
	return ProbeCanceled
}

var nativeInterface = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,14}$`)

func (t Target) valid() bool {
	switch t.Kind {
	case Reachability, Management:
		return validAddress(t.Address) && t.Prefix == (netip.Prefix{}) && t.Gateway == (netip.Addr{}) && t.Interface == ""
	case Route:
		return t.Prefix.Addr().Is4() && t.Prefix == t.Prefix.Masked() && t.Address == (netip.Addr{}) &&
			(t.Gateway == (netip.Addr{}) || validAddress(t.Gateway)) &&
			(t.Interface == "" || nativeInterface.MatchString(t.Interface))
	case Neighbor:
		return validAddress(t.Address) && t.Prefix == (netip.Prefix{}) && t.Gateway == (netip.Addr{}) &&
			nativeInterface.MatchString(t.Interface)
	default:
		return false
	}
}

func validAddress(address netip.Addr) bool {
	return address.Is4() && !address.IsUnspecified() && !address.IsLoopback() && !address.IsMulticast() &&
		address != netip.AddrFrom4([4]byte{255, 255, 255, 255})
}

package assertion

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"
)

type fixtureProbe struct {
	id      string
	measure func(context.Context, Target) (Presence, error)
	calls   int
}

func (p *fixtureProbe) Identity() string { return p.id }

func (p *fixtureProbe) Probe(ctx context.Context, target Target) (Presence, error) {
	p.calls++
	return p.measure(ctx, target)
}

func TestNegativeReachabilityNeedsBothIndependentControls(t *testing.T) {
	target := Target{Kind: Reachability, Address: netip.MustParseAddr("198.51.100.10")}
	health := Target{Kind: Reachability, Address: netip.MustParseAddr("192.0.2.1")}
	for _, test := range []struct {
		name      string
		controlID string
		control   Presence
		want      Status
		reason    Reason
		calls     int
	}{
		{"both controls passed", "destination-namespace", Present, Pass, "", 2},
		{"destination does not respond", "destination-namespace", Absent, Unknown, ControlsFailed, 1},
		{"same namespace", "source-namespace", Present, Unknown, InvalidAssertion, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := &fixtureProbe{id: "source-namespace", measure: func(_ context.Context, target Target) (Presence, error) {
				if target == health {
					return Present, nil
				}
				return Absent, nil
			}}
			control := &fixtureProbe{id: test.controlID, measure: func(context.Context, Target) (Presence, error) {
				return test.control, nil
			}}
			engine, err := New([]Enrollment{
				{Source: "client", Prober: source, Targets: []Target{target, health}},
				{Source: "near-target", Prober: control, Targets: []Target{target}},
			}, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			report := engine.Verify(t.Context(), []Assertion{{
				Name: "deny", Request: Request{Source: "client", Target: target}, Expect: Absent,
				Controls: &Controls{SourceDestination: health.Address, DestinationSource: "near-target"},
			}})
			result := report[0]
			if result.Status != test.want || result.Observation.Reason != test.reason ||
				source.calls != test.calls || report.Passed() != (test.want == Pass) {
				t.Fatalf("unexpected result %+v with %d calls", result, source.calls)
			}
		})
	}
}

func TestUnauthorizedTargetsAndChangedIdentityNeverDispatch(t *testing.T) {
	target := Target{Kind: Management, Address: netip.MustParseAddr("198.18.1.2")}
	source := &fixtureProbe{id: "lab-operator", measure: func(context.Context, Target) (Presence, error) {
		t.Error("unexpected dispatch")
		return Present, nil
	}}
	engine, err := New([]Enrollment{{Source: "operator", Prober: source, Targets: []Target{target}}}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for _, request := range []Request{
		{Source: "operator", Target: Target{Kind: Management, Address: netip.MustParseAddr("8.8.8.8")}},
		{Source: "operator", Target: Target{Kind: Reachability, Address: target.Address}},
		{Source: "other", Target: target},
	} {
		result := engine.Verify(t.Context(), []Assertion{{Name: "check", Request: request, Expect: Present}})[0]
		if result.Status != Unknown || result.Observation.Reason != NotAuthorized {
			t.Fatalf("unapproved request returned %+v", result)
		}
	}
	source.id = "replacement"
	result := engine.Verify(t.Context(), []Assertion{{
		Name: "check", Request: Request{Source: "operator", Target: target}, Expect: Present,
	}})[0]
	if result.Status != Unknown || result.Observation.Reason != NotAuthorized || source.calls != 0 {
		t.Fatalf("replacement vantage returned %+v, calls=%d", result, source.calls)
	}
}

func TestRequiredUnknownAndCanceledChecksDoNotPass(t *testing.T) {
	target := Target{Kind: Route, Prefix: netip.MustParsePrefix("198.51.100.0/24")}
	for _, test := range []struct {
		name    string
		measure func(context.Context, Target) (Presence, error)
		reason  Reason
	}{
		{"timeout", func(ctx context.Context, _ Target) (Presence, error) {
			<-ctx.Done()
			return "", ctx.Err()
		}, ProbeTimeout},
		{"infrastructure error", func(context.Context, Target) (Presence, error) {
			return Absent, errors.New("private error from a native probe")
		}, ProbeFailed},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := &fixtureProbe{id: "router", measure: test.measure}
			engine, err := New([]Enrollment{{Source: "router", Prober: source, Targets: []Target{target}}}, 20*time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}
			query := Assertion{Name: "route", Request: Request{Source: "router", Target: target}, Expect: Absent}
			report := engine.Verify(t.Context(), []Assertion{query})
			if report.Passed() || report[0].Status != Unknown || report[0].Observation.Reason != test.reason {
				t.Fatalf("probe failure treated as absence: %+v", report)
			}
			query.Optional = true
			if report := engine.Verify(t.Context(), []Assertion{query}); !report.Passed() || report[0].Status != Unknown {
				t.Fatalf("optional probe did not retain its result: %+v", report)
			}
			query.Optional = false
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if report := engine.Verify(ctx, []Assertion{query}); report.Passed() || report[0].Status != Skipped || source.calls != 2 {
				t.Fatalf("canceled probe reported %+v, calls=%d", report, source.calls)
			}
		})
	}
}

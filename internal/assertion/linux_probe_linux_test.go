package assertion

import (
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestNetworkAssertionsLab(t *testing.T) {
	phase := os.Getenv("NETSTATE_ASSERTION_PHASE")
	if phase == "" {
		t.Skip("run with the isolated open lab assertion mode")
	}
	netns, err := os.Readlink("/proc/thread-self/ns/net")
	if outer := os.Getenv("NETSTATE_ASSERTION_OUTER_NET"); err != nil || outer == "" || outer == netns || os.Getpid() <= 1 {
		t.Fatalf("expected the disposable open lab: %v", err)
	}
	if phase != "reachable" && phase != "blocked" && phase != "restored" {
		t.Fatalf("unexpected phase %q", phase)
	}
	tools := LinuxTools{NSEnter: fixtureTool(t, "nsenter"), IP: fixtureTool(t, "ip"), Ping: fixtureTool(t, "ping")}
	for _, wrongNamespace := range []string{"/proc/thread-self/ns/mnt", "/dev/null"} {
		file, err := os.Open(wrongNamespace)
		if err != nil {
			t.Fatal(err)
		}
		invalid, err := NewLinuxProbe(file, tools)
		file.Close()
		if err == nil {
			invalid.Close()
			t.Fatal("accepted a descriptor outside a network namespace")
		}
	}
	remote := Target{Kind: Reachability, Address: netip.MustParseAddr("198.51.100.10")}
	gateway := Target{Kind: Reachability, Address: netip.MustParseAddr("192.0.2.1")}
	management := Target{Kind: Management, Address: netip.MustParseAddr("198.18.1.2")}
	route := Target{Kind: Route, Prefix: netip.MustParsePrefix("198.51.100.0/24"),
		Gateway: netip.MustParseAddr("203.0.113.2"), Interface: "transit"}
	neighbor := Target{Kind: Neighbor, Address: gateway.Address, Interface: "eth0"}

	engine, err := New([]Enrollment{
		{Source: "client-a", Prober: fixtureNamespace(t, tools, "client-a"), Targets: []Target{remote, gateway, neighbor}},
		{Source: "router-b", Prober: fixtureNamespace(t, tools, "router-b"), Targets: []Target{remote}},
		{Source: "router-a", Prober: fixtureNamespace(t, tools, "router-a"), Targets: []Target{route}},
		{Source: "operator", Prober: fixtureNamespace(t, tools, "operator"), Targets: []Target{management}},
	}, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	assertions := []Assertion{
		{Name: "client-forwarding", Request: Request{Source: "client-a", Target: remote}, Expect: Present},
		{Name: "blocked-forwarding", Request: Request{Source: "client-a", Target: remote}, Expect: Absent,
			Controls: &Controls{SourceDestination: gateway.Address, DestinationSource: "router-b"}},
		{Name: "management", Request: Request{Source: "operator", Target: management}, Expect: Present},
		{Name: "remote-route", Request: Request{Source: "router-a", Target: route}, Expect: Present},
		{Name: "client-neighbor", Request: Request{Source: "client-a", Target: neighbor}, Expect: Present},
	}
	want := []Status{Pass, Fail, Pass, Pass, Pass}
	if phase == "blocked" {
		want[0], want[1] = Fail, Pass
	}
	report := engine.Verify(t.Context(), assertions)
	for i, result := range report {
		if result.Status != want[i] {
			t.Fatalf("%s from %s got %+v, want %s", result.Name, result.Request.Source, result, want[i])
		}
	}
	if len(report[1].Controls) != 2 || report[1].Controls[0].Presence != Present || report[1].Controls[1].Presence != Present {
		t.Fatal("negative assertion did not show working source and destination controls")
	}
	t.Logf("%s phase verified from client, router, and operator namespaces", phase)
}

func fixtureTool(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func fixtureNamespace(t *testing.T, tools LinuxTools, name string) *LinuxProbe {
	t.Helper()
	file, err := os.Open(filepath.Join("/run/netns", name))
	if err != nil {
		t.Fatal(err)
	}
	probe, err := NewLinuxProbe(file, tools)
	file.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := probe.Close(); err != nil {
			t.Error(err)
		}
	})
	return probe
}

package compiler_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/compiler"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

func TestCompileProducesStableOfflinePreview(t *testing.T) {
	directory := t.TempDir()
	files := []string{"switch-a.yaml", "switch-b.yaml", "switch-c.yaml"}
	for _, file := range files {
		name := strings.TrimSuffix(file, ".yaml")
		write(t, directory, file, deviceDocument(name, "example.mock"))
	}
	service := app.New("test")
	manifest := writeManifest(t, directory, files)
	first, err := service.Compile(context.Background(), manifest, compiler.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if first.Output == nil || !first.Output.Provisional || first.Output.Applicable || len(first.Diagnostics) != 0 {
		t.Fatalf("unexpected compile report: %+v", first)
	}
	if len(first.Output.Previews) != len(files) {
		t.Fatalf("got %d previews, want %d", len(first.Output.Previews), len(files))
	}
	for i, preview := range first.Output.Previews {
		name := strings.TrimSuffix(files[i], ".yaml")
		if preview.Device.Name != intent.Name(name) || preview.Text != fmt.Sprintf("mock device %q", name) ||
			preview.Profile.Transport != driver.TransportOffline || preview.Source != (intent.SourceLocation{File: files[i], Line: 2}) {
			t.Fatalf("unexpected preview: %+v", preview)
		}
	}
	want, err := os.ReadFile(filepath.Join("testdata", "offline.golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	checkGoldenReport(t, first, want)
	random := rand.New(rand.NewSource(42))
	shuffled := slices.Clone(files)
	for range 12 {
		random.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		writeManifest(t, directory, shuffled)
		report, err := service.Compile(context.Background(), manifest, compiler.Options{})
		if err != nil {
			t.Fatal(err)
		}
		checkGoldenReport(t, report, want)
	}
}

func checkGoldenReport(t *testing.T, report compiler.Report, want []byte) {
	t.Helper()
	got, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(got)+"\n" {
		t.Fatalf("compile report differs from the golden fixture\nwant:\n%s\ngot:\n%s", want, got)
	}
}

func TestCompileSelectsExplicitTargets(t *testing.T) {
	directory := t.TempDir()
	write(t, directory, "supported.yaml", deviceDocument("supported", "example.mock"))
	write(t, directory, "other.yaml", deviceDocument("other", "example.other"))
	manifest := writeManifest(t, directory, []string{"other.yaml", "supported.yaml"})
	service := app.New("test")
	options := compiler.Options{Targets: []compiler.Target{{Device: intent.NamedReference{Name: "supported"}}}}
	report, err := service.Compile(context.Background(), manifest, options)
	if err != nil || report.Output == nil || len(report.Output.Previews) != 1 || report.Output.Previews[0].Device.Name != "supported" {
		t.Fatalf("got %+v and %v, want only the explicitly selected preview", report, err)
	}
	all, err := service.Compile(context.Background(), manifest, compiler.Options{})
	checkDiagnostic(t, all, err, compiler.CodeUnknownDriver, "/resources/Device//other/driver")
	options.Targets = append(options.Targets, options.Targets[0])
	duplicate, err := service.Compile(context.Background(), manifest, options)
	checkDiagnostic(t, duplicate, err, compiler.CodeDuplicateTarget, "/resources/Device//supported")
}

func TestCompileReportsStablePathsAndCodes(t *testing.T) {
	directory := t.TempDir()
	device := deviceDocument("edge", "example.mock")
	write(t, directory, "edge.yaml", strings.Replace(device, "spec: {driver: example.mock}", "spec: {driver: example.mock, password: fixture}", 1))
	manifest := writeManifest(t, directory, []string{"edge.yaml"})
	service := app.New("test")
	badInput, err := service.Compile(context.Background(), manifest, compiler.Options{})
	checkDiagnostic(t, badInput, err, compiler.CodeInvalidInput, "/spec/password")
	if badInput.Diagnostics[0].File != "edge.yaml" {
		t.Fatalf("unexpected diagnostic source: %+v", badInput.Diagnostics[0])
	}

	write(t, directory, "edge.yaml", device)
	options := compiler.Options{Targets: []compiler.Target{{Device: intent.NamedReference{Name: "missing"}}}}
	missing, err := service.Compile(context.Background(), manifest, options)
	checkDiagnostic(t, missing, err, compiler.CodeUnknownTarget, "/resources/Device//missing")
	options.Targets[0] = compiler.Target{Device: intent.NamedReference{Name: "edge"}, Profile: &compiler.Profile{
		Platform: driver.MockPlatform, OSRelease: "fixture-v2", Transport: driver.TransportOffline,
	}}
	unsupported, err := service.Compile(context.Background(), manifest, options)
	checkDiagnostic(t, unsupported, err, compiler.CodeUnsupportedCapability, "/resources/Device//edge")

	write(t, directory, "duplicate.yaml", device)
	writeManifest(t, directory, []string{"edge.yaml", "duplicate.yaml"})
	badIntent, err := service.Compile(context.Background(), manifest, compiler.Options{})
	checkDiagnostic(t, badIntent, err, compiler.CodeInvalidIntent, "/devices")
}

func TestCompileRejectsUnrenderableIntent(t *testing.T) {
	directory := t.TempDir()
	write(t, directory, "edge.yaml", strings.Replace(deviceDocument("edge", "example.mock"), "spec: {driver: example.mock}", `spec:
  driver: example.mock
  interfaces: {uplink: Ethernet1}
---
apiVersion: netstate.io/v1alpha1
kind: InterfaceProfile
metadata: {name: uplinks}
spec:
  adminState: up
  targets: [{device: {name: edge}, interface: uplink}]`, 1))
	manifest := writeManifest(t, directory, []string{"edge.yaml"})
	report, err := app.New("test").Compile(context.Background(), manifest, compiler.Options{})
	checkDiagnostic(t, report, err, compiler.CodeUnsupportedCapability, "/resources/Device//edge/interfaces/uplink")
}

func TestCompilePassesOnlyTheTargetsTypedIntent(t *testing.T) {
	directory := t.TempDir()
	write(t, directory, "edge.yaml", `apiVersion: netstate.io/v1alpha1
kind: Device
metadata: {name: edge}
spec:
  driver: fixture.render
  interfaces: {uplink: Ethernet1}
---
apiVersion: netstate.io/v1alpha1
kind: Segment
metadata: {name: users}
spec:
  l2: {vlanId: 100}
---
apiVersion: netstate.io/v1alpha1
kind: InterfaceProfile
metadata: {name: uplinks}
spec:
  adminState: up
  switching: {mode: access, accessSegment: {name: users}}
  targets: [{device: {name: edge}, interface: uplink}]
`)
	write(t, directory, "other.yaml", deviceDocument("other", "fixture.render"))
	manifest := writeManifest(t, directory, []string{"other.yaml", "edge.yaml"})
	implementation := &recordingRenderer{}
	registry, err := driver.NewRegistry(driver.Mock{}, implementation)
	if err != nil {
		t.Fatal(err)
	}
	report := compiler.Compile(t.Context(), registry, manifest, compiler.Options{})
	if report.Output == nil || len(report.Output.Previews) != 2 || len(implementation.requests) != 2 {
		t.Fatalf("unexpected report: %+v", report)
	}
	edge, other := implementation.requests[0], implementation.requests[1]
	if edge.Device.Name != "edge" || len(edge.Intent.Interfaces) != 1 || len(edge.Intent.Segments) != 1 {
		t.Fatalf("unexpected edge request: %+v", edge)
	}
	uplink, segment := edge.Intent.Interfaces[0], edge.Intent.Segments[0]
	if uplink.Target.Interface.Native != "Ethernet1" || uplink.AdminState != intent.AdminUp ||
		uplink.Switching == nil || uplink.Switching.AccessSegment == nil || *uplink.Switching.AccessSegment != segment.ID ||
		segment.VLANID != 100 || !slices.Equal(segment.Members, []intent.ResourceID{edge.Device}) {
		t.Fatalf("unexpected interface or VLAN: %+v, %+v", uplink, segment)
	}
	if other.Device.Name != "other" || len(other.Intent.Interfaces) != 0 || len(other.Intent.Segments) != 0 {
		t.Fatalf("unexpected other request: %+v", other)
	}
	if preview := report.Output.Previews[0]; preview.Text != "fixture edge" || preview.Profile.Platform != "fixture" {
		t.Fatalf("unexpected preview: %+v", preview)
	}
}

type recordingRenderer struct {
	requests []driver.RenderRequest
}

func (*recordingRenderer) ID() intent.DriverRef { return "fixture.render" }

func (*recordingRenderer) Capabilities() driver.Capabilities {
	entries := make([]driver.Capability, 0, 2)
	for _, feature := range []driver.Feature{driver.FeatureInterface, driver.FeatureVLAN} {
		entries = append(entries, driver.Capability{
			CapabilityRequest: driver.CapabilityRequest{
				Platform: "fixture", OSRelease: "fixture-v1", Transport: driver.TransportOffline,
				Feature: feature, Operation: driver.OperationRender, Mode: intent.ModeScoped,
			},
			Evidence: driver.EvidenceFixture, EvidenceRef: "TestCompilePassesOnlyTheTargetsTypedIntent",
		})
	}
	return driver.Capabilities{Entries: entries}
}

func (renderer *recordingRenderer) Render(ctx context.Context, request driver.RenderRequest) (driver.NativePreview, error) {
	if err := ctx.Err(); err != nil {
		return driver.NativePreview{}, err
	}
	if err := renderer.Capabilities().RequireRender(request); err != nil {
		return driver.NativePreview{}, err
	}
	renderer.requests = append(renderer.requests, request)
	return driver.NativePreview{Text: "fixture " + string(request.Device.Name)}, nil
}

func TestCompileRejectsInvalidReferences(t *testing.T) {
	for _, test := range []struct {
		name   string
		source string
		path   string
	}{
		{
			name: "missing site",
			source: `apiVersion: netstate.io/v1alpha1
kind: Device
metadata: {name: other}
spec: {driver: example.mock, site: {name: missing}}`,
			path: "/devices",
		},
		{
			name: "missing link endpoint",
			source: `apiVersion: netstate.io/v1alpha1
kind: Link
metadata: {name: edge-link}
spec:
  endpoints:
    - {device: {name: edge}, interface: uplink}
    - {device: {name: missing}, interface: uplink}`,
			path: "/links",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			write(t, directory, "edge.yaml", `apiVersion: netstate.io/v1alpha1
kind: Device
metadata: {name: edge}
spec: {driver: example.mock, interfaces: {uplink: Ethernet1}}`)
			write(t, directory, "reference.yaml", test.source)
			manifest := writeManifest(t, directory, []string{"edge.yaml", "reference.yaml"})
			report, err := app.New("test").Compile(t.Context(), manifest, compiler.Options{})
			checkDiagnostic(t, report, err, compiler.CodeInvalidIntent, test.path)
			if !strings.Contains(report.Diagnostics[0].Message, "missing") {
				t.Errorf("reference diagnostic does not identify the missing object: %+v", report.Diagnostics[0])
			}
		})
	}
}

func TestCompileChecksCancellationBeforeLoading(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	report, err := app.New("test").Compile(ctx, filepath.Join(t.TempDir(), "missing.yaml"), compiler.Options{})
	checkDiagnostic(t, report, err, compiler.CodeCanceled, "/")
}

func checkDiagnostic(t *testing.T, report compiler.Report, err error, code compiler.Code, path string) {
	t.Helper()
	if err != nil || report.Output != nil || report.APIVersion != compiler.ReportVersion || len(report.Diagnostics) != 1 {
		t.Fatalf("unexpected failure report: %+v, %v", report, err)
	}
	got := report.Diagnostics[0]
	if got.Code != code || got.Path != path {
		t.Fatalf("got %+v, want %s at %s", got, code, path)
	}
	encoded, err := json.Marshal(report)
	if err != nil || strings.Contains(string(encoded), `"output"`) {
		t.Fatalf("failure report included output: %s (%v)", encoded, err)
	}
	var decoded compiler.Report
	if err := json.Unmarshal(encoded, &decoded); err != nil || !reflect.DeepEqual(decoded.Diagnostics, report.Diagnostics) {
		t.Fatalf("diagnostics did not round trip: %+v (%v)", decoded.Diagnostics, err)
	}
}

func deviceDocument(name, driverID string) string {
	return fmt.Sprintf("# Synthetic inventory\napiVersion: netstate.io/v1alpha1\nkind: Device\nmetadata: {name: %s}\nspec: {driver: %s}\n", name, driverID)
}

func writeManifest(t *testing.T, directory string, sources []string) string {
	t.Helper()
	encoded, err := json.Marshal(sources)
	if err != nil {
		t.Fatal(err)
	}
	return write(t, directory, "workspace.json", fmt.Sprintf(`{"apiVersion":"netstate.io/v1alpha1","kind":"Workspace","metadata":{"name":"demo"},"spec":{"sources":%s}}`, encoded))
}

func write(t *testing.T, directory, name, data string) string {
	t.Helper()
	path := filepath.Join(directory, name)
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

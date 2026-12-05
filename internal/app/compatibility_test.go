package app

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/drivers/linuxfrr"
	"github.com/xmahdi1/netstate/internal/drivers/srlinux"
	"github.com/xmahdi1/netstate/internal/intent"
)

type compatibilityMatrix struct {
	APIVersion string                       `json:"apiVersion"`
	Entries    []compatibilityEntry         `json:"entries"`
	Evidence   map[string]compatibilityTest `json:"evidence"`
}

type compatibilityKey struct {
	Driver intent.DriverRef `json:"driver"`
	driver.CapabilityRequest
}

type compatibilityEntry struct {
	compatibilityKey
	Certification string   `json:"certification"`
	Result        string   `json:"result"`
	Recovery      string   `json:"recovery"`
	Coverage      []string `json:"coverage"`
	Evidence      []string `json:"evidence"`
}

type compatibilityTest struct {
	Kind      string `json:"kind"`
	Path      string `json:"path"`
	Test      string `json:"test,omitempty"`
	CheckedOn string `json:"checkedOn"`
	Result    string `json:"result"`
	Image     string `json:"image,omitempty"`
}

func readCompatibilityMatrix(t *testing.T, root fs.FS) compatibilityMatrix {
	t.Helper()
	data, err := fs.ReadFile(root, "internal/app/testdata/compatibility.json")
	if err != nil {
		t.Fatal(err)
	}
	var matrix compatibilityMatrix
	if err := json.Unmarshal(data, &matrix, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}
	if matrix.APIVersion != "netstate.io/compatibility/v1alpha1" || len(matrix.Entries) == 0 {
		t.Fatal("missing or unsupported compatibility matrix")
	}
	return matrix
}

func TestReferenceCompatibilityMatrix(t *testing.T) {
	root := os.DirFS("../..")
	matrix := readCompatibilityMatrix(t, root)
	for id, evidence := range matrix.Evidence {
		t.Run(id, func(t *testing.T) {
			path, _, _ := strings.Cut(evidence.Path, "#")
			data, err := fs.ReadFile(root, path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := time.Parse(time.DateOnly, evidence.CheckedOn); err != nil {
				t.Fatal(err)
			}
			if evidence.Kind == "contract" && evidence.Test == "" {
				t.Fatal("contract evidence requires a test name")
			}
			if evidence.Test != "" && !bytes.Contains(data, []byte("func "+evidence.Test+"(")) {
				t.Fatalf("evidence test %q is missing from %s", evidence.Test, path)
			}
		})
	}

	registry, err := builtInDrivers()
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[compatibilityKey]bool, len(matrix.Entries))
	for _, entry := range matrix.Entries {
		if seen[entry.compatibilityKey] {
			t.Fatalf("duplicate capability for %s: %+v", entry.Driver, entry.CapabilityRequest)
		}
		seen[entry.compatibilityKey] = true
		implementation, err := registry.Lookup(entry.Driver)
		if err != nil {
			t.Fatal(err)
		}
		if err := matrix.validateEntry(entry, implementation.Capabilities()); err != nil {
			t.Errorf("%s %s: %v", entry.Driver, entry.Feature, err)
		}
	}
	for _, id := range []intent.DriverRef{linuxfrr.ID, srlinux.ID} {
		implementation, err := registry.Lookup(id)
		if err != nil {
			t.Fatal(err)
		}
		for _, capability := range implementation.Capabilities().Entries {
			if !seen[compatibilityKey{Driver: id, CapabilityRequest: capability.CapabilityRequest}] {
				t.Errorf("%s is missing from the matrix: %+v", id, capability.CapabilityRequest)
			}
		}
	}
}

func (matrix compatibilityMatrix) validateEntry(entry compatibilityEntry, capabilities driver.Capabilities) error {
	if entry.Result != "pass" || len(entry.Coverage) == 0 {
		return errors.New("certified coverage requires a passing result and a feature subset")
	}
	for _, item := range entry.Coverage {
		if strings.TrimSpace(item) == "" {
			return errors.New("empty feature coverage")
		}
	}
	if err := capabilities.Require(entry.CapabilityRequest); err != nil {
		return err
	}
	var wantCertification string
	switch entry.Operation {
	case driver.OperationRender:
		wantCertification = "render"
	case driver.OperationDiscover:
		wantCertification = "observed"
	case driver.OperationApply, driver.OperationVerify, driver.OperationRecover:
		wantCertification = "live-certified"
	}
	if wantCertification == "" || entry.Certification != wantCertification {
		return fmt.Errorf("%q certification does not match the %q operation", entry.Certification, entry.Operation)
	}
	evidencePath := ""
	for _, capability := range capabilities.Entries {
		if capability.CapabilityRequest == entry.CapabilityRequest {
			evidencePath = capability.EvidenceRef
			break
		}
	}
	var contract, lab, recovery bool
	for _, id := range entry.Evidence {
		evidence, exists := matrix.Evidence[id]
		if !exists || evidence.Result != "pass" {
			return fmt.Errorf("evidence %q is missing or did not pass", id)
		}
		switch evidence.Kind {
		case "contract":
			contract = true
		case "lab":
			lab = lab || evidence.Path == evidencePath
		case "recovery":
			recovery = true
		default:
			return fmt.Errorf("unknown evidence kind %q", evidence.Kind)
		}
	}
	if !contract || !lab {
		return errors.New("certification requires contract evidence and the driver lab reference")
	}
	switch entry.Recovery {
	case "not-tested":
		if entry.Operation == driver.OperationApply || entry.Operation == driver.OperationRecover {
			return errors.New("write operations require verified recovery")
		}
	case "verified":
		if !recovery {
			return errors.New("verified recovery requires passing recovery evidence")
		}
	default:
		return fmt.Errorf("unknown recovery level %q", entry.Recovery)
	}
	return nil
}

func TestCompatibilityDoesNotCertifyMissingEvidence(t *testing.T) {
	matrix := readCompatibilityMatrix(t, os.DirFS("../.."))
	registry, err := builtInDrivers()
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(matrix.Entries, func(entry compatibilityEntry) bool {
		return entry.Driver == linuxfrr.ID && entry.Operation == driver.OperationRender && entry.Feature == driver.FeatureInterface
	})
	if index < 0 {
		t.Fatal("missing reference interface render row")
	}
	base := matrix.Entries[index]
	implementation, err := registry.Lookup(base.Driver)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		change func(*compatibilityEntry)
	}{
		{"missing evidence", func(row *compatibilityEntry) { row.Evidence = nil }},
		{"unknown test ID", func(row *compatibilityEntry) { row.Evidence = []string{"unknown-id"} }},
		{"missing exact lab evidence", func(row *compatibilityEntry) {
			row.Evidence = []string{"linux-frr-contract", "mixed-ipv4"}
		}},
		{"skipped result", func(row *compatibilityEntry) { row.Result = "skip" }},
		{"unsupported release", func(row *compatibilityEntry) { row.OSRelease = "unverified-release" }},
		{"render presented as observation", func(row *compatibilityEntry) { row.Certification = "observed" }},
		{"render presented as live", func(row *compatibilityEntry) { row.Certification = "live-certified" }},
		{"recovery without evidence", func(row *compatibilityEntry) { row.Recovery = "verified" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := base
			test.change(&entry)
			if err := matrix.validateEntry(entry, implementation.Capabilities()); err == nil {
				t.Fatal("accepted an unverified claim")
			}
		})
	}
}

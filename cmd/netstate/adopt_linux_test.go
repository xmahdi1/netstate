package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
)

func TestAdoptPreviewsThenRecordsExactOwnership(t *testing.T) {
	options := adoptionFixture(t, "mtu", time.Now().Add(-time.Minute))
	base := append([]string{"adopt"}, options...)
	var stdout, stderr bytes.Buffer
	call := func(want int, arguments ...string) string {
		t.Helper()
		stdout.Reset()
		stderr.Reset()
		status := run(t.Context(), app.New(version), append(slices.Clone(base), arguments...), &stdout, &stderr)
		if status != want || (want == exitSuccess && stderr.Len() != 0) || (want != exitSuccess && stdout.Len() != 0) {
			t.Fatalf("adopt %v returned %d, want %d\nstdout: %s\nstderr: %s", arguments, status, want, &stdout, &stderr)
		}
		return stdout.String()
	}
	checkOwnership := func(want bool) {
		t.Helper()
		store, err := state.OpenReadOnly(t.Context(), options[3], "lab")
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		port := intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.InterfaceKind, Name: "uplink"}}
		ownership, err := store.Ownership(t.Context(), testReviewDevice(), port, "mtu")
		if !want {
			if !errors.Is(err, state.ErrNotFound) {
				t.Fatalf("preview or mismatched approval created ownership: %+v, %v", ownership, err)
			}
			return
		}
		if err != nil || ownership.Adoption == (state.Digest{}) {
			t.Fatalf("approved adoption missing: %+v, %v", ownership, err)
		}
		if other, err := store.Ownership(t.Context(), testReviewDevice(), port, "ipv4"); !errors.Is(err, state.ErrNotFound) {
			t.Fatalf("unselected field was adopted: %+v, %v", other, err)
		}
	}
	preview := call(exitSuccess, "--format", "json")
	var proposed app.AdoptionView
	if err := json.Unmarshal([]byte(preview), &proposed); err != nil || proposed.Adopted || len(proposed.Snapshot.Fields) != 1 ||
		proposed.Snapshot.Fields[0].Name != "mtu" || string(proposed.Snapshot.Fields[0].Value) != "1500" {
		t.Fatalf("unexpected adoption preview: %s, %v", preview, err)
	}
	checkOwnership(false)
	call(exitConflict, "--approve", strings.Repeat("1", 64))
	checkOwnership(false)
	id, err := proposed.ID.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	if output := call(exitSuccess, "--approve", string(id)); !strings.Contains(output, "Ownership recorded.") {
		t.Fatalf("missing confirmation: %s", output)
	}
	checkOwnership(true)
	call(exitConflict, "--approve", string(id))
	replaceAdoptionText(t, options[1], "    adopt:\n", "    ownership:\n")
	replaceAdoptionText(t, filepath.Join(filepath.Dir(options[1]), "network.yaml"), "      ipv4:", "      mtu: 1450\n      ipv4:")
	stdout.Reset()
	stderr.Reset()
	if status := run(t.Context(), app.New(version), append([]string{"drift"}, options...), &stdout, &stderr); status != exitSuccess ||
		!strings.Contains(stdout.String(), "Interface/uplink.mtu desired_change") {
		t.Fatalf("approved ownership missing from drift, status %d, stdout %q, stderr %q", status, &stdout, &stderr)
	}
}

func TestAdoptRejectsStaleAndUnknownFields(t *testing.T) {
	for _, test := range []struct {
		name  string
		field string
		age   time.Duration
		text  string
	}{
		{name: "stale", field: "mtu", age: time.Hour, text: "run discover again"},
		{name: "unknown", field: "adminState", age: time.Minute, text: "present observation"},
	} {
		t.Run(test.name, func(t *testing.T) {
			options := adoptionFixture(t, test.field, time.Now().Add(-test.age))
			var stdout, stderr bytes.Buffer
			status := run(t.Context(), app.New(version), append([]string{"adopt"}, options...), &stdout, &stderr)
			if status != exitConflict || stdout.Len() != 0 || !strings.Contains(stderr.String(), test.text) {
				t.Fatalf("adopt returned %d, stdout %q, stderr %q", status, &stdout, &stderr)
			}
		})
	}
}

func adoptionFixture(t *testing.T, field string, captured time.Time) []string {
	t.Helper()
	options := planningFixture(t, captured)
	replaceAdoptionText(t, options[1], "    ownership:\n", "    adopt:\n")
	replaceAdoptionText(t, options[1], "fields: [ipv4]", "fields: ["+field+"]")
	return options
}

func replaceAdoptionText(t *testing.T, path, old, updated string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(data, []byte(old)) {
		t.Fatalf("fixture source is missing %q: %v", old, err)
	}
	if err := os.WriteFile(path, bytes.Replace(data, []byte(old), []byte(updated), 1), 0600); err != nil {
		t.Fatal(err)
	}
}

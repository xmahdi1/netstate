// Package conformance provides shared tests for first-party driver packages.
package conformance

import (
	"context"
	"errors"
	"testing"

	"github.com/xmahdi1/netstate/internal/driver"
)

type RenderFixture struct {
	Request     driver.RenderRequest
	Unsupported driver.RenderRequest
	WantText    string
}

// CheckRender exercises the registered driver with a supported fixture and an
// unsupported request. Expected output comes from the driver package's test.
func CheckRender(t *testing.T, implementation driver.Driver, fixture RenderFixture) {
	t.Helper()
	registry, err := driver.NewRegistry(implementation)
	if err != nil {
		t.Fatal(err)
	}
	registered, err := registry.Lookup(implementation.ID())
	if err != nil {
		t.Fatal(err)
	}
	renderer, ok := registered.(driver.Renderer)
	if !ok {
		t.Fatal("registered driver does not implement rendering")
	}
	if err := registered.Capabilities().RequireRender(fixture.Request); err != nil {
		t.Fatalf("supported fixture lacks a matching capability: %v", err)
	}
	for range 2 {
		got, err := renderer.Render(t.Context(), fixture.Request)
		if err != nil || got.Text != fixture.WantText {
			t.Fatalf("preview = %q, err = %v, want %q", got.Text, err, fixture.WantText)
		}
	}
	got, err := renderer.Render(t.Context(), fixture.Unsupported)
	if got.Text != "" || !errors.Is(err, driver.ErrUnsupportedFeature) {
		t.Fatalf("unsupported request returned %q, %v", got.Text, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err = renderer.Render(ctx, fixture.Request)
	if got.Text != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled request returned %q, %v", got.Text, err)
	}
}

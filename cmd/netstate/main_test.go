package main

import (
	"bytes"
	"context"
	"testing"

	"github.com/xmahdi1/netstate/internal/app"
)

func TestRun(t *testing.T) {
	const expectedHelp = "Usage: netstate <init|validate|compile|generate|schema|discover|adopt|plan|show|apply|verify|rollback|reconcile|drift|history|serve|version> [options]\n" +
		"Usage: netstate --server URL --token-file FILE [--ca-file FILE] [--workspace ID] <command> [options]\n"
	tests := []struct {
		name       string
		args       []string
		wantStatus int
		wantStdout string
		wantStderr string
	}{
		{name: "default help", wantStdout: expectedHelp},
		{name: "explicit help", args: []string{"--help"}, wantStdout: expectedHelp},
		{name: "short help", args: []string{"-h"}, wantStdout: expectedHelp},
		{name: "version flag", args: []string{"--version"}, wantStdout: "netstate 0.0.0-dev\n"},
		{name: "version command", args: []string{"version"}, wantStdout: "netstate 0.0.0-dev\n"},
		{
			name: "unsupported command", args: []string{"deploy"}, wantStatus: 2,
			wantStderr: "netstate: unknown command or unexpected arguments\n" + expectedHelp,
		},
		{
			name: "unexpected argument", args: []string{"--version", "extra"}, wantStatus: 2,
			wantStderr: "netstate: unknown command or unexpected arguments\n" + expectedHelp,
		},
		{
			name: "unapproved apply", args: []string{"apply", "plan.json"}, wantStatus: 6,
			wantStderr: "netstate: pass --allow-lab-write and --approve with the reviewed plan ID\n",
		},
		{
			name: "serve requires config", args: []string{"serve"}, wantStatus: 2,
			wantStderr: "netstate: usage: netstate serve --config FILE\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if status := run(t.Context(), app.New(version), tt.args, &stdout, &stderr); status != tt.wantStatus {
				t.Errorf("exit status = %d, want %d", status, tt.wantStatus)
			}
			if got := stdout.String(); got != tt.wantStdout {
				t.Errorf("stdout = %q, want %q", got, tt.wantStdout)
			}
			if got := stderr.String(); got != tt.wantStderr {
				t.Errorf("stderr = %q, want %q", got, tt.wantStderr)
			}
		})
	}
}

func TestRunCancelledVersion(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	var stdout, stderr bytes.Buffer
	if status := run(ctx, app.New(version), []string{"version"}, &stdout, &stderr); status != 1 {
		t.Errorf("exit status = %d, want 1", status)
	}
	if got := stdout.String(); got != "" {
		t.Errorf("stdout = %q, want empty", got)
	}
	if got := stderr.String(); got != "netstate: context canceled\n" {
		t.Errorf("stderr = %q, want cancellation diagnostic", got)
	}
}

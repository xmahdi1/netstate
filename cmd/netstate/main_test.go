package main

import (
	"bytes"
	"testing"
)

func TestRun(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantStatus int
		wantStdout string
		wantStderr string
	}{
		{name: "default help", wantStdout: usage},
		{name: "explicit help", args: []string{"--help"}, wantStdout: usage},
		{name: "short help", args: []string{"-h"}, wantStdout: usage},
		{name: "version", args: []string{"--version"}, wantStdout: "netstate 0.0.0-dev\n"},
		{
			name: "unsupported command", args: []string{"deploy"}, wantStatus: 2,
			wantStderr: "netstate: expected --help or --version\n" + usage,
		},
		{
			name: "unexpected argument", args: []string{"--version", "extra"}, wantStatus: 2,
			wantStderr: "netstate: expected --help or --version\n" + usage,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if status := run(tt.args, &stdout, &stderr); status != tt.wantStatus {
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

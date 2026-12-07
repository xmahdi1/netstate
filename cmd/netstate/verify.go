package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/state"
)

func verifyCommand(ctx context.Context, service app.Service, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("verify", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	request := app.LabVerifyRequest{}
	flags.Func("run", "finished execution run ID", historyID(&request.Run))
	flags.StringVar(&request.Artifact, "plan", "", "exact plan file used by the run")
	flags.StringVar(&request.Manifest, "f", app.ManifestName, "workspace manifest used for the plan")
	flags.StringVar(&request.Enrollment, "enrollment", "", "trusted local lab enrollment file")
	flags.StringVar(&request.StateDir, "state-dir", "", "existing workspace state directory")
	flags.StringVar(&request.KeyFile, "key-file", "", "private snapshot key file")
	format := flags.String("format", "human", "output format (human or json)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(stdout)
			fmt.Fprintln(stdout, "Usage: netstate verify --run ID --plan FILE --enrollment FILE --state-dir DIR --key-file FILE [options]")
			flags.PrintDefaults()
			return exitSuccess
		}
		return cliError(stderr, exitUsage, err)
	}
	if flags.NArg() != 0 || request.Run <= 0 || request.Artifact == "" || request.Manifest == "" ||
		request.Enrollment == "" || request.StateDir == "" || request.KeyFile == "" {
		return cliError(stderr, exitUsage, errors.New("verify requires --run, --plan, --enrollment, --state-dir, and --key-file"))
	}
	if *format != "human" && *format != "json" {
		return cliError(stderr, exitUsage, errors.New("format must be human or json"))
	}
	view, err := service.VerifyLab(ctx, request)
	if err != nil {
		if errors.Is(err, state.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return cliError(stderr, exitConflict, err)
		}
		return cliError(stderr, applyStatus(err), err)
	}
	status := exitSuccess
	if view.Status != state.VerificationPass {
		status = exitApplyUnknown
	}
	if *format == "json" {
		return outputResult(stderr, status, writeJSON(stdout, view))
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Run %d  %s  %s\n", view.Run, fieldLabel(view.Field), view.Status)
	fmt.Fprintf(&text, "  Expected %s\n", view.Expected)
	if len(view.Observed) != 0 {
		fmt.Fprintf(&text, "  Observed %s (snapshot %d)\n", view.Observed, view.SnapshotID)
	}
	if view.Reason != "" {
		fmt.Fprintf(&text, "  %s\n", view.Reason)
	}
	_, err = io.WriteString(stdout, text.String())
	return outputResult(stderr, status, err)
}

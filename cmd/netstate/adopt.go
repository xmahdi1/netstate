package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/state"
)

func adoptCommand(ctx context.Context, service app.Service, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("adopt", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	request := app.AdoptRequest{}
	flags.StringVar(&request.Manifest, "f", app.ManifestName, "workspace manifest")
	flags.StringVar(&request.StateDir, "state-dir", "", "existing workspace state directory")
	flags.StringVar(&request.KeyFile, "key-file", "", "private snapshot key file")
	flags.Int64Var(&request.SnapshotID, "snapshot", 0, "saved snapshot ID")
	format := flags.String("format", "human", "output format (human or json)")
	approval := flags.String("approve", "", "exact adoption ID from the preview")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(stdout)
			fmt.Fprintln(stdout, "Usage: netstate adopt --snapshot ID --state-dir DIR --key-file FILE [options]")
			flags.PrintDefaults()
			return exitSuccess
		}
		return cliError(stderr, exitUsage, err)
	}
	if *format != "human" && *format != "json" {
		return cliError(stderr, exitUsage, errors.New("format must be human or json"))
	}
	if flags.NArg() != 0 || request.Manifest == "" || request.SnapshotID <= 0 || request.StateDir == "" || request.KeyFile == "" {
		return cliError(stderr, exitUsage, errors.New("adoption requires --snapshot, --state-dir, and --key-file"))
	}
	if *approval != "" && (request.Approval.UnmarshalText([]byte(*approval)) != nil || request.Approval == (planner.PlanDigest{})) {
		return cliError(stderr, exitUsage, errors.New("pass the exact adoption ID from the preview"))
	}
	view, err := service.Adopt(ctx, request, time.Now())
	switch {
	case errors.Is(err, app.ErrAdoptionScope):
		return cliError(stderr, exitUsage, err)
	case errors.Is(err, state.ErrInvalidApproval):
		return cliError(stderr, exitConflict, errors.New("adoption ID differs from the selected snapshot or fields. Preview again"))
	case errors.Is(err, state.ErrConflict):
		return cliError(stderr, exitConflict, errors.New("one or more fields already have recorded ownership"))
	case errors.Is(err, state.ErrUnobservedField), errors.Is(err, app.ErrStaleObservation), errors.Is(err, state.ErrExecutionLocked),
		errors.Is(err, state.ErrNotFound), errors.Is(err, os.ErrNotExist), errors.Is(err, state.ErrBusy),
		errors.Is(err, state.ErrWorkspaceMismatch), errors.Is(err, state.ErrUnsupportedVersion):
		return cliError(stderr, exitConflict, err)
	case err != nil:
		return planningError(stderr, err)
	}
	if *format == "json" {
		return outputResult(stderr, exitSuccess, writeJSON(stdout, view))
	}
	if _, err := fmt.Fprintf(stdout, "Adoption %x\n", view.ID[:]); err != nil {
		return outputResult(stderr, exitSuccess, err)
	}
	if err := printSnapshot(stdout, view.Snapshot); err != nil {
		return outputResult(stderr, exitSuccess, err)
	}
	if view.Adopted {
		_, err = fmt.Fprintln(stdout, "Ownership recorded.")
	} else {
		_, err = fmt.Fprintln(stdout, "Preview only. Pass this ID with --approve to record ownership.")
	}
	return outputResult(stderr, exitSuccess, err)
}

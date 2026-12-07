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
	"github.com/xmahdi1/netstate/internal/execution"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/preflight"
	"github.com/xmahdi1/netstate/internal/state"
)

const (
	exitApplyFailed  = 4
	exitApplyUnknown = 5
	exitUnauthorized = 6
	exitRecovered    = 8
)

func applyCommand(ctx context.Context, service app.Service, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("apply", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	request := app.LabApplyRequest{}
	flags.StringVar(&request.Manifest, "f", app.ManifestName, "workspace manifest")
	flags.StringVar(&request.StateDir, "state-dir", "", "existing workspace state directory")
	flags.StringVar(&request.KeyFile, "key-file", "", "private snapshot key file")
	flags.StringVar(&request.Enrollment, "enrollment", "", "trusted local lab enrollment file")
	flags.StringVar(&request.SourceArtifact, "source-plan", "", "original plan file when applying a recovery plan")
	flags.BoolVar(&request.AllowWrite, "allow-lab-write", false, "permit the reviewed Linux lab MTU write")
	approve := flags.String("approve", "", "exact plan ID from review")
	format := flags.String("format", "human", "output format (human or json)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(stdout)
			fmt.Fprintln(stdout, "Usage: netstate apply --allow-lab-write --approve ID --enrollment FILE --state-dir DIR --key-file FILE [options] plan.json")
			flags.PrintDefaults()
			return exitSuccess
		}
		return cliError(stderr, exitUsage, err)
	}
	if !request.AllowWrite || *approve == "" {
		return cliError(stderr, exitUnauthorized, errors.New("pass --allow-lab-write and --approve with the reviewed plan ID"))
	}
	if *format != "human" && *format != "json" {
		return cliError(stderr, exitUsage, errors.New("format must be human or json"))
	}
	if request.Confirmed.UnmarshalText([]byte(*approve)) != nil || request.Confirmed == (planner.PlanDigest{}) {
		return cliError(stderr, exitUsage, errors.New("pass the exact plan ID from review"))
	}
	if flags.NArg() != 1 || request.Manifest == "" || request.Enrollment == "" || request.StateDir == "" || request.KeyFile == "" {
		return cliError(stderr, exitUsage, errors.New("apply requires a plan file, --enrollment, --state-dir, and --key-file"))
	}
	request.Artifact = flags.Arg(0)
	view, err := service.ApplyLab(ctx, request, time.Now())
	status := applyStatus(err)
	if err == nil && view.Run.Recovery == state.RecoveryRecovered {
		status = exitRecovered
	}
	if view.Run.ID != 0 {
		var outputErr error
		if *format == "json" {
			outputErr = writeJSON(stdout, view)
		} else {
			outputErr = printHistory(stdout, app.HistoryView{Workspace: view.Workspace, Runs: []app.HistoryRun{view.Run}}, true)
		}
		if outputErr != nil {
			return cliError(stderr, max(status, exitFailure), outputErr)
		}
	}
	if err != nil {
		return cliError(stderr, status, err)
	}
	return status
}

func applyStatus(err error) int {
	switch {
	case err == nil:
		return exitSuccess
	case errors.Is(err, execution.ErrReobserve), errors.Is(err, execution.ErrJournal), errors.Is(err, execution.ErrManualRecovery):
		return exitApplyUnknown
	case errors.Is(err, execution.ErrNotApplied):
		return exitApplyFailed
	case errors.Is(err, preflight.ErrApproval), errors.Is(err, preflight.ErrAuthorization):
		return exitUnauthorized
	case errors.Is(err, app.ErrLabApplyScope), errors.Is(err, state.ErrUnsupportedPlatform), errors.Is(err, planner.ErrInvalidPlan):
		return exitUsage
	case errors.Is(err, planner.ErrStalePlan), errors.Is(err, planner.ErrPlanMismatch), errors.Is(err, app.ErrStaleObservation),
		errors.Is(err, app.ErrMissingObservation), errors.Is(err, preflight.ErrPreview), errors.Is(err, preflight.ErrUnsafe),
		errors.Is(err, preflight.ErrIdentity), errors.Is(err, preflight.ErrObservation), errors.Is(err, preflight.ErrCapability),
		errors.Is(err, execution.ErrPrecondition), errors.Is(err, state.ErrExecutionLocked), errors.Is(err, state.ErrExecutionState),
		errors.Is(err, state.ErrBusy), errors.Is(err, os.ErrExist):
		return exitConflict
	default:
		return exitFailure
	}
}

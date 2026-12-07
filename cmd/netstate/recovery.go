package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/state"
)

func recoveryCommand(ctx context.Context, service app.Service, command string, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	request := app.LabPlanRequest{}
	var run state.RunID
	flags.Func("run", "execution run ID", historyID(&run))
	artifact := flags.String("plan", "", "plan file used by the run")
	flags.StringVar(&request.Manifest, "f", app.ManifestName, "workspace manifest used for the plan")
	flags.StringVar(&request.Enrollment, "enrollment", "", "trusted local lab enrollment file")
	flags.StringVar(&request.StateDir, "state-dir", "", "existing workspace state directory")
	flags.StringVar(&request.KeyFile, "key-file", "", "private snapshot key file")
	format := flags.String("format", "human", "output format (human or json)")
	var snapshot int64
	var out string
	var settled bool
	if command == "rollback" {
		flags.Int64Var(&snapshot, "snapshot", 0, "fresh discovery snapshot ID")
		flags.StringVar(&out, "out", "", "write the recovery plan to this file")
	} else {
		flags.BoolVar(&settled, "confirm-settled", false, "confirm that earlier device requests have finished or were canceled")
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(stdout)
			fmt.Fprintf(stdout, "Usage: netstate %s --run ID --plan FILE --enrollment FILE --state-dir DIR --key-file FILE [options]\n", command)
			flags.PrintDefaults()
			return exitSuccess
		}
		return cliError(stderr, exitUsage, err)
	}
	if flags.NArg() != 0 || run <= 0 || *artifact == "" || request.Manifest == "" || request.Enrollment == "" ||
		request.StateDir == "" || request.KeyFile == "" {
		return cliError(stderr, exitUsage, errors.New("select --run, --plan, --enrollment, --state-dir, and --key-file"))
	}
	if *format != "human" && *format != "json" {
		return cliError(stderr, exitUsage, errors.New("format must be human or json"))
	}
	if command == "rollback" {
		if snapshot <= 0 || out == "" {
			return cliError(stderr, exitUsage, errors.New("rollback requires a fresh --snapshot and --out"))
		}
		request.SnapshotIDs = []int64{snapshot}
		view, err := service.PlanLabRecovery(ctx, app.LabRecoveryRequest{LabPlanRequest: request, SourceRun: run, SourceArtifact: *artifact}, out, time.Now())
		if err != nil {
			return cliError(stderr, applyStatus(err), err)
		}
		if *format == "json" {
			return outputResult(stderr, exitSuccess, writeJSON(stdout, view))
		}
		return outputResult(stderr, exitSuccess, printPlan(stdout, view))
	}
	if !settled {
		return cliError(stderr, exitUnauthorized, errors.New("confirm the device has finished or canceled the earlier request with --confirm-settled"))
	}
	verify := app.LabVerifyRequest{LabPlanRequest: request, Artifact: *artifact, Run: run}
	view, err := service.ReconcileLab(ctx, app.LabReconcileRequest{LabVerifyRequest: verify, ConfirmedSettled: settled})
	status := applyStatus(err)
	if view.Run.ID != 0 {
		var outputErr error
		if *format == "json" {
			outputErr = writeJSON(stdout, view)
		} else {
			outputErr = printHistory(stdout, app.HistoryView{Workspace: view.Workspace, Runs: []app.HistoryRun{view.Run}}, true)
			if outputErr == nil && view.SnapshotID != 0 {
				_, outputErr = fmt.Fprintf(stdout, "Observed MTU %s (snapshot %d)\n", view.Observed, view.SnapshotID)
			}
		}
		if outputErr != nil {
			return cliError(stderr, max(status, exitFailure), outputErr)
		}
	}
	if err != nil {
		return cliError(stderr, status, err)
	}
	return exitSuccess
}

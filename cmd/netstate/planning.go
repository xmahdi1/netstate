package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/state"
)

func planningCommand(ctx context.Context, service app.Service, command string, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	request := app.PlanningRequest{}
	format := flags.String("format", "human", "output format: human or json")
	flags.StringVar(&request.Manifest, "f", app.ManifestName, "workspace manifest")
	flags.StringVar(&request.StateDir, "state-dir", "", "existing workspace state directory")
	flags.StringVar(&request.KeyFile, "key-file", "", "private snapshot key file")
	flags.DurationVar(&request.MaxAge, "max-age", 15*time.Minute, "maximum age of each snapshot")
	flags.Func("snapshot", "saved snapshot ID (repeat for multiple snapshots)", func(value string) error {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil || id <= 0 {
			return errors.New("snapshot ID must be positive")
		}
		request.SnapshotIDs = append(request.SnapshotIDs, id)
		return nil
	})
	var path string
	var forApply bool
	var enrollment string
	if command == "plan" {
		flags.StringVar(&path, "out", "", "write the plan artifact to this file")
		flags.BoolVar(&forApply, "for-apply", false, "prepare a plan for the isolated Linux lab")
		flags.StringVar(&enrollment, "enrollment", "", "lab enrollment file for --for-apply")
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(stdout)
			fmt.Fprintf(stdout, "Usage: netstate %s --snapshot ID --state-dir DIR --key-file FILE [options]\n", command)
			flags.PrintDefaults()
			return exitSuccess
		}
		return cliError(stderr, exitUsage, err)
	}
	if *format != "human" && *format != "json" {
		return cliError(stderr, exitUsage, errors.New("format must be human or json"))
	}
	if flags.NArg() != 0 || request.Manifest == "" || request.StateDir == "" || request.KeyFile == "" ||
		len(request.SnapshotIDs) == 0 || request.MaxAge <= 0 {
		return cliError(stderr, exitUsage, errors.New("select a workspace, saved snapshots, a state directory and its key file. Set a positive observation age limit"))
	}
	if command == "plan" {
		var view app.PlanView
		var err error
		if forApply {
			if enrollment == "" || path == "" || len(request.SnapshotIDs) != 1 || request.MaxAge > app.LabPlanMaxAge {
				return cliError(stderr, exitUsage, errors.New("--for-apply requires one snapshot, --enrollment, --out, and a maximum age of at most 15m"))
			}
			view, err = service.PlanLab(ctx, app.LabPlanRequest{PlanningRequest: request, Enrollment: enrollment}, path, time.Now())
		} else {
			if enrollment != "" {
				return cliError(stderr, exitUsage, errors.New("--enrollment is only used with --for-apply"))
			}
			view, err = service.PreviewPlan(ctx, request, path, time.Now())
		}
		if err != nil {
			if forApply {
				return cliError(stderr, applyStatus(err), err)
			}
			return planningError(stderr, err)
		}
		status := exitSuccess
		if len(view.Plan.Blockers) != 0 {
			status = exitConflict
		}
		if *format == "json" {
			return outputResult(stderr, status, writeJSON(stdout, view))
		}
		return outputResult(stderr, status, printPlan(stdout, view))
	}
	view, err := service.Drift(ctx, request, time.Now())
	if err != nil {
		return planningError(stderr, err)
	}
	if *format == "json" {
		return outputResult(stderr, exitSuccess, writeJSON(stdout, view))
	}
	return outputResult(stderr, exitSuccess, printDrift(stdout, view))
}

func planningError(stderr io.Writer, err error) int {
	switch {
	case errors.Is(err, app.ErrMissingObservation), errors.Is(err, app.ErrStaleObservation), errors.Is(err, os.ErrExist):
		return cliError(stderr, exitConflict, err)
	case errors.Is(err, state.ErrSnapshotKey):
		return cliError(stderr, exitFailure, errors.New("cannot decrypt the observation. Use the private key file from this workspace"))
	default:
		return cliError(stderr, exitFailure, err)
	}
}

func printDrift(out io.Writer, view app.DriftView) error {
	var text strings.Builder
	fmt.Fprintf(&text, "Drift for %s from snapshots %v\n", view.Workspace, view.SnapshotIDs)
	for _, field := range view.Fields {
		fmt.Fprintf(&text, "%s %s\n", fieldLabel(field.Field), field.Class)
		fmt.Fprintf(&text, "  Observed %s", field.ObservedState)
		if len(field.Observed) != 0 {
			fmt.Fprintf(&text, " %s", field.Observed)
		}
		fmt.Fprintln(&text)
		if len(field.Desired) != 0 {
			fmt.Fprintf(&text, "  Desired %s\n", field.Desired)
		}
		if field.Reason != "" {
			fmt.Fprintf(&text, "  Reason %s\n", field.Reason)
		}
		if field.Redacted {
			fmt.Fprintln(&text, "  Value redacted.")
		}
	}
	_, err := io.WriteString(out, text.String())
	return err
}

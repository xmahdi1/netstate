package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/state"
)

func showCommand(ctx context.Context, service app.Service, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("show", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	format := flags.String("format", "human", "output format: human or json")
	digest := flags.String("id", "", "trusted plan ID")
	snapshot := flags.Int64("snapshot", 0, "saved snapshot ID")
	directory := flags.String("state-dir", "", "existing workspace state directory")
	workspace := flags.String("workspace", "", "workspace name")
	keyFile := flags.String("key-file", "", "private snapshot key file")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(stdout)
			fmt.Fprintln(stdout, "Usage: netstate show [options] plan.json")
			fmt.Fprintln(stdout, "       netstate show --snapshot ID --state-dir DIR --workspace NAME --key-file FILE")
			flags.PrintDefaults()
			return exitSuccess
		}
		return cliError(stderr, exitUsage, err)
	}
	if *format != "human" && *format != "json" {
		return cliError(stderr, exitUsage, errors.New("format must be human or json"))
	}

	if *snapshot != 0 || *directory != "" || *workspace != "" || *keyFile != "" {
		name := intent.Name(*workspace)
		if *snapshot <= 0 || *directory == "" || !name.Valid() || *keyFile == "" || *digest != "" || flags.NArg() != 0 {
			return cliError(stderr, exitUsage, errors.New("snapshot inspection requires --snapshot, --state-dir, --workspace, and --key-file"))
		}
		report, err := service.ShowSnapshot(ctx, *directory, name, *snapshot, state.FileSnapshotKeys(*keyFile))
		if err != nil {
			return cliError(stderr, exitFailure, err)
		}
		if *format == "json" {
			return outputResult(stderr, exitSuccess, writeJSON(stdout, report))
		}
		return outputResult(stderr, exitSuccess, printSnapshot(stdout, report))
	}

	var id planner.PlanDigest
	if flags.NArg() != 1 || id.UnmarshalText([]byte(*digest)) != nil {
		return cliError(stderr, exitUsage, errors.New("pass the trusted plan ID with --id followed by the plan file"))
	}
	report, err := service.ShowPlan(ctx, flags.Arg(0), id, time.Now())
	if errors.Is(err, planner.ErrPlanMismatch) {
		return cliError(stderr, exitConflict, errors.New("plan ID or contents differ from the reviewed plan. Check the trusted ID and file"))
	}
	if err != nil {
		return cliError(stderr, exitFailure, err)
	}
	status := exitSuccess
	if report.Expired {
		status = exitConflict
	}
	if *format == "json" {
		return outputResult(stderr, status, writeJSON(stdout, report))
	}
	return outputResult(stderr, status, printPlan(stdout, report))
}

func printPlan(out io.Writer, view app.PlanView) error {
	var text strings.Builder
	fmt.Fprintf(&text, "Plan %x\n", view.ID[:])
	fmt.Fprintf(&text, "Workspace %s, expires %s\n", view.Plan.Binding.Workspace.Name, view.Plan.ExpiresAt.Format(time.RFC3339))
	if view.Plan.PreviewOnly {
		fmt.Fprintln(&text, "Preview only.")
	} else if view.Plan.Recovery != nil {
		fmt.Fprintf(&text, "Recovery plan for run %d. Separate approval and preflight are required.\n", view.Plan.Recovery.Run)
	} else {
		fmt.Fprintln(&text, "Execution plan. Approval and preflight are required.")
	}
	if view.SavedPath != "" {
		fmt.Fprintf(&text, "Wrote %s\n", view.SavedPath)
	}
	if view.Expired {
		fmt.Fprintln(&text, "This plan has expired. Create a fresh plan.")
	}
	if len(view.Plan.Changes) == 0 && len(view.Plan.Blockers) == 0 {
		fmt.Fprintln(&text, "No changes.")
	}
	for _, change := range view.Plan.Changes {
		fmt.Fprintf(&text, "%s %s (%s, %s)\n", change.Kind, fieldLabel(change.Field), change.Risk, change.RiskReason)
		printPlanValues(&text, change.Change, change.ValueDigest != nil)
		for _, dependency := range change.DependsOn {
			fmt.Fprintf(&text, "  Requires %s\n", fieldLabel(dependency))
		}
		for _, action := range change.Native {
			fmt.Fprintf(&text, "  Native action %s\n", action.Kind)
		}
	}
	for _, proposal := range view.Plan.Proposals {
		fmt.Fprintf(&text, "Proposed %s %s\n", proposal.Kind, fieldLabel(proposal.Field))
		printPlanValues(&text, proposal.Change, proposal.ValueDigest != nil)
	}
	for _, blocker := range view.Plan.Blockers {
		fmt.Fprintf(&text, "Blocked %s (%s)\n", fieldLabel(blocker.Field), blocker.Code)
	}
	_, err := io.WriteString(out, text.String())
	return err
}

func printPlanValues(text *strings.Builder, change planner.Change, redacted bool) {
	if redacted {
		fmt.Fprintln(text, "  Value redacted.")
		return
	}
	if len(change.Before) != 0 {
		fmt.Fprintf(text, "  Before %s\n", change.Before)
	}
	if len(change.After) != 0 {
		fmt.Fprintf(text, "  After %s\n", change.After)
	}
}

func printSnapshot(out io.Writer, view app.SnapshotView) error {
	var text strings.Builder
	fmt.Fprintf(&text, "Snapshot %d on %s, captured %s\n", view.ID, resourceLabel(view.Device), view.CapturedAt.Format(time.RFC3339))
	if !view.Complete {
		fmt.Fprintln(&text, "Some fields are unknown. Run discovery again for current observations.")
	}
	for _, field := range view.Fields {
		fmt.Fprintf(&text, "%s %s", fieldLabel(field.Field), field.State)
		switch {
		case field.Redacted:
			fmt.Fprint(&text, " [redacted]")
		case len(field.Value) != 0:
			fmt.Fprintf(&text, " %s", field.Value)
		}
		fmt.Fprintln(&text)
	}
	_, err := io.WriteString(out, text.String())
	return err
}

func fieldLabel(field planner.Field) string {
	return fmt.Sprintf("%s %s/%s.%s", resourceLabel(field.Device), field.Resource.Kind, resourceLabel(field.Resource), field.Name)
}

func resourceLabel(id intent.ResourceID) string {
	if id.Scope == "" {
		return string(id.Name)
	}
	return string(id.Scope) + "/" + string(id.Name)
}

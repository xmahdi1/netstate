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
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
)

func historyCommand(ctx context.Context, service app.Service, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("history", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	request := app.HistoryRequest{}
	flags.StringVar(&request.StateDir, "state-dir", "", "existing workspace state directory")
	workspace := flags.String("workspace", "", "workspace name")
	format := flags.String("format", "human", "output format (human or json)")
	flags.Func("run", "show the operations for one run", historyID(&request.Run))
	flags.Func("before", "list runs older than this run ID", historyID(&request.Before))
	flags.Func("limit", fmt.Sprintf("maximum runs to list (default %d)", app.DefaultHistoryLimit), func(value string) error {
		limit, err := strconv.Atoi(value)
		if err != nil || limit < 1 || limit > app.MaxHistoryLimit {
			return fmt.Errorf("limit must be between 1 and %d", app.MaxHistoryLimit)
		}
		request.Limit = limit
		return nil
	})
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(stdout)
			fmt.Fprintln(stdout, "Usage: netstate history --state-dir DIR --workspace NAME [options]")
			flags.PrintDefaults()
			return exitSuccess
		}
		return cliError(stderr, exitUsage, err)
	}
	request.Workspace = intent.Name(*workspace)
	if *format != "human" && *format != "json" {
		return cliError(stderr, exitUsage, errors.New("format must be human or json"))
	}
	if flags.NArg() != 0 || !request.Workspace.Valid() || request.StateDir == "" {
		return cliError(stderr, exitUsage, errors.New("history requires --state-dir and --workspace"))
	}
	if request.Run != 0 && (request.Before != 0 || request.Limit != 0) {
		return cliError(stderr, exitUsage, errors.New("use --run by itself or list runs with --before and --limit"))
	}
	view, err := service.History(ctx, request)
	if err != nil {
		switch {
		case errors.Is(err, os.ErrNotExist), errors.Is(err, state.ErrNotFound):
			return cliError(stderr, exitConflict, errors.New("workspace state or run not found. Check the directory and run ID"))
		case errors.Is(err, state.ErrBusy), errors.Is(err, state.ErrWorkspaceMismatch), errors.Is(err, state.ErrUnsupportedVersion):
			return cliError(stderr, exitConflict, err)
		default:
			return cliError(stderr, exitFailure, err)
		}
	}
	if *format == "json" {
		return outputResult(stderr, exitSuccess, writeJSON(stdout, view))
	}
	return outputResult(stderr, exitSuccess, printHistory(stdout, view, request.Run != 0))
}

func historyID(id *state.RunID) func(string) error {
	return func(value string) error {
		number, err := strconv.ParseInt(value, 10, 64)
		if err != nil || number <= 0 {
			return errors.New("run ID must be positive")
		}
		*id = state.RunID(number)
		return nil
	}
}

func printHistory(out io.Writer, view app.HistoryView, details bool) error {
	var text strings.Builder
	fmt.Fprintf(&text, "Execution history for %s\n", view.Workspace)
	if len(view.Runs) == 0 {
		fmt.Fprintln(&text, "No runs found.")
	}
	for _, run := range view.Runs {
		status := run.State
		if !run.InterruptedAt.IsZero() && !run.FinishedAt.IsZero() {
			status = "finished after interruption"
		}
		fmt.Fprintf(&text, "Run %d  %s  %s\n", run.ID, run.CreatedAt.Format(time.RFC3339), status)
		fmt.Fprintf(&text, "  Plan %x\n", run.PlanID[:])
		if run.RecoveryOf != 0 {
			fmt.Fprintf(&text, "  Recovery of run %d", run.RecoveryOf)
			if run.Recovery != "" {
				fmt.Fprintf(&text, " (%s)", run.Recovery)
			}
			fmt.Fprintln(&text)
		}
		if details && !run.Prepared {
			fmt.Fprintln(&text, "  No operation journal was prepared.")
		}
		for _, op := range run.Operations {
			fmt.Fprintf(&text, "  %d  %s  %s/%s  %s\n", op.Position, resourceLabel(op.Device), op.Resource.Kind, resourceLabel(op.Resource), op.Status)
			if op.ReadbackSnapshot != 0 {
				fmt.Fprintf(&text, "     Readback %s (snapshot %d)\n", op.Readback, op.ReadbackSnapshot)
			}
			if op.Reconciled != "" && op.Reconciled != op.Readback {
				fmt.Fprintf(&text, "     Reconciled %s\n", op.Reconciled)
			}
		}
	}
	if view.NextBefore != 0 {
		fmt.Fprintf(&text, "Use --before %d to list older runs.\n", view.NextBefore)
	}
	_, err := io.WriteString(out, text.String())
	return err
}

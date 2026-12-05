package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/state"
)

func discoverCommand(ctx context.Context, service app.Service, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("discover", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	format := flags.String("format", "human", "output format: human or json")
	request := app.DiscoverRequest{}
	flags.StringVar(&request.Manifest, "f", app.ManifestName, "workspace manifest")
	flags.StringVar(&request.Target, "target", "", "inventory device name or scope/name")
	flags.StringVar(&request.Enrollment, "enrollment", "", "trusted local lab enrollment file")
	flags.StringVar(&request.StateDir, "state-dir", "", "workspace state directory")
	flags.StringVar(&request.KeyFile, "key-file", "", "private snapshot key file")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(stdout)
			fmt.Fprintln(stdout, "Usage: netstate discover --target NAME --enrollment FILE --state-dir DIR --key-file FILE [options]")
			flags.PrintDefaults()
			return exitSuccess
		}
		return cliError(stderr, exitUsage, err)
	}
	if *format != "human" && *format != "json" {
		return cliError(stderr, exitUsage, errors.New("format must be human or json"))
	}
	if flags.NArg() != 0 || request.Manifest == "" || request.Target == "" || request.Enrollment == "" ||
		request.StateDir == "" || request.KeyFile == "" {
		return cliError(stderr, exitUsage, errors.New("discovery requires --target, --enrollment, --state-dir, and --key-file"))
	}
	snapshot, err := service.Discover(ctx, request)
	switch {
	case errors.Is(err, discovery.ErrIdentityMismatch):
		return cliError(stderr, exitConflict, errors.New("lab identity or release does not match enrollment. Check the namespace and qualified profile"))
	case errors.Is(err, discovery.ErrDenied):
		return cliError(stderr, exitUsage, errors.New("target or resource is outside the enrollment. Check the workspace, target, and scope"))
	case errors.Is(err, state.ErrSnapshotKey):
		return cliError(stderr, exitFailure, errors.New("use a private 32-byte snapshot key file. For existing state, use its original key"))
	case err != nil:
		return cliError(stderr, exitFailure, err)
	}
	if *format == "json" {
		return outputResult(stderr, exitSuccess, writeJSON(stdout, snapshot))
	}
	return outputResult(stderr, exitSuccess, printSnapshot(stdout, snapshot))
}

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/xmahdi1/netstate/internal/app"
)

const (
	version = "0.0.0-dev"
	usage   = "Usage: netstate <init|validate|compile|generate|schema|discover|adopt|plan|show|apply|verify|rollback|reconcile|drift|history|serve|version> [options]\n" +
		remoteUsage + "\n"

	exitSuccess  = 0
	exitFailure  = 1
	exitUsage    = 2
	exitConflict = 3
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := run(ctx, app.New(version), os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(status)
}

func run(ctx context.Context, service app.Service, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stdout, usage)
		return exitSuccess
	}
	if len(args) == 1 {
		switch args[0] {
		case "--help", "-h":
			fmt.Fprint(stdout, usage)
			return exitSuccess
		case "--version", "version":
			value, err := service.Version(ctx)
			if err != nil {
				fmt.Fprintln(stderr, "netstate:", err)
				return exitFailure
			}
			fmt.Fprintln(stdout, "netstate", value)
			return exitSuccess
		}
	}
	if isRemoteFlag(args[0]) {
		return remoteCommand(ctx, args, stdout, stderr)
	}
	switch args[0] {
	case "init", "validate", "compile", "generate", "schema":
		return workspaceCommand(ctx, service, args[0], args[1:], stdout, stderr)
	case "discover":
		return discoverCommand(ctx, service, args[1:], stdout, stderr)
	case "adopt":
		return adoptCommand(ctx, service, args[1:], stdout, stderr)
	case "show":
		return showCommand(ctx, service, args[1:], stdout, stderr)
	case "plan", "drift":
		return planningCommand(ctx, service, args[0], args[1:], stdout, stderr)
	case "history":
		return historyCommand(ctx, service, args[1:], stdout, stderr)
	case "apply":
		return applyCommand(ctx, service, args[1:], stdout, stderr)
	case "verify":
		return verifyCommand(ctx, service, args[1:], stdout, stderr)
	case "rollback", "reconcile":
		return recoveryCommand(ctx, service, args[0], args[1:], stdout, stderr)
	case "serve":
		return serveCommand(ctx, service, args[1:], stdout, stderr)
	}
	fmt.Fprintln(stderr, "netstate: unknown command or unexpected arguments")
	fmt.Fprint(stderr, usage)
	return exitUsage
}

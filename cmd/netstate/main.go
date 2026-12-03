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
	usage   = "Usage: netstate [--help | --version]\n"

	exitSuccess = 0
	exitFailure = 1
	exitUsage   = 2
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
	switch args[0] {
	case "init", "validate", "compile", "plan", "apply", "serve":
		fmt.Fprintf(stderr, "netstate: command %q is not implemented\n", args[0])
		return exitUsage
	}
	fmt.Fprintln(stderr, "netstate: expected --help or --version")
	fmt.Fprint(stderr, usage)
	return exitUsage
}

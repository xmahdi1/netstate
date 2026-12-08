package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"

	"github.com/xmahdi1/netstate/internal/api"
	"github.com/xmahdi1/netstate/internal/app"
)

func serveCommand(ctx context.Context, service app.Service, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	config := flags.String("config", "", "server configuration file")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stdout, "Usage: netstate serve --config FILE")
			flags.SetOutput(stdout)
			flags.PrintDefaults()
			return exitSuccess
		}
		return cliError(stderr, exitUsage, err)
	}
	if *config == "" || flags.NArg() != 0 {
		return cliError(stderr, exitUsage, errors.New("usage: netstate serve --config FILE"))
	}
	logger := slog.New(slog.NewJSONHandler(stderr, nil))
	err := api.Serve(ctx, service, *config, logger, func(url string) error {
		_, err := fmt.Fprintln(stdout, "NetState listening on", url)
		return err
	})
	return outputResult(stderr, exitSuccess, err)
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/compiler"
)

func workspaceCommand(ctx context.Context, service app.Service, command string, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	var format, manifest, directory string
	if command != "schema" {
		flags.StringVar(&format, "format", "human", "output format: human or json")
	}
	if command == "validate" || command == "compile" || command == "generate" {
		flags.StringVar(&manifest, "f", app.ManifestName, "workspace manifest")
	}
	if command == "compile" || command == "generate" {
		flags.StringVar(&directory, "out", "", "write compile.json in this directory")
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(stdout)
			fmt.Fprintln(stdout, "Usage: netstate", command+commandArguments(command))
			flags.PrintDefaults()
			return exitSuccess
		}
		return cliError(stderr, exitUsage, err)
	}
	if flags.NArg() > 0 && (command != "init" || flags.NArg() > 1) {
		return cliError(stderr, exitUsage, errors.New("unexpected positional arguments"))
	}
	if command != "schema" && format != "human" && format != "json" {
		return cliError(stderr, exitUsage, errors.New("format must be human or json"))
	}
	if command == "schema" {
		_, err := io.WriteString(stdout, service.Schema())
		return outputResult(stderr, exitSuccess, err)
	}
	if command == "init" {
		directory = "."
		if flags.NArg() == 1 {
			directory = flags.Arg(0)
		}
		paths, err := service.Init(ctx, directory)
		if err != nil {
			return fileError(stderr, err)
		}
		if format == "json" {
			return outputResult(stderr, exitSuccess, writeJSON(stdout, struct {
				Files []string `json:"files"`
			}{Files: paths}))
		}
		for _, path := range paths {
			if _, err := fmt.Fprintln(stdout, "Created", path); err != nil {
				return cliError(stderr, exitFailure, err)
			}
		}
		return exitSuccess
	}
	if manifest == "" {
		return cliError(stderr, exitUsage, errors.New("workspace manifest must be specified after -f"))
	}
	if command == "validate" {
		report, err := service.Validate(ctx, manifest)
		if err != nil {
			return cliError(stderr, exitFailure, err)
		}
		if !report.Valid {
			return reportFailure(stdout, stderr, format, report, report.Diagnostics)
		}
		if format == "json" {
			return outputResult(stderr, exitSuccess, writeJSON(stdout, report))
		}
		_, err = fmt.Fprintln(stdout, "Workspace is valid.")
		return outputResult(stderr, exitSuccess, err)
	}
	report, err := service.Compile(ctx, manifest, compiler.Options{})
	if err != nil {
		return cliError(stderr, exitFailure, err)
	}
	if report.Output == nil {
		return reportFailure(stdout, stderr, format, report, report.Diagnostics)
	}
	var reportPath string
	if directory != "" {
		reportPath, err = service.SaveCompileReport(ctx, directory, report)
		if err != nil {
			return fileError(stderr, err)
		}
	}
	if format == "json" {
		return outputResult(stderr, exitSuccess, writeJSON(stdout, report))
	}
	if _, err := fmt.Fprintln(stdout, "Provisional offline previews"); err != nil {
		return cliError(stderr, exitFailure, err)
	}
	for _, preview := range report.Output.Previews {
		device := string(preview.Device.Name)
		if preview.Device.Scope != "" {
			device = string(preview.Device.Scope) + "/" + device
		}
		if _, err := fmt.Fprintf(stdout, "%s (%s:%d)\n%s\n", device, preview.Source.File, preview.Source.Line, preview.Text); err != nil {
			return cliError(stderr, exitFailure, err)
		}
	}
	if reportPath != "" {
		_, err = fmt.Fprintln(stdout, "Wrote", reportPath)
	}
	return outputResult(stderr, exitSuccess, err)
}

func commandArguments(command string) string {
	switch command {
	case "init":
		return " [options] [path]"
	case "schema":
		return ""
	default:
		return " [options]"
	}
}

func reportFailure(stdout, stderr io.Writer, format string, report any, diagnostics []compiler.Diagnostic) int {
	status := exitUsage
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == compiler.CodeCanceled || diagnostic.Code == compiler.CodeRenderFailed {
			status = exitFailure
		}
	}
	if format == "json" {
		return outputResult(stderr, status, writeJSON(stdout, report))
	}
	for _, diagnostic := range diagnostics {
		location := diagnostic.Path
		if diagnostic.File != "" {
			location = diagnostic.File + ":" + location
		}
		fmt.Fprintf(stderr, "netstate: %s (%s): %s\n", location, diagnostic.Code, diagnostic.Message)
	}
	return status
}

func writeJSON(writer io.Writer, value any) error {
	encoder := json.NewEncoder(writer)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func outputResult(stderr io.Writer, status int, err error) int {
	if err != nil {
		return cliError(stderr, exitFailure, err)
	}
	return status
}

func fileError(stderr io.Writer, err error) int {
	if errors.Is(err, os.ErrExist) {
		return cliError(stderr, exitConflict, err)
	}
	return cliError(stderr, exitFailure, err)
}

func cliError(stderr io.Writer, status int, err error) int {
	fmt.Fprintln(stderr, "netstate:", err)
	return status
}

package main

import (
	"fmt"
	"io"
	"os"
)

const (
	version = "0.0.0-dev"
	usage   = "Usage: netstate [--help | --version]\n"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if len(args) == 1 {
		switch args[0] {
		case "--help", "-h":
			fmt.Fprint(stdout, usage)
			return 0
		case "--version":
			fmt.Fprintln(stdout, "netstate", version)
			return 0
		}
	}
	fmt.Fprintln(stderr, "netstate: expected --help or --version")
	fmt.Fprint(stderr, usage)
	return 2
}

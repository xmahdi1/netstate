# Contributing

Use the Go version in `go.mod`. CI installs that release and verifies it before running the build checks. Install Git, Go, and Make. The race detector also needs a supported C compiler.

Start a short-lived branch from current `main` for one issue. Reference the issue in the pull request and describe the behavior change, tests run, and any security or compatibility implications. A maintainer other than the author reviews changes before merge.

## Local checks

~~~sh
make toolchain-check
make check
make build-linux
~~~

Install the same analysis tools used by the workflows. Ensure the Go binary installation directory is on your `PATH`, or pass their paths to Make.

~~~sh
go install github.com/rhysd/actionlint/cmd/actionlint@v1.7.12
go install golang.org/x/vuln/cmd/govulncheck@v1.10.0
make workflow-check
make vulncheck
~~~

On Linux, `make release-preview` creates and verifies local archives and SHA-256 checksums in `bin/`.

GitHub manages CodeQL through the repository's default code scanning setup. The security workflow runs Go vulnerability scanning.

Use synthetic network examples and scrub logs before posting them. Keep credentials, private addresses tied to real environments, device configurations, and operational inventories out of commits, issues, and pull requests.

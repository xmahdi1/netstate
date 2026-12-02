# Contributing

Use the Go version in `go.mod`. CI installs that release and verifies it before running the build checks. Install Git, Go, and Make. The race detector also needs a supported C compiler.

Start a short-lived branch from current `main` for one issue. Reference the issue in the pull request and describe the behavior change, tests run, and any security or compatibility implications.

## Review and merge

The `protect-main` ruleset requires a pull request, resolved review conversations, and a squash merge. It blocks branch deletion and force pushes. The GitHub Actions checks **Verify Go and workflows** and **Go vulnerability scan** must pass against the current base branch. GitHub also runs CodeQL through its default setup.

While the repository has one maintainer, the owner reviews the diff and check results before merging. The ruleset requires zero approving reviews during solo maintenance. When a second maintainer has write access and can review, the owner enables one approval from someone other than the author and enables approval of the most recent reviewable push. Verify the review rule on a pull request before relying on it.

### Recover from a broken change

To undo a merged change, branch from current `main`, revert the squash commit, and open a pull request. Run the required checks and review the revert before squash-merging it. If the required checks themselves block recovery, the repository owner should inspect the failed workflow and ruleset configuration, then verify the fix on a pull request.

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

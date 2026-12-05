# Contributing

## Set up a checkout

Install Git, Make, the Go release listed in `go.mod`, and a C compiler supported by the Go race detector. To try the project locally, run the following.

~~~sh
git clone https://github.com/xmahdi1/netstate.git
cd netstate
make toolchain-check
make check
go run ./cmd/netstate --version
~~~

`make check` runs formatting checks, vet, unit tests, race tests, and a build. These checks use synthetic fixtures and run locally without device credentials or network infrastructure.

## Send a change

Pick an open issue and coordinate with the maintainer before starting work. If you have write access, use the repository you cloned above. Otherwise fork the repository on GitHub and clone your fork so `origin` points to a repository you can push to.

~~~sh
git switch main
git pull --ff-only
git switch -c docs/clarify-setup
~~~

If you are working from a fork, sync its `main` with NetState on GitHub before pulling. Use a short branch name that describes the change. Review the diff, stage the files you want to send, and sign off your commit with `git commit -s` to certify the [Developer Certificate of Origin](https://developercertificate.org/).

Push with `git push -u origin HEAD` and open a pull request against `xmahdi1/netstate:main`. Explain the change, list the checks you ran, and mention relevant compatibility or security implications. Use `Closes #123` when the PR completes issue #123, or `Refs #123` when it addresses part of it. Follow the review and CI status on the PR.

## Review and merge

The `protect-main` ruleset requires a pull request, resolved review conversations, and a squash merge. It blocks branch deletion and force pushes. The GitHub Actions checks **Verify Go and workflows** and **Go vulnerability scan** must pass against the current base branch. GitHub also runs CodeQL through its default setup.

While the repository has one maintainer, the owner reviews the diff and check results before merging. The ruleset requires zero approving reviews during solo maintenance. When a second maintainer has write access and can review, the owner enables one approval from someone other than the author and enables approval of the most recent reviewable push. Verify the review rule on a pull request before relying on it.

### Recover from a broken change

To undo a merged change, branch from current `main`, revert the squash commit, and open a pull request. Run the required checks and review the revert before squash-merging it. If the required checks themselves block recovery, the repository owner should inspect the failed workflow and ruleset configuration, then verify the fix on a pull request.

## Additional checks

Run `make build-linux` to compile the CLI for Linux AMD64 and ARM64.

On Linux with `strace` installed, `make test-offline` fails if the CLI, intent, compiler, or driver tests issue a network system call. Run `make fuzz-smoke` for short JSON and YAML parser fuzz runs. Keep sanitized reproductions of parser failures as regression seeds under `internal/intent/testdata/fuzz/` or in a focused test.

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

## Development reference

- [Architecture decisions](docs/adr/README.md)
- [Driver contracts](docs/development/drivers.md)
- [Local state and adoption](docs/development/state.md)
- [Semantic diff internals](docs/development/scoped-diff.md)
- [Compatibility matrix and lab evidence](docs/compatibility/README.md)

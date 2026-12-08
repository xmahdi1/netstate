GO ?= go
GOFMT ?= gofmt
ACTIONLINT ?= actionlint
GOVULNCHECK ?= govulncheck
BUILD_DIR ?= bin

.PHONY: check toolchain-check fmt-check vet test test-offline fuzz-smoke race build build-linux workflow-check vulncheck release-preview

check: fmt-check vet test race build

toolchain-check:
	@expected=$$(awk '$$1 == "go" { print "go" $$2; exit }' go.mod) && \
	actual=$$(GOTOOLCHAIN=local $(GO) env GOVERSION) && \
	printf 'Go toolchain: %s (go.mod: %s)\n' "$$actual" "$$expected" && \
	if [ "$$actual" != "$$expected" ]; then \
		printf 'Install the Go release selected in go.mod.\n' >&2; \
		exit 1; \
	fi

fmt-check:
	@unformatted=$$(git ls-files -z --cached --others --exclude-standard -- '*.go' | xargs -0 "$(GOFMT)" -l) && \
	if [ -n "$$unformatted" ]; then \
		printf 'Run gofmt on these files:\n%s\n' "$$unformatted"; \
		exit 1; \
	fi

vet:
	$(GO) vet ./...

test:
	$(GO) test ./...

test-offline:
	CGO_ENABLED=0 $(GO) test -count=1 -exec 'sh "$(CURDIR)/scripts/check-offline.sh"' ./cmd/netstate ./internal/intent ./internal/compiler ./internal/driver ./internal/drivers/... ./internal/app ./internal/planner ./internal/preflight ./internal/execution ./internal/state ./internal/assertion ./tests/rest

fuzz-smoke:
	$(GO) test ./internal/intent -run '^$$' -fuzz '^FuzzJSONDevice$$' -fuzztime=3s -parallel=2
	$(GO) test ./internal/intent -run '^$$' -fuzz '^FuzzYAMLDevice$$' -fuzztime=3s -parallel=2

race:
	$(GO) test -race ./...

build:
	mkdir -p "$(BUILD_DIR)"
	$(GO) build -o "$(BUILD_DIR)/" ./...

build-linux:
	mkdir -p "$(BUILD_DIR)"
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GO) build -trimpath -o "$(BUILD_DIR)/netstate-linux-amd64" ./cmd/netstate
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 $(GO) build -trimpath -o "$(BUILD_DIR)/netstate-linux-arm64" ./cmd/netstate

workflow-check:
	"$(ACTIONLINT)"

vulncheck:
	"$(GOVULNCHECK)" ./...

release-preview: build-linux
	cd "$(BUILD_DIR)" && \
	tar -czf netstate-linux-amd64.tar.gz netstate-linux-amd64 && \
	tar -czf netstate-linux-arm64.tar.gz netstate-linux-arm64 && \
	sha256sum netstate-linux-amd64.tar.gz netstate-linux-arm64.tar.gz > SHA256SUMS && \
	sha256sum --check SHA256SUMS

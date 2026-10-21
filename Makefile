SHA := $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/carlosframework/platform/internal/version.Build=$(SHA)
GOOS ?=
GOARCH ?=

.PHONY: test build fmt

# The build gate: vet, format, tests. `.amadan/ci.d/10-gate` runs this same
# target, so what CI checks and what you check are one definition.
#
# -count=1 is CLAUDE.md's rule: never satisfy the gate from a cached pass.
# The 30m timeout is above Go's 10m default because the root package's e2e
# tests compile the carlos binary many times over.
#
# .amadan/test-gate.sh runs launchctx, vet, gofmt and the tests at once,
# and splits the slowest packages' tests across processes. TEST_SPLIT
# overrides which packages and how many ways (TEST_SPLIT= runs none split).
test:
	.amadan/test-gate.sh

build:
	CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) go build -ldflags "$(LDFLAGS)" -o carlos .

fmt:
	gofmt -w .

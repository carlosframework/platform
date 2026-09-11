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
test:
	cd launchctx && go vet ./... && go test ./... -count=1
	go vet ./...
	@fmt_out=$$(gofmt -l .); if [ -n "$$fmt_out" ]; then echo "gofmt needed:"; echo "$$fmt_out"; exit 1; fi; echo "gofmt -l .: clean"
	go test ./... -count=1 -timeout 30m

build:
	CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) go build -ldflags "$(LDFLAGS)" -o carlos .

fmt:
	gofmt -w .

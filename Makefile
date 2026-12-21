SHA := $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
# COMMIT is the full commit, stamped beside the version: a console names it
# in the hostname history's floor, and release builds from a linked
# worktree (-buildvcs=false) have no other record of it (#442).
COMMIT := $(shell git rev-parse HEAD 2>/dev/null)
LDFLAGS := -s -w -X github.com/carlosframework/platform/internal/version.Build=$(SHA) -X github.com/carlosframework/platform/internal/version.Commit=$(COMMIT)
GOOS ?=
GOARCH ?=

.PHONY: test build build-console fmt staticcheck govulncheck gitleaks race tofu-test census-card census-propose code-health code-health-record console-mockup-kit parity-doc media-image media-image-binary media-image-lock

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

# Each release recipe's build line starts with exactly the text of
# tlsGodebugBuildPrefix (internal/edge/tlskex_guard_test.go, pq-cert-keys
# spec section 2b). No other line of this file may name the workspace
# variable or spell out the Go build command, comments included, and that
# line runs it once. The build's other settings are exported to it from
# target variables instead.
build build-console: export GOOS := $(GOOS)
build build-console: export GOARCH := $(GOARCH)

build:
	CGO_ENABLED=0 GOWORK=off go build -ldflags "$(LDFLAGS)" -o carlos .

build-console:
	@test -n "$(COMMIT)" || { echo "build-console: git can't say which commit this is, so the console couldn't name it. Build from a git checkout." >&2; exit 1; }
	CGO_ENABLED=0 GOWORK=off go build -trimpath -ldflags "$(LDFLAGS)" -o console ./cmd/console

# The media engine's arm64 image (deploy/media-image/README.md). The image's
# time is the commit's and its build id is cut from the full commit hash, so
# a commit builds the same image on any machine, whatever core.abbrev says.
# Go is the release pin; mediaimage refuses any other.
MEDIA_IMAGE_LOCK := deploy/media-image/debs.lock
MEDIA_IMAGE_KEYRING := deploy/media-image/debian-archive-keyring.gpg
MEDIA_IMAGE_BINARY ?= dist/carlos-media
MEDIA_IMAGE_GO = $(shell sed -n 's/^GOTOOLCHAIN=\(go[0-9.]*\).*/\1/p' .amadan/go-toolchain.sh)
MEDIA_IMAGE_LDFLAGS = -s -w -X github.com/carlosframework/platform/internal/version.Build=$(shell git rev-parse HEAD | cut -c1-12) -X github.com/carlosframework/platform/internal/version.Commit=$(shell git rev-parse HEAD)
MEDIA_IMAGE_CACHE ?= dist/media-image-cache
MEDIA_IMAGE_CREATED ?= $(shell TZ=UTC git log -1 --format=%cd --date=format-local:%Y-%m-%dT%H:%M:%SZ)
MEDIA_IMAGE_SNAPSHOT ?= $(shell date -u +%Y%m%dT000000Z)
MEDIA_IMAGE_BASE ?= $(shell sed -n 's/^\# base //p' $(MEDIA_IMAGE_LOCK))

# override: a GOOS or GOARCH on the command line must not retarget it.
media-image-binary: override export GOTOOLCHAIN = $(MEDIA_IMAGE_GO)
media-image-binary: override export GOOS := linux
media-image-binary: override export GOARCH := arm64

media-image-binary:
	CGO_ENABLED=0 GOWORK=off go build -trimpath -buildvcs=false -ldflags "$(MEDIA_IMAGE_LDFLAGS)" -o $(MEDIA_IMAGE_BINARY) ./cmd/carlos-media

media-image: media-image-binary
	GOTOOLCHAIN=$(MEDIA_IMAGE_GO) GOOS= GOARCH= go run ./cmd/mediaimage build --lock $(MEDIA_IMAGE_LOCK) --binary $(MEDIA_IMAGE_BINARY) --created $(MEDIA_IMAGE_CREATED) --cache $(MEDIA_IMAGE_CACHE) --out dist/media-image

# Pins the newest packages at today's snapshot, on the base the lock already
# names. MEDIA_IMAGE_BASE=docker.io/library/debian@sha256:... moves the base.
media-image-lock:
	GOTOOLCHAIN=$(MEDIA_IMAGE_GO) GOOS= GOARCH= go run ./cmd/mediaimage lock --snapshot $(MEDIA_IMAGE_SNAPSHOT) --base $(MEDIA_IMAGE_BASE) --keyring $(MEDIA_IMAGE_KEYRING) --cache $(MEDIA_IMAGE_CACHE) --out $(MEDIA_IMAGE_LOCK)

fmt:
	gofmt -w .

# staticcheck's bug checks, as CI runs them (.amadan/checks/staticcheck).
# Not part of `make test`: it adds a few minutes of CPU that a developer
# who did not ask for it should not pay. staticcheck.conf at the root says
# which checks run, and which families are off until a follow-up fixes
# them.
#
# Pinned, and fetched with `go run pkg@version` rather than a tool line in
# go.mod: a tool's requirements would join the module graph the release
# binaries are built from, and could move a shared dependency
# (golang.org/x/tools, x/sync) under them. Bump the pin with the Go
# toolchain (.amadan/go-toolchain.sh): a staticcheck older than the Go it
# reads cannot decode that release's export data.
#
# -tags rootrunner, so the root-runner tests are read too. The one file
# that drops out under it, internal/host/departure_queue_default.go, is two
# one-line stubs; its rootrunner twin is read in its place. The cutover
# witnesses' tag is not named here: TestCutoverWitnessControlsAreTagged
# allows it only in .amadan/test-gate.sh and the files it builds, so no
# Makefile target can ever build with it. Its two files are vetted by the
# gate's vet-tags job and compiled by its cutover-witness job instead.
STATICCHECK := honnef.co/go/tools/cmd/staticcheck@v0.8.2
# staticcheck caches in the user cache directory (~/.cache/staticcheck),
# which a sandboxed CI runner may mount read-only. Where the environment
# hands make an absolute GOCACHE, staticcheck's cache goes inside it,
# writable wherever Go's is and evicted with it. Otherwise (a laptop, this
# repo's shared dev box) it stays in the default user cache.
ifneq ($(filter /%,$(firstword $(GOCACHE))),)
export STATICCHECK_CACHE ?= $(GOCACHE)/staticcheck
endif

# Green means no findings at all, not just a zero exit: a //lint:ignore
# that no longer matches anything is reported, and the exit status alone
# does not promise to count it. Findings go to stdout; go run's own
# "downloading" lines go to stderr and are left alone.
staticcheck:
	@out=$$(go run $(STATICCHECK) -tags rootrunner ./...); rc=$$?; \
	if [ -n "$$out" ]; then printf '%s\n' "$$out"; fi; \
	if [ $$rc -ne 0 ] || [ -n "$$out" ]; then echo "staticcheck: findings above (staticcheck.conf says which checks run)" >&2; exit 1; fi; \
	echo "staticcheck: clean"

# Known vulnerabilities the code calls, as CI checks them
# (.amadan/checks/govulncheck). Not part of `make test`, like staticcheck,
# and pinned and fetched with `go run pkg@version` for the same reason (no
# tool line in go.mod).
#
# The modules the gate tests: this one, launchctx, which has its own
# go.mod, and third_party/vulnscan, the upstream litestream and ltx the
# pinned forks are cut from (a directory replace has no version to match). Release code only (no -test), for the platform make runs on.
# govulncheck cannot accept a finding, so it writes JSON and
# scripts/govulncheck-gate judges it: a called finding fails unless
# .amadan/govulncheck-exceptions.tsv lists it, and an expired or unused
# exception fails too. Imported-only and required-only findings are
# printed, not fatal. In JSON mode govulncheck exits 0 whatever it finds,
# so a non-zero exit is a scan that failed (no vuln.go.dev, no module
# proxy) and fails the target.
#
# Keep the `&&` chain: the checker must only see output from scans that
# exited 0. The JSON has no end marker, so a scan that crashes after its
# SBOM leaves a stream that looks complete, and only the exit status
# tells the two apart. The checker rejects everything else that is not
# a whole source scan.
GOVULNCHECK := golang.org/x/vuln/cmd/govulncheck@v1.8.0
govulncheck:
	@dir=$$(mktemp -d) || exit 1; trap 'rm -rf "$$dir"' EXIT; \
	go run $(GOVULNCHECK) -format json ./... >"$$dir/platform.json" && \
	(cd launchctx && go run $(GOVULNCHECK) -format json ./...) >"$$dir/launchctx.json" && \
	(cd third_party/vulnscan && go run $(GOVULNCHECK) -format json ./...) >"$$dir/vulnscan.json" && \
	go run ./scripts/govulncheck-gate -exceptions .amadan/govulncheck-exceptions.tsv "$$dir/platform.json" "$$dir/launchctx.json" "$$dir/vulnscan.json"

# Secrets committed to the tracked files, as CI checks them
# (.amadan/checks/gitleaks): gitleaks, pinned, with its default rules less
# the exact values .gitleaks.toml allows. Not part of `make test`, like
# staticcheck, and fetched at a pinned version for the same reason (no tool
# line in go.mod).
#
# Installed once and handed to scripts/gitleaks-gate, because the gate runs
# it many times: it plants keys and proves they are reported, then scans the
# tracked files as they are now, uncommitted edits included. Untracked files
# are not scanned, nor are the digest files scripts/gitleaks-gate/notscanned.go
# names by exact path. The tree, not the history: what a branch adds is found in
# the run that adds it, and old values already in every clone would hold
# every branch red. The `&&` matters: no binary, no pass.
GITLEAKS_VERSION := v8.30.1
gitleaks:
	@dir=$$(mktemp -d) || exit 1; trap 'rm -rf "$$dir"' EXIT; \
	GOBIN="$$dir" go install github.com/zricethezav/gitleaks/v8@$(GITLEAKS_VERSION) && \
	go run ./scripts/gitleaks-gate -gitleaks "$$dir/gitleaks" -version $(GITLEAKS_VERSION) -config .gitleaks.toml

# The race detector over the packages with real concurrency, as CI runs it
# (.amadan/checks/race). Not part of `make test`: -race compiles every
# package again and runs its tests several times slower. The tests in
# those packages (internal/host's loop and lease tests only), dealt onto
# shards and fenced by .amadan/test-gate.sh exactly as `make test` deals
# its own (GATE_RACE=1; RACE_SPLIT names the packages and shard counts,
# RACE_ONLY narrows one). Needs cgo and a C compiler.
race:
	GATE_RACE=1 .amadan/test-gate.sh

# The OpenTofu module tests, as CI runs them beside `make test` in
# .amadan/ci.d/10-gate: every *.tftest.hcl under infra/, with the pinned
# tofu and providers from the CI mirror and no AWS credentials. The
# header of .amadan/opentofu.sh says what runs and what turns it red.
# The tofu on your PATH is not used: OpenTofu before 1.13 cannot load
# region-host's tests.
tofu-test:
	.amadan/opentofu.sh

# Regenerates docs/console-mockup-kit/shell.html: a signed-in console page
# from the real templates with every stylesheet inlined and an empty
# <main> to draw a mockup in (docs/console-mockup-kit/README.md).
console-mockup-kit:
	CONSOLE_MOCKUP_KIT_DIR="$(CURDIR)/docs/console-mockup-kit" go test ./internal/console/ -run '^TestConsoleMockupKit$$' -count=1

# Regenerates parity/cli.tsv from the command tree (TestCLIProjection), then
# docs/parity.md from parity/parity.tsv and parity/packages.tsv.
# It writes nothing while the table breaks a rule (internal/parity).
parity-doc:
	go test -run '^TestCLIProjection$$' -update .
	go run ./internal/parity/cmd/parity-doc

# The root-read census as an approval (#369, AGENTS.md "The census"):
# census-card prints what changed and writes nothing; census-propose writes
# the overlay, its chain manifest line and the approval card. CLAIMS has
# one line per changed unit, "<file>:<unit><TAB><what changed>". Kept here
# rather than in a script: every .sh in the tree is itself a census unit.
CENSUS_RUN = out=$$(mktemp "$${TMPDIR:-/tmp}/census.XXXXXX") || exit 1; \
	trap 'rm -f "$$out"' EXIT; \
	GOFLAGS="$${GOFLAGS:--buildvcs=false}" go test ./internal/provision/ -run '^TestPlan14RootReadCensusPropose$$' -count=1 -v >"$$out" 2>&1; rc=$$?; \
	if [ $$rc -eq 0 ]; then sed -n '/^--- census card ---$$/,/^--- end census card ---$$/p' "$$out" | sed '1d;$$d'; \
	else grep -v '^20[0-9][0-9]/' "$$out" | tail -20 >&2; fi; exit $$rc
# CLAIMS is kept as one value, spaces and all, and made absolute for go test.
CENSUS_CLAIMS = c='$(CLAIMS)'; if [ -n "$$c" ]; then case "$$c" in /*) ;; *) c="$$PWD/$$c" ;; esac; \
	CARLOS_CENSUS_CLAIMS="$$c"; export CARLOS_CENSUS_CLAIMS; fi

census-card:
	@CARLOS_CENSUS_CARD=1; export CARLOS_CENSUS_CARD; $(CENSUS_CLAIMS); $(CENSUS_RUN)

census-propose:
	@if [ -z '$(NAME)' ] || [ -z '$(CLAIMS)' ]; then echo "usage: make census-propose NAME=<branch> CLAIMS=<file>" >&2; exit 2; fi; \
	CARLOS_CENSUS_PROPOSE='$(NAME)'; export CARLOS_CENSUS_PROPOSE; $(CENSUS_CLAIMS); $(CENSUS_RUN)

# The code-health ratchet's gate, as CI runs it (.amadan/checks/code-health):
# scans the tree and fails where the code is above .amadan/code-health.tsv,
# naming the site. It prints every count, the sites below the record, the
# line metrics' physical lengths and the files it did not scan. Not part
# of `make test`: on a cold build cache the scan's other architecture and
# tag set compile every package again. The test skips without
# CODEHEALTH_GATE, and a skipped test exits 0, so its PASS line must show.
code-health:
	@out=$$(mktemp "$${TMPDIR:-/tmp}/code-health.XXXXXX") || exit 1; \
	trap 'rm -f "$$out"' EXIT; \
	CODEHEALTH_GATE=1 go test ./internal/codehealth/ -run '^TestCodeHealth$$' -count=1 -v >"$$out" 2>&1; rc=$$?; \
	grep -v '^=== RUN' "$$out"; \
	if [ $$rc -eq 0 ] && ! grep -q '^--- PASS: TestCodeHealth (' "$$out"; then echo "code-health: TestCodeHealth did not PASS (skipped, filtered out or renamed)" >&2; rc=1; fi; \
	exit $$rc

# The code-health ratchet's record, .amadan/code-health.tsv (its header
# says how the ratchet works): lowers every line to what the code has and
# drops the sites that are gone. It never adds or raises a line, and it
# writes nothing while the code is above the record anywhere; it says
# which sites. MOVE='<old>:<new>' first carries a site's allowance to its
# new name, each side "package function callee", ";" between pairs.
code-health-record:
	@out=$$(mktemp "$${TMPDIR:-/tmp}/code-health.XXXXXX") || exit 1; \
	trap 'rm -f "$$out"' EXIT; \
	CODEHEALTH_RECORD=1 CODEHEALTH_MOVE='$(MOVE)' go test ./internal/codehealth/ -run '^TestCodeHealthRecord$$' -count=1 -v >"$$out" 2>&1; rc=$$?; \
	if [ $$rc -eq 0 ]; then sed -n '/^--- code-health-record ---$$/,/^--- end code-health-record ---$$/p' "$$out" | sed '1d;$$d'; \
	else grep -v '^=== RUN' "$$out" >&2; fi; exit $$rc

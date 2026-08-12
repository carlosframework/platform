# Delegated-Challenge Wildcard Certs Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** the edge can obtain `*.<customer-domain>` certs by publishing
ACME DNS-01 challenge TXTs **in the platform's own zone**, at a
delegation target the customer has CNAMEd to — no customer DNS
credentials, no knowledge of their provider.

**Architecture:** `wildcardManager` gains a delegated-parent source (a
closure, like its existing `hosts` closure) and a delegation zone; the
only issuance-path change is *where* the challenge TXT is published
(`challengeFQDN()` mapping). The `dnsProvider` seam, obtain flow,
backoff, cache, and fall-back-to-per-host behavior are untouched.
The claim-derived parent source (`wildcard: true` on
`internal/domains.Claim`) is **Plan C** (gated on #151 landing); this
plan ships the mechanics inert-until-sourced.

**Tech Stack:** Go, `internal/edge` (platform repo), existing
`wildcard.go`/`dns.go` seams, `golang.org/x/crypto/acme`.

**Spec:** `docs/superpowers/specs/2026-08-12-woodstar-carloku-migration-design.md`
§4 (this branch).

## Global Constraints

- Platform repo gate before any commit lands: `go build ./...`,
  `go vet ./...`, `go test ./... -count=1` all clean, every package;
  `gofmt -l` clean on touched files; `GOOS=darwin go build ./...`
  compiles (CI runs it).
- Sandbox: `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off`;
  disable the sandbox if the toolchain reports "read-only file system".
- Every change lands through a PR — no direct commits to `main`.
- Delegation-target convention (fixed here, per spec §10):
  `_acme-challenge.<parent>.<delegation-zone>`, with the deployment's
  delegation zone in env `CARLOS_ACME_DELEGATION_ZONE` (flagship value:
  `acme.oncarlos.com` — a zone the existing DNSimple token already
  writes; no new credentials).
- Every failure degrades to per-host issuance — never a dead edge
  (wildcard.go's standing contract; nothing here may violate it).
- Work in a fresh worktree off `main`:
  `git worktree add .claude/worktrees/delegated-wildcards -b edge-delegated-wildcards main`
  (run from the repo root `/home/paulca/github.com/carlosframework/platform`).
  All paths below are relative to that worktree.

---

### Task 1: Delegated parents join the parent set; challenges publish at the delegation target

**Files:**
- Modify: `internal/edge/wildcard.go` (struct fields, constructor,
  `parentsFor` call site in `refresh()`, `solveDNS01`, new
  `challengeFQDN`/`isDelegated` methods)
- Test: `internal/edge/wildcard_test.go`

**Interfaces:**
- Consumes: existing `wildcardManager`, `parentsFor`, `solveDNS01`,
  `fakeDNS` test double (wildcard_test.go:231).
- Produces: `newWildcardManager(static []string, appsDomain string,
  hosts func() []string, delegated func() []string, delegationZone
  string, cache autocert.Cache, dns dnsProvider) *wildcardManager` —
  two NEW trailing params before cache: `delegated` (nil = none) and
  `delegationZone`. Also `(*wildcardManager).challengeFQDN(parent
  string) string`, which Task 2's env plumbing and Plan C's derivation
  rely on.

- [ ] **Step 1: Write the failing tests**

Append to `internal/edge/wildcard_test.go`:

```go
func TestDelegatedParentsJoinTheSet(t *testing.T) {
	w := newWildcardManager(nil, "oncarlos.com", func() []string {
		return []string{"app.bab.oncarlos.com"}
	}, func() []string {
		return []string{"woodstar.app"}
	}, "acme.oncarlos.com", autocert.DirCache(t.TempDir()), &fakeDNS{})
	w.refresh()
	w.mu.Lock()
	parents := append([]string(nil), w.parents...)
	w.mu.Unlock()
	want := []string{"bab.oncarlos.com", "woodstar.app"}
	if !reflect.DeepEqual(parents, want) {
		t.Fatalf("parents = %v, want %v", parents, want)
	}
}

func TestChallengeFQDNDelegation(t *testing.T) {
	w := newWildcardManager(nil, "oncarlos.com", func() []string { return nil },
		func() []string { return []string{"woodstar.app"} },
		"acme.oncarlos.com", autocert.DirCache(t.TempDir()), &fakeDNS{})
	w.refresh()
	// A delegated parent's TXT publishes into OUR zone, at the target
	// the customer's CNAME points to.
	if got, want := w.challengeFQDN("woodstar.app"), "_acme-challenge.woodstar.app.acme.oncarlos.com"; got != want {
		t.Errorf("delegated: %q, want %q", got, want)
	}
	// A platform-zone parent publishes directly, exactly as before.
	if got, want := w.challengeFQDN("bab.oncarlos.com"), "_acme-challenge.bab.oncarlos.com"; got != want {
		t.Errorf("own-zone: %q, want %q", got, want)
	}
}

func TestChallengeFQDNWithoutZoneNeverDelegates(t *testing.T) {
	// No delegation zone configured: even a listed delegated parent
	// publishes directly (misconfiguration degrades to the historical
	// behavior, which per-host issuance then covers — never a dead edge).
	w := newWildcardManager(nil, "", func() []string { return nil },
		func() []string { return []string{"woodstar.app"} },
		"", autocert.DirCache(t.TempDir()), &fakeDNS{})
	w.refresh()
	if got, want := w.challengeFQDN("woodstar.app"), "_acme-challenge.woodstar.app"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}

func TestNilDelegatedSourceIsFine(t *testing.T) {
	// Every existing construction site passes nil — the zero-source
	// manager must behave exactly as before this feature existed.
	w := newWildcardManager([]string{"go.tito.io"}, "", func() []string { return nil },
		nil, "acme.oncarlos.com", autocert.DirCache(t.TempDir()), &fakeDNS{})
	w.refresh()
	w.mu.Lock()
	parents := append([]string(nil), w.parents...)
	w.mu.Unlock()
	if !reflect.DeepEqual(parents, []string{"go.tito.io"}) {
		t.Fatalf("parents = %v, want [go.tito.io]", parents)
	}
	if got, want := w.challengeFQDN("go.tito.io"), "_acme-challenge.go.tito.io"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}
```

Add `"reflect"` to the test file's imports if not already present.

- [ ] **Step 2: Run to verify they fail**

```bash
cd /home/paulca/github.com/carlosframework/platform/.claude/worktrees/delegated-wildcards
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off \
  go test ./internal/edge/ -run 'TestDelegated|TestChallengeFQDN|TestNilDelegated' -count=1
```

Expected: FAIL — `newWildcardManager` has the old arity;
`challengeFQDN` undefined. (Compilation failure across
wildcard_test.go's existing call sites is part of the expected output.)

- [ ] **Step 3: Implement**

In `internal/edge/wildcard.go`:

1. Add fields to `wildcardManager` (after `hosts`):

```go
	// delegated lists customer domains approved for delegated-challenge
	// wildcard issuance (spec §4: claim-derived; nil = none). Their
	// challenge TXTs publish into delegationZone — our own zone — at
	// _acme-challenge.<parent>.<delegationZone>, which the customer has
	// CNAMEd _acme-challenge.<parent> to. The platform never touches,
	// or knows, the customer's DNS provider.
	delegated      func() []string
	delegationZone string

	// delegatedSet is refresh()'s snapshot of delegated(), read by
	// challengeFQDN under mu (issuance runs on run()'s goroutine).
	delegatedSet map[string]bool
```

2. Extend the constructor (two new params before `cache`):

```go
func newWildcardManager(staticDomains []string, appsDomain string, hosts func() []string, delegated func() []string, delegationZone string, cache autocert.Cache, dns dnsProvider) *wildcardManager {
	return &wildcardManager{
		cache:          cache,
		dns:            dns,
		directory:      envOr("CARLOS_ACME_DIRECTORY", letsEncryptDirectory),
		staticDomains:  staticDomains,
		appsDomain:     strings.ToLower(strings.TrimSpace(appsDomain)),
		hosts:          hosts,
		delegated:      delegated,
		delegationZone: strings.ToLower(strings.TrimSpace(delegationZone)),
		certs:          map[string]*tls.Certificate{},
		nextAttempt:    map[string]time.Time{},
		delegatedSet:   map[string]bool{},
		wake:           make(chan struct{}, 1),
	}
}
```

3. In `refresh()`, snapshot the delegated set and include it in the
parent union. Replace the first two lines of `refresh()`:

```go
func (w *wildcardManager) refresh() {
	var delegated []string
	if w.delegated != nil {
		for _, d := range w.delegated() {
			if d = strings.ToLower(strings.TrimSpace(d)); d != "" {
				delegated = append(delegated, d)
			}
		}
	}
	parents := parentsFor(append(append([]string(nil), w.staticDomains...), delegated...), w.appsDomain, w.hosts())
	now := time.Now()
	w.mu.Lock()
	w.parents = parents
	set := make(map[string]bool, len(delegated))
	for _, d := range delegated {
		set[d] = true
	}
	w.delegatedSet = set
```

(the rest of `refresh()` — the `need` loop, unlock, wake — is
unchanged; `parentsFor` already dedupes and sorts, so a delegated
domain that is also a static domain appears once).

4. Add the mapping methods (near `wildcardPEMKey`):

```go
// challengeFQDN returns where parent's DNS-01 TXT is published: the
// delegation target inside our own zone for delegated parents, or
// directly at _acme-challenge.<parent> otherwise. With no delegation
// zone configured the direct form is used for everyone — the
// misconfigured state degrades to the historical behavior and per-host
// issuance keeps covering (obtain will fail on the CA's lookup, log,
// and back off — never a dead edge).
func (w *wildcardManager) challengeFQDN(parent string) string {
	if w.delegationZone != "" && w.isDelegated(parent) {
		return "_acme-challenge." + parent + "." + w.delegationZone
	}
	return "_acme-challenge." + parent
}

func (w *wildcardManager) isDelegated(parent string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.delegatedSet[parent]
}
```

5. In `solveDNS01`, replace the one line
`challengeFQDN := "_acme-challenge." + parent` with:

```go
	challengeFQDN := w.challengeFQDN(parent)
```

(`present`, cleanup, and `waitForTXT(ctx, challengeFQDN, …)` then all
operate on the delegation target for delegated parents — the TXT we
wait for is the one we wrote, in our own zone, which also sidesteps
negative-caching of the customer-side name. The CA independently
follows the customer's CNAME.)

6. Update `newWildcardFromEnv`'s construction call (Task 2 refines it;
for this task pass the inert values so the package compiles):

```go
	return newWildcardManager(static, appsDomain, e.currentHosts, nil, os.Getenv("CARLOS_ACME_DELEGATION_ZONE"), cache, dns)
```

7. Mechanically update every existing `newWildcardManager(` call in
`internal/edge/wildcard_test.go` (six sites listed at lines 251, 256,
277, 288, 324, and inside `TestOnReloadHookFires`; grep for the exact
set) to pass `nil, ""` for the two new params, e.g.:

```go
	w1 := newWildcardManager(nil, "oncarlos.com", func() []string { return nil }, nil, "", cache, &fakeDNS{})
```

- [ ] **Step 4: Run the full edge package**

```bash
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off \
  go test ./internal/edge/ -count=1
```

Expected: PASS — the four new tests and every pre-existing wildcard
test (their behavior is pinned by `TestNilDelegatedSourceIsFine`'s
contract).

- [ ] **Step 5: Commit**

```bash
git add internal/edge/wildcard.go internal/edge/wildcard_test.go
git commit -m "edge: delegated-challenge wildcard parents — publish DNS-01 TXTs at a delegation target in our own zone"
```

---

### Task 2: Env plumbing + provider-miss logging

**Files:**
- Modify: `internal/edge/wildcard.go` (`newWildcardFromEnv`)
- Test: `internal/edge/wildcard_test.go`

**Interfaces:**
- Consumes: Task 1's constructor.
- Produces: `CARLOS_ACME_DELEGATION_ZONE` as the deployment config
  surface (flagship: `acme.oncarlos.com`). Plan C replaces the `nil`
  delegated source with the claim-derived one; nothing else changes.

- [ ] **Step 1: Write the failing test**

Append to `internal/edge/wildcard_test.go` (match the env-isolation
style of the existing `TestNewWildcardFromEnv` at line 358 — it uses
`t.Setenv`):

```go
func TestNewWildcardFromEnvDelegationZone(t *testing.T) {
	t.Setenv("CARLOS_WILDCARD_DOMAINS", "go.tito.io")
	t.Setenv("CARLOS_DNS_PROVIDER", "dnsimple")
	t.Setenv("CARLOS_DNSIMPLE_TOKEN", "test-token")
	t.Setenv("CARLOS_ACME_DELEGATION_ZONE", " Acme.OnCarlos.Com ")
	e := &Edge{}
	w := newWildcardFromEnv(e, autocert.DirCache(t.TempDir()))
	if w == nil {
		t.Fatal("manager should be on")
	}
	if w.delegationZone != "acme.oncarlos.com" {
		t.Errorf("delegationZone = %q, want lowercased+trimmed acme.oncarlos.com", w.delegationZone)
	}
}
```

(If `Edge{}` needs more construction in the existing
`TestNewWildcardFromEnv`, mirror exactly what that test does — it is
the pattern-setter for this seam.)

- [ ] **Step 2: Run to verify it fails**

```bash
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off \
  go test ./internal/edge/ -run TestNewWildcardFromEnvDelegationZone -count=1
```

Expected: FAIL — `w.delegationZone` is `" Acme.OnCarlos.Com "` (raw
env, not normalized) — Task 1's step 6 passed the env through without
normalization; the constructor lowercases/trims, so if this PASSES
already, note it and move on (the constructor normalizes). Either
result is acceptable evidence; the test stays as the lock.

- [ ] **Step 3: Confirm `newWildcardFromEnv` final form**

```go
func newWildcardFromEnv(e *Edge, cache autocert.Cache) *wildcardManager {
	static := splitDomains(os.Getenv("CARLOS_WILDCARD_DOMAINS"))
	appsDomain := strings.ToLower(strings.TrimSpace(os.Getenv("PLATFORM_APPS_DOMAIN")))
	if len(static) == 0 && appsDomain == "" {
		return nil
	}
	dns, reason := dnsProviderFromEnv()
	if dns == nil {
		log.Printf("edge: wildcard certs off (%s) — per-host issuance continues", reason)
		return nil
	}
	// Delegated parents (spec §4): the SOURCE is claim-derived and lands
	// with the claim-derivation pass (Plan C); until then the zone is
	// configured but the set is empty — inert by construction.
	return newWildcardManager(static, appsDomain, e.currentHosts, nil, os.Getenv("CARLOS_ACME_DELEGATION_ZONE"), cache, dns)
}
```

- [ ] **Step 4: Run the whole gate**

```bash
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off go build ./... && \
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off go vet ./... && \
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off go test ./... -count=1 && \
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off GOOS=darwin go build ./... && \
gofmt -l internal/edge
```

Expected: all clean; gofmt prints nothing.

- [ ] **Step 5: Commit**

```bash
git add internal/edge/wildcard.go internal/edge/wildcard_test.go
git commit -m "edge: CARLOS_ACME_DELEGATION_ZONE names the delegation zone; claim-derived source arrives with Plan C"
```

---

### Task 3: PR

- [ ] **Step 1: Push and open the PR**

```bash
git push -u origin edge-delegated-wildcards
gh pr create --title "edge: delegated-challenge wildcard certs (customer domains, zero customer DNS knowledge)" --body "$(cat <<'EOF'
Wildcard DNS-01 for a customer domain without holding customer DNS
credentials: the customer CNAMEs _acme-challenge.<domain> to
_acme-challenge.<domain>.<CARLOS_ACME_DELEGATION_ZONE> (a zone our
existing DNSimple token already writes), and the edge publishes the
challenge TXT at that target in OUR zone. Let's Encrypt follows the
CNAME. The dnsProvider seam, obtain flow, backoff and
degrade-to-per-host contract are untouched; the only issuance change is
where the TXT goes (challengeFQDN mapping).

Ships inert: the delegated-parent SOURCE is claim-derived
(wildcard:true on internal/domains.Claim, agreed with #151) and lands
with the claim-derivation pass after #151 merges; until then the set is
empty by construction.

Spec: docs/superpowers/specs/2026-08-12-woodstar-carloku-migration-design.md §4.

🤖 Generated with [Claude Code](https://claude.com/claude-code)
EOF
)"
```

## Self-review notes

- Spec §4 coverage: delegation-target convention ✓ (fixed:
  `_acme-challenge.<parent>.<zone>`, env `CARLOS_ACME_DELEGATION_ZONE`,
  flagship `acme.oncarlos.com`), provider-blind ✓ (dnsProvider
  untouched), degrade-to-per-host ✓ (no-zone case tested), claim-derived
  source explicitly deferred to Plan C with the seam (`delegated func()
  []string`) already shaped for it.
- NOT in this plan (Plan C, gated on #151 landing): claims → delegated
  set derivation, `catchall` alias derivation, the `up.alias`
  parent-derivation exclusion, `delegation_status` stamps, attach-door
  refusals. NOT in this plan (Plan D): everything operational.
- Wire-shape check: no storage shapes change here; the cert cache keys
  (`wildcard-<domain>.pem`) already accommodate any parent string.

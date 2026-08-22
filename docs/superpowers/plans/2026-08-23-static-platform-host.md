# Static platform host Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `carlos deploy` gives a static site a working URL without the member owning a domain, by minting `<app>.<sqid>.<apps-domain>` through the instances door.

**Architecture:** No new doors and no security boundary moves. `staticDeployHosts`'s refusal becomes typed; `runDeploy` answers it by calling the existing `instances-manifest` PUT (idempotent upsert, returns the account's pinned domain) and the existing `POST /instances` with `kind:"static"` and an explicit channel, then continues into the ship it was always going to run.

**Tech Stack:** Go 1.x, stdlib `flag`/`net/http`, existing `apiSession` client in `apimode.go`.

**Spec:** `docs/superpowers/specs/2026-08-23-static-platform-host-design.md`

## Global Constraints

- Full gate before any commit lands: `go build ./...`, `go vet ./...`, `go test ./... -count=1`, and `gofmt -l` clean for touched files.
- Sandbox env for go commands: `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off`.
- Wire-shape changes are additive: anything written before this change must still parse.
- A test that shells out to the carlos binary builds its env through `carlosTestEnv` and sets `cmd.Dir` to a scratch dir.
- Never classify an API refusal by matching error text. Status-carrying typed errors only (`domainListError` is the precedent).
- The mint always sends an explicit channel. A record that reaches the door with no channel is defaulted to `stable` and becomes unfixable.

---

### Task 1: Type the no-static-host refusal and extract channel resolution

**Files:**
- Modify: `deploy.go` (`staticDeployHosts`, `deployTargets`)
- Test: `deploy_test.go`

**Interfaces:**
- Produces: `var errNoStaticHost = errors.New(...)`; `staticChannel(channelFlag, hostFlag string, recs []apiInstanceRecord, channels func() (apiChannelsResult, error)) (string, error)`.
- `deployTargets` keeps its signature but may now return a non-nil `channel` **together with** `errNoStaticHost` — the one case where both are meaningful.

- [ ] **Step 1: Write the failing tests**

```go
func TestDeployTargetsStaticNoHostIsTyped(t *testing.T) {
	_, _, static, err := deployTargets(nil, "static", "", "", func() (apiChannelsResult, error) {
		return apiChannelsResult{PipelineEntry: "edge"}, nil
	})
	if !static {
		t.Fatal("static = false, want true")
	}
	if !errors.Is(err, errNoStaticHost) {
		t.Fatalf("err = %v, want errNoStaticHost", err)
	}
}

func TestDeployTargetsStaticNoHostCarriesResolvedChannel(t *testing.T) {
	channel, hosts, _, err := deployTargets(nil, "static", "", "", func() (apiChannelsResult, error) {
		return apiChannelsResult{PipelineEntry: "edge"}, nil
	})
	if !errors.Is(err, errNoStaticHost) {
		t.Fatalf("err = %v, want errNoStaticHost", err)
	}
	if channel != "edge" {
		t.Fatalf("channel = %q, want %q — the mint needs it", channel, "edge")
	}
	if len(hosts) != 0 {
		t.Fatalf("hosts = %v, want none", hosts)
	}
}

// Both unresolved: the host refusal is the one that names something the
// member can supply, so it wins.
func TestDeployTargetsStaticNoHostNoChannelPrefersHostRefusal(t *testing.T) {
	_, _, _, err := deployTargets(nil, "static", "", "", func() (apiChannelsResult, error) {
		return apiChannelsResult{}, nil
	})
	if !errors.Is(err, errNoStaticHost) {
		t.Fatalf("err = %v, want errNoStaticHost", err)
	}
}

// Unchanged behaviour: a named host with a record resolves from the record
// and never lists channels.
func TestDeployTargetsStaticHostRecordChannelSkipsListing(t *testing.T) {
	recs := []apiInstanceRecord{{Host: "site.example.com", Kind: "static", Channel: "beta"}}
	channel, hosts, static, err := deployTargets(recs, "static", "", "site.example.com", func() (apiChannelsResult, error) {
		t.Fatal("channels() called; the record already names the channel")
		return apiChannelsResult{}, nil
	})
	if err != nil || !static || channel != "beta" || len(hosts) != 1 || hosts[0] != "site.example.com" {
		t.Fatalf("got %q %v %v %v", channel, hosts, static, err)
	}
}
```

- [ ] **Step 2: Run them and watch them fail**

Run: `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off go test . -run 'TestDeployTargetsStatic' -count=1`
Expected: FAIL — `undefined: errNoStaticHost`.

- [ ] **Step 3: Implement**

In `deploy.go`, add the typed error beside `errAmbiguousChannel` and give it the same reasoning comment:

```go
// errNoStaticHost marks the refusal "this static app has no host to deploy
// to". Typed for the reason errAmbiguousChannel is: runDeploy answers this
// one by MINTING the app's platform host, and a refusal matched by text
// would eventually mint in answer to a different sentence that merely
// mentioned a hostname.
var errNoStaticHost = errors.New("no static host")
```

Wrap it in `staticDeployHosts`'s existing message with `fmt.Errorf("%w: this app has no instance records — …", errNoStaticHost)`, keeping the current wording verbatim after the prefix.

Extract the static branch's channel resolution:

```go
// staticChannel resolves the channel a static deploy promotes onto, in the
// order the flag, the record and the app's channels earn: an explicit
// -channel wins; a static record naming the deploy's own -host already
// knows its channel (and saves the round trip); otherwise the app's
// channels decide, with a one-channel pipeline's entry standing in when
// nothing has been promoted yet.
func staticChannel(channelFlag, hostFlag string, recs []apiInstanceRecord,
	channels func() (apiChannelsResult, error)) (string, error) {
	if channelFlag != "" {
		return channelFlag, nil
	}
	if ch := staticRecordChannel(recs, hostFlag); ch != "" {
		return ch, nil
	}
	res, err := channels()
	if err != nil {
		return "", fmt.Errorf("list channels: %w", err)
	}
	if len(res.Channels) == 0 && res.PipelineEntry != "" {
		return res.PipelineEntry, nil
	}
	return staticDeployChannel(res.Channels)
}
```

Rewrite the static branch of `deployTargets` to resolve hosts and channel independently, documenting the dual return:

```go
	if kind == "static" && staticOnlyRecords(recs) {
		// hosts and channel are resolved independently, because the mint
		// path needs the CHANNEL precisely when the host is missing.
		// errNoStaticHost therefore travels WITH a usable channel — the one
		// place this function returns both a value and an error.
		hosts, herr := staticDeployHosts(hostFlag, recs)
		channel, cerr := staticChannel(channelFlag, hostFlag, recs, channels)
		if cerr != nil {
			// Both unresolved: the host refusal names something the member
			// can supply, so it is the more useful of the two.
			if herr != nil {
				return "", nil, true, herr
			}
			return "", nil, true, cerr
		}
		return channel, hosts, true, herr
	}
```

- [ ] **Step 4: Run the tests**

Run: `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off go test . -count=1`
Expected: PASS, including every pre-existing deploy test.

- [ ] **Step 5: Commit**

```bash
git add deploy.go deploy_test.go
git commit -m "deploy: type the no-static-host refusal, resolve its channel alongside"
```

---

### Task 2: `-kind` on `carlos instances create`

**Files:**
- Modify: `apimode.go:2026` (`instanceCreate`), `instances_cli.go` (flag + usage)
- Test: `instances_cli_test.go`, `internal/console/apiinstances_test.go`

**Interfaces:**
- Consumes: nothing from Task 1.
- Produces: `instanceCreate(ctx, a, app, host, region, channel, kind string, addrs []string, probe *instanceProbeReq)` — `kind` inserted after `channel`, empty meaning the door's own instance default.

- [ ] **Step 1: Write the failing tests**

Console door, in `internal/console/apiinstances_test.go` — the app's own apex is the shape the mint depends on:

```go
func TestAPIInstanceCreateStaticAtOwnApex(t *testing.T) {
	// harness: account sqid "bab", app "mysite", manifest domain
	// "bab.oncarlos.com" (see the existing create tests for the fixture).
	rec := createInstance(t, srv, "bab", "mysite", map[string]any{
		"host": "mysite.bab.oncarlos.com", "kind": "static", "channel": "edge",
	})
	if rec.Kind != "static" {
		t.Fatalf("Kind = %q, want static", rec.Kind)
	}
	if rec.Channel != "edge" {
		t.Fatalf("Channel = %q, want edge — an omitted channel defaults to stable", rec.Channel)
	}
}

func TestAPIInstanceCreateStaticAtSiblingApexIs409(t *testing.T) {
	// "other" is a second claimed app in the same account.
	status, body := createInstanceRaw(t, srv, "bab", "mysite", map[string]any{
		"host": "other.bab.oncarlos.com", "kind": "static", "channel": "edge",
	})
	if status != http.StatusConflict {
		t.Fatalf("status = %d, want 409: %s", status, body)
	}
}

func TestAPIInstanceCreateStaticOutsideDomainIs400(t *testing.T) {
	status, _ := createInstanceRaw(t, srv, "bab", "mysite", map[string]any{
		"host": "mysite.example.com", "kind": "static", "channel": "edge",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", status)
	}
}
```

CLI, in `instances_cli_test.go`: `-kind static` reaches the wire.

```go
func TestInstancesCreateSendsKind(t *testing.T) {
	var got map[string]any
	srv := fakeConsole(t, func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"host": "mysite.bab.oncarlos.com", "kind": "static"})
	})
	runCLI(t, srv, "instances", "create", "-app", "mysite", "-host", "mysite.bab.oncarlos.com", "-kind", "static")
	if got["kind"] != "static" {
		t.Fatalf("kind = %v, want static", got["kind"])
	}
}
```

- [ ] **Step 2: Run them and watch them fail**

Run: `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off go test . ./internal/console -run 'InstanceCreateStatic|InstancesCreateSendsKind' -count=1`
Expected: FAIL — `flag provided but not defined: -kind` and a nil `Kind` on the console side if the fixture omits it.

- [ ] **Step 3: Implement**

`apimode.go`: add `Kind string \`json:"kind,omitempty"\`` to `instanceCreate`'s anonymous request struct, take `kind` as a parameter, and update the one existing call site in `instances_cli.go`.

`instances_cli.go`: register the flag and document it in `instancesRecordsUsage`:

```go
	kind := fs.String("kind", "", "route class for the record: instance (default) | service | static")
```

- [ ] **Step 4: Run the tests**

Run: `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off go test . ./internal/console -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add apimode.go instances_cli.go instances_cli_test.go internal/console/apiinstances_test.go
git commit -m "instances: -kind reaches the door the record shape already had"
```

---

### Task 3: `mintPlatformHost`

**Files:**
- Modify: `apimode.go` (typed error on `instancesEnable`), `deploy.go` (new function)
- Test: `deploy_test.go`

**Interfaces:**
- Consumes: `instanceCreate(..., kind, ...)` from Task 2.
- Produces: `mintPlatformHost(ctx context.Context, sess *apiSession, acct apiAcct, app, channel string) (string, error)`; `type enableError struct { status int; msg string }` with `Error() string` and `func enableUnavailable(err error) bool`.

- [ ] **Step 1: Write the failing tests**

```go
func TestMintPlatformHostSendsKindAndChannel(t *testing.T) {
	var create map[string]any
	srv := fakeConsole(t, routes{
		"PUT /instances-manifest": jsonOK(map[string]any{"app": "mysite", "domain": "bab.oncarlos.com"}),
		"POST /instances": func(w http.ResponseWriter, r *http.Request) {
			json.NewDecoder(r.Body).Decode(&create)
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]any{
				"host": "mysite.bab.oncarlos.com", "kind": "static", "channel": "edge"})
		},
	})
	host, err := mintPlatformHost(context.Background(), sessFor(srv), acct, "mysite", "edge")
	if err != nil {
		t.Fatal(err)
	}
	if host != "mysite.bab.oncarlos.com" {
		t.Fatalf("host = %q", host)
	}
	if create["kind"] != "static" || create["channel"] != "edge" {
		t.Fatalf("create body = %v, want kind static and an EXPLICIT channel", create)
	}
}

// A deployment with no platform namespace answers 503; the mint must report
// it as unavailable so deploy can fall back to its own -host refusal rather
// than hand a member console-configuration language.
func TestMintPlatformHostAppsDomainUnsetIsUnavailable(t *testing.T) {
	srv := fakeConsole(t, routes{
		"PUT /instances-manifest": jsonStatus(http.StatusServiceUnavailable,
			map[string]any{"error": "this console has no platform apps domain configured"}),
	})
	_, err := mintPlatformHost(context.Background(), sessFor(srv), acct, "mysite", "edge")
	if !enableUnavailable(err) {
		t.Fatalf("err = %v, want an unavailable-classified error", err)
	}
}

// An operator-pinned instance domain answers 409. Same fallback: this
// deployment will not mint a platform host for this app.
func TestMintPlatformHostOperatorPinnedDomainIsUnavailable(t *testing.T) {
	srv := fakeConsole(t, routes{
		"PUT /instances-manifest": jsonStatus(http.StatusConflict,
			map[string]any{"error": "instances for mysite are managed under go.tito.io"}),
	})
	_, err := mintPlatformHost(context.Background(), sessFor(srv), acct, "mysite", "edge")
	if !enableUnavailable(err) {
		t.Fatalf("err = %v, want an unavailable-classified error", err)
	}
}
```

- [ ] **Step 2: Run them and watch them fail**

Run: `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off go test . -run TestMintPlatformHost -count=1`
Expected: FAIL — `undefined: mintPlatformHost`.

- [ ] **Step 3: Implement**

`apimode.go` — give `instancesEnable` a status-carrying error, the `domainListError` pattern:

```go
// enableError carries the instances-manifest door's STATUS alongside its
// message, because two of its refusals (503 no platform apps domain, 409 an
// operator-pinned instance domain) mean "this deployment will not mint a
// platform host for this app" and one caller — the deploy mint — must tell
// them from a real failure without reading English.
type enableError struct {
	status int
	msg    string
}

func (e *enableError) Error() string { return e.msg }

// enableUnavailable reports whether the deployment simply has no platform
// host to give: no apps domain configured (503), or an operator-pinned
// instance domain this door refuses to speak for (409).
func enableUnavailable(err error) bool {
	var ee *enableError
	return errors.As(err, &ee) && (ee.status == http.StatusServiceUnavailable || ee.status == http.StatusConflict)
}
```

Return `&enableError{status, apiErrorFromBody(status, body).Error()}` from `instancesEnable`'s non-200 branch.

`deploy.go`:

```go
// mintPlatformHost gives an app its platform hostname —
// <app>.<sqid>.<apps-domain> — and the static route record that serves it.
//
// Two existing doors, in order. The manifest PUT is an idempotent upsert
// that CREATES when absent and otherwise preserves every field (nil channel
// and nil seed are "preserve"), and it answers with the domain the console
// pins to the account, so the CLI never has to know the deployment's apps
// domain to build the host. Then the record, carrying kind and — the rail
// that must not bend — an EXPLICIT channel: an omitted one defaults the
// record to stable (internal/console/apiinstances.go), and no door can
// change a record's channel afterwards.
func mintPlatformHost(ctx context.Context, sess *apiSession, acct apiAcct, app, channel string) (string, error) {
	m, err := sess.instancesEnable(ctx, acct, app, nil, nil)
	if err != nil {
		return "", err
	}
	rec, err := sess.instanceCreate(ctx, acct, app, app+"."+m.Domain, "", channel, "static", nil, nil)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(stdout, "%s %s (static, channel %s)\n",
		colorFor(stdout).ok("minted"), rec.Host, rec.Channel)
	return rec.Host, nil
}
```

- [ ] **Step 4: Run the tests**

Run: `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off go test . -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add apimode.go deploy.go deploy_test.go
git commit -m "deploy: mint an app's platform host through the instances door"
```

---

### Task 4: Wire the mint into `runDeploy`

**Files:**
- Modify: `deploy.go` (`runDeploy`, `-host` help text)
- Test: `deploy_test.go`, `deploy_e2e_test.go`

**Interfaces:**
- Consumes: `errNoStaticHost` (Task 1), `mintPlatformHost` / `enableUnavailable` (Task 3).

- [ ] **Step 1: Write the failing test**

End-to-end through the fake console: a fresh static app deploys with no `-host` and the calls land in order.

```go
func TestDeployStaticFreshAppMintsThenShips(t *testing.T) {
	var calls []string
	srv := fakeConsole(t, recordCalls(&calls, routes{
		"GET /instances":          jsonOK(map[string]any{"instances": []any{}}),
		"GET /channels":           jsonOK(map[string]any{"channels": []any{}, "pipeline_entry": "edge"}),
		"PUT /instances-manifest": jsonOK(map[string]any{"app": "mysite", "domain": "bab.oncarlos.com"}),
		"POST /instances": jsonStatus(http.StatusCreated, map[string]any{
			"host": "mysite.bab.oncarlos.com", "kind": "static", "channel": "edge"}),
		"POST /ship":    jsonOK(map[string]any{"version": "a1b2c3d"}),
		"POST /promote": jsonOK(map[string]any{}),
	}))
	out := runCLI(t, srv, "deploy", "-app", "mysite", "-kind", "static", siteDir(t))
	if !strings.Contains(out, "minted mysite.bab.oncarlos.com") {
		t.Fatalf("output did not name the minted host:\n%s", out)
	}
	if got := callOrder(calls); !reflect.DeepEqual(got, []string{
		"GET /instances", "GET /channels", "PUT /instances-manifest", "POST /instances", "POST /ship", "POST /promote",
	}) {
		t.Fatalf("call order = %v — the mint must precede the ship", got)
	}
}

// No platform namespace: the member gets the actionable -host refusal, with
// the door's own reason kept as a note rather than swallowed.
func TestDeployStaticFallsBackWhenNoAppsDomain(t *testing.T) {
	srv := fakeConsole(t, routes{
		"GET /instances": jsonOK(map[string]any{"instances": []any{}}),
		"GET /channels":  jsonOK(map[string]any{"channels": []any{}, "pipeline_entry": "edge"}),
		"PUT /instances-manifest": jsonStatus(http.StatusServiceUnavailable,
			map[string]any{"error": "this console has no platform apps domain configured"}),
	})
	_, err := runCLIErr(t, srv, "deploy", "-app", "mysite", "-kind", "static", siteDir(t))
	if err == nil {
		t.Fatal("want a refusal")
	}
	if !strings.Contains(err.Error(), "-host") {
		t.Fatalf("refusal must name -host: %v", err)
	}
}

// A redeploy has a record and must not mint again.
func TestDeployStaticRedeployDoesNotMint(t *testing.T) {
	var calls []string
	srv := fakeConsole(t, recordCalls(&calls, routes{
		"GET /instances": jsonOK(map[string]any{"instances": []any{
			map[string]any{"host": "mysite.bab.oncarlos.com", "kind": "static", "channel": "edge"}}}),
		"POST /ship":    jsonOK(map[string]any{"version": "a1b2c3d"}),
		"POST /promote": jsonOK(map[string]any{}),
	}))
	runCLI(t, srv, "deploy", "-app", "mysite", "-kind", "static", siteDir(t))
	for _, c := range calls {
		if strings.HasPrefix(c, "PUT /instances-manifest") || strings.HasPrefix(c, "POST /instances") {
			t.Fatalf("redeploy minted again: %v", calls)
		}
	}
}
```

- [ ] **Step 2: Run them and watch them fail**

Run: `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off go test . -run TestDeployStatic -count=1`
Expected: FAIL — the deploy still exits with "this app has no instance records".

- [ ] **Step 3: Implement**

In `runDeploy`, directly after the `errAmbiguousChannel` retry block and before the `if err != nil` fatal:

```go
	// A static app with nothing serving it yet: mint its platform host
	// rather than refusing. Typed, never text-matched (errNoStaticHost's own
	// comment), and BEFORE the ship — matching attachUnclaimedHost, so a
	// failed mint never leaves a published version with nothing serving it.
	if errors.Is(err, errNoStaticHost) {
		host, mErr := mintPlatformHost(ctx, sess, acct, *app, channel)
		switch {
		case mErr == nil:
			hosts, err = []string{host}, nil
		case enableUnavailable(mErr):
			// This deployment has no platform host to give. The original
			// refusal is the actionable one; the door's reason rides along
			// so nothing is hidden.
			mutedf(stdout, "%v\n", mErr)
		default:
			log.Fatalf("deploy: mint the platform host: %v", mErr)
		}
	}
	if err != nil {
		log.Fatalf("deploy: %v", err)
	}
```

Update the `-host` flag help:

```go
	hostFlag := fs.String("host", "", "serve on this hostname instead of the app's platform host (also scopes channel resolution and the watch to it)")
```

- [ ] **Step 4: Run the tests**

Run: `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off go test ./... -count=1`
Expected: PASS across every package.

- [ ] **Step 5: Commit**

```bash
git add deploy.go deploy_test.go deploy_e2e_test.go
git commit -m "deploy: a static app with no route mints its platform host"
```

---

### Task 5: Gate and live verification

**Files:** none changed unless the gate finds something.

- [ ] **Step 1: Full gate**

```bash
export GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off
go build ./... && go vet ./... && go test ./... -count=1
gofmt -l deploy.go apimode.go instances_cli.go
GOOS=darwin go build ./...
```
Expected: all clean, `gofmt -l` prints nothing, the darwin cross-compile succeeds (the CI gate is not Linux-only).

- [ ] **Step 2: Live verification**

Build this branch's binary and deploy a throwaway static app on flagship, then prove it with the header — never a cached answer, and with the binary just built:

```bash
go build -o /tmp/claude-1001/carlos . && CARLOS_BIN=/tmp/claude-1001/carlos
/tmp/claude-1001/carlos deploy -app <throwaway> -kind static <site-dir>
curl -sI https://<throwaway>.<sqid>.oncarlos.com | grep -i x-carlos-version
```
Expected: the minted URL serves 2xx with `X-Carlos-Version` naming the shipped build. Allow up to the 60s static recheck window.

- [ ] **Step 3: Record the result in the PR body, including anything that did not work.**

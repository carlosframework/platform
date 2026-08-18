# `carlos canary` Verb + TTL Reaper Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The pipelines ladder's bottom rung becomes a verb: `carlos canary up|down|list` mints a per-branch canary instance with a TTL the provisioning reconciler enforces.

**Architecture:** One additive field (`expires_at`) on the provision record with a canary-channel-only rail; the reaper is three lines in the reconciler's existing collection loop; a dedicated console door (`/api/cli/apps/{a}/{app}/canary`) owns create-or-refresh and teardown; the CLI verb composes existing ship + promote clients with the new door and the existing deploy wait.

**Tech Stack:** Go; existing internal/provision, internal/console, internal/release, CLI apimode patterns.

## Global Constraints

- Spec: `docs/superpowers/specs/2026-08-18-carlos-canary-workflow-design.md`.
- **Additive wire rule**: records written before this change parse and materialize byte-identically; `ExpiresAt` is a `*time.Time`, `json:"expires_at,omitempty"`.
- `expires_at` requires the record's channel to start `canary/` — refused at the door, dropped-not-deleted (protected, logged) at reconcile.
- Reaper touches ONLY records carrying `expires_at`; default TTL `168h`.
- Reserved canary names: `dev`, `stable`, `beta`, `edge`, `main`, `prod`, and the app's own name. Name shape `[a-z0-9][a-z0-9-]*`, ≤ 30 chars.
- Kinds: instance (empty) and `static` only; `service` refused with a message naming the reason (no process owner).
- Canary host = `<app>-<name>.` + the app's instances-manifest domain; the create door's one-label + sibling-apex rails apply unchanged.
- Full gate before every commit: `go build ./... && go vet ./... && go test ./... -count=1`, `gofmt -l` clean on touched files, `GOOS=darwin go build ./...`. Sandbox env: `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off` (disable sandbox if the toolchain reports read-only fs).

---

### Task 1: `ExpiresAt` on the record + the canary-channel rail

**Files:**
- Modify: `internal/provision/provision.go` (Record struct ~line 80s, after `StatusNamed`; `ValidateShape` tail ~line 400)
- Test: `internal/provision/provision_test.go`

**Interfaces:**
- Produces: `Record.ExpiresAt *time.Time` (`json:"expires_at,omitempty"`); `ValidateShape` returns an error for `ExpiresAt != nil && !strings.HasPrefix(rec.Channel, "canary/")`.

- [ ] **Step 1: Failing tests** — in `provision_test.go`:

```go
// TestRecordExpiresAtAdditive: a pre-expires_at record JSON round-trips
// with no expires_at key, and parses with ExpiresAt == nil.
func TestRecordExpiresAtAdditive(t *testing.T) {
	legacy := []byte(`{"schema":1,"host":"a.bx.example.com","app":"a","account":"bx","channel":"stable","created_at":"2026-08-01T00:00:00Z"}`)
	var rec Record
	if err := json.Unmarshal(legacy, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.ExpiresAt != nil {
		t.Fatalf("legacy record grew an expiry: %v", rec.ExpiresAt)
	}
	out, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "expires_at") {
		t.Fatalf("nil ExpiresAt serialized: %s", out)
	}
}

// TestValidateShapeExpiryNeedsCanaryChannel: expires_at on a non-canary
// channel is refused; on canary/<n> it passes.
func TestValidateShapeExpiryNeedsCanaryChannel(t *testing.T) {
	exp := time.Now().UTC().Add(time.Hour)
	rec := Record{Host: "a-b.bx.example.com", App: "a", Account: "bx",
		Channel: "stable", ExpiresAt: &exp}
	if err := ValidateShape(rec); err == nil {
		t.Fatal("expiring record on stable accepted")
	}
	rec.Channel = "canary/b"
	if err := ValidateShape(rec); err != nil {
		t.Fatalf("expiring canary record refused: %v", err)
	}
}
```

- [ ] **Step 2: Run** `go test ./internal/provision/ -run 'ExpiresAt|ExpiryNeeds' -count=1` — expect FAIL (no field).
- [ ] **Step 3: Implement.** Struct field, beside the other §3 shape fields, with this comment and shape:

```go
	// ExpiresAt, when set, marks this record as disposable: the
	// provisioning reconciler deletes the record — and thereby retires
	// the route — on the first pass after this instant (carlos canary,
	// canary-workflow design §3). A POINTER because absent and zero are
	// different facts: every record already in a production bucket has
	// no such key, and absent must mean "never expires".
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
```

In `ValidateShape`, after the existing addr/hibernate wedge checks:

```go
	if rec.ExpiresAt != nil && !strings.HasPrefix(rec.Channel, "canary/") {
		return errors.New("expires_at on channel " + rec.Channel + ": only canary/<name> records may expire — nothing gives production a shelf life")
	}
```

- [ ] **Step 4: Run** the two tests — PASS; then the full gate.
- [ ] **Step 5: Commit** `provision: expires_at marks a record disposable, canary channels only`.

---

### Task 2: The reaper in the reconciler

**Files:**
- Modify: `internal/provision/reconcile.go` (the collect loop, after the `rec.Channel == ""` protect check, ~line 425)
- Test: `internal/provision/reconcile_test.go`

**Interfaces:**
- Consumes: `Record.ExpiresAt` (Task 1); `cfg.Now` (already exists for tests).
- Produces: expired canary records are deleted from the store during collection and omitted from `recs`, so the existing removal phase retires their routes; no new exported API.

- [ ] **Step 1: Failing tests** (use the file's existing fake-store + registry test scaffolding — copy the arrangement of the nearest existing Reconcile test):

```go
// TestReconcileReapsExpiredCanary: an expired canary/<n> record is
// deleted from the store on the pass and its provisioned route retires.
// A FUTURE expiry converges normally. A record WITHOUT expires_at on the
// same pass is untouched.
func TestReconcileReapsExpiredCanary(t *testing.T) { … }

// TestReconcileExpiryOnWrongChannelProtects: a bucket record carrying
// expires_at on channel "stable" (written by a rogue writer — the door
// refuses it) is PROTECTED like a malformed body: not materialized, not
// deleted, its existing route left alone, a log line printed.
func TestReconcileExpiryOnWrongChannelProtects(t *testing.T) { … }
```

Write both fully against the existing test scaffolding: three records in the fake store (expired canary, live canary with `ExpiresAt` one hour past `cfg.Now`, no-expiry stable), pre-provisioned routes for each, then one `Reconcile` call; assert store keys and registry rows.
- [ ] **Step 2: Run** — FAIL (expired record still materializes).
- [ ] **Step 3: Implement** in the collect loop. The wrong-channel case falls out of the existing `ValidateShape` protect check (Task 1's rail) — verify, don't re-code. Then, immediately after that check:

```go
		// The reaper (canary-workflow design §3): an expired disposable
		// record is deleted HERE, during collection, and simply not
		// added to recs — the removal phase below then retires its route
		// through the exact authority it already has for a record the
		// bucket no longer holds. Only records CARRYING expires_at are
		// ever touched; delete failure protects the host (a record we
		// failed to delete must not read as retired).
		if rec.ExpiresAt != nil && rec.ExpiresAt.Before(cfg.Now()) {
			if err := s.Delete(ctx, key); err != nil {
				log.Printf("provision: reap %s: delete failed: %v — holding the route this pass", key, err)
				protect[host] = true
				continue
			}
			log.Printf("provision: reaped expired canary %s (expired %s)", host, rec.ExpiresAt.UTC().Format(time.RFC3339))
			continue
		}
```

- [ ] **Step 4: Run** both tests — PASS; full gate.
- [ ] **Step 5: Commit** `provision: reconcile reaps expired canary records`.

---

### Task 3: The canary door

**Files:**
- Create: `internal/console/apicanary.go`
- Modify: `internal/console/server.go` (route registration beside the instances endpoints: `POST /api/cli/apps/{acct}/{app}/canary` and `DELETE /api/cli/apps/{acct}/{app}/canary/{name}`)
- Test: `internal/console/apicanary_test.go`

**Interfaces:**
- Consumes: `instanceGate`, `instanceManifest`, `provision.{Record,ValidateShape,CreateRecord,GetRecordETag,DeleteRecord,RecordKey}`, `release.{ValidChannel,ChannelKey}`, `s.audit`, `s.bumpSerial` — all existing.
- Produces: POST body `{"name","ttl_seconds","environment","kind"}` → 200 `{"host","channel","expires_at","created"}`; DELETE → 200 `{"host","channel_removed"}`. The CLI (Task 4) calls exactly these.

- [ ] **Step 1: Failing tests** — full httptest coverage in `apicanary_test.go`, using the fixture pattern from `apiinstances_test.go` (same fake store + session setup; copy its arrangement):
  - create: POST name `w1` on an instances-enabled app → record exists at `RecordKey` with channel `canary/w1`, host `<app>-w1.<domain>`, `ExpiresAt ≈ now+168h`, environment stamped when sent.
  - refresh: second POST same name with a new `ttl_seconds` → SAME host, `created:false`, `ExpiresAt` moved forward, other fields (CreatedAt) preserved.
  - reserved: each of `dev stable beta edge main prod <app>` → 400 naming the reservation; bad shape `UPPER`/`-x`/31 chars → 400.
  - service refusal: `kind:"service"` → 400 with text containing "no process owner".
  - teardown: DELETE `w1` → record gone AND channel pointer `ChannelKey(acct, app, "canary/w1")` gone; DELETE again → 404. With a second record still on `canary/w1` (hand-written into the fake store), the pointer SURVIVES and the response says `channel_removed:false`.
- [ ] **Step 2: Run** — FAIL (404, no route).
- [ ] **Step 3: Implement** `apicanary.go`. Shape:

```go
func (s *Server) handleAPICanaryUp(w http.ResponseWriter, r *http.Request) {
	principal, acct, app, ok := s.instanceGate(w, r)
	// … manifest via s.instanceManifest (its absence = "enable instances first", same as create)
	// name rails: regexp `^[a-z0-9][a-z0-9-]{0,29}$`, reserved-set check incl. app
	// kind rail: "" | "static" allowed; "service" → 400 "…a service route's
	//   process is owned by a box unit — no process owner would run the canary"
	// host := app + "-" + name + "." + m.Domain  (then the create door's
	//   sibling-apex check, copied: a label naming another claimed app is refused)
	// channel := "canary/" + name  (release.ValidChannel asserted)
	// ttl := 168h default; body ttl_seconds clamped to [10m, 30d]
	// read-modify-write: GetRecordETag → exists? preserve CreatedAt/CreatedBy,
	//   update Channel/Environment/ExpiresAt, CAS put (created=false)
	//   : fresh Record{…, CreatedAt: now, CreatedBy: principal, ExpiresAt: &exp,
	//     Kind: req.Kind, Environment: req.Environment}, ValidateShape, CreateRecord (created=true)
	// s.audit(acct, app, principal, "canary-up", …); s.bumpSerial(ctx)
}

func (s *Server) handleAPICanaryDown(w http.ResponseWriter, r *http.Request) {
	// gate; name from path; host derived as above; DeleteRecord (404 if absent)
	// channel pointer removal: list the app's records (RecordsPrefix walk);
	//   none left on "canary/"+name → s.cfg.Releases.Delete(ctx,
	//   release.ChannelKey(acct.Sqid, app, "canary/"+name)) — best-effort,
	//   log on error, report channel_removed
	// audit "canary-down"; bumpSerial
}
```

Write the record update with the same CAS discipline the claims code uses (etag put, one retry). The refresh path must go through `ValidateShape` too — the door never writes an unvalidated record.
- [ ] **Step 4: Run** — PASS; full gate.
- [ ] **Step 5: Commit** `console: canary door — create-or-refresh with TTL, teardown with channel cleanup`.

---

### Task 4: The CLI verb

**Files:**
- Create: `canary_cli.go` (repo root, beside `instances_cli.go`)
- Modify: `main.go` (dispatch `case "canary":`), `cli.go` (usage listing)
- Modify: `apimode.go` — add `canaryUp`/`canaryDown` session methods calling Task 3's endpoints (follow `instanceCreate`'s shape exactly)
- Test: `canary_cli_test.go` (+ e2e in `deploy_e2e_test.go` style if the harness fits)

**Interfaces:**
- Consumes: `apiSession.ship` (apimode.go:2113), `apiSession.promote` (:801), `apiSession.instanceList` (:1838), the deploy verb's version-wait helper (deploy.go ~1013 — extract/reuse, do not duplicate), `requireAPISession` (instances_cli.go), `carlosTestEnv` for any test that shells the binary, `cmd.Dir` to a scratch dir (CLAUDE.md rule).
- Produces: `carlos canary up|down|list` per the spec's §2 flag surface.

- [ ] **Step 1: Failing tests** — name-derivation unit tests (branch `Feature/X_y` → `feature-x-y`; empty/detached HEAD → error demanding `-name`), flag-parse tests, and a session-mock test that `up` calls ship→promote→canary POST in order and refuses to exit 0 before the wait helper returns the shipped version. Write them fully against the CLI's existing test patterns (see `deploy_test.go` for the session-mock arrangement).
- [ ] **Step 2: Run** — FAIL.
- [ ] **Step 3: Implement.** `up`: resolve name (flag beats branch; sanitize exactly as the door does so refusals happen client-side first), build nothing (artifacts are arguments, as with deploy), ship (version = `-version` or `git rev-parse --short HEAD` of the cwd repo), promote to `canary/<name>`, POST the door (ttl from `-ttl` duration flag), then the deploy wait against the returned host, print the URL. `down`: DELETE (name defaulting identically). `list`: `instanceList` filtered to `strings.HasPrefix(channel, "canary/")`, columns NAME VERSION AGE TTL-LEFT HEALTH URL. Usage text follows the house voice (see `instancesRecordsUsage`).
- [ ] **Step 4: Run** — PASS; full gate incl. darwin build.
- [ ] **Step 5: Commit** `cli: carlos canary up/down/list — the ladder's bottom rung as a verb`.

---

### Task 5: Docs + ledger tie-off

**Files:**
- Modify: `docs/superpowers/specs/2026-08-02-pipelines-design.md` (§9: move "canary TTL"/verb from deferred-adjacent text to built, one line, dated)
- Modify: `README.md` / CLI docs if a verb table exists (match whatever `carlos logs`' PR touched)

- [ ] **Step 1:** Make the edits; full gate (docs don't break it, but run anyway — the habit is the point).
- [ ] **Step 2: Commit** `docs: carlos canary is built — pipelines §3's bottom rung exists`.

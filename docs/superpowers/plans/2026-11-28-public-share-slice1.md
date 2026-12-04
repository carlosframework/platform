# Public shares, slice 1: `carlos share`. Implementation plan

**Goal:** `carlos share 3000` prints a public HTTPS link that reaches a
server on the member's own computer through the hub, outbound only, signed
in as the member, bounded by the limits Paul ruled on, and ended by
Ctrl-C, its 8-hour lifetime, an owner, an operator or the switch.

**Spec:** `docs/superpowers/specs/2026-11-28-public-share-design.md`
rev 3.1 (review closed at round 3, READY AFTER FIXES, fixes applied).
Decisions: its §10 (Paul, 2026-11-28, #1464). Copy:
`docs/superpowers/plans/2026-11-28-public-share-copy.md`, approved by
delegation to Luna.

**Architecture:** A share is a links row of kind `share` with a mint-time
name, an expiry and a one-name publishing power. A person-only console
door mints it. The CLI dials the hub with `tunnelclient.Loop`, publishes
the one name through the existing link door once connected, and serves a
reverse proxy to one loopback address or socket. Nothing in
`internal/edge`, `internal/host` or `internal/registry` changes.

**Plan revision:** rev 2.1. Round 2 (`CODEX-FINDINGS-public-share-plan-R2.md`, against rev 2, 2d295212): **READY AFTER FIXES**, no P1; its three P2s are applied below without another round.

Previous: Review budget: three rounds (AGENTS.md stopping
rules). Round 1 (`CODEX-FINDINGS-public-share-plan-R1.md`, against rev 1,
2b4d72bd): NOT READY, 1 P1 and 3 P2; rev 2 answers all four (map at the
end). Round 1 confirmed Task 4's one-publication argument.

## Global constraints

- Link kinds: `home` (every existing row, the column default) and `share`.
  One constant pair in `internal/console/links_store.go`.
- Live share: `kind = 'share' AND revoked_at = 0`. That one predicate is
  used by the limit count and the sweep.
- Settings live on `console.Config` with zero values meaning the defaults,
  so every existing constructor and test fixture gets shares on with 3
  per account and 8 hours: `SharesOff bool`, `ShareLimit int` (0 means 3),
  `ShareLifetime time.Duration` (0 means 8h; more than 168h is refused at
  parse). `cmd/console/main.go` parses `CONSOLE_SHARES` (`on`|`off`, unset
  is on), `CONSOLE_SHARE_LIMIT` (positive integer), `CONSOLE_SHARE_LIFETIME`
  (a Go duration), and fails to start on a bad value, as
  `reservePlatformDomains` does.
- `internal/console/server.go` is over the file-lines ratchet; the three
  Config fields are its only growth, recorded with a `# raised:` line in
  `.amadan/code-health.tsv`, as domain transfers did. Everything else goes
  in new files: `internal/console/shares.go`, `shares_copy.go`,
  `shares_test.go`; `share_cli.go`, `system_shares.go`, `share_cli_test.go`
  in the root package; `internal/share/` for the CLI's serving half.
  `apimode.go` gains nothing (it is over the ratchet too).
- New CLI code returns errors (`rawErr`), never `log.Fatal`, and so does
  not use `resolvedAccount` or any helper that exits (`apimode.go:721`);
  `share_cli.go` resolves the account with `apiAccount` plus
  `sess.defaultAccount`, returning the error (R1-3).
- The share lifecycle (mint, dial, publish once connected, status checks,
  end) lives in `internal/share` behind a small `Console` interface, so the
  root package's CLI and the console package's integrated test (Task 6b)
  drive the same code; the CLI implements `Console` with its `apiSession`
  and prints copy from the events `share.Run` reports.
- Strings come only from approved copy rows, verbatim, one constant per
  id, filled with the existing `linkCopy`-style brace filler.
  `approved_share_copy_test.go` is the gate (complete, built rows
  approved, built rows applied, no em dash), as the devbox gate is.
- Tests wait on signals or seams, not `time.Sleep` (ratchet `sleep`).
  Socket tests use a short temp dir (Unix socket path length).
- Locally: only the touched packages with `-run`, `-p 4`, after checking
  the machine's load. CI runs the full gate.

## Review focus

1. The share credential reaches nothing but `GET`/`DELETE /api/link` and a
   publish of its own `share_name`: never rotate, another name, or any
   person or service door. Tasks 3, 4.
2. The live-share limit and the name binding hold under concurrent
   requests on a console with no plan catalog. Tasks 1, 4.
3. Public traffic reaches only the named target, and only with the hub's
   publication header naming the share. Task 6.
4. Every ending revokes on the console first and then runs the existing
   `unlink`; a share's self-unlink revokes with the registry down. Tasks 4,
   5.

---

### Task 1: Store: share links

**Files:** `internal/console/links_store.go` (columns, `Link` fields, scan),
`internal/console/shares.go` (store functions), `shares_test.go`.

- [ ] Test first: `TestShareMintRespectsLimitConcurrently` (20 goroutines
  mint against limit 3 on a store with no plan catalog; exactly 3 links
  and 3 credentials exist), `TestShareMintSetsExpiry` (links and
  cli_tokens rows carry the same `expires_at`; the credential stops
  resolving after it), `TestExistingLinksAreHome` (a links row written
  by `mintLinkTx` reads back kind `home`, empty share name, zero expiry).
- [ ] `migrateLinks`: `ALTER TABLE links ADD COLUMN kind TEXT NOT NULL
  DEFAULT 'home'`, `expires_at INTEGER NOT NULL DEFAULT 0`, `share_name TEXT
  NOT NULL DEFAULT ''`, duplicate-column errors swallowed as for
  `linked_link_id`.
- [ ] `Link` gains `Kind`, `ShareName`, `ExpiresAt`; `linkStateCols` and
  `scanLinkState` read them; `IsShare()` on `Link`.
- [ ] `(*Store).MintShareLink(ctx, accountID, address, name, remote string,
  lifetime time.Duration, limit int, now time.Time) (id, raw string, err
  error)`: one transaction; the links row by `INSERT INTO links (...)
  SELECT ... WHERE (SELECT COUNT(*) FROM links WHERE account_id = ? AND
  kind = 'share' AND revoked_at = 0) < ?`; zero rows affected is
  `ErrShareLimit`; then the `cli_tokens` row (kind `link`, name the link
  ID, `expires_at` the same instant). ID minting reuses
  `linkIDSource` with `mintLinkTx`'s retry.
- [ ] `(*Store).liveShareLinks(ctx)`: id, account, creator, expiry of every
  live share.

### Task 2: Settings

**Files:** `internal/console/server.go` (three Config fields),
`internal/console/shares.go` (`shareLimit()`, `shareLifetime()`
accessors applying defaults), `cmd/console/main.go` (parse),
`.amadan/code-health.tsv` (the raise), tests beside each.

- [ ] Test first: parse table for the three variables (unset, valid,
  invalid, lifetime over 168h refused), and the accessors' defaults.
- [ ] Implement.

### Task 3: The share door

**Files:** `internal/console/routedecls.go`, `shares.go`, `shares_copy.go`,
`svcroutes_test.go`, `shares_test.go`. In `svcroutes_test.go` (R1-1):
`mintDoors` gains the prefix `"/api/cli/shares/"` (it matches by
substring, `:695`); `closedDoors` gains the exact entry
`"POST /api/cli/shares/{account}"` (it needs `METHOD /path`, `:1784`),
and the walker's pinned count and its sentence (`:1826`) rise by one.

- [ ] Test first, through the real router: a person owner and member get
  201 with `link_id`, `token`, `tunnel_url` (`https://<TunnelHost>/register`),
  `channel` (`registry.LinkChannelName`), `expires_at`, `name`; a minted
  name matches `^share-[a-z0-9]{6}$`; a given name is normalised and
  checked with `release.ValidApp` (400 otherwise, SH-C9 is the CLI's, so
  the console answers the publish door's existing invalid-name copy).
  Refusals in the spec's order, each its own copy: off (503 SH-C14), no
  apps domain, no tunnel host or host claims on (503 SH-C15), a role that
  cannot create apps (403 SH-C16), the create budget spent (429 SH-C17),
  the limit (409 SH-C18 with `{limit}`). A service credential, an
  instance token and a link credential are refused as at every
  person-only door. Each start writes the account's Activity row SH-C26.
- [ ] `POST /api/cli/shares/{account}`: `kindCLI`, `Allow: svcrole.Set{}`;
  the handler resolves the account with `apiPrincipalAccount`, refuses a
  non-person (`apiPerson`), checks `linkRoleCreates` on the person's role,
  `allowAppCreate` on the person, then `MintShareLink`, then
  `firstLinkSync`.
- [ ] `TestNoRoleReachesAMintFleetOrPolicyDoor` and
  `TestEveryCLIDoorNamesItsRoles`, `TestEveryClosedDoorRefusesAServiceCredential`
  and the configuration matrix test pass with the new entry.

### Task 4: Link doors for a share

**Files:** `internal/console/apilinks.go`, `linkedpolicy.go`,
`accountlinks.go`, `templates/account_fleet.html`, `shares.go`,
`shares_test.go`.

- [ ] Test first:
  - publish of any name but `share_name` is 409 SH-C19, at first
    publication and after an unpublish; the share's own name publishes
    (201) and is idempotent (200); concurrent publishes of the share's
    name and another name leave exactly the share's name. (The apps
    table's one row per account and name, plus the immutable
    `share_name`, give spec §4.3's one-publication rule; no extra
    `NOT EXISTS` clause is needed, since no second name can ever pass.)
  - `POST /api/link/rotate` with a share credential is 409 SH-C20, and
    the expiry is unchanged.
  - `DELETE /api/link` with a share credential and a registry whose
    writes fail: the console row is revoked, the credential no longer
    resolves, the answer is 202; with the registry up it is 204; a home
    link with the registry down keeps today's 503.
  - an app-acting door on a share's app answers SH-C21 (with `{app}`,
    `{person}` the share's creator); a home link's app keeps LD-C11.
  - the Fleet tab card of a share shows SH-C22, a home link's LD-C25.
  - `DELETE /api/link` by a share writes Activity SH-C27 with SH-C28.
- [ ] `handleLinkPublish`: after `linkCaller`, for a share link compare
  the normalised name with `l.ShareName` before any other check.
- [ ] `handleLinkRotate`: refuse a share link before minting.
- [ ] `linkRoute`: when the pattern is `linkUnlinkPattern` and the
  resolved link is a share, call the handler without the pre-sync.
- [ ] `linkedRefusalFor` and the card view choose the share strings by
  `Link.IsShare()`; the template reads the card's own kind text.
  UX: same component, one word changes; no layout change.

### Task 5: The sweep and operator stop

**Files:** `internal/console/links_sync.go` (one call from
`linkSyncPass`), `shares.go`, `routedecls.go`, `shares_test.go`.

- [ ] Test first, each with a fake clock seam on the sweep: a share past
  `expires_at` ends with reason SH-C29; with `SharesOff` every live share
  ends with SH-C31; a creator removed from the account ends it with
  SH-C30; a live, unexpired share of a member stays, connected or not.
  An owner's Unlink of a share writes SH-C32. Every end goes through
  `unlink` and leaves the credential unresolvable, the forward row and
  the apps row gone (registry up).
- [ ] `shareSweep(ctx, now)` called from `linkSyncPass`; errors joined
  like the pass's others.
- [ ] `POST /api/cli/system/shares/stop {"host"}`: `kindCLI`, zero Set,
  **no gate** (R1-1: a gated door leaves the registration matrix when host
  claims are on; a host-claim console holds no shares, so the door simply
  finds none there). Authorization is `apiSystemRoller`
  (`apisystemupdate.go:144`, ops owners and `SystemOperators`), not
  `demoOperator`, which also needs demo box mode (R1-2). A host or URL is
  reduced to a host; the share whose app's forward host (or its
  account-name form) equals it is ended (200 SH-C23, Activity SH-C33);
  anything else is 404 SH-C24, the same answer whether the host is a home
  link's, an app's or unknown. `closedDoors` gains
  `"POST /api/cli/system/shares/stop"` and the count rises by one more.
  Tests: an ops owner and a listed system operator each stop a share on a
  console with no demo configuration; a non-operator person gets the
  system doors' 404.

### Task 6: `internal/share`, the serving half

**Files:** `internal/share/share.go`, `share_test.go`;
`internal/edge/share_e2e_test.go`.

A leaf package: the standard library and `internal/tunnelclient` only.

- [ ] Test first (unit): `ParseTarget` accepts `3000`, `localhost:3000`,
  `127.0.0.1:3000`, `[::1]:3000`, a path containing `/`; refuses `0`,
  `70000`, `example.com:80`, `10.0.0.5:80`, `:3000`, empty. The handler:
  no `Carlos-Link-App`, two values, or another name answer 404 and the
  target sees nothing; the right name reaches the target with the header
  removed, the `Host` and `X-Forwarded-For`/`-Host`/`-Proto` the hub set
  kept; a dead target answers 502 and logs SH-C11 at most once a minute.
- [ ] Test first (E2E, `internal/edge`, reusing `newLinkScene`): a real
  hub Edge with a share's forward row; `tunnelclient.Loop` serving
  `share.Handler` to a loopback `httptest` server; a GET through the
  public host reaches it; a WebSocket echo round-trips; a client-sent
  `Carlos-Link-App` naming another app is scrubbed by the hub and the
  request still reaches only the share's target.
- [ ] `Handler(name string, t Target, logf) http.Handler`: an
  `httputil.ReverseProxy` with `Rewrite` that sets the target URL, keeps
  `In.Host`, copies the three forwarded headers from `In`, deletes the
  link header; a Unix-socket target dials through `Transport.DialContext`.

### Task 6b: Integrated lifecycle witness (R1-4)

**Files:** `internal/console/shares_e2e_test.go`.

One scene, the real pieces wired as in production: the console fixture's
router and registry file; a real hub (`edge.New` on that registry,
`CARLOS_TUNNEL_HOST` set, `EnableTunnels`, `Reload` after each console
write, as `newLinkScene` arms one); `share.Run` with a `Console` that
calls the fixture's real doors with the minted credential, dialing the
hub's `/register`, and `share.Handler` in front of a loopback server.

- [ ] A person's mint, the dial and the publish make the public host
  answer through the hub: a GET and a WebSocket echo reach the loopback
  server.
- [ ] Ctrl-C (cancelling `Run`'s context): the run's own `DELETE
  /api/link` answers 204 and, after a hub reload, the public host has no
  route.
- [ ] Operator stop while connected: the hub cuts the channel after its
  reload, and `Run` ends at its next status check (driven by a ticker
  seam) reporting "stopped elsewhere".
- [ ] Owner's Unlink through the real person door
  (`DELETE /api/cli/links/{account}/{id}`) while `share.Run` is connected
  and traffic has flowed: the credential is revoked, the channel and route
  go after the hub reload, and `Run` ends at its next status check (R2-1).
- [ ] Expiry while connected and serving: the sweep with a clock past
  `expires_at` revokes, the hub reload removes the route, and `Run` ends
  at its next status check (R2-1).
- [ ] A CLI lost without stopping (the run abandoned: its loop cancelled
  and no `DELETE`): the public host answers the offline page (503,
  `Retry-After`); after the sweep runs with a clock past `expires_at`
  and the hub reloads, it has no route.

### Task 7: The CLI

**Files:** `share_cli.go`, `system_shares.go`, `commands.go` (register
`share` with `clireg.Customer`, and `shares` under `carlos system`),
`share_cli_test.go`, `testdata/clireg-golden.jsonl`.

- [ ] Test first: account resolution failure returns its error (no exit);
  with the account omitted, both a configured default and a single
  membership leave the URL as stdout's first line: `defaultAccount`'s
  notices (`apimode.go:530-573`) go to stderr for this command, by
  pointing the root package's `stdout` writer at stderr for the duration
  of the resolution call only, so `apimode.go` and every other command are
  unchanged (R2-2);
  then, against an `httptest` console and a seam for the loop:
  target refused before any request (SH-C9); mint, then the loop starts,
  then publish only after the seam reports connected, then stdout's first
  line is the URL and stderr has SH-C2, SH-C3 (`{lifetime}` from
  `expires_at`); no connection within the window ends the share
  (`DELETE /api/link`) and prints SH-C10; a status-check 401 prints SH-C7
  and exits; status checks stay at one a minute while the seam reports
  `StateReconnecting` many times; Ctrl-C cancels the loop before the
  `DELETE`, which answers 204 (SH-C6), 202 (SH-C6), 401 (SH-C7) or 503
  (SH-C8); the token appears in no output. `carlos system shares stop`
  prints SH-C23/SH-C24 and SH-C25 for bad usage.
- [ ] Implement with `resolveMode` (direct bucket mode refused with the
  existing `copyLinkDirectMode`, verb `share`), `apiAccount` plus
  `defaultAccount` (errors returned), the
  session's JSON helpers (new methods in `share_cli.go`), `signal.NotifyContext`
  for SIGINT/SIGTERM, `tunnelclient.Loop` with `OnState`, and a ticker
  for the status check.

### Task 8: Docs, parity, copy gate

**Files:** `docs/site/cli.md` (`### carlos share`; `carlos system shares`
under the system section), `parity/parity.tsv` (rows for `share` and
`system shares stop`), `parity/cli.tsv` and the parity page via
`make parity-doc`, `approved_share_copy_test.go`.

- [ ] The docs carry SH-C34 to SH-C38 verbatim with a fenced example and
  the usage line.
- [ ] `go test . -run 'Parity|CLIGolden|CLIProjection|Share.*Copy'`,
  `go test ./internal/docsite -run 'TestCLICommandsAreDocumented|TestInternalLinksResolve|Example'`
  and `go test ./internal/console -run Parity` pass (R2-3: the selectors
  name the real tests).

### Task 9: Census

- [ ] `make census-card`; a CLAIMS file for the root package's new files
  and `internal/share`'s new envelope (no root-owned state read: the CLI
  runs as the member and reads only its own CLI login); `make
  census-propose NAME=public-share CLAIMS=...`; a Codex census review
  from the template; the verdict recorded on #280.

### Task 10: Whole-branch review and merge

- [ ] `make code-health`, `gofmt -l .`, `go vet` of the touched packages.
- [ ] Push; `amadan ci status` green.
- [ ] One whole-branch Codex review from the template (risk-sized per
  rule 3: Tasks 3 to 5 touch a credential gate, so they are covered
  here and by the census, not by separate per-task rounds).
- [ ] Apply P2s; describe the branch; merge with `amadan branch merge
  carlos/platform public-share -squash -expect <tip>`; read `main`'s CI.

## Plan round 1 findings and where they went

| Finding | Sev | Disposition | Where |
|---|---|---|---|
| R1-1: closed-door entries need exact patterns, the count, and the host-claim matrix | P1 | Accepted: exact entries, prefix only in `mintDoors`, count raised, the stop door ungated so the matrix needs no change. | Tasks 3, 5 |
| R1-2: `demoOperator` needs demo box mode | P2 | Accepted: `apiSystemRoller`; tests with no demo config. | Task 5 |
| R1-3: `resolvedAccount` exits | P2 | Accepted: `apiAccount` + `defaultAccount`, errors returned, tested. | Constraints, Task 7 |
| R1-4: no integrated lifecycle witness | P2 | Accepted: Task 6b, with the lifecycle in `internal/share` so CLI and test share it. | Constraints, Task 6b |

## Plan round 2 findings and where they went

| Finding | Sev | Disposition | Where |
|---|---|---|---|
| R2-1: Task 6b lacks owner unlink and expiry while connected | P2 | Applied. | Task 6b |
| R2-2: `defaultAccount` prints to stdout before the URL | P2 | Applied: notices to stderr for this command only; first-line tests. | Task 7 |
| R2-3: validation selectors miss the real tests | P2 | Applied. | Task 8 |

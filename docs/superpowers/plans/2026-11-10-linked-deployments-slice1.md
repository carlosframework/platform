# Linked deployments, slice 1: link and dynamic publish — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A single-box home deployment links to a Carloku account and publishes a dynamic app at a public Carloku hostname, served through a tunnel the home box dials, with an offline page when home is dark and a Linked deployments view on the serving console.

**Architecture:** The serving console mints a link credential through its device-code flow and writes three things into the hub's registry: the link's channel auth, and one forward row per publication placed `link/<id>`. The hub edge treats link rows like fleet forward rows (TLS, backhaul, protection, metering) but dials them down `link:<id>/home` channels and names the published app in a hub-set header. On the home side the console stores the credential and published set in its own registry; the agent on the box that claims the link runs a second, registry-driven tunnel loop whose handler serves only published apps.

**Tech Stack:** Go; SQLite registry (`internal/registry`) and console store (`internal/console`); `internal/tunnelclient`; `internal/edge`; `internal/clireg` CLI.

**Spec:** `docs/superpowers/specs/2026-11-10-linked-deployments-design.md` (rev 3). Slice 1 is §7 item 1. Static copies (§6.5) and custom domains are later slices and are refused here with a clear message.

## Global Constraints

- Channel name for a link: `link:<linkID>/home`. `:` is outside `ValidTunnelName`'s alphabet `^[a-z0-9-]{1,32}$` (`internal/registry/registry.go:518`), so no fleet can take it.
- Link IDs: 12 lowercase hex characters, regex `^[0-9a-f]{12}$`, minted from `crypto/rand` by the serving console.
- Placement for link forward rows: `Region = "link/" + linkID`. One parser, `registry.LinkPlacement`.
- Hub-set header naming the published app: `Carlos-Link-App`. Stripped from every inbound client request and set only by the hub on requests going down a link channel.
- Link credential: a `cli_tokens` row with `kind = "link"`; its sha256 hex is also the channel's token hash in the hub registry. One secret, two uses.
- No new per-box object-store polling (spec anti-goal 4). Everything flows through console APIs and the shared registry.
- New registry tables and columns are added to `Fingerprint()` (`registry.go:3990`) unless a task says otherwise, to `consoleRegistry` (`internal/console/view.go:522`) when the console uses them, and to `internal/registry/remote_dispatch.go` when the agent uses them through `OpenRemote`.
- Every new console route that is a parity member gets its row in the parity table checked by `internal/console/parity_test.go`, and every new top-level CLI command gets its heading on the CLI reference page checked by `internal/docsite/cli_test.go` (Tasks 5, 6, 7, 9).
- Plan revision: rev 4. Round 3 (`...-R3.md`): Fable READY AFTER FIXES, Astra NOT READY with two P1s in the revocation family; Paul chose on 2026-11-10 (discussion 812) to apply the fixes below, check the family with the randomized simulations of Task 11, and skip a fourth plan round. Round 1: both NOT READY (`docs/superpowers/reviews/linked-deployments-slice1-plan-R1.md`). Round 2: Astra NOT READY, Fable READY AFTER FIXES (`...-R2.md`). Three round-2 P1s recurred in round-1 fault families (AGENTS.md rule 2); Paul chose on 2026-11-10 (amadan discussion 812): (1) **one writer** for link channel state, (2) linked requests run the **normal edge pipeline with a pinned upstream**, (3) **unpublish replaces the whole link connection**. Rev 3 implements those three and the round-2 P2s.
- Parity rows go only to routes that are console parity members; `/api/cli/` doors and the `kindLink` doors are not members (`parity_test.go:41-42`).
- Migrations are additive: `CREATE TABLE IF NOT EXISTS` and `ALTER TABLE ADD COLUMN` with duplicate-column errors swallowed, following `migrateFleets` (registry) and `Store.migrate()` (console). New `apps` columns go in by ALTER after `migrateAppsKey` runs.
- User-facing strings come from the approved copy deck (Task 0) verbatim. Neutral names only in examples and tests (`shop`, `blog`, `example.com`).
- Socket tests run with `TMPDIR=/tmp/g` (Unix socket path length).
- Locally run only the touched packages with `-run`; CI runs the full suite. `TestPlan14RootReadCensus` failing means a census overlay is needed (AGENTS.md census section).
- Commit subjects under 80 characters, body after a blank line, ending with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.

## Review Focus

1. **A link credential used anywhere but its own doors.** A link token presented to the store door, the replica coordinator, interactive/run/demo box doors, any `/api/cli/` route, or `/register` under another name must be refused. Tests in Tasks 3 and 4.
2. **Unpublished app reached through the tunnel.** Missing header, header naming an unpublished app, a client-supplied `Carlos-Link-App`, a Host header naming another home app, a host later re-pointed to another app, a path-map prefix: the home handler must refuse each without touching an instance. Tests in Task 8.
3. **Revocation that doesn't cut a live connection.** Rotate and unlink while the tunnel is connected: the old channel closes within one hub reload and the old token cannot redial. Test in Task 3 (edge) and Task 5 (console end to end).
4. **Link rows deleted or altered by other passes.** A full hub `provision.Reconcile` pass and a `domains` reconcile pass leave link rows untouched and mint no platform alias for them. Test in Task 2.
5. **Unpublish ordering and open streams.** Unpublish while requests and streams are in flight: the home set drops the app before the serving console is called, so a hub that has not reloaded yet still gets a refusal from home, and the link connection is replaced so open streams end. Tests in Tasks 7 and 8.

---

### Task 0: Copy deck

**Files:**
- Create: `docs/drafts/linked-deployments-copy/deck.md`

Every user-facing string slice 1 adds, with an ID (`LD-C01`...), where it appears, and a draft:
- CLI output and refusals for `carlos link create|status|publish|unpublish|rotate|remove` and `carlos links ls`;
- the approval page text for a link request (names the home deployment and the account; says it will be able to publish apps under the account and nothing else);
- the linked-app refusal on serving-side app commands (spec §6.0: "managed by its home deployment");
- the refusal for static apps and custom domains in slice 1;
- the Linked deployments section on the Fleet tab (heading, empty state, reachable/not reachable, last seen, Unlink button and confirm);
- the offline page's title and body (spec §6.4: the app runs at home and home is offline right now);
- the home-side refusals (unpublished app, app not on the linked box).

- [ ] **Step 1:** Draft the deck following the house voice (no em dashes, plain words).
- [ ] **Step 2:** Run the copy-review skill on the deck and apply Paul's edits verbatim. Tasks that write strings wait for this.
- [ ] **Step 3:** Commit the approved deck.

### Task 1: Registry — link channels and link placement

**Files:**
- Create: `internal/registry/links.go`, `internal/registry/links_test.go`
- Modify: `internal/registry/registry.go` (migrate chain after `migrateHADuties`; `Fingerprint` section), `internal/registry/forward.go:363-371` (accept link placement), `internal/registry/remote_dispatch.go`, `internal/console/view.go:522`

**Interfaces:**
- Produces:
  - `const LinkPlacementPrefix = "link/"`
  - `func LinkPlacement(region string) (linkID string, ok bool)` — ok only for `link/` + a valid link ID.
  - `func ValidLinkID(id string) bool`
  - `func LinkChannelName(linkID string) string` → `"link:" + linkID + "/home"`
  - `func LinkOfChannel(name string) (linkID string, ok bool)` — inverse; false for every fleet channel.
  - `type LinkChannel struct { LinkID, Account, TokenHash, Status string; Generation uint64; CreatedAt time.Time }` (Status `active` | `revoked`)
  - `func (r *Registry) PutLinkChannel(c LinkChannel) (applied bool, err error)` — **one-writer contract (Paul's choice 1):** applies only when `c.Generation` is greater than the stored generation and the stored row is not `revoked` (revoked is terminal; a revoked link ID is never reused). A stale or replayed write returns `applied=false` and changes nothing. Validates ID, 64-hex hash, non-empty account. Only Task 4's `syncLinkChannel` calls it.
  - `func (r *Registry) RevokeLinkChannel(linkID string) (bool, error)` — in one transaction marks the channel `revoked` and deletes every forward row placed `link/<linkID>`.
  - `func (r *Registry) LinkChannelAuth() (map[string]string, error)` — active rows keyed by `LinkChannelName`.
  - `func (r *Registry) LinkOwners() (map[string]string, error)` — active link ID → account sqid.
  - `func (r *Registry) LinkSeen() (map[string]LinkSeen, error)` with `type LinkSeen struct { Connected bool; At time.Time }`. The `connected`, `seen_at` and `seq` columns are **excluded** from `Fingerprint` (they change on every connect and must not trigger reloads).
  - `PutForward` accepts `Region` for which `LinkPlacement` is ok, alongside fleet placements. For a link row, in the same transaction, `PutForward` requires an `active` `link_channels` row for that link ID whose account equals the row's `Account`, so a publication racing an unlink can never leave a row behind. **Placement classes are disjoint:** in the same transaction, `PutForward` returns `ErrHostHeld` when a forward row already holds the host with a different class (fleet vs link) or, for link rows, a different link ID. Fleet rows written by the provision pass can therefore never overwrite a link row, nor a link row a fleet row.
  - `func (r *Registry) DeleteLinkForward(host, linkID string) (bool, error)` — deletes only a forward row whose Region is exactly `link/<linkID>`. `DeleteForward` refuses (returns false) for any link-placed row, so only the link's own owner path can remove it.
  - `func (r *Registry) LinkForwards(linkID string) ([]Route, error)` — every forward row placed `link/<linkID>`; unlink deletes from this list, not from console app rows.
  - `SetLinkSeen` carries the connection's registration sequence: `SetLinkSeen(linkID string, seq uint64, connected bool, at time.Time) error` applies a disconnect only when the stored `seq` equals `seq` (a re-register's newer connect is never overwritten by the older connection's close). `func (r *Registry) ResetLinkSeen() error` marks every link disconnected; the hub calls it at start.

Table `link_channels(link_id TEXT PRIMARY KEY, account TEXT NOT NULL, token_hash TEXT NOT NULL, status TEXT NOT NULL, created_at INTEGER NOT NULL, generation INTEGER NOT NULL DEFAULT 0, connected INTEGER NOT NULL DEFAULT 0, seen_at INTEGER NOT NULL DEFAULT 0, seq INTEGER NOT NULL DEFAULT 0)`.

- [ ] **Step 1: Write failing tests** in `links_test.go`:
  - `TestLinkChannelNameNeverAFleet`: for 2,000 random `ValidTunnelName` strings `f` and labels, `LinkOfChannel(f+"/"+l)` is false; `LinkOfChannel(LinkChannelName(id))` round-trips for valid IDs; `LinkPlacement("fleet/x")` and `LinkPlacement("link/NOTHEX")` are false.
  - `TestLinkChannelAuthOnlyActive`: put two links, revoke one; `LinkChannelAuth()` has exactly the active one keyed `link:<id>/home`; `LinkOwners()` likewise.
  - `TestPutForwardAcceptsLinkPlacement`: with an active channel for link `0123456789ab` owned by `acct1`, `PutForward(Route{Kind: KindForward, Host: "shop.acct1.apps.example.com", App: "shop", Account: "acct1", Region: "link/0123456789ab"})` succeeds; `Region: "link/bad"` returns `ErrNotForward`.
  - `TestLinkSeenDoesNotMoveFingerprint`: `Fingerprint()` before and after `SetLinkSeen` is equal; after `PutLinkChannel` it differs.
  - `TestForwardClassesDisjoint`: with a link row on host H, `PutForward` of a fleet row on H returns `ErrHostHeld` and H is unchanged; the reverse also holds; a link row of link L2 cannot replace L1's; `DeleteForward(H)` returns false for the link row and `DeleteLinkForward(H, L2)` returns false.
  - `TestLinkSeenOrdering`: connect seq 1, connect seq 2, disconnect seq 1 → still connected; disconnect seq 2 → disconnected; `ResetLinkSeen` clears all.
  - `TestPutLinkChannelOneWriter`: generation 2 applied; generation 1 afterwards not applied and the hash is unchanged; after `RevokeLinkChannel`, generation 3 is not applied and the row stays revoked.
  - `TestLinkForwardNeedsActiveChannel`: `PutForward` of a link row with no channel, a revoked channel, or a channel of another account fails; `RevokeLinkChannel` removes the link's forward rows in the same transaction.
- [ ] **Step 2:** `go test ./internal/registry -run 'TestLink|TestPutForwardAcceptsLinkPlacement|TestForwardClassesDisjoint|TestPutLinkChannelOneWriter'` — FAIL (undefined).
- [ ] **Step 3:** Implement `links.go`, the migration, the `PutForward` placement check, the Fingerprint section (with `connected`, `seen_at` and `seq` excluded), and the `consoleRegistry` / `internal/registry/remote_dispatch.go` entries for `PutLinkChannel`, `RevokeLinkChannel`, `LinkChannelAuth`, `LinkOwners`, `SetLinkSeen`, `ResetLinkSeen`, `LinkSeen`, `LinkForwards`, `DeleteLinkForward`, and also `PutForward` (missing from `consoleRegistry` today), plus the home-side methods of Task 7 when that task lands.
- [ ] **Step 4:** Same command — PASS. Also `go test ./internal/registry ./internal/host -run 'Remote|Fingerprint'`.
- [ ] **Step 5:** Commit `registry: link channels and link placement for forward rows`.

### Task 2: Provision and domains leave link rows alone

**Files:**
- Modify: `internal/provision/forward.go:154-178` (`retirements`), `internal/provision/forward.go:104` (`decideForward` never claims a link row)
- Test: `internal/provision/forward_link_test.go`, `internal/domains/reconcile_link_test.go`

**Interfaces:**
- Consumes: `registry.LinkPlacement`, `PutForward` (Task 1).

- [ ] **Step 1: Write failing tests:**
  - `TestHubReconcileKeepsLinkRows`: a hub-armed `Reconcile` (cfg with `FleetOwners` set) over a registry holding one fleet forward row with a record and one `link/<id>` forward row with no record. After a whole pass the link row is byte-identical (`registry.Get`), and a fleet row whose record is gone is still retired.
  - `TestNonHubReconcileKeepsLinkRows`: same on a non-hub cfg (today every forward row is retired there); the link row survives.
  - `TestDomainsReconcileSkipsLinkRows`: domains reconcile over a registry with a link row mints no platform alias and removes nothing for it.
- [ ] **Step 2:** `go test ./internal/provision ./internal/domains -run 'LinkRows'` — FAIL on the retirement.
- [ ] **Step 3:** In `retirements`, skip any row for which `registry.LinkPlacement(rt.Region)` is ok. `mint` (`internal/provision/forward.go:288-302`) treats an existing forward row as its own today; make it report a link-placed row as held (skip, with the existing held reporting), relying on Task 1's disjoint `PutForward` as the backstop. Reword the "the forward phase retires it" log at `internal/provision/reconcile.go:1860` for link-placed rows, which are never retired. Add to the first test: a bucket record naming the link host leaves the link row unchanged and is reported held.
- [ ] **Step 4:** Same command — PASS.
- [ ] **Step 5:** Commit `provision: keep link forward rows out of the retirement pass`.

### Task 3: Hub edge — link channels, eligibility, header, offline page

Risk: security gate and production serving path. Gets its own review.

**Files:**
- Modify: `internal/edge/edge.go` (Reload ~956-1053, ~1433; `fleetProxy` ~4057-4072; inbound strip ~2120; `scrubTunnelMarkers` ~3984; upgrade admission ~2687), `internal/edge/upgrades.go:210` (tenancy match), `internal/edge/fleetforward.go:117-176, 230, 261-286`, `internal/edge/tunnel.go` (`VerifyDynamic` :334-352, `ServeHTTP` :165-274, `SetDynamicAuth` :391), `internal/edge/storedoor.go:169-205`, `internal/console/apiinteractivebox.go:117`, and every `FleetArmVerdict` caller: `internal/host/hub.go:26-36, 72` (`fleetArmInputs`), `internal/host/edgesfile.go:649`, `internal/console/apiinstances.go:429`
- Create: `internal/edge/linkforward.go`, `internal/edge/linkoffline.go`
- Test: `internal/edge/link_e2e_test.go`, `internal/edge/linkforward_test.go`, `internal/console/fleetidentity_link_test.go`

**Interfaces:**
- Consumes: Task 1's registry methods.
- Produces:
  - `const LinkAppHeader = "Carlos-Link-App"` (in `internal/tunnelclient` beside `UpgradeHeader`, so the home side shares it).
  - `type ForwardOwners struct { Fleets, Links map[string]string }` replaces the bare owners map in both judges:
    - `FleetServeEligible(rt registry.Route, hub bool, owners ForwardOwners) (ok bool, why string)`. A link row is eligible iff hub, `InertForward()`, `LinkPlacement` ok, and `rt.Account != "" && rt.Account == owners.Links[id]`. One function judges both kinds.
    - `FleetArmVerdict(routes []registry.Route, owners ForwardOwners, hub, tunnels bool) FleetVerdict`. `FleetServed` gains `Link string`; the `Arm` map gets an entry for eligible link rows (today it is filled only for `FleetPlacement`, `fleetforward.go:284-286`), and `DispatchArm` returns a new `ArmLink` for them.
    - `fleetArmInputs` (`internal/host/hub.go:26-36`) returns `ForwardOwners` with `LinkOwners()`; the edges file (`edgesfile.go:649`) and the console's instance view (`apiinstances.go:429`) pass the same, so link hosts are published for backhaul like fleet hosts.
  - The fleet owners snapshot stored for the store door (`edge.go:1435`, read by `fleetAccount`) keeps **fleet owners only**; link owners live in a separate snapshot.
  - `VerifyDynamic` refuses every link channel name (returns false). A new `(h *TunnelHub) verifyLink(name, token string) (linkID string, ok bool)` is what `ServeHTTP` uses for names where `registry.LinkOfChannel` is ok, and `verifyLinkLocked` repeats the check under `h.mu` at publish, as `verifyDynamicLocked` does for fleets (`tunnel.go:269-276`), so a dial authenticated before a rotation never publishes on the old token. No fleet helper ever returns a link ID as a fleet. When `SetDynamicAuth` closes a link channel on a hash change it closes the **captured** connection, not the name, so a home that redials with the new token in that gap keeps its fresh connection.
  - Upgrade admission: the `tenancy` value gains `Link string`; a request on an `ArmLink` row is admitted for upgrade with `{Arm: ArmLink, Account, App, Link}` and matches at reserve time (`upgrades.go:210`) the same way fleet tenancies do.
  - `func linkProxy(linkID, app string, hub *TunnelHub) *httputil.ReverseProxy` — dials `LinkChannelName(linkID)`; sets `LinkAppHeader: app` after the shared `tunnelRewrite`.
  - `SetDynamicAuth` closes a channel whose token hash **changed** when the name is a link channel (`registry.LinkOfChannel`). Fleet rotation keeps today's behaviour.
  - The hub calls `reg.ResetLinkSeen()` once when tunnels are enabled, then `reg.SetLinkSeen(id, seq, connected, now)` on each link channel's register and close (not per request). `seq` is the hub's per-registration sequence already used to tell a replaced connection from the current one (`tunnel.go:269-276`); add one if none is exposed.

- [ ] **Step 1: Write failing tests:**
  - `TestLinkEndToEnd` (pattern: `TestTunnelEndToEnd`, `startFakeRemoteHost`): registry with a link channel and a link forward row for `shop.acct1.apps.example.com`; hub-armed edge; fake home dials `link:<id>/home` with the token; `GET https://shop.acct1.apps.example.com/up` returns the home handler's body, and the handler saw `Carlos-Link-App: shop`.
  - `TestLinkHeaderFromClientIsStripped`: the client sends `Carlos-Link-App: other`; the home handler sees `shop`.
  - `TestLinkOwnerMismatchRefused`: link owned by `acct2`, row account `acct1` → refused at Reload (verdict `Refused`), request is not dialled.
  - `TestLinkDarkServesOfflinePage`: no home connected → 503, `Retry-After` present, `Content-Type: text/html`, body contains the LD offline title from the deck; a fleet row in the same state still returns today's plain text.
  - `TestLinkRotationClosesChannel`: connected home; `PutLinkChannel` with a new hash and higher generation; after `Reload` the channel is closed and the old token is refused on redial; a redial with the new token during the close keeps its connection.
  - `TestLinkRotateBetweenAuthAndPublish`: using the hub's `afterAuth` hook, rotate between authentication and publish; the connection is closed and never selected.
  - `TestLinkCredentialRefusedByStoreDoor`: a link channel name and token against `/store/o/...` → 404.
  - `TestFleetIdentityRefusesLinkChannel` (console): `fleetIdentityOK(reg, "link:<id>/home", token, "link:<id>", acct)` is false, and so is every fleet name.
  - `TestConnectedOfFleetIgnoresLinks`: a connected link channel never appears in `ConnectedOfFleet(f)` for any fleet `f`.
  - `TestLinkSeenRecorded`: connect then disconnect flips `LinkSeen()[id].Connected`; a re-register (second connection with the same name) leaves it connected after the first connection closes.
  - `TestLinkWebSocket`: a WebSocket upgrade through the link reaches the home handler and echoes; after `RevokeLinkChannel` and a reload the socket is closed.
  - `TestVerifyDynamicRefusesLinks`: `VerifyDynamic("link:<id>/home", token)` is false even with the right token; `verifyLink` accepts it.
  - `TestLinkHostsPublishedForBackhaul` (`internal/host`): the edges file built from a registry with an eligible link row lists the link host for the hub, as for a fleet row.
- [ ] **Step 2:** `TMPDIR=/tmp/g go test ./internal/edge ./internal/console ./internal/host -run 'Link|FleetIdentityRefusesLink|VerifyDynamicRefusesLinks'` — FAIL.
- [ ] **Step 3:** Implement. In Reload, merge `LinkChannelAuth()` into the map passed to `SetDynamicAuth`, load `LinkOwners()` beside `FleetOwners()`, arm link rows with `linkProxy`. In the store door, refuse when `registry.LinkOfChannel(name)` is ok before `fleetAccount`. In `fleetIdentityOK`, refuse link channel names first. The offline page follows `internal/edge/plandisabled.go`'s pattern (template built once, `no-store`, `noindex`) with `Retry-After: 30`; `noteCause` stays `apperr.CauseFleetDark`.
- [ ] **Step 4:** Same command — PASS. Then `go test ./internal/edge -run 'Fleet|Tunnel|Upgrade'` to check fleet behaviour is unchanged.
- [ ] **Step 5:** Commit `edge: serve link forward rows down link channels, with an offline page`.

### Task 4: Serving console — link credential and approval

Risk: authority. Gets its own review.

**Files:**
- Modify: `internal/console/authstore.go` (migrate `cli_auth_requests` ALTER: `purpose TEXT NOT NULL DEFAULT ''`, `link_name TEXT NOT NULL DEFAULT ''`, `account_id INTEGER NOT NULL DEFAULT 0`; kind constant `cliKindLink = "link"`; `PollCLIAuth` minting), `internal/console/svcprincipal.go:96` (`CLIPrincipal`), `internal/console/authcli.go` (`handleCLIStart` :762, `handleCLIPoll` :793, approve page :997, approve :1072), `internal/console/templates/cli_approve.html`
- Create: `internal/console/links_store.go` (table `links`), `internal/console/links_auth_test.go`

**Interfaces:**
- Produces:
  - Console table `links(id TEXT PRIMARY KEY, account_id INTEGER NOT NULL, name TEXT NOT NULL, created_by TEXT NOT NULL, created_at INTEGER NOT NULL, revoked_at INTEGER NOT NULL DEFAULT 0)`.
  - `type Link struct { ID string; AccountID int64; Name, CreatedBy string; CreatedAt, RevokedAt time.Time }`
  - `func (s *Store) LinkByID(id string) (*Link, error)`, `func (s *Store) LinksForAccount(accountID int64) ([]Link, error)`
  - `PrincipalLink` added to `PrincipalKind`; `Principal.LinkID string`. `CLIPrincipal` returns `{Kind: PrincipalLink, AccountID, LinkID}` for an unrevoked `kind = "link"` token whose link is not revoked.
  - `POST /auth/cli/start` accepts JSON `{"purpose":"link","name":"<home name>"}`; any other purpose value is 400. Without `purpose` it behaves exactly as today. A link start's response echoes `"purpose":"link"`; the home side (Task 7) aborts with the deck's "serving console too old" string when the echo is missing, because an older console ignores unknown fields and would start an ordinary person login.
  - Approval for a link request shows an account picker limited to accounts where the approver holds the role `handleAPICreateApp` requires, and passes step-up (`requireFreshAuth`) as today. Approving stores `account_id` on the request.
  - `PollCLIAuth` for an approved link request, in one transaction: mints the token with `kind='link'`, `account_id`, `name=<linkID>`; inserts the `links` row with `token_hash` and `generation = 1`; commits; then calls `syncLinkChannel`. The token is delivered in the poll response even if that sync fails, because the console row is authoritative and the channel is derived from it: the sync runs again at console start and before every `/api/link/` handler, and can only ever write the console's current state.
  - **One writer (Paul's choice 1).** Console `links` gains `token_hash TEXT NOT NULL` and `generation INTEGER NOT NULL`. `func (s *Server) syncLinkChannel(ctx context.Context, linkID string) error` reads the `links` row and writes the registry from it alone: `PutLinkChannel{TokenHash: row.token_hash, Generation: row.generation, Status: active}` for a live link, `RevokeLinkChannel` for a revoked one. It never takes a hash from a request. Rotate and unlink change the console row in one transaction (rotate: new hash, `generation+1`, old token revoked; unlink: `revoked_at`), then call `syncLinkChannel`. It is the only caller of `PutLinkChannel` and `RevokeLinkChannel`. On success it records `links.synced_generation` (and `links.revoke_synced = 1` for a revoked link) in the console DB.
  - **Delivery retry.** `func (s *Server) linkSyncLoop(ctx context.Context)` runs every 10 s on the serving console and calls `syncLinkChannel` for every link whose `synced_generation < generation` or that is revoked with `revoke_synced = 0`. It reads only the console DB and writes only the registry (no bucket reads). Rotate and unlink also retry their own sync three times with a short backoff before returning. So a failed registry write is repaired without any further API call or restart, revoked links included. The poll response for a link adds `link_id`, `account` (sqid), `tunnel_url` (`https://` + `TunnelHost` + `/register`; `tunnelclient.Dial` accepts only `https` and `http`, `tunnelclient.go:204-220`) and `apps_domain`.
  - Link tokens never expire: `expires_at = 0` for `kind='link'`, and the expiry purge (`authstore.go:478`) skips them. They are excluded from `CLITokens(address)` listings (`authstore.go:718-720`), `RevokeCLIToken` (`:763`) and `RevokeAccountToken` (`svcprincipal.go:534`); the only ways to end one are rotate and unlink (Task 5, Task 6), which also revoke the channel.
  - The rate key for link principals is the link ID (`principalKey`, `svcprincipal.go:577`), not the account.

- [ ] **Step 1: Write failing tests** (`newConsoleFixture`, `cliToken` helpers):
  - `TestLinkApprovalMintsLinkToken`: start with purpose link → approve for account A with step-up → poll returns token, `link_id`, `account`, `tunnel_url`; `CLIPrincipal(token)` is `PrincipalLink` for A; registry `LinkOwners()[link_id] == A.Sqid`; `LinkChannelAuth()` holds sha256(token); `tunnelclient.Dial` accepts the returned `tunnel_url`'s scheme against an `httptest` TLS hub.
  - `TestLinkTokenLifecycle`: the token has `expires_at = 0`, survives the purge with the clock advanced past `CLITokenTTL`, does not appear in `CLITokens(address)`, and is not revoked by `RevokeCLIToken` or `RevokeAccountToken`.
  - `TestLinkApprovalNeedsCreateRole`: an approver without the create role does not see account A in the picker and a forged POST naming A is refused.
  - `TestLinkTokenRefusedEverywhereElse`: walk **every** `routeDecl` except `kindLink` (browser, CLI, plain and person-only alike); a request with the link token gets exactly the status the same request gets with no bearer at all. The reverse: every `kindLink` door answers 401 to person, app and service tokens. Fill every placeholder the declarations use (not only `acct`/`app`/`host`) from one table that fails the test on an unknown placeholder, and enable every configuration gate the declarations carry (`routedecls.go:35`, `:456`) so gated routes are exercised. As a positive control, the same walk with a person token reaches at least one handler past the gate.
  - `TestPlainLoginUnchanged`: start without purpose → token is user-kind as today.
- [ ] **Step 2:** `go test ./internal/console -run 'TestLinkApproval|TestLinkTokenRefused|TestPlainLoginUnchanged'` — FAIL.
  - `TestSyncCannotResurrect`: a request authenticated with token A pauses (test barrier) before its pre-handler sync; rotate installs B (generation 2); the paused request resumes and syncs; the registry still holds B. Same with unlink: the registry stays revoked.
  - `TestPollDeliversTokenWhenSyncFails`: a registry that fails `PutLinkChannel` once; poll still returns the token; the next `/api/link` call heals the channel.
- [ ] **Step 3:** Implement. Link principals must fail every existing gate by construction: check `cliGateRefused` and `serviceBinding` refuse `PrincipalLink` explicitly, and route link principals only to the `kindLink` doors of Task 5.
- [ ] **Step 4:** Same command — PASS.
- [ ] **Step 5:** Commit `console: link credentials through the device-code flow`.

### Task 5: Serving console — link API, linked apps and the guard

Risk: authority, plan caps. Gets its own review.

**Files:**
- Create: `internal/console/apilinks.go`, `internal/console/apilinks_test.go`
- Create: `internal/console/linkedpolicy.go`
- Modify: `internal/console/routedecls.go` (new routes, `kindLink`), `internal/console/svcroutes_test.go`, `internal/console/lifetimes_store.go:430-449` (`newAppRow.LinkID`), console `apps` ALTER `linked_link_id TEXT NOT NULL DEFAULT ''`, `internal/console/apicli.go:69-98` (`apiAccountAppSaying`), `internal/console/server.go:4166` (`accountApp`), `internal/console/materialize.go`, `settle.go`, `expirypass.go`, `lifetimes_purge.go`, `store.go:1829` (`ReapAccount` caller)

**Interfaces:**
- Consumes: Task 4's `PrincipalLink`, `LinkByID`; Task 1's registry methods; `checkCreateApp` (`plancaps.go:285`) under `planLock`; `allowAppCreate` (`svcprincipal.go:602`); `insertAppRow`; `Config.AppsDomain`.
- Produces:
  - A new route kind `kindLink` in `routedecls.go`, registered through one gate `func (s *Server) linkRoute(h http.HandlerFunc) http.HandlerFunc` that resolves the bearer with `CLIPrincipal`, admits only `PrincipalLink` (anything else gets `cliNotSignedIn`'s 401), runs `syncLinkChannel` for the link (answering 503 when that sync fails), and puts the principal on the context. Link handlers call no resolver themselves. Extend `registerDecls`, `TestRouteDeclsMatchRegistrations` and the resolver scan in `TestAuthCLIFamilyResolvesOnlyPersons` (`svcroutes_test.go:1423, 1506`) so `linkRoute` is the one permitted resolver site for `kindLink`. `kindLink` is not a parity member (machine-to-machine doors with no browser twin).
  - The doors (all `kindLink`):
  - `GET /api/link` → `{"link_id","account","name","publications":[{"app","url","created_at"}]}`
  - `POST /api/link/publications` body `{"app":"<name>"}` → 201 `{"app","url"}`. Name rules as for app create. Refusals: name taken in the account by anything other than this link's own linked app (409, deck string), cap (409 `{"code":"cap"}` as today), rate limit (429). Writes the `apps` row with `LinkID` set, then `reg.PutForward(Route{Kind: KindForward, Host: app+"."+acct.Sqid+"."+AppsDomain, App: app, Account: acct.Sqid, Region: "link/"+linkID})`. **Idempotent for the same link:** when this link already has a linked app of that name, it re-puts the forward row and answers 200 with the same body, so a retry after a partial failure completes instead of answering "name taken".
  - `DELETE /api/link/publications/{app}` → 204. `DeleteLinkForward(host, linkID)` first, then the `apps` row (only where `linked_link_id` = this link) through the same cleanup as `PurgeAppRow` (`store.go:2136`: stars, lapse items), so a re-created name inherits nothing. A missing row on either side is not an error.
  - `POST /api/link/rotate` → 200 `{"token"}`: one console transaction (new token and hash, `generation+1`, old token revoked), then `syncLinkChannel` (the hub then closes the old connection, Task 3).
  - `DELETE /api/link` → 204: `func (s *Server) unlink(ctx, l *Link, by string) error` — one console transaction sets `revoked_at` and revokes the token; then `syncLinkChannel` (which runs `RevokeLinkChannel`, removing every `link/<id>` forward row atomically in the registry); then every `apps` row with this `linked_link_id` is deleted.
  - **Linked app rows are removed only by unpublish and unlink.** `claimRawTrashAppRow`, `PurgeAppRow`, the bucket-convergence trash and purge (`materialize.go:402, 431`; `settle.go:102, 144`) and the expiry passes (`expirypass.go:255`, `lifetimes_purge.go:258`) skip or refuse rows with `linked_link_id` set. `ReapAccount`'s caller (`materialize.go:120`) runs `unlink` for each of the account's links first.
  - **One linked-app policy for every app door, browser and CLI.** `func linkedAppPolicy(pattern string) linkedPolicy` in `internal/console/linkedpolicy.go`, with `linkedPolicy` one of `linkedAllow` (reads the spec keeps: analytics, protection, usage, the app's overview) or `linkedRefuse` (everything that acts on code, config, instances, data, the app's identity or lifetime: deploy, promote, rollback, environments, config/secrets, instances, runs, exec, logs, db, moves, regions, replicas, schedules, retention, pipeline, place, sidecars, store, relay, email, ledgers, rename, delete, transfer) and, in slice 1, domains. The table is keyed by route pattern from `routeDecls`.
  - `func (s *Server) linkedAppRefusal(r *http.Request, acct *Account, app string) *doorRefusal` returns 409 with the deck's "managed by its home deployment" string when the app is linked and the matched pattern's policy is `linkedRefuse`. It is consulted by `apiAccountAppSaying` (all methods, not only mutations) **and** by the browser app resolver `accountApp` (`server.go:4166` and its callers such as `handlePromote` at `server.go:5648` and `envform.go:722`).

- [ ] **Step 1: Write failing tests:**
  - `TestPublishCreatesLinkedAppAndRow`: publish `shop` → `apps` row with `linked_link_id`, registry forward row with `Region link/<id>`, response URL `https://shop.<sqid>.<AppsDomain>`.
  - `TestPublishRefusesTakenName`, `TestPublishRespectsCap` (cap fixture at the limit → `{"code":"cap"}`).
  - `TestUnpublishRemovesRowThenApp`, `TestUnlinkRemovesEverything` (two publications, then unlink: no rows, no apps, link token refused by `CLIPrincipal`, `LinkChannelAuth` empty).
  - `TestRotateReplacesHash`: old token refused, new token works, registry hash changed.
  - `TestLinkedPolicyCoversEveryAppRoute`: walk `routeDecls`; every route whose pattern contains `{app}` (under `/api/cli/` and `/a/{sqid}/apps/{app}` alike) must have an entry in `linkedAppPolicy`'s table. The test fails on any unclassified route, independently of which helper the handler uses.
  - `TestLinkedAppRefusedOnAppRoutes`: for every `linkedRefuse` route, a request for a linked app (person token or browser session with the right role) gets 409 and the deck string, GET and non-GET alike, and the handler's side effect did not happen; for every `linkedAllow` route it does not get the linked refusal.
  - `TestPublishIsIdempotent`: publish `shop`, delete its forward row behind the console's back, publish `shop` again from the same link → 200, row restored; from another link → 409.
  - `TestUnlinkUsesRegistryRows`: a link forward row with no matching `apps` row is still deleted by unlink.
  - `TestPublishRacingUnlink`: with a barrier between the `apps` insert and `PutForward`, unlink completes; the publish's `PutForward` fails and the handler removes its `apps` row; no forward row remains.
  - `TestEveryAppDeleteRespectsLinked`: scan the console package's SQL for every `DELETE FROM apps` and trash statement (pattern: `TestEveryAppInsertMintsALifetime`); each must carry the `linked_link_id = ''` condition or be the unpublish/unlink path. Plus behaviour tests: a tombstone under `apps/<sqid>/<linked app>/` and an expiry pass leave the linked row; reaping an account unlinks first.
  - `TestLinkCannotTouchAnotherLinksApps`: link L1 cannot unpublish an app published by L2 in the same account.
- [ ] **Step 2:** `go test ./internal/console -run 'Publish|Unpublish|Unlink|Rotate|LinkedPolicy|LinkedAppRefused|AnotherLinks|Parity|EveryAppDelete|RouteDecls|AuthCLIFamily'` — FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Same command — PASS.
- [ ] **Step 5:** Commit `console: link API, linked apps and the linked-app guard`.

### Task 6: Serving console — Linked deployments view and person-side unlink

**Files:**
- Modify: `internal/console/accountfleet.go:82` (`assembleAccountFleet` also returns links), `internal/console/templates/account_fleet.html`, `internal/console/server.go:2639` (page fields), `internal/console/routedecls.go`
- Create: `internal/console/accountlinks.go`, `internal/console/accountlinks_test.go`

**Interfaces:**
- Produces:
  - `type accountLinkCard struct { ID, Name, CreatedBy string; CreatedAt time.Time; Reachable bool; LastSeen time.Time; Apps []accountLinkApp }`, `type accountLinkApp struct { Name, URL string }`. Reachability from `reg.LinkSeen()`.
  - Page field `AccountLinks []accountLinkCard`.
  - `POST /a/{sqid}/links/{id}/unlink` (browser, same role as fleet detach, CSRF as the existing fleet POSTs) and `GET /api/cli/links/{account}`, `DELETE /api/cli/links/{account}/{id}` (person CLI). Unlink shares one function with Task 5's `DELETE /api/link`: `func (s *Server) unlink(ctx context.Context, l *Link, by string) error`, which is re-runnable on an already revoked link. The card stays, marked "removing", until the registry has no channel or forward rows for the link and no `apps` row carries its ID; the person doors can run unlink again on such a card.
  - The apps list marks linked apps with the deck's "served from <home name>" label. The Fleet tab's platform-app count (`accountfleet.go:144`) and `regionlabel.ForRoute` both treat a `link/<id>` row as linked, not as a platform app or a region code.
  - Parity rows for the new routes.

- [ ] **Step 1: Write failing tests:** `TestFleetTabShowsLinkedDeployments` (name, reachable state from a `SetLinkSeen` fixture, both published apps with URLs; empty state when none), `TestUnlinkFromConsole` (POST removes everything, as `TestUnlinkRemovesEverything`), `TestLinksListCLI`.
- [ ] **Step 2:** `go test ./internal/console -run 'LinkedDeployments|UnlinkFromConsole|LinksListCLI'` — FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** PASS.
- [ ] **Step 5:** Commit `console: Linked deployments on the Fleet tab`.

### Task 7: Home console — link state and the home API

**Files:**
- Create: `internal/registry/homelink.go` (+ test), `internal/console/homelink.go`, `internal/console/linkclient.go`, `internal/console/homelink_test.go`
- Modify: `internal/console/routedecls.go` and the parity table, `internal/registry/registry.go` (migrate, Fingerprint), `internal/registry/remote_dispatch.go`, `internal/console/view.go:522`

**Interfaces:**
- Produces (registry, home side):
  - Table `home_link(id TEXT PRIMARY KEY, serving_url TEXT, tunnel_url TEXT, token TEXT, account TEXT, apps_domain TEXT, box_label TEXT NOT NULL DEFAULT '', state TEXT NOT NULL DEFAULT '', conn_gen INTEGER NOT NULL DEFAULT 0, created_at INTEGER)` — at most one row in slice 1. `conn_gen` is in `Fingerprint`. `state` (`connected` | `reconnecting` | ``) is written by the claiming agent and excluded from `Fingerprint`.
  - `func (r *Registry) SetHomeLinkState(state string) error`
  - Table `home_link_apps(name TEXT PRIMARY KEY, home_account TEXT NOT NULL, home_app TEXT NOT NULL, home_host TEXT NOT NULL, created_at INTEGER)` — the published set; `name` is the serving-side app name. `home_account`/`home_app` are the authority; `home_host` is where to find the route.
  - `type HomeLinkApp struct { Name, HomeAccount, HomeApp, HomeHost string }`
  - `func (r *Registry) HomeLink() (*HomeLink, error)` (nil when unlinked), `PutHomeLink(HomeLink) error`, `DeleteHomeLink() error` (also clears `home_link_apps`), `ClaimHomeLink(label string) (bool, error)` (conditional update where `box_label = ''`), `HomeLinkApps() ([]HomeLinkApp, error)`, `HomeLinkAppByName(name string) (*HomeLinkApp, error)` (nil when not published; read on **every** link request, Task 8), `PutHomeLinkApp(a HomeLinkApp) error`, `DeleteHomeLinkApp(name string) (bool, error)`. `DeleteHomeLinkApp`, and `PutHomeLinkApp` when it changes an existing name's home account, app or host, increment `home_link.conn_gen` in the same transaction. `func (r *Registry) HomeLinkConnGen() (uint64, error)`.
  - The `token` column is never returned by any console API and never logged.
- Produces (console, home side; system-operator gate, the one `carlos system` commands use):
  - `POST /api/cli/link/start {"to":"<serving console URL>","name":"<home name>"}` → calls the serving `/auth/cli/start` with purpose link and refuses (deck string) when the response does not echo `"purpose":"link"`, and later when the poll's approved response lacks `link_id` or `tunnel_url`; returns `{"verification_uri","user_code"}`; the home console polls the serving console in the background until approved, denied or expired, then `PutHomeLink`.
  - `GET /api/cli/link` → serving console, account, claimed box, the agent's tunnel `state`, and each published app with its URL.
  - `POST /api/cli/link/publications {"account":"<home acct>","app":"<home app>","name":"<public name, default app>"}` → checks the home app exists, is an instance app (static refused with the deck string, slice 2) and has no password gate or admission hold (refused with deck strings; slice 1 does not carry those gates through a link), resolves its home host (the app's primary ready route), calls serving `POST /api/link/publications`, then `PutHomeLinkApp`.
  - `DELETE /api/cli/link/publications/{name}` → `DeleteHomeLinkApp` **first**, then serving `DELETE /api/link/publications/{name}`.
  - `POST /api/cli/link/rotate`, `DELETE /api/cli/link` → serving calls, then update or `DeleteHomeLink`. `DELETE /api/cli/link?local=1` forgets the link at home (`DeleteHomeLink`) without calling the serving console: the recovery when the serving console refuses the home's credential (for example a rotate whose response was lost). The person then unlinks the stale link on the serving console (Task 6). Without `local=1`, a 401 from the serving console is reported with the deck string that names this recovery.
  - Where the credential sits: `home_link.token` is in the registry file, which the agent already keeps out of every app's view (instances run with an explicit mount layout that excludes `/data`). Step 3 checks the registry file's mode is not world-readable and documents this beside the table definition.
  - `type linkClient struct` in `linkclient.go` (pattern: `keymail.go:55-71`): base URL, bearer token, no redirects, 30 s timeout; methods `Start`, `Poll`, `Status`, `Publish`, `Unpublish`, `Rotate`, `Remove`.

- [ ] **Step 1: Write failing tests:** `TestHomeLinkClaimOnce` (two labels race, exactly one wins), `TestHomeStartPollStores` (fake serving console from `newConsoleFixture`; approve; home registry has the link with token, account, tunnel URL), `TestHomeStartRefusesOldServingConsole` (a fake `/auth/cli/start` that ignores `purpose`), `TestHomePublishRefusesStatic`, `TestHomePublishRefusesGatedApp`, `TestHomeLostRotationRecovery` (serving fake answers 401; `remove` without `local` reports the recovery string; `remove --local` clears home state with no serving call), `TestHomeUnpublishDropsHomeSetFirst` (serving fake that records call order and asserts `HomeLinkApps()` no longer has the app when the DELETE arrives), `TestHomeLinkTokenNeverReturned` (no API response body contains the token).
- [ ] **Step 2:** `go test ./internal/registry ./internal/console -run 'HomeLink|HomeStart|HomePublish|HomeUnpublish'` — FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** PASS.
- [ ] **Step 5:** Commit `console: home side of a link (state, publish, unpublish)`.

### Task 8: Home agent — link loop and link handler

Risk: the anti-goal 1 guard. Gets its own review.

**Files:**
- Create: `internal/host/link_client.go`, `internal/host/link_handler.go`, `internal/host/link_e2e_test.go`
- Modify: `internal/host/agent.go` (~1257, start beside `tunnelLoop`), `internal/edge/edge.go` (new `ServeLinked`)

**Interfaces:**
- Consumes: Task 7's registry methods, `tunnelclient.Loop`, `tunnelclient.LinkAppHeader`, `(*Edge).OnReload` (`edge.go:1519`).
- Produces:
  - **Pinned pipeline (Paul's choice 2).** `func (e *Edge) ServeLinked(w http.ResponseWriter, r *http.Request, want LinkedTarget)` with `type LinkedTarget struct { Host, Account, App, PublicHost string }`. It puts `want` on the request context (`withLinkPin`) and runs the edge's **normal** `ServeHTTP` path with `r.Host = want.Host`, so every stage a tailnet request to that host passes (admission, the import gate with its header strip, plan-disabled, the password gate, upgrade tracking, activator) runs unchanged. The pin changes exactly two things:
    - **Upstream selection, one site.** `func (e *Edge) selectUpstream(r *http.Request, host, path string) (*upstream, bool)` becomes the only request-path caller of `lookupUpstream`/`lookupUpstreamPath` (`edge.go:1785, 1840`). Every request-path site calls it instead: `edge.go:2126`, the login re-resolution at `:2405`, `demo.go:94` and `:116`, `pagecache.go:533`. With a pin it uses only the exact upstream map entry for `want.Host` (no wildcard or path-map targets) and admits it only when its route has `registry.EffectiveAccount(rt) == want.Account`, `App == want.App`, `Kind == "instance"` and a local socket or activator-owned backend; anything else answers 502 with the deck's "not on this box" string.
    - **Edge-owned handlers.** With a pin, the edge-owned handlers inside `ServeHTTP` are skipped: HA control (`edge.go:1984`), hop acceptance (`:2088`), burst notice (`:2094`), the replica probe (`:2137`), demo handling (`:1998`), and edge-owned static/status (`:1193`). The only possible outcomes are a stage's refusal or the pinned upstream.
    - **Public origin throughout.** Under a pin the request's public authority is `want.PublicHost` (from the hub's `X-Forwarded-Host`) with scheme https. Origin-sensitive stages use it: the password gate's Origin check (`internal/gate/gate.go:189`) compares against the public origin; at the backend boundary the proxy sends `Host: want.PublicHost`, `X-Forwarded-Host: want.PublicHost` and `X-Forwarded-Proto: https` (after `setForwarded`, `homemap.go:1676`, which would otherwise write the home host). Selection never reads these.
    - **No home caching for linked requests.** Pinned requests skip the edge LRU, the page cache and the asset catch in both directions (as forward rows do on the hub, `edge.go:2790`), so a response rendered for one origin is never replayed to the other. A `Carlos-Purge-Host` equal to `want.PublicHost` is treated as the route's own.
  - `type linkHandler struct { reg linkRegistry; serve func(w, r, LinkedTarget) }` with `ServeHTTP`: reads `LinkAppHeader`; calls `reg.HomeLinkAppByName` **per request** (so an unpublish is refused from the next request, without waiting for a reload); missing header or not published → 404 with the deck string; otherwise `serve` with the published account, app and host. It never selects by the request's Host.
  - **Connection replacement (Paul's choice 3).** No per-stream tracking. When a reload shows that `HomeLinkConnGen()` changed (every unpublish and every retarget bumps it, Task 7), the loop cancels the running `tunnelclient.Loop` and starts a new one, which ends every in-flight request and stream on the old connection (WebSockets, SSE, long downloads alike). Other published apps reconnect within about a second. Bound: an unpublished app's open streams end within one registry watch (2 s) plus the cancel.
  - `func linkLoop(e *edge.Edge, reg linkRegistry, label string)` — `label` is the agent's box label when it has one, else `os.Hostname()`. It writes the loop's state with `SetHomeLinkState` from `OnState`: on start and on every `OnReload`, reads `HomeLink()` and `HomeLinkApps()` (replacing the connection when `conn_gen` changed); claims with `ClaimHomeLink(label)` when unclaimed; when the link exists and `box_label == label`, runs one `tunnelclient.Loop` with `Name = registry.LinkChannelName(id)`, `Token`, `URL = tunnel_url`, `Handler = linkHandler`; cancels it on unlink, rotation (token change) or loss of the claim. Never claims when `tunnelEnvComplete()` is true (a fleet box).

- [ ] **Step 1: Write failing tests** (real registry in a temp dir, real `edge.New`, a real hub `TunnelHub` from Task 3, real `tunnelclient.Loop`, a Unix-socket test app; pattern `replicaTunnelFixture`):
  - `TestLinkServesPublishedApp`: publish `shop` → request through the hub reaches the `shop` socket.
  - `TestLinkRefusesUnpublished`: a second home app `admin` with a route on the same box; hub-side requests carrying `Carlos-Link-App: admin`, no header, and `Carlos-Link-App: shop` with `Host: admin...` → the first two get 404, the third reaches `shop`, and the `admin` socket sees zero requests.
  - `TestLinkUnpublishStopsServing`: with the home edge's reload paused, unpublish → the next request is 404 from home; an already-open WebSocket and an open SSE response for that app both end within one watch interval after reloads resume, and a request to another published app succeeds after the reconnect.
  - `TestLinkHostReassigned`: publish `shop` (account a1, app shop, host H); re-point host H in the registry to app `admin` → requests naming `shop` get 502, `admin` sees none.
  - `TestLinkIgnoresPathMapAndEdgeHandlers`: a `route_paths` prefix on H pointing at `admin`, an edge-owned status handler host, and a gate login POST on H with `next=/<admin prefix>/` (judged against `shop`'s gate, never `admin`'s) are never routed to `admin` through the link.
  - `TestSelectUpstreamIsTheOnlySite`: a source scan of `internal/edge` fails when any function other than `selectUpstream` and the non-request builders it lists calls `lookupUpstream` or `lookupUpstreamPath`.
  - `TestLinkReuseNameBetweenTicks`: with an open SSE response and an open WebSocket for `shop` published as `demo`, unpublish `demo` and publish `admin` as `demo` before the next watch tick; both streams end within one watch interval.
  - `TestLinkGateLoginFromPublicOrigin`: a published app that gains a password gate accepts a correct login POST whose `Origin` is the public origin.
  - `TestLinkNoHomeCacheReplay`: a cacheable response served through the link is never replayed to a tailnet request for the home host, and the reverse.
  - `TestLinkGatedAppRefused`: a published app that later gains a password gate gets the gate's answer, not the app.
  - `TestLinkImportGatedAppRefused`: a published app that later gains an import gate answers 503 through the link, and a client-sent `ImportVerifyHeader` is stripped.
  - `TestLinkAppSeesPublicOrigin`: the backend sees `Host` and `X-Forwarded-Host` equal to the public hostname and `X-Forwarded-Proto: https`; a backend enforcing `Origin == https://<Host>` accepts a WebSocket and a form POST.
  - `TestLinkPinSkipsEdgeHandlers`: with a pin, `/.well-known/acme-challenge/x`, the edge's status path and a purge request reach the pinned app or a refusal, never the edge's own handler.
  - `TestLinkLoopFollowsRegistry`: link added → loop dials within one reload; token rotated → redials with the new token; unlinked → loop stops.
  - `TestFleetBoxNeverClaims`: with tunnel env complete, `ClaimHomeLink` is never called.
- [ ] **Step 2:** `TMPDIR=/tmp/g go test ./internal/host ./internal/edge -run 'TestLink|TestFleetBoxNeverClaims|ServeLinked|LinkPin'` — FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** PASS.
- [ ] **Step 5:** Commit `host: home link loop that serves only published apps`.

### Task 11: Revocation simulations (one invariant, three sides)

Risk: the revocation family that recurred in all three plan rounds. Gets its own review. Runs after Tasks 3, 5 and 8 (numbered 11 to keep earlier task numbers stable).

**Invariant.** After any revocation event (unpublish, retarget, rotate, unlink), within a bound and with no further API call or restart, nothing revoked is served: no hub connection on a revoked hash, no hub row for an unpublished or unlinked publication, and no home request or stream for a publication that is no longer published with the same (name, account, app). The registry is the contract between the sides, so each side is simulated against it.

**Files:**
- Create: `internal/console/link_sim_test.go`, `internal/edge/link_sim_test.go`, `internal/host/link_sim_test.go`

- [ ] **Step 1: Serving side** (`internal/console`): seeded random sequences (at least 500 seeds, each up to 40 steps) of publish, unpublish, rotate, unlink, retry, `linkSyncLoop` ticks and injected registry failures (a fault-injecting `consoleRegistry` wrapper that fails a chosen write once). After the sequence plus 3 ticks with no faults, the registry equals the state derived from the console DB: no active channel for a revoked link, the active hash is the current one, and the link forward rows are exactly the live publications. Print the seed on failure.
- [ ] **Step 2: Hub side** (`internal/edge`): seeded random sequences of registry mutations (channel put with higher or stale generation, revoke, forward put and delete) interleaved with home dials using current and stale tokens. After one reload: no channel is connected on a hash that is not the registry's active one, and no request is dialled for a row the registry no longer holds.
- [ ] **Step 3: Home side** (`internal/host`): seeded random sequences of publish, unpublish, retarget and same-name reuse between watch ticks, with open SSE and WebSocket streams. After one watch interval plus the cancel, no request or stream is live for a (name, account, app) that is not currently published, and every request admitted after an unpublish of its name was refused.
- [ ] **Step 4:** `TMPDIR=/tmp/g go test ./internal/console ./internal/edge ./internal/host -run 'LinkSim'` — PASS; run once with `-count=3` before review.
- [ ] **Step 5:** Commit `link: revocation simulations on all three sides`.

### Task 9: CLI — `carlos link` and `carlos links`

**Files:**
- Create: `link_cli.go`, `link_cli_test.go` (repo root, package main, beside `fleets.go`)
- Modify: `commands.go:69` (`buildCommandRoot`), `apimode.go` (client calls)

**Interfaces:**
- Consumes: Task 7's home API, Task 6's `GET /api/cli/links/{account}`.
- Produces: `carlos link create --to <url> [--name <n>]` (prints the approval link and code, waits, prints the linked account), `carlos link status`, `carlos link publish <app> [--account <a>] [--name <n>]` (prints the public URL), `carlos link unpublish <name>`, `carlos link rotate`, `carlos link remove [--local]`. These talk to the home console (`--console` or `CARLOS_CONSOLE`, `resolveMode`). `carlos links ls --account <a>` talks to the serving console (default console). Registered with `raw(...)` like `fleetsCommand()`. Headings for `carlos link` and `carlos links` on the CLI reference page (`internal/docsite/cli_test.go:80` checks them), and the command projection/parity docs regenerated with the repo's generator.

- [ ] **Step 1: Write failing tests** with a fake console (`newFakeConsole` pattern): each command's request path, body and printed output (deck strings).
- [ ] **Step 2:** `go test . ./internal/docsite -run 'TestLink|TestCLI'` — FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** PASS. Also the CLI registry golden test if `Golden` is set on the new nodes.
- [ ] **Step 5:** Commit `cli: carlos link and carlos links`.

### Task 10: Docs and dev witness (controller)

**Files:**
- Create: `docs/site/linked-deployments.md` (user guide; humane-docs + copy review)

- [ ] **Step 1:** Write the guide: link, publish, unpublish, what Carloku can and cannot reach, offline behaviour, and recovery when a rotate's response is lost (the home side then holds a revoked token: `carlos link remove --local` at home, Unlink on the Carloku Fleet tab, then `carlos link create` again).
- [ ] **Step 2:** After merge and a dev release (Paul's go for the roll), link a single-box home deployment to the dev console and record on the branch discussion:
  - the public URL serves the published app from outside the tailnet;
  - an unpublished app on the same box is not reachable by any header or Host;
  - pulling the home box's network gives the offline page within one reload;
  - unpublish stops the URL; unlink empties the Linked deployments section;
  - the Fleet tab shows the link reachable, then not.

---

## Self-review notes

- Spec coverage: §5.1 (Tasks 4, 7, 9), §5.2 (5, 7, 9), §5.3 (5, 6, 7, 9), §5.4 (6), §6.0 (5), §6.1 (4, 5), §6.2 (1, 3, 8), §6.3 (8), §6.4 (3), §6.7 (5, cap and rate; metering is unchanged forward-row behaviour), §6.8 (accepted, no task), §6.9 (version floor: an old hub has no link auth, so `/register` refuses; an old home has no link commands). §6.5 and custom domains are refused in slice 1 (Tasks 5, 7).
- Review Focus lines each have a test: 1 → Tasks 3, 4; 2 → Task 8; 3 → Tasks 3, 5, 11; 4 → Task 2; 5 → Tasks 7, 8, 11.
- Execution order: 0, 1, 2, 3, 4, 5, 6, 7, 8, 11, 9, 10.

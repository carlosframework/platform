# Region HA G2 rerun: W1-W4 investigation (2026-11-06)

Read-only investigation against 98c43eea. Line numbers are as of that commit.

## W2: group members cannot serve a mirrored wildcard

(a) `internal/edge/wildcard.go:877-881` returns nil when
`dnsProviderFromEnv` (`internal/edge/dns.go`) finds no provider, so the edge
never wraps `getCert` (`internal/edge/edge.go:4719-4731`). Inside the
manager, `dns` is used only in `obtain` (`:633` zone check, `:733`
`w.dns.present`). `refresh`, `loadCached` (`:358`), `certFor` (`:314`) and
`pass` (cache load before the issuer gate, `:515-530`) are provider-free.
`run()` loops `pass()`; a non-issuer stands down after loading
(`:560-569`). A `dns == nil` manager works if it never reaches `obtain`.
Spec: certsync.go header "Serving is never gated"; wildcard.go:105-111;
§17 "The housekeeper election and certificates: unchanged (S2 §6)".
`devbox.go:190-195` must keep refusing without a provider.

(b) `internal/host/housekeeper.go:181-202` (`newHousekeeper`): any box with
`CARLOS_DEPLOYMENT_BUCKET` is `housekeeperElect`; wired as
`edge.WithIssuerGate`/`WithIssuerContender` at `internal/host/agent.go:1134-1139`.
The same lease gates retention prune (`agent.go:4455`), domains/health
(`:4255`), steering (`steering_loop.go:250`), mesh key mint
(`housekeeper.go:487`). Group signal: `groupReferenced(getenv)`
(`CARLOS_BOX_REFERENCE=group`, `internal/host/boxreference.go:34`; always set by
`hostenv.AssembleGroup`). Group role has no Route53/steering grant
(`infra/modules/region-host/main.tf:276-310`). Fix amends §7.2/§17: ruling
pending.

(c) Not derived: `PLATFORM_APPS_DOMAIN` is not in `hostenv.Optional`
(`internal/hostenv/hostenv.go:75-112`); home map `WildcardParents`
(`homemap.go:708-725`) carries only delegated parents; edges files carry no
static parents; mirrored `control/certs/wildcard-*.pem` includes detached
parents and would bypass the current-set bound (certsync.go ~`:1208`,
`ownsCertName` `:1344`); the group module (`region-host/group.tf:26-53`)
does not write `/carlos/<env>/<region>/*`. Document
`CARLOS_WILDCARD_DOMAINS` as a required group parameter.

## W4: cross-region 503 "waking elsewhere" for 10+ min

Not the activator holder cache (`internal/activator/hacache.go`: no
"waking" state; local routes only). Retry-After 1 + `X-Carlos-Holder` is
written only by `answerForwarded` (`internal/activator/haforward.go:313-324`)
on a box that received a verified hop; dennis's own unreachable answer is
Retry-After 10 (`internal/edge/forwardha.go:376-380`).

Dennis: `backhaul` -> `homes.Home` -> `backhaulTo` (`edge.go:4183-4228`).
`Home` resolves over every region box advertising the name (`foldHomes`,
`homemap.go:855-925`; `ResolveNameAuthority`,
`edgesfile/nameauthority.go:117-146`). Equal stamps: `DialBeats` false
(`edgesfile/dial.go:39`), so the first file in sorted key order wins
(`homemap.go:862`): g-6ce4ffb7, holder of hapair-a1 only. `backhaulTo`
relays the 503 verbatim, no holder follow.

Spec §6.5: "On that 503, the box that first received the request may
forward once more, to the named holder, when the holder is in view(H's
region) and the request is a GET or HEAD with no body, or an upgrade that
has not switched protocols." §4.3: validate a named holder against
view(r) for cross-region callers too. Conformance gap.

## W3: dead member admitted ~10 min; dennis dials it

Forwarding: same sorted-first choice; no liveness filter, no second
candidate; `backhaulDialTimeout` 5 s -> 502. §9.1 suspicion is own-region
only.

Retirement: departure controller 30 s step (`hadepartures.go:291-316`);
`ScanPass` one departure per step (`hadepartures_scan.go:77-95`); scan and
`complete` require `inv.FreshAfter(d.ObservedAt)` (`:138`, `:435`;
`provision/departure_inventory.go:25-27`). `SourceReadStartedAt` set only in
`rebuildLocked` (`provision/recordview.go:261`); incremental `Refresh`
(`:128-186`) clones it (`recordview_store.go:129`). Rebuilds: boot or
backstop 30 min +-10% (`host/changeindex.go:168-183`,
`release/changewatch.go:17`). Pages only after 1.1 x backstop
(`hadepartures_scan.go:139`). Matches the log: first two dead members
retired at sophie/leo restarts (boot rebuilds), 19:49:31 in leo's backstop
window. Spec §9.3 "every box drops the dead box from its views within
about 30 seconds". Digest is record-based (`:542-547`): a rebuild does not
invalidate completed lock reads.

## W1: withdrawal proof `code=cgroup` ~6 min after restart

19:14:30 proof starts (restart+4 s) and fails at `haContained` ->
`nestedReady` -> `tenantStartRefusal`/`NestedOK`
(`activator/poolwithdrawal.go:169-172`; `hawake.go:150-165`;
`backend_exec.go:3027-3040`; `group_admission.go:29-34`); admission opened
19:14:56. 19:15:26 stored error reported (`old.reported`);
`provision/poolwithdrawal.go:155` lists "cgroup" for backoff; `pending`
sets a flat 5 min (`:238`). 19:20:39 success. The underlying error is
discarded (`return pending("cgroup")`). Instance-control `ProbeEvery`
(`instancectl/server.go:298`; `probeLoop` `:1344`) is a possible
contributor via `NestedOK` (follow-up 12).

## Families

W1: F-B withdrawal (follow-ups 3, 4, 12). W3 retirement: departure / I3.
W3/W4 forwarding: next to F-A item 6, different path. W2: new.

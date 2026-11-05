# Agent /start demo, plan 2 rulings and evidence

Task 6 prepares local evidence only. The controller owns the copy pass,
whole-branch and cross-family census review, CI, landing and dev activation.
No live activation or census approval is recorded here.

## Controller rulings

The following ledger lines are verbatim, including their cost-if-wrong.
R8's complete ledger wording supersedes the shorter plan-context copy.
The task brief overrides R5's timing: Task 6 prepares the copy deck and commits;
the controller runs the remaining copy pass afterward.

Ruling R1: Task 3 wires SetDemoTraffic on the host with a serving func that returns false (closed) until Task 4 replaces it with demoServingAllowed — off by default, start-closed — cost if wrong: none beyond T3 being untestable end-to-end on host until T4.

Ruling R2: Task 3 builds Initialize/Purge and tests them, wires store open/close and purge; the production Initialize call site is Task 4's applyDemoServing (authenticated stream, caps from the console's per-lifetime snapshot), not a separate T3 path — one owner of initialization, matching T4 text — cost if wrong: T3 reviewer may flag missing call site; T4 adds it.

Ruling R3: each task that adds a console table also adds its store_gate inventory entry and claims-mode refusal witness in the same task; T6 verifies — keeps every task's tree green — cost if wrong: small duplicated edits.

Ruling R4: census card/claims/proposal once in Task 6 (as planned); intermediate branch CI may be red on census only — cost if wrong: red CI between tasks, expected.

Ruling R5: implementers put every human string in internal/edge/demo_copy.go (console strings beside their templates) using the plan's draft copy table verbatim; the Luna copy pass runs before Task 6's commit and is applied verbatim — cost if wrong: one copy edit pass.

Ruling R6: browser witness is opt-in (CARLOS_DEMO_BROWSER_TESTS=1) and drives /usr/bin/chromium headless via the Chrome DevTools Protocol using only existing deps (x/net websocket or net/http); no new go.mod dependency and no downloads; Firefox (and Safari) recorded as outstanding evidence, never a passing skip; Safari stays Paul's Task 6 live check — cost if wrong: weaker cross-browser evidence than planned.

Ruling R7: locally run targeted tests, go build ./..., go vet on changed packages, gofmt -l, and the five cross-compiles; the full go test ./... runs in amadan CI only (controller brief overrides plan step) — cost if wrong: a failure surfaces in CI rather than locally.

Ruling: Task 2's P2-1 is fixed inside Task 3 (switch to an allowlist: text/html gets the banner, other browser-renderable document types refused), since Task 3 owns the resident pipeline and gets its own security review — saves a separate fix round — cost if wrong: Task 3 review must check it; if missed, the whole-branch review catches it.

Ruling R8: a box may create a counter row only for a lifetime the console still marks as never initialized: ServingDemo gains an additive `Initialize bool` (JSON omitempty) set until the console records the box acknowledgement of a revision that carried it; a missing row with Initialize=false refuses serving. Without this a box whose disk was lost would start a fresh allowance, which the plan forbids — cost if wrong: one extra wire field and console column.

Ruling R9: Plan 1 demos (routes lacking a FleetBox label, or initialized without a counter) are not migrated or backfilled; they stay refused, and Task 4 takedown/retirement must work for them, because activation (Task 6 step 6) takes every existing Plan 1 demo down through the new CLI before serving opens — cost if wrong: those few dev demos stay dark until expiry, which they would anyway.

Ruling: Task 3's P2-1 plus P3-6 (demo ownership must use the fleet identity label, not metricsBoxLabel's group reference, else every demo on a group-referenced box fails closed), P3-1 (WAL with synchronous=FULL) and P3-4 (SetDemoTraffic one-time hook) are fixed inside Task 4, which owns retirement and the serving wiring and gets its own security/termination review — cost if wrong: Task 4 grows; whole-branch review is the net.

Task 4: N-P2-1 fix commit 62f9bad7 pushed; scoped Opus check dispatched. Ruling: Task 5 dispatched in parallel with that read-only check (one implementer at a time still holds); any check finding is fixed after T5 — cost if wrong: a fix lands on top of T5.

Ruling: P1-2 option (a): the report door verifies edge-forwarded client IPs through the existing edgeProofKeys loader the login door already uses (cached 30 s), so at most one key read per 30 s while reports arrive (worst case ~2,880/day, about $0.001/day), shared with login. This departs from the plan's literal "no new S3 reads on the report path"; chosen because (b) leaves the abuse channel closable by the reported party and (c) adds a standing periodic read even with no reports — cost if wrong: Paul prefers (b), a small contained change; flagged in the final report.

Task 5: fix round 1 commit b031a93a pushed; review r2 (scoped, Opus) dispatched. Ruling: Task 6 dispatched in parallel with that read-only re-review; a later Task 5 fix would require rerunning census-propose — cost if wrong: one census regeneration.

## Review history

Plan 1's whole-branch review finished at round 3 READY. Its merged design is
not reopened. Plan 2 whole-branch review has used zero rounds as of Task 6.
Task 6 does not dispatch a reviewer. Counts follow each change across fixes.
Stop at the first round without P1; a fourth round needs Paul's approval.

Task 1: review r1 (Opus): spec issues 1 P2, quality needs fixes; P1 0, P2 1, P3 5. Review closes per stopping rules; P2 fix + scoped security re-check.

Task 1: complete (commits 14dd4de6..6f4bc286, review clean after one P2 fix)

Task 2: review r1 (Opus): P1 0, P2 1, P3 9. Review closes. P2-1 active-document denylist misses application/*+xml, multipart/x-mixed-replace, text/xsl (family: banner on every rendered document).

Task 2: complete (commits 6f4bc286..7e43747c, P2 carried into T3 by ruling)

Task 3: review r1 (Opus): P1 0, P2 1, P3 11. Review closes. P2-1 legacy (FleetBox-less) demos cannot retire locally (family: expired/retired demos purge and acknowledge).

Task 3: complete (commits 7e43747c..92819283, P2 carried into T4 by ruling)

Task 4: review r1 (Opus): spec issues, NOT READY. P1 1, P2 4, P3 7.

Task 4: fix round 1/5 (5 addressed, 0 open; commits 3ba6873f..2514f61e). Review r2 (Opus): P1 0 -> review stops (round 2 of 3). New N-P2-1 transient Initialize/registry error still acked -> console marks initialized -> demo 503 for life (family: per-lifetime control/ack scope, 2nd round in that family; this P2 fix is the last allowed in it per rule 2).

Task 4: N-P2-1 ADDRESSED (scoped check), no new P1/P2.

Task 4: complete (commits 92819283..62f9bad7, review r2 clean after fixes; rounds used 2 of 3)

Task 5: review r1 (Opus): NOT READY. P1 2, P2 0, P3 6.

Task 5: fix round 1/5 (P1-1, P1-2, P3-1, P3-3 addressed, 0 open; commits beb841f7..b031a93a). Review r2 READY (rounds used 2 of 3).

Task 5: complete (commits 62f9bad7..b031a93a, review clean after fixes)

Task 1 round 1: zero P1, one P2, five P3. Review closed; the Host
normalization P2 and three scoped P3 repairs passed a scoped check.
Task 2 round 1: zero P1, one P2, nine P3. Review closed; Task 3 applied
the active-document allowlist fix within its resident-pipeline review.
Task 3 round 1: zero P1, one P2, eleven P3. Review closed; Task 4 applied
legacy retirement, WAL/FULL, fleet identity and one-time-hook repairs.
Task 4 round 1: one P1, four P2, seven P3. Round 2: zero P1, one new P2,
two new P3; READY AFTER FIXES. The final acknowledgement-scope fix passed
a scoped storage/ack check with no new P1/P2. That family has reached its
second round; no third repair round is authorized.
Task 5 round 1: two P1, zero P2, six P3. Round 2: READY after the browser
Origin and cold-cache client-IP repairs; two new minors remain deferred.

## Deferred minors

These ledger lines retain their original scope. Documentation in Task 6 does
not turn a deferred implementation issue into a fix.

Task 1: minor (deferred): P3-3 unparseable Expires drops cookie (doc line in T6 README); P3-5 polish (see task-1-review-r1.md)

Task 2: minor (deferred): P3-1..P3-9 in task-2-review-r1.md (P3-1 edge.go wiring owned by T3).

Task 3: minor (deferred): P3-2 deadline ErrNotSupported treated as success, P3-3 tombstone UNIQUE collision, P3-5 retired set unbounded, P3-7 bodyless 429 after byte cap, P3-8 test strength, P3-9 stale FleetBox doc, P3-10 corrupt traffic db blocks retirement (document in T6), P3-11 resident trailers dropped.

Task 4: minor (deferred): N-P3-1 console clock forward jump sticks ValidUntil; N-P3-2 offline box initialized=1 assumes no downgrade (T6 runbook); round-1 P3s in task-4-review-r1.md.

Task 4: minor (deferred): withheld ack pauses box job intake (delay only); UNIQUE conflict treated as transient (unreachable without manual db edit); TestDemoServingStreamRegistryRetry precondition assert.

Task 5: minor (deferred): P3-2 same-second cursor gap; P3-4 GET/HEAD unmetered (T6 docs); P3-5 copy/help gaps (T6 assembled help); P3-6 CARLOS_DEMO_CONSOLE_URL vs CONSOLE_ORIGIN mismatch (T6 docs/activation check).

Task 5: minor (deferred): P3-7 no test for cold key-load failure on report path; P3-8 shared edgeProofKeys cache can be held cold by a cancelled first load (fix in shared loader, e.g. context.WithoutCancel; pre-existing on login).

Task 1 P3-5 covers a receiver-free helper using new(Edge) and duplicate
ordinary-route lookup work. Task 2's remaining details: unused
platform HTML helper; BOM/comment placement without a doctype; body tags
inside templates can hide the notice; HTML HEAD metadata describes the
original representation; reserved-path refusal wording; SVG refusal;
readiness-test naming; compound-condition readability. Its production
wiring and production browser rerun are now covered by Tasks 3 and 6.

Task 4 round-1 details: stale genuine acknowledgements can disconnect;
new workers require the new console heartbeat decoder; renewal takes an
exclusive gate and can wait for a slow writer; a mismatched Fence host can
return nil before purge refuses it; stop-deadline and retired maps grow;
missing-console help and undocumented override copy; several test-strength
items. Cancellation and unrelated-lifetime coverage were added in its fixes.
Task 6 documents console-first rollout and assembles existing help verbatim.

Task 5 pagination can miss a new report inserted in the same second before
the cursor. Report GET/HEAD requests remain outside the POST budget. The
shared key loader can remain cold after cancellation of its first load;
there is no new cold-load-failure witness. These remain follow-ups.

## Task 6 decisions

- Keep the moved-page hook false, without redirect-target state or claim authority.
  Call it only on the resident path after serving permission, before local
  retirement and quota handling. Expired and unknown hosts remain plain 404.
- Exercise the real worker in a local test subprocess because its serving and
  counter implementation is private to the host package. No production test API
  is exported. Only root compilation, native launch and deletion are substituted.
- Build both source revisions offline from the existing pinned fixture. No
  module download, real box compilation or new dependency is needed.
- Correct demo_serving to deployment-wide NonApp. Keep demo_reports refusal-only
  on demo_id; demo_report_attempts remains NonApp. All demo HTTP operations still
  refuse claims mode. Local counter tables belong only to the assigned box.
- Treat the report cache ruling as an explicit exception. One refresh calls the
  existing loader and reads two key objects, not one underlying object GET.
- Preserve approved runtime strings. Operator prose is a review candidate in
  copy-deck-t6.md; no review server or delegated copy writer runs in Task 6.

## Local evidence

TestDemoProtectionsSourceToLimitAndTakedown passed with two real ingress
channels, the production worker stream and durable counter store, offline
builds of two source revisions, preserved SQLite data and counters, a killed
and restarted worker, truncated streaming output, reports, serving off/on,
and pending offline retirement followed by acknowledged purge. The store
spy separates ordinary traffic from existing retirement work and the approved
shared report-key cache exception.

Chromium 151.0.7922.173 passed TestDemoBannerBrowser through Edge.ServeHTTP
and Reload's production proxy wrappers. The only transport substitution is the
fixture's scratch Unix socket. Exactly one warning appeared; same-origin assets,
forms and fetch worked; 320px layout passed at 100% and 200% CSS zoom. Hostile
same-origin script removed the notice while the tested foreign form, fetch,
image and script requests were blocked. No foreign server request arrived.
The witness recorded 37 resident requests and 373230 body bytes. CSS zoom is
layout evidence, not a claim about native browser zoom controls.

The final local gate passed: targeted console/edge/host/CLI/documentation tests,
console mutation and SQL sealing checks, census/root-scope/J4 checks, vet, one
native repository build, five cross-compiles and empty whole-tree gofmt output.
The generated proposal covers 24 units and seven envelopes after the merged
Plan 1 follow-ups overlay. No independent census verdict is implied.

## Outstanding evidence and activation

Firefox and Safari have not run. The pinned fixture uses Rastrillo day;
no separate Fiesta theme evidence is claimed. The Chromium witness is local and does not
prove public DNS/TLS, systemd isolation, real cgroups or root compilation.
The dev controller must verify every ingress with a fresh lifetime, the existing
wildcard certificate, matching console origins, small cap snapshots, reporting,
serving off and confirmed purge. It must remove all Plan 1 demos before opening
serving. No grandfathering or counter backfill is permitted.

The full Go suite runs in amadan CI under R7. Independent whole-branch review,
all census unit/envelope verdicts, recording reviewer/tip on #280, the final copy
pass, green tip CI and live activation remain controller work. Task 6 neither
pushes nor lands. A later source change requires regeneration of the proposal.

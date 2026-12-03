# Review brief: backhaul stream pool (#1535), round 2 of 3

Repo carlos/platform, branch `backhaul-streams-1535`, commit named in your prompt. Under review: the diff `583fac44fb7e..HEAD` (git diff 583fac44 HEAD -- . ':!docs/superpowers/reviews'). Authorities: everything on main, especially internal/edge/edge.go's backhaul containment ruling (backhaulMaxInflight doc), backhaul-share, and the metrics/alert path (internal/metrics, internal/host/metrics_loop.go, alertsink.go, internal/alerting, the console's alert engine).

Incident (amadan #1535): upgraded websocket responses hold a backhaul slot for the socket's life, so ~64 open sockets filled the per-home-box in-flight cap and every ordinary request to that home box got 503 for two hours. The fix: upgrade requests take slots from a separate per-box stream pool (CARLOS_BACKHAUL_MAX_STREAMS, default 512, per-client share min(64, cap/4) once half full; since round 1 a hop is admitted on a request slot and swaps to a stream slot only at the home's 101); the request/response default rises 64 -> 128 (round 1 changed it from 256); refusals are counted in-process and raise a `backhaul_shed` box alert (warning, via the console's alert engine, not the box's own sink) through the existing metrics sample path.

## Fixed: do not re-argue
- Containment stays: there is still a finite bound per home box on each pool; no "off" value.
- SSE / long-poll responses are not reclassified in this slice (documented follow-up).
- The alert is a warning through the existing console alert engine, not a box-sink page.

## What to check
1. Classification: can a client get a request onto the stream pool or vice versa in a way that defeats containment or fairness (header tricks, upgrade without 101, HTTP/2 hops, door/tunnel callers)? Is the upgrade test identical to what ReverseProxy actually treats as an upgrade?
2. Accounting: no slot or share drift in either pool (count-first-rollback, release once, observe/enforce modes, concurrent paths), and every refusal counted exactly once.
3. The home box: the inbound bound is now sum of siblings' (request + stream) caps. Is 1024 streams per sender per home box with 256 requests a safe default for the home box's memory (each hop costs the home box a TLS conn, proxy goroutines and buffers, and for a fleet hub a tunnel stream onward)? If not, say what default is.
4. The shed metric seam (agent.go edge-ready callback -> backhaulShedSource -> sampler -> backhaulShedWatch -> alertTick -> Evaluate): correct deltas across restarts and counter resets, no new polling or S3 reads, no data race, published state shape additive and parseable by older consoles.
5. Console alert registration (alertRuleLevels, order, copy, page copy, valued): consistent with the other box rules; nothing on the Rules page breaks.
6. Tests: do they actually prove the incident cannot recur (sockets never shed requests) and the share works?
7. Census (Astra only): verdict per unit and envelope on docs/superpowers/notes/census-proposal-backhaul-streams-1535.md per AGENTS.md "The census: the reviewer decides", and on internal/host/group_names_test.go's serveAssetFar re-pin. Overall APPROVED / REJECTED.

## Round 2

Round 1: Astra NOT READY (ASTRA-FINDINGS-R1.md: P1 home-box memory defaults, P1 alert lost on failed publish, P2 contention test); Fable READY AFTER FIXES (FABLE-FINDINGS-R1.md: P2 client-controlled classification, P2 1024 default, P2 unscaled share, P3s). All were taken; see the commits after 9ac6ad3e. First give one line per round-1 P1/P2 from BOTH files: resolved, partly, not. Then new findings, especially in the 101 swap (ModifyResponse/ErrorHandler wrapping in hopTo, interaction with the holder and forward hooks and retries), the alert's quiet-run clearing and commit-on-success watch, and the defaults' justification in the backhaulMaxStreams doc.

## Severity
- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list; never a reason for another round.

A P1 states its failure scenario and evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output
Findings ranked P1, P2, P3, each with problem, evidence (file:line, verified), failure scenario, fix, fault family. End with exactly one verdict: READY / READY AFTER FIXES / NOT READY. Astra: census tables and an overall census verdict too.

Do not edit files. Do not spawn reviewers or subagents. Targeted go tests only (e.g. go test ./internal/edge/ -run Backhaul); not the full suites.

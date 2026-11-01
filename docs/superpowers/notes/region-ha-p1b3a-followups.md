# Region HA P1b-3a agent follow-ups

- P3-1. The app's own headerless 503 or 502 on a successfully woken host marks the peer suspect
- P3-2. Ingress Base meeting a held lease answers with Retry-After of up to the lease TTL (about 900 s)
- P3-3. A Recovery decision that turns NotInView falls through to a local wake on a box whose own file forbids local service
- P3-4. P1b-2 holder semantics changed independently of the switch
- P3-5. Switch-off boxes now log one placement line per cold born-HA host per minute
- P3-6. The over-capacity page can fire on a rollout where every candidate's totals read 0
- Task 2: minor (deferred): placement fields re-decoded per wakeSnapshot call (decode once per poll)
- Task 2: minor (deferred): duplicate box across files: wakeSnapshot keeps last sorted, boxInView keeps last map-iteration
- Task 2: minor (deferred): negative headroom.awake unclamped; headroom:null excludes candidate while absent keeps it ineligible
- Task 2: minor (deferred): carry-forward test cannot tell kept from dropped file; assert Usable at exactly wakeNow
- Task 2: minor (deferred): non-empty own placement required (stricter than brief, fails toward Base); comment already present per branch review, wakeplacement.go:114 (Done)
- Task 3: minor (deferred): failure not recorded against a ref when this box is awake/waking the host or a holder is now known; ref stays eligible for other hosts until their own attempt fails (Task 4 model must not assume every failure is recorded)
- Task 3: minor (deferred): placementPeers lock held while DecidePlacement runs; cold decisions on a box serialized
- Task 4: minor (deferred): budget 10s re-read P3-3/P3-4/P3-7 not taken (see task-4-review-r1.md); root payload agent composition still hand-assembled (P3-2 partial)
- Task 4: minor (deferred): coldRootAuthorize opens leo's live SQLite registry as root per request; read gate hash once at setup
- Task 4: minor (deferred): control relay makes sophie's controller calls appear from carlos-edge main pid; witnesses say nothing about the controller peer check for a second box

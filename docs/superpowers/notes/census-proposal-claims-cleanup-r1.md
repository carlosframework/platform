# Census approval: claims-cleanup-r1

Ruling `census-ruling-claims-cleanup-r1`. Every change below keeps the disposition it already has, so it needs an approval, not a decision.

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/console/apiinstancemove_offline.go` `Server.offlineClaimEvidence` | body | unchanged (1) | claims cleanup R1: the admission and backfill reads use the console's own keys and a local copy of hostops.BackfillPlan (same store Gets, same refusals) instead of hostops.AdmissionKey and CheckCreateFreeze; the host claim is still read through hostclaim.Read; no read added, the one scanned read (hostclaim.Read) unchanged |
| `internal/console/apiruns.go` `Server.handleAPIRunCreate` | body | unchanged (1) | claims cleanup R1: the request's incarnation comes from provision.Incarnation, hostclaim.Incarnation's body moved unchanged (golden vectors); no read added or changed |
| `internal/host/agent.go` `runAdoptUnderRootRelease` | body | unchanged (4) | claims cleanup R1: the claims shutdown timeout is the host constant claimsShutdownLimit (120s) instead of hostbox.RequestLimit (120s); no read added or changed |

Envelopes re-pinned: `internal/console`, `internal/dbreads`, `internal/host`, `internal/hostclaim`, `internal/instancectl`, `internal/park`, `internal/provision`, `internal/regionname`, `internal/runs`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Escalate if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. An escalation goes to the census owner as a decision.

Recorded dispositions, which each change must still satisfy:

- `internal/console/apiinstancemove_offline.go` `Server.offlineClaimEvidence`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-moves-offline;basis=root-input (J4, as main's moves units); the console (cmd/console serve under console.service, user carlos-console): new, reads the host claim, the record's acquisition, a domains claim and the app's admission only to refuse an offline start (MV-O29, MV-O20); a failed read refuses with a 502, never reads as absence; deny-only
- `internal/console/apiruns.go` `Server.handleAPIRunCreate`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-self-serve-moves-1;basis=the console (cmd/console serve under console.service, user carlos-console): the run create door reads the record, and rereads it after an unknown admit, through readRecord, judged under a unit admitted on and unjudged before; read sites unchanged, offsets moved
- `internal/host/agent.go` `runAdoptUnderRootRelease`: authority, task B3,E1,E2,E3. Basis: rev3=census-ruling-self-serve-moves-1;basis=root claim/adopt/update controller uid 0: builds root's lifetime judge once from the host-claim switch and hands it to both productionRestartRequestPass calls; read sites unchanged, offsets moved; the preceding B3,E1,E2,E3 classification retained

Seal: `a864cf31b6bf2c30b5aa8c2647835efdc456f34f4945eea12751daab2457728e` → `9cef5e93a1e3520e02efe66455bf70c1170d380b6d6a72ede02036ce3dd41924`.

Overlay: `internal/provision/testdata/plan14-root-reads-claims-cleanup-r1.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.

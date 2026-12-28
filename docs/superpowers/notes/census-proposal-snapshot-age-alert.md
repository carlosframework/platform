# Census approval: snapshot-age-alert

Ruling `census-ruling-snapshot-age-alert`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/metrics/verify.go` `ReadVerify` | body | unchanged (1) | one more list in the parsed reading: hosts whose verdict in the same file says snap_old (dbverify.Verdict.SnapshotOld), sorted. The same single boxself.ReadFile of verify.json with the same size cap and the same parsing. A host name in it only names an alert, as for the failed and unverified lists. No read added, and nothing named in the file is opened, run or queried |

Envelopes re-pinned: `internal/alerting`, `internal/dbdoor`, `internal/dbverify`, `internal/metrics`, `internal/ops`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/metrics/verify.go` `ReadVerify`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-member-backups-2a;basis=new, the agent's metrics loop, every alert tick, and only for an agent that is not root: host.newVerifyWatch(euid, path) gives a root-run agent no path, so it never calls ReadVerify or works out the path (ls284, drillRecordsArmed, as newRestartWatchFile). Reads <data>/monitor/verify.json (dbverify.LocalPath), the drill's local copy, through boxself.ReadFile with a 1 MiB cap (dbverify.LocalMax): no symlink followed, a regular single-link file only. json.Unmarshal takes exactly one value. A missing file is no reading. Parsed into alert readings only. Never opens, runs or queries anything named in it. Final fix wave: the same single boxself.ReadFile read; the parsed reading no longer counts a host whose latest verdict is unverified/no_record as behind (coverage). No new read.

Seal: `eb98361b27043508edc4b6ffbb8cd182a93a21b55025a689d2858c0fe86afff9` → `ebaf9d75d7aeff3504b9e8ff0ceedf1e2b29f420c75450a6a1e6e8e21b594b95`.

Overlay: `internal/provision/testdata/plan14-root-reads-snapshot-age-alert.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.

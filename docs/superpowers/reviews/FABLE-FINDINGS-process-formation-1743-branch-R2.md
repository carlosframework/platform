**Verdict: READY.** Every round 1 P1 and P2 is resolved at eac042c2e, and the fix diff adds no P1 or P2.

## Round 1 findings

| Finding | Status | Evidence |
|---|---|---|
| Astra P1: an unreadable sibling suppresses a revoke | Resolved | A listed worker slice other than the starting one is written its bound when its read fails, owed as a revoke, in every mode (`internal/instancectl/egress.go:368`, `:585`, `:630`). The read after the write still decides. |
| Astra P1: a database restore lifts the permanent floor | Resolved | `processSizesFloorOwed` falls through to the bucket key, and `replicaFloorJudge` asks it before the same-version shortcut and the empty-inventory pass (`internal/console/replicafloor.go:161-169`). A listing error refuses. |
| Astra P2: drill approval names v0.52.0 | Resolved | Plan line 786 now says v0.56.0. |
| Fable P1-1: floor pinned to a release cut without the branch | Resolved | `ProcessSizesFloor = "v0.56.0"`, with tests, copy record, docs, golden and plan moved together. The only v0.55.0 mentions left are unrelated or mean "below the floor". |
| Fable P2-1: re-sign confirms `repaired` without the sizes | Resolved | The same-revision path compares the recorded policy with the table and applies `psPublishFailed` when they differ (`internal/console/apipolicy.go:1295`). The next pass repairs at the next revision. |

Both round 1 P3s were also taken: the serial bump on both republishes, and the plan table's test name.

## New findings in the fix diff

No P1 or P2. Three P3s for the follow-up list:

- **A transient sibling read failure can now restart a worker.** For an app with no egress allow, the blind empty write is owed as a revoke. If the slice then reads back, `reach` restarts its units whenever `carlos-instances.slice` holds no allow (`egress.go:630`, `:681`, `:707`). Before the fix nothing was written. This errs closed and follows the ruling, but the implementer's notes mention only the drop-in, not the restart.
- **The starting slice keeps the old gap in one narrow case.** If the slice a capped worker starts in is already listed with running units and its read fails, the strict path writes nothing (`slice != starting`, `egress.go:368`). The start is refused, and the next sweep or copy assert writes it blind, so the revoke is delayed, not lost.
- **The tag guard passes trivially without tags.** `TestProcessSizesFloorTagCarriesTheFloor` only bites where tags are fetched; it should be run at the release step.

## The implementer's concerns

1. **Bucket listing on a below-floor publication: acceptable.** It runs only for targets below v0.56.0 with no local obligation, and failing closed is what the permanent-floor ruling asks. The host role already has unconditional `s3:ListBucket` on the deployment bucket (`infra/modules/region-host/main.tf:199`, `group_iam.tf:20`). One wording nit: a bucket failure is reported as "cannot read the first-use obligation".
2. **Capped start proceeds when the sibling reads back after the write: acceptable.** The sibling is then proven to hold its bound and `reach` has succeeded on its units, which is `AssertWorkerStart`'s contract. The mandatory read before any write stays on the starting slice and the copy's own.

## Other checks

- **Sweep fix (census reject):** sound. Ids begun after the first look are reported whether in flight or ended, and the label map is kept only while a sweep watches. The agent's startup sweep runs before `Start` and `Ready`, so its own starts cannot starve it.
- **Tests run, all passing:** the new egress, sweep and slice-guard tests in `instancectl`; the release floor tests (the tag guard logs "no tag v0.56.0"); `TestApprovedProcessSizesCopy` and `TestCLIGolden`; and six console tests including `TestRestoredDatabaseKeepsThePermanentFloor`, `TestResignOverAnUnverifiableObjectConfirmsNoRepair` and `TestProcessSizeRepublishesBumpTheSerial`.
- **Not run:** full suites and the provision census suite. The census verdict is a separate review.
- The Go tests were run with the sandbox off, because the default build cache is read-only inside it; GOCACHE was left unset.

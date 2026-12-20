# Edge image resize plan 2 — census re-verdict

Astra (codex/gpt-6.3-astra), 2026-12-20. Census only, at the tip that
carries the round-3 fixes; the branch review stays closed after round 3.

Reviewed `36e0f02f0babac31c55241cba74495f61ab3a370`, matching `origin/edge-image-resize-2`, against the previously approved census at `c243d686c`.

Census only. The branch review remains closed. I ran no builds or tests and changed no files.

## Units

| Unit | Verdict | Evidence and reason |
|---|---|---|
| `internal/host/flock_unix.go:lockImageDir` | APPROVE | Lines 20-37 open the directory read-only with `O_DIRECTORY` and `O_NOFOLLOW`, acquire a nonblocking exclusive flock and close the descriptor on failure or release. `imageensure.go:26,56-65,168-182,218-229` supplies the fixed directory after `CheckRootDir`. No file content is read or caller-controlled path introduced. Frozen accepted-legacy is appropriate. |
| `internal/host/units/carlos-image-ensure.service:external` | APPROVE | `imageensure.go:136-154,161-183,215-260` retains the group decision and fixed socket operations. Both filesystem paths validate the directory and acquire the lock before reaping or modifying its contents. Lock contention fails before those operations. The off path tolerates a missing directory without creating it. The revised claim at `census-claims-edge-image-resize-2.tsv:16` accounts for the lock, enumeration, three stores and corrected fetch bound. Frozen accepted-legacy remains appropriate. |
| `internal/host/imageensure.go:imageEnsureCurrent` | APPROVE | Lines 77-97 retain both following stats, inode comparison and bounded host-environment reopen. Lines 154 and 250 retain the final and pre-rename checks. The lock introduces no additional input to this decision. |
| `internal/host/bootstrap.go:const tmpfilesConf` | APPROVE | Lines 141-147 change the explanatory comment only. The emitted root-owned 0750 directory declaration is unchanged. The comment now agrees with `carlos-image.socket:35`. A,C,G,J4 disposition preserved. |

## Cleanup boundary

`internal/host/imageensure.go:181-183,228-260` holds the directory lock through cleanup and installation, including deferred removal of `.next`. The writer's deferred cleanup runs before the deferred unlock.

`internal/safefile/reap_linux.go:40-93,157-219` retains direct-child enumeration, constrained descriptor opens, ownership, mode, regular-file, link-count and inode-identity checks. Passing zero removes the ten-minute waiting period while preserving those checks.

The new lock therefore covers the filesystem operations that previously required an age-based precaution. It introduces no new tenant-selected or agent-selected path into root's work.

The corrected fetch claim agrees with `internal/release/fetch.go:24-44`. The accepted maximum is 64 MiB, with one additional byte read to detect an oversized object.

## Envelopes

| Envelope | Verdict | Evidence and reason |
|---|---|---|
| `internal/host` | APPROVE | `flock_unix.go:18-38`, `imageensure.go:46-97,136-194,215-280` and `bootstrap.go:141-147` account for the changed production behaviour. The new directory open is declared, and the existing ownership, group, currentness and digest checks remain effective. The Windows implementation at `flock_windows.go:23-31` refuses the operation. |
| `internal/host/units` | APPROVE | The unit files are unchanged since the previous approval. The revised installer basis accurately describes the behaviour reached through `carlos-image-ensure.service:26-41`. No additional executable, environment, writable path or service authority is introduced. |

## Record-write layer

| Entry | Verdict | Evidence and reason |
|---|---|---|
| `internal/host/bootstrap.go:const tmpfilesConf` | APPROVE | `internal/provision/edge_image_resize_2_census_test.go:27` updates only the digest for the comment change. It matches the overlay's new fingerprint. The constant's emitted contents, classification and kinds are unchanged. |
| Inventory composition | APPROVE | `edge_image_resize_2_census_test.go:23-42` retains `importConfigEnvWriteCensusInventory` as its base, the three existing re-pins and the single nonrecord artifact write. The directory lock and cleanup changes introduce no record field or record writer. |

## Remaining approvals and seal

All remaining unit, envelope and record-write approvals from round 3 stand at this tip. The overlay contains 29 units, including five new accepted-legacy dispositions, and eight envelopes.

`internal/provision/testdata/plan14-root-reads-chain.tsv:428-430` preserves `import-config-env` and `outcome-loops`, followed by the regenerated overlay. The card and chain agree on the new seal.

`191ce90169320601319641d97057ba8138867e35c0e0719dd870304ce0ca33ab`

This is a source-review approval. Seal regeneration and executable census verification remain with CI.

CENSUS APPROVED

# Review brief: store versioning (spec and branch), round 1 of 3

Repo carlos/platform, branch `store-versioning`, code tip
`c953103e49795730d39c0a0a891b54b567db3e9e` (this brief is committed after it
and changes no code).
Under review: `docs/superpowers/specs/2026-11-22-store-versioning-design.md`
and the diff `74aeb271c..c953103e4` (the branch's base; `origin/main` has
moved on since and is not part of this review), which builds it. The census card for the same diff is
`docs/superpowers/notes/census-proposal-store-versioning.md`; give a verdict
on every unit and envelope it names, as AGENTS.md "The census" asks.
Authorities: the store code on `main` (`internal/objstore`,
`internal/console/apistore*.go`, `internal/console/mediastore.go`,
`internal/console/instanceprivatestore.go`), the media conversion spec
`docs/superpowers/specs/2026-11-16-video-conversion-design.md` (§5.2, §5.6,
§11 A3/A4) and the private storage spec
`docs/superpowers/specs/2026-09-22-instance-private-storage-design.md`. Do
not review against unmerged branches; if this work needs one, say so as a
P1 and stop.

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code.

## Fixed: do not re-argue

- Paul, 2026-11-22 (carlos/platform #1372): the platform builds opt-in
  store versioning itself, for Slopbox. Report only mechanisms that fail to
  honour that.
- Settled in the spec, not for re-arguing unless a mechanism fails them:
  AWS S3 only (decision 8); versioned stores refuse media conversion and
  browser uploads (decision 7); restore copies and never deletes (decision
  6); 30 days default and floor, never lowered (§5.2).

## What to check

1. **The history property** (spec §4.1, fault family "the store credential
   cannot destroy history"). Is there any route by which a principal holding
   the store user's policy (`objstore.storePolicyJSON`, inside the boundary
   in `infra/modules/region-host/main.tf` `store_boundary_statements`) can
   make a noncurrent version unrecoverable before `keep_days`, or change the
   bucket's versioning, lifecycle or policy? Check the table's completeness,
   not just its rows. Does `TestVersionedContractMinio` and its CI fixture
   (`.amadan/ci.d/30-minio-contract`) test what the spec says it does?
2. **The console role's new grant** (`host_store_versioning`, §8.2). Is it
   exactly the calls the code makes (`internal/objstore/aws_versioning.go`,
   `internal/console/economicspass.go` `sizeVersionedStore`)? Can it reach
   the deployment, data, staging or fleet buckets? `s3:GetObjectVersion` and
   `s3:PutObject` on tenant objects are new for this role: is the
   justification sound and the scope minimal?
3. **Grant ordering** (§6.1). Is a new versioned store's bucket versioned
   before any key is minted or delivered, on every path that grants: the
   provision and grant doors, instance private storage, seeded creates?
   Does a re-walk converge a block added later? Does a non-Versioner
   backend refuse before anything is created?
4. **Teardown** (§6.2, production storage and termination). Does a
   versioned store's teardown remove every version and delete marker, keep
   the record intact on every failure, and leave an unversioned store's
   teardown byte for byte as before? Can `EmptyVersions` loop without end
   or skip entries?
5. **The setter door** (`handleAPIStoreVersioningSet`). Person only? Every
   refusal before any write? Can `keep_days` be lowered by any sequence of
   calls (on, off, create, the manifest)? Lock order against
   `handleAPIStoreUploadsSet` and the grant walk.
6. **Restore** (`handleAPIStoreRestore`, `RestoreVersion`). Can it destroy
   or hide any version? Does a restored object carry a scan verdict it was
   never given? Is the CopySource encoding right for every key S3 accepts?
7. **Media conversion** (§7). Can a versioned store reach conversion or
   browser uploads by any order of events, including a verification
   recorded before the block?
8. **Billing** (§6.5). Are noncurrent versions counted exactly once, and
   does a sizing failure mark the store unswept rather than undercount it?
9. **Wire shapes** (AGENTS.md "Wire-shape changes are additive"): the
   record's `versioning` block, `objstore.Deployment.Versioning`, the
   manifest's `store_versioning`, the store reply, the enable door's body.
   Anything an older reader or writer breaks or drops?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

In round 3, a NOT READY also says whether the P1s share one cause, and
whether refusing the case up front or cutting the feature would remove
them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.

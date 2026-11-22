# Astra review, store versioning, round 1

Reviewer: Astra (`gpt-6-astra`, reasoning effort high, `codex exec -s read-only`), from outside the author's model family (Claude Opus 5.5). Reviewed `74aeb271c..c953103e4` with `docs/superpowers/reviews/CODEX-REVIEW-BRIEF-store-versioning.md`.

**Verdict: NOT READY.** It found 3 P1s and 3 P2s and approved every census unit and envelope.

## What was done about each finding

1. **P1, suspension and restore can destroy history** (family: existing history survives suspension and restore). Fixed by cutting the feature that produced it, stopping rule 2's second option, rather than guarding suspension.
   - There is no `off`. The setter refuses `enabled: false` (`versioning_permanent`).
   - The walks refuse a block that says false (`objstore.ErrVersioningPermanent`).
   - `EnsureVersioning` only ever sets Enabled.
   - Restore refuses unless the bucket reads Enabled (`not_enabled`).
   - The in-memory fake now writes `null` versions as S3 does, replacing them in an unversioned or Suspended bucket. `TestMemSuspendedWriteReplacesTheNullVersion` pins the behaviour that made the cut necessary.
   - Tests: `TestVersioningOnProvisionedStoreAndNoOff`, `TestVersioningOffNeverOnWritesNothing`, the `not_enabled` case in `TestVersionsAndRestore`, and `TestConvergeVersioningInTouchesOnlyTheBucket`'s refusal of an off block.
2. **P1, a writer can push old versions past the only recovery interface** (family: retained versions stay recoverable).
   - `ListVersions` pages (`after`/`next`, `--after`).
   - Restore looks the version up by its id with `StatVersion` (a HEAD naming the version, plus a one-entry listing for "current"), however deep it is. No new IAM is needed: `s3:GetObjectVersion` and `s3:ListBucketVersions` were already in the grant.
   - Tests: `TestRestoreReachesAVersionPastThePage`, `TestMemStatVersionAndPaging`, `TestStatVersion`, and the paging in `TestListVersionsOneKeyNewestFirst`.
3. **P1, an older console silently ignores requested versioning** (family: requested protection is acknowledged before provisioning).
   - `store create --versioning` refuses, before provisioning, an answer without an enabled versioning block.
   - `instances enable --store-versioning` refuses an answer whose `store_versioning` is not true.
   - Tests: `TestStoreCreateVersionedRefusesAnOlderConsole` and `TestInstancesEnableRefusesAnOlderConsole`.
4. **P2, a negative `--keep-days` selects an unversioned create.** Fixed. Versioning is now a separate bool, and `--keep-days` is checked (30 to 365) before any request, for both create and `versioning on`. Test: `TestStoreCreateRefusesBadKeepDaysLocally`.
5. **P2, re-create could lower retention.** Fixed. The create door uses the setter's rule (`nextKeepDays`): omitted keeps the record's retention, lower is refused. Test: `TestStoreCreateNeverLowersRetention`.
6. **P2, the create door bypassed the person-only rule.** Fixed. Create with a versioning block refuses a non-person principal (`person_only`, 403); an ordinary create is unchanged. Test: `TestStoreCreateVersioningIsPersonOnly`.

## Census verdicts (round 1)

All approved:
- `infra/modules/region-host/main.tf:external`
- `infra/modules/region-host/variables.tf:external`
- the new `infra/modules/region-host/tests/store_versioning.tftest.hcl:external`
- envelopes `.`, `infra/modules/region-host`, `infra/modules/region-host/tests`, `internal/objstore` and `internal/provision`

The fixes re-pin the same envelopes. `variables.tf` changes only its description text (copy review). The census check of the fix diff is round 2's.

## Reply, whole

Reviewed `74aeb271c..c953103e4`, the named specs, and the census card. Found **3 P1s and 3 P2s**. No files were modified and no test suites were run. `git diff --check` passed.

1. **P1 — Suspension can destroy retained history; restore can also overwrite a version.**  
   **Spec:** decisions 3/6, §§4.1 and 6.4. **Fault family:** existing history survives suspension and restore.

   [aws_versioning.go:170](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/internal/objstore/aws_versioning.go:170) suspends the bucket without checking for `null` versions. A concrete failure is: write object A before enabling versioning; enable; overwrite with B, making A’s `null` version noncurrent; suspend; overwrite again. S3 permanently replaces A before its retention expires. The unconditional `DeleteObjectVersion` deny cannot prevent this `PutObject` route. [AWS documents this behavior](https://docs.aws.amazon.com/AmazonS3/latest/userguide/AddingObjectstoVersionSuspendedBuckets.html).

   Separately, `versionedStore` accepts a suspended record (`internal/console/apistoreversioning.go:367`), and restore calls `CopyObject` without checking the bucket is Enabled (`internal/objstore/aws_versioning.go:269`). Restoring an older numbered version over a current `null` version destroys the latter.

   **Fix:** gate suspension on preserving existing `null` history, and refuse restore unless actual bucket versioning is Enabled. Add both transition cases to the server contract tests. The fake currently conceals this: `memversioning.go:64` and `:182` allocate fresh version IDs even while suspended.

2. **P1 — A credential can push recoverable history beyond the only recovery interface.**  
   **Spec:** §§4.1 and 6.4. **Fault family:** retained versions remain recoverable through the CLI/API.

   [apistoreversioning.go:483](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/internal/console/apistoreversioning.go:483) searches only `MaxListedVersions`—100—and returns `no_version` when the requested ID is outside that result. `internal/objstore/aws_versioning.go:236` and `:243` enforce that cap; the listing response offers no continuation.

   A stolen credential can overwrite or delete a key 100 times. The original bytes remain in S3, but the owner cannot list or restore them through CARLOS—even with the original version ID already known.

   **Fix:** make listing paginated and resolve a requested restore version independently of the display limit, either through exact-version inspection or a bounded, resumable search.

3. **P1 — An older console silently ignores requested versioning, and the new CLI proceeds successfully.**  
   **Spec:** §§6.1, 6.3 and 10.2; review check 9. **Fault family:** requested storage protection must be acknowledged before provisioning.

   [store.go:248](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/store.go:248) sends the new body, but checks only the environment before issuing provision at line 265. It never requires an enabled versioning block in the response.

   At the reviewed base, `internal/console/apistore.go:389` accepts only `env_prefix`; its permissive JSON decoder ignores `versioning`. Thus a new CLI against that console creates and provisions an **unversioned** store successfully. The instance-policy path has the same problem: `apimode.go:3582` accepts a response lacking `store_versioning`, and `instances_cli.go:132` reports success.

   **Fix:** require affirmative response fields matching the requested protection before provisioning or reporting enable success. Refuse with an upgrade instruction when the server lacks support. Cover both paths with older-console response fixtures.

4. **P2 — Negative `--keep-days` silently selects an unversioned create.**  
   **Spec:** §§5.2 and 10.1. **Fault family:** invalid retention must not remove requested protection.

   [store.go:194](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/store.go:194) passes the supplied integer into a helper where every negative value means unversioned (`store.go:248–251`). Consequently, `store create --versioning --keep-days=-1` sends the ordinary create request instead of reaching the server’s retention validation.

   **Fix:** validate supplied retention before any request and represent “versioning not requested” separately from the numeric value.

5. **P2 — Re-create can lower retention after a declared store is switched off.**  
   **Spec:** §5.2; review check 5. **Fault family:** `keep_days` never decreases.

   [apistore.go:505](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/internal/console/apistore.go:505) replaces the entire block whenever `!v.Enabled`, regardless of its existing retention.

   Before provisioning: create with 90 days; turn versioning off; POST create with `"versioning": {}`. The stored retention becomes 30 days. No existing bucket history is lost in this sequence, but the promised monotonic setting is violated.

   **Fix:** share the setter’s retention validation with create; omission preserves existing retention, and explicit decreases are refused.

6. **P2 — The create door bypasses the person-only versioning rule.**  
   **Spec:** decision 5. **Fault family:** only a person may choose versioning policy.

   The create route admits Admin service credentials at `internal/console/routedecls.go:1071`. [apistore.go:407](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/internal/console/apistore.go:407) checks deployment support but adds no person check before recording versioning at line 506.

   An Admin service credential can therefore enable versioning on a new or declared-only store, including reversing a person’s disabled declaration.

   **Fix:** require a person when create requests a versioning block, preserving ordinary create authorization. Add a service-credential test for this second entry point.

The remaining checks found no additional blocking issue: IAM grants use the dedicated-prefix exclusions; grants converge before minting; teardown preserves the record on backend failure; media checks reject the versioning block before trusting verification; and sizing follows both pagination markers and marks API failures unswept. CopySource encoding and scan-tag replacement match the stated design. The MinIO fixture exercises the specified denial requests and requires a PASS line, but does not cover the transition failure in finding 1.

NOT READY

Census verdicts below are limited to the recorded root-read dispositions. The findings above remain branch merge blockers.

| Census unit or envelope | Verdict | Basis and inspected source |
|---|---|---|
| `infra/modules/region-host/main.tf:external` | **approve** | Switched grant, dedicated resource prefixes and deployment/data/staging/fleet exclusions; store boundary unchanged. [main.tf:1149](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/infra/modules/region-host/main.tf:1149), `:1182`, `:829`. |
| `infra/modules/region-host/variables.tf:external` | **approve** | Operator input, default false; no box runtime read. [variables.tf:309](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/infra/modules/region-host/variables.tf:309). |
| `infra/modules/region-host/tests/store_versioning.tftest.hcl:external` — new disposition | **approve** | `legacy / accepted-legacy` fits a mock-provider, plan-time test; no runtime authority. [store_versioning.tftest.hcl:7](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/infra/modules/region-host/tests/store_versioning.tftest.hcl:7), `:44`, `:56`, `:141`. |
| `.` envelope | **approve** | CLI/API changes add no root filesystem input or execution path. [store_versioning.go:119](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/store_versioning.go:119), `:221`; `apimode.go:3573`. Findings 3–4 require functional fixes. |
| `infra/modules/region-host` envelope | **approve** | Same operator-only IAM changes and exclusions as the two approved units. [main.tf:1182](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/infra/modules/region-host/main.tf:1182). |
| `infra/modules/region-host/tests` envelope | **approve** | New file contains mock planning assertions only. [store_versioning.tftest.hcl:29](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/infra/modules/region-host/tests/store_versioning.tftest.hcl:29). |
| `internal/objstore` envelope | **approve** | Existing name/ownership checks remain; bounded AWS client reused; policy adds denies; no new root filesystem input. [aws.go:94](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/internal/objstore/aws.go:94), `walk.go:269`, `:292`, `:727`. Finding 1 requires storage-behavior fixes. |
| `internal/provision` envelope | **approve** | Additive manifest field; census updates retain existing classifications. [provision.go:403](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/internal/provision/provision.go:403), [store_versioning_census_test.go:17](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/internal/provision/store_versioning_census_test.go:17). |

---

# Round 2

Reviewer: Astra (`gpt-6-astra`, effort high, `codex exec -s read-only`). Brief: `CODEX-REVIEW-BRIEF-store-versioning-R2.md`. Reviewed the fixes `c953103e4..1858cf224` and the whole branch `74aeb271c..1858cf224`.

**Verdict: NOT READY.** One P1 and four P2s. Round 1's findings: five resolved, and one P1 partly resolved and carried forward. It approved every census unit, envelope and record-write declaration.

## Stopping rule 2 applies

The P1 ("valid S3 keys can still make retained versions unrecoverable": the version listings do not request `EncodingType: url`, so a key containing a control character fails to decode) is in round 1's fault family, **retained versions remain recoverable through the CLI/API**, two rounds running. Per AGENTS.md, no third fix is written in that family. **The choice goes to Paul:**

1. **Refuse the case up front.** Refuse keys that are not printable UTF-8 at the API. This does not cover a key the app's own credential writes straight to S3, which can still poison a listing under the same prefix, so it is incomplete.
2. **Cut the feature.** Drop `carlos store versions` and restore-by-listing. This loses the recovery path the ask requires.
3. **State the invariant and enforce it in one place, with a guard test** (Astra's recommendation, and mine). Every `ListObjectVersions` call in the branch goes through one helper that sets `EncodingType: url` and URL-decodes every returned key and marker exactly once. The calls are the listing, `StatVersion`'s current lookup, `EmptyVersions` and the sizing sweep. A guard test fails on any other `ListObjectVersions` call site, and an SDK-level XML fixture holds control characters, literal `%` escapes and `+`.

## The four P2s: fixed

These are in other families, so they are fixed without reopening the review.

1. **The next-page line lost the target and did not quote the key.** It now reads "more: run the same command with --after <cursor>", with the cursor shell-quoted (`shellQuote`, `TestShellQuote`).
2. **Retention was validated after session resolution, and an explicit 0 slipped through.** `--keep-days` is now checked straight after flag parsing, for both `store create` and `store versioning on`, and an explicit value (0 included) must be 30 to 365. `TestKeepDaysRefusedBeforeAnySession` runs the built binary with no login.
3. **`versioning.permanent` promised indefinite retention.** Reworded as Astra suggested.
4. **`cli.versioning.old_console` pointed at the wrong recovery.** It now says to run the original command again.

Round 2's copy table is applied in full: `versioning.permanent`, `versioning.person_only`, `restore.not_enabled`, `restore.no_version`, `restore.failed`, `cli.versioning.old_console`, `cli.versions.more`, and the two `docs/site/cli.md` sentences.

## Reply, whole

- **R1 P1, suspension/restore destroys history — resolved.** Suspension is removed; restore requires actual bucket status Enabled (`internal/objstore/aws_versioning.go:173`, `internal/console/apistoreversioning.go:511`).
- **R1 P1, retained versions become unreachable — partly resolved, P1 carried forward.** Pagination and direct lookup remove the 100-version limit, but XML-invalid keys still break recovery; finding 1 below (`internal/objstore/aws_versioning.go:213`, `:270`).
- **R1 P1, older consoles silently ignore versioning — resolved.** Create checks the response before provisioning; instances enable refuses missing acknowledgement (`store.go:265`, `instances_cli.go:128`).
- **R1 P2, negative retention selects an unversioned create — resolved.** Versioning has a separate boolean, and negative values are refused (`store.go:196`, `:247`).
- **R1 P2, re-create lowers retention — resolved.** Create and setter share `nextKeepDays`, preserving omitted retention and refusing decreases (`internal/console/apistore.go:510`, `internal/console/apistoreversioning.go:142`).
- **R1 P2, create bypasses person-only policy — resolved.** A versioning request requires `PrincipalUser` before writing (`internal/console/apistore.go:414`).

Reviewed `c953103e4..1858cf224` and `74aeb271c..1858cf224`, the named specifications, census material and copy. **One P1 and four P2s remain.** No files, index or branches changed; no tests were run.

1. **P1 — Valid S3 keys can still make retained versions unrecoverable.**  
   **Section:** §6.4, listing and restore. **Fault family:** retained versions remain recoverable through CLI/API.

   [aws_versioning.go:213](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/internal/objstore/aws_versioning.go:213) omits `EncodingType: url`. The new current-version lookup does likewise at line 270. The API accepts control characters other than NUL (`internal/console/apistoreversioning.go:393`), while the installed SDK decodes the response as XML without automatically requesting URL encoding. AWS explicitly documents that some valid object-key characters cannot be parsed in these responses without encoding. [AWS ListObjectVersions documentation](https://docs.aws.amazon.com/AmazonS3/latest/API/API_ListObjectVersions.html).

   **Failure:** an object named `blobs/\u0001` can have retained versions, but listing fails to decode. Even with its old version ID known, restore fails at the current-version listing after HEAD succeeds. A writer can also poison an ordinary key’s listing by adding a longer key containing such a character under the requested prefix. Exact-key filtering happens after decoding, too late to help. The same omission affects teardown and sizing (`aws_versioning.go:368`, `economicspass.go:1256`).

   **Fix:** centralize version-list transport handling: request URL encoding and decode returned keys and key markers exactly once before comparisons or reuse. Cover listing, direct restore lookup, sizing and teardown with an actual SDK response fixture containing control characters, literal percent escapes and `+`; the existing typed stubs bypass XML decoding.

2. **P2 — The next-page instruction loses the selected store and mishandles keys.**  
   **Section:** §10.1, CLI pagination. **Fault family:** pagination preserves the original target and key.

   [store_versioning.go:376](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/store_versioning.go:376) prints only `--key` and `--after`, interpolated without shell quoting. It discards console, account, app and environment.

   **Failure:** after listing an instance’s private store, following the suggested command selects the app’s default store or fails target resolution. A key containing spaces is split; shell metacharacters can be interpreted when the instruction is pasted.

   **Fix:** either render the complete original target with safely quoted arguments, or print “run the same command with `--after …`”, quoting the cursor appropriately. Check a nondefault environment and a key containing spaces/metacharacters.

3. **P2 — Retention validation still happens after requests, and explicit zero bypasses the stated range.**  
   **Section:** §10.5, local validation. **Fault family:** invalid retention is rejected before target discovery or mutation.

   [store.go:190](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/store.go:190) resolves the session/account/app before reaching validation at line 247. The versioning command follows the same order (`store_versioning.go:249`, `:282`). Default resolution can call `listAccounts` (`apimode.go:579`, `:667`).

   **Failure:** with no saved default, `--keep-days=-1` contacts the console and can fail authentication or account selection before reporting the invalid flag. Explicit `--keep-days=0` is accepted as omission despite the advertised 30–365 range.

   **Fix:** validate immediately after flag parsing, before session/default resolution. Distinguish an omitted flag from explicit zero. Exercise the command entry points; the current helper-level test does not cover this ordering.

4. **P2 — The permanent-versioning refusal promises indefinite retention.**  
   **Section:** `versioning.permanent`. **Fault family:** retention copy matches actual expiry.

   [store_versioning_copy.go:17](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/internal/console/store_versioning_copy.go:17) says old versions remain until the store is destroyed. The lifecycle rule expires them after `keep_days` (`internal/objstore/aws_versioning.go:69`).

   **Failure:** a reader can reasonably conclude that old versions survive beyond their configured retention period.

   **Fix:** distinguish permanent versioning from finite retention; replacement below.

5. **P2 — The older-console recovery instruction does not finish provisioning.**  
   **Section:** `cli.versioning.old_console`. **Fault family:** recovery instructions complete the interrupted operation.

   [store_versioning.go:53](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/store_versioning.go:53) instructs the user to upgrade and run `store versioning on`. For a declaration without a bucket, that command records the setting and returns pending; it does not provision (`internal/console/apistoreversioning.go:180`, `:349`).

   **Failure:** a user follows the instruction after a rejected create and still has no usable store.

   **Fix:** instruct them to repeat the original create command after upgrading. That preserves its target and retention flags and resumes provisioning.

Finding 1 repeats round 1’s retained-version recovery invariant. **Stopping rule 2 applies:** choose an upfront refusal, cut the affected feature, or enforce the invariant centrally with a guard test before another fix cycle. I recommend the centralized encoded-listing boundary described above.

The other checks found no additional blocker: the production adapter only enables versioning; grants converge before minting; media eligibility rejects the block before trusting prior verification; teardown retains the record on backend failure; sizing failures mark stores unswept; and the IAM grant remains bounded by the dedicated-prefix exclusions.

Static digest checks matched the three external census units, four non-root envelopes, and both record-write declarations. `git diff --check` reported only six Markdown hard-break trailing spaces in the archived round 1 findings.

NOT READY

Census verdicts apply to the recorded authority and dispositions at `1858cf224`, independently of the functional blockers above.

| Unit or envelope | Verdict | Evidence and basis |
|---|---|---|
| `infra/modules/region-host/main.tf:external` | Approve | Switched policy, scoped resources and all four prefix restrictions; boundary unchanged. `main.tf:1149`, `:1165`, `:1182`. External digest matches. |
| `infra/modules/region-host/variables.tf:external` | Approve | Default-false operator input; no runtime read. `variables.tf:309`. External digest matches. |
| `infra/modules/region-host/tests/store_versioning.tftest.hcl:external` | Approve | `legacy / accepted-legacy` remains appropriate for mock-provider planning assertions. `store_versioning.tftest.hcl:7`, `:44`, `:56`, `:141`. Digest matches. |
| `.` envelope | Approve | CLI response checks and pagination add no root filesystem or execution authority. `store.go:246`, `store_versioning.go:125`, `instances_cli.go:128`. Functional fixes remain required. |
| `infra/modules/region-host` envelope | Approve | Operator-controlled IAM change with dedicated-prefix exclusions. `main.tf:1182`, `variables.tf:309`. Envelope matches. |
| `infra/modules/region-host/tests` envelope | Approve | Mock planning tests only. `store_versioning.tftest.hcl:29`, `:106`. Envelope matches. |
| `internal/objstore` envelope | Approve | Existing name/ownership checks remain; convergence rejects suspension; no new root filesystem input. `walk.go:269`, `:292`, `:727`; `versioning.go:151`, `:176`. Envelope matches; finding 1 remains a functional blocker. |
| `internal/provision` envelope | Approve | Additive manifest policy field; census classifications preserved. `provision.go:403`, `store_versioning_census_test.go:19`. Envelope matches. |
| Record-write `routeDecls` | Approve | Four routes, person-only setter, existing instance/sidecar classification unchanged. `routedecls.go:1088`; `store_versioning_census_test.go:22`. Recomputed digest matches `7cddf423…`. |
| Record-write `linkedPolicies` | Approve | All four routes remain `linkedRefuse`; classification unchanged. `linkedpolicy.go:274`; `store_versioning_census_test.go:23`. Recomputed digest matches `864a5e59…`. |

Copy replacements below preserve formatting arguments unless noted. “Keep” means no replacement.

| Key | Keep/change | New text | Why |
|---|---|---|---|
| `versioning.permanent` | Change | `versioning can't be turned off once it is on; old versions still expire after the store's retention period` | Corrects finding 4. |
| `versioning.person_only` | Change | `sign in as a person to turn versioning on; a service credential can't do it` | Gives the next action. |
| `versioning.lifecycle_in_use` | Keep | — | Names the responsible operator and retry action. |
| `restore.not_enabled` | Change | `versioning isn't enabled on this store's bucket; run carlos store versioning on for this store, then try again` | Covers an externally suspended bucket as well as initial setup. |
| `restore.no_version` | Change | `object %s has no version %s; list its versions with carlos store versions` | Lowercase-first and actionable. |
| `restore.failed` | Change | `object %s may not have been restored; check its current version with carlos store versions before trying again` | Preserves uncertainty and avoids implying an unconditional retry. |
| `cli.versioning.bad_keep_days` | Keep | — | Clear range; implementation must reject explicit zero. |
| `cli.versioning.old_console` | Change | `this console is older than store versioning, so this command stopped before provisioning. Ask your deployment operator to upgrade it, then run this command again` | Corrects finding 5 and preserves the original arguments. |
| `cli.instances.old_console` | Keep | — | Clear refusal and upgrade/retry instruction. |
| `cli.versioning.flag_after` | Keep | — | Explains the cursor’s source and purpose. |
| `cli.versions.more` | Change | `more: run the same command with --after %s` | Preserves target and key; pass the safely quoted cursor as the sole argument. |
| `docs.cli.store_versioning` | Keep | — | Correctly distinguishes permanent enablement from bounded retention. |
| `docs.cli.store_versions` | Change | Replace the final paragraph with: “`deleted` marks a delete. It holds no bytes. When there are more versions, the last line gives the `--after` value for the next page. Run the same command with that value.” | Matches the corrected paging instruction. |
| `docs.cli.store_restore` | Change | Replace the final sentence with: “It also refuses a store whose bucket doesn't currently have versioning enabled, and a store that blocks uploads because its plan's storage is full.” | Avoids describing every non-Enabled bucket as never enabled. |

---

# Round 3

**Paul's ruling on round 2's P1, 2026-11-22: option 3.** It was relayed from the Slopbox session and recorded on #1380. Built in `1ae9761bb`: `objstore.ListObjectVersionsPage` is the one listing helper, with a call-site guard and an SDK-level XML fixture.

Reviewer: Astra (`gpt-6-astra`, effort high, `codex exec -s read-only`). Brief: `CODEX-REVIEW-BRIEF-store-versioning-R3.md`. Reviewed `8a67586ff..1ae9761bb` and the whole branch `74aeb271c..1ae9761bb`.

**Verdict: READY AFTER FIXES.** No P1, one P2. Round 2's P1 and all four P2s are resolved, and every census unit and envelope is approved.

## The P2: fixed without reopening (stopping rule 1)

**The guard missed some call shapes:** method values, method expressions, package-level initializers, and the SDK's raw version paginator. `listingBypasses` now walks whole files and flags any `ListObjectVersions` reference outside the helper's own body, plus any `NewListObjectVersionsPaginator`. `TestListingGuardCatchesEveryShape` holds a negative fixture for each shape, and positive fixtures for the helper and for interface declarations. The change is test-only.

## Reply, whole

- **R2 P1, XML-invalid keys break recovery — resolved.** All four production listing paths use the encoded-listing helper. [versionlist.go:39](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/internal/objstore/versionlist.go:39)
- **R2 P2, pagination loses target/key — resolved.** The instruction preserves the original command and quotes the cursor. [store_versioning.go:391](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/store_versioning.go:391)
- **R2 P2, retention validation ordering/zero — resolved.** Explicit values are checked before session resolution. [store.go:188](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/store.go:188), [store_versioning.go:253](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/store_versioning.go:253)
- **R2 P2, indefinite-retention wording — resolved.** Copy now states that old versions expire. [store_versioning_copy.go:17](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/internal/console/store_versioning_copy.go:17)
- **R2 P2, older-console recovery instruction — resolved.** It directs the user to repeat the original create command. [store_versioning.go:53](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/store_versioning.go:53)

Reviewed both specified diffs through `1ae9761bb`. **No P1; one P2.** No files, index or branches changed; no tests run. The round 3 diff passes `git diff --check`.

1. **P2 — The guard does not catch every alternative listing call shape.**

   **Section:** §6.6, enforcing Paul’s centralized-listing ruling.  
   **Fault family:** every store version listing crosses the encoded-listing boundary.

   **Evidence:** [versionlist_test.go:333](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/internal/objstore/versionlist_test.go:333) visits only function declarations; [line 339](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/internal/objstore/versionlist_test.go:339) checks only calls whose immediate function is a selector named `ListObjectVersions`.

   **Failure scenario:** `list := api.ListObjectVersions; list(ctx, in)` passes this guard. So does an immediately invoked package-level initializer. `awss3.NewListObjectVersionsPaginator(api, in).NextPage(ctx)` also bypasses it: the SDK performs the raw listing internally. A future store caller can therefore reintroduce the original failure while this required guard remains green. Current production callers do use the helper, making this an enforcement gap rather than a current runtime blocker.

   **Fix:** inspect complete files, reject method references outside the helper—including method values/expressions—and reject direct SDK version-paginator construction. Add negative fixtures for these shapes and a positive fixture for the helper.

The helper’s decoding, raw-response fallback and decode-error handling are sound by inspection. Version-specific URL deletion remains within the existing object grant; AWS documents its `s3:DeleteObjectVersion` permission. [AWS DeleteObject](https://docs.aws.amazon.com/AmazonS3/latest/API/API_DeleteObject.html)

Apply the P2 without reopening review, under the stopping rule.

READY AFTER FIXES

Census verdicts apply to `1ae9761bb`, independently of the guard finding. The three external-unit hashes and four non-root envelope hashes match.

| Unit or envelope | Verdict | Evidence and basis |
|---|---|---|
| `infra/modules/region-host/main.tf:external` | APPROVE | Switched, scoped grant; dedicated-prefix exclusions; boundary unchanged. [main.tf:1149](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/infra/modules/region-host/main.tf:1149) |
| `infra/modules/region-host/variables.tf:external` | APPROVE | Default-false operator input; no runtime read. [variables.tf:309](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/infra/modules/region-host/variables.tf:309) |
| `infra/modules/region-host/tests/store_versioning.tftest.hcl:external` | APPROVE | Mock-provider planning tests; `legacy / accepted-legacy` disposition appropriate. [store_versioning.tftest.hcl:7](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/infra/modules/region-host/tests/store_versioning.tftest.hcl:7) |
| `.` envelope | APPROVE | CLI validation, response checks and presentation add no root filesystem or execution authority. [store_versioning.go:236](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/store_versioning.go:236) |
| `infra/modules/region-host` envelope | APPROVE | Operator-controlled IAM scope retains all four prefix restrictions. [main.tf:1182](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/infra/modules/region-host/main.tf:1182) |
| `infra/modules/region-host/tests` envelope | APPROVE | Mock grant, boundary and refusal assertions only. [store_versioning.tftest.hcl:56](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/infra/modules/region-host/tests/store_versioning.tftest.hcl:56) |
| `internal/objstore` envelope | APPROVE | Ownership checks preserved; URL deletion names the listed version in the same authorized bucket; no new root filesystem input. [walk.go:727](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/internal/objstore/walk.go:727), [versionlist.go:103](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/internal/objstore/versionlist.go:103) |
| `internal/provision` envelope | APPROVE | Additive manifest field; record-write classifications preserved. [provision.go:403](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/internal/provision/provision.go:403), [store_versioning_census_test.go:19](/Users/paulcampbell/amadan.net/carlos/platform/.claude/worktrees/store-versioning/internal/provision/store_versioning_census_test.go:19) |
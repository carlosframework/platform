# Review brief: post-quantum secrets envelope (CSB3) spec, round 4 (final, by Paul's go)

Repo carlos/platform, branch `pq-secrets-envelope`, commit ee8af3ce0aa79d39787e6962dd6d294c3e55079d (the spec as committed there).
Under review: `docs/superpowers/specs/2026-12-06-pq-secrets-envelope-design.md`.
Authorities: `docs/superpowers/specs/2026-10-29-fleet-secrets-key-design.md` and the code on this branch (forked from main 7e3aa9f8f). `docs/superpowers/notes/2026-11-29-secret-envelope-v1-sunset.md` for the v1 sunset. Do not review against unmerged branches; if this work needs one, say so as a P1 and stop.

You are an independent reviewer. Read the document, then the code it names, and check every claim against that code. The Go toolchain is 1.26.10; its `crypto/hpke` (with `MLKEM1024P384`, `MLKEM768P256`, `HKDFSHA384`, `NewSender`/`NewRecipient`) and `testing/cryptotest.SetGlobalRandom` are the APIs the spec relies on; check them in the toolchain source under `~/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.10.linux-amd64/src`.

## Fixed: do not re-argue

- The goal: move stored sealed secrets off ECDH P-256 to a hybrid post-quantum KEM now, on Go 1.26. Paul approved that direction on 2026-12-06 (discussion #1735). The suite choice (§4.1 and §11 q1) is open for Paul; report only if a suite is unsafe or does not work with the toolchain.
- Keymail (`keymail1`), signatures and TLS are out of scope (§8).
- Paul's rulings in the spec's §11 (2026-12-06): the suite (MLKEM1024-P384 + HKDF-SHA384 + AES-256-GCM, on Fable and Astra advice in `SUITE-GUIDANCE-pq-secrets-envelope.md`), rotating our own secret values, Keymail as separate work. Report only mechanisms that fail to honour them.
- Paul's stopping-rule-2 ruling (#1742, spec §11.4): platform boxes only; owner and managed fleets are a follow-up spec. Fleet findings are out of scope for this round unless the platform design breaks fleets that stay on CSB2 (e.g. a platform change that makes a fleet box unable to open its CSB2 config).
- Paul's go for revision 4 and this final round (#1742, spec §11.5): activation is a quiesced operator window and dormant escrow is report-only, both taken from round 3's own recommendations. A bounded write drain replaces strict serialization (spec §10).
- The cuts recorded in the spec's §10 (no key retirement, no DBR2, no v1 conversion, stale direct-mode CLI bounded rather than blocked). Raise one only if the cut leaves this design unsafe or unworkable, with new evidence; disagreement with the trade-off alone is not a finding.

## What to check

1. **Inventory completeness (§1).** Is there any other public-key encryption or key agreement for confidentiality that the table misses, or a place that opens or parses `CSB2` (hard-coded prefix, length checks, `EnvelopeBound`, `KeyFingerprint`, `sealed_to`) that §4.5 does not list? A missed opener means a box that cannot read a `CSB3` envelope after the switch.
2. **Rollout ordering (§4.5-4.7, §5).** Can any writer produce `CSB3` before every reader that will see it can open it? Consider the CLI in direct-bucket mode, managed fleets, fleets whose boxes are not on the console's version report, box rollback below release R, moves between a deployment and a fleet (different keys), and accounts migrate. Is the console version gate implementable with what boxes report today?
3. **Cryptographic construction (§4.1-4.3).** Is the HPKE use correct (info vs AAD, base mode, one-shot vs context, nonce handling)? Does stripping or swapping prefixes between v1, v2 and v3 fail closed in every case? Is the KEM fingerprint domain-separated from the P-256 fingerprint everywhere `sealed_to` is compared?
4. **Re-seal (§4.8).** Can the sweep lose a concurrent write, re-seal to the wrong binding, or upgrade a v1 envelope to a binding it was never meant for (for example, a v1 var copied between apps)? Is "must not restart apps" achievable given `appconfig.Digest` (`internal/appconfig/observe.go:50`) and config receipts?
5. **Retirement (§4.9).** After the old key is removed, what still needs it: escrow restore, in-flight or staged move archives, non-current versions an operator restores, backups, `accounts migrate`? Would anything break silently rather than fail closed?
6. **DB reads `DBR2` (§4.11).** Is sending both keys safe (any downgrade an attacker who can write `request.json` or the reply objects could force)? Does an old box really ignore the unknown field?
7. **Size (§4.1, §9).** Do any limits on manifests, config writes, env vars, `request.json` or registry rows break with a ~2.3 KB envelope and a 1665-byte public key?
8. **Claims in §6.** Is anything protected that the spec says is not, or the reverse?

## Round 4 (final)

Earlier rounds: R1 (`CODEX-FINDINGS-pq-secrets-envelope-R1.md`, 12 P1), R2 (`-R2.md`, 11 P1), R3 (`-R3.md`, 8 P1, 6 P2). Paul approved this fourth round only; there is no fifth.

First give one line per P1 and P2 from round 3: resolved, partly, or not. Carry every unresolved finding forward at its current severity, then add new findings. Name each finding's fault family. Hold P1 to the brief's definition: unsafe or would not work. A gap the plan can close by confirming a fact listed in the spec's §9 is a P2 unless the design itself is wrong. A NOT READY must say whether the P1s share one cause, and whether refusing the case up front or cutting the feature would remove them.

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

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.

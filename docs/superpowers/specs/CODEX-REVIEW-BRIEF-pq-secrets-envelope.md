# Review brief: post-quantum secrets envelope (CSB3) spec, round 1 of 3

Repo carlos/platform, branch `pq-secrets-envelope`, commit 1131599362 (see `git log -1`; review the spec as committed there).
Under review: `docs/superpowers/specs/2026-12-06-pq-secrets-envelope-design.md`.
Authorities: `docs/superpowers/specs/2026-10-29-fleet-secrets-key-design.md` and the code on this branch (forked from main 7e3aa9f8f). `docs/superpowers/notes/2026-11-29-secret-envelope-v1-sunset.md` for the v1 sunset. Do not review against unmerged branches; if this work needs one, say so as a P1 and stop.

You are an independent reviewer. Read the document, then the code it names, and check every claim against that code. The Go toolchain is 1.26.10; its `crypto/hpke` (with `MLKEM1024P384`, `MLKEM768P256`, `HKDFSHA384`, `NewSender`/`NewRecipient`) and `testing/cryptotest.SetGlobalRandom` are the APIs the spec relies on; check them in the toolchain source under `~/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.10.linux-amd64/src`.

## Fixed: do not re-argue

- The goal: move stored sealed secrets off ECDH P-256 to a hybrid post-quantum KEM now, on Go 1.26. Paul approved that direction on 2026-12-06 (discussion #1735). The suite choice (§4.1 and §11 q1) is open for Paul; report only if a suite is unsafe or does not work with the toolchain.
- Keymail (`keymail1`), signatures and TLS are out of scope (§8).

## What to check

1. **Inventory completeness (§1).** Is there any other public-key encryption or key agreement for confidentiality that the table misses, or a place that opens or parses `CSB2` (hard-coded prefix, length checks, `EnvelopeBound`, `KeyFingerprint`, `sealed_to`) that §4.5 does not list? A missed opener means a box that cannot read a `CSB3` envelope after the switch.
2. **Rollout ordering (§4.5-4.7, §5).** Can any writer produce `CSB3` before every reader that will see it can open it? Consider the CLI in direct-bucket mode, managed fleets, fleets whose boxes are not on the console's version report, box rollback below release R, moves between a deployment and a fleet (different keys), and accounts migrate. Is the console version gate implementable with what boxes report today?
3. **Cryptographic construction (§4.1-4.3).** Is the HPKE use correct (info vs AAD, base mode, one-shot vs context, nonce handling)? Does stripping or swapping prefixes between v1, v2 and v3 fail closed in every case? Is the KEM fingerprint domain-separated from the P-256 fingerprint everywhere `sealed_to` is compared?
4. **Re-seal (§4.8).** Can the sweep lose a concurrent write, re-seal to the wrong binding, or upgrade a v1 envelope to a binding it was never meant for (for example, a v1 var copied between apps)? Is "must not restart apps" achievable given `appconfig.Digest` (`internal/appconfig/observe.go:50`) and config receipts?
5. **Retirement (§4.9).** After the old key is removed, what still needs it: escrow restore, in-flight or staged move archives, non-current versions an operator restores, backups, `accounts migrate`? Would anything break silently rather than fail closed?
6. **DB reads `DBR2` (§4.11).** Is sending both keys safe (any downgrade an attacker who can write `request.json` or the reply objects could force)? Does an old box really ignore the unknown field?
7. **Size (§4.1, §9).** Do any limits on manifests, config writes, env vars, `request.json` or registry rows break with a ~2.3 KB envelope and a 1665-byte public key?
8. **Claims in §6.** Is anything protected that the spec says is not, or the reverse?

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

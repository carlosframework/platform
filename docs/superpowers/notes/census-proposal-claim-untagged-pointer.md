# Census proposal: claim-untagged-pointer

Status: RULED. platform-1e accepted every row as proposed on 2026-10-18 (census-ruling-claim-untagged-pointer): no 9B8 entry, and the seal stands. Overlay `internal/provision/testdata/plan14-root-reads-claim-untagged-pointer.tsv`, loaded last (after `claim-prev-rehearsal-fix2`), every row `rev3=census-ruling-claim-untagged-pointer`.

## What changed

The channel pointer `carlos system update` writes before a host floor is published carries no `release_tag` and no `moves_protocol`: the console's door promotes `{Version, Source "release:<tag>", Artifacts}` and tags a release only once a floor is published (`reserveHostUpdate`). install-channel found the release identity through the pointer's tag, so on dev's v0.28.3 pointers step 6.1a would have refused.

`carlos system install-channel --policy FILE` now also takes `--identity FILE` (controller ruling R1, Paul's approval of 2026-10-18). FILE is exactly what `carlos system claims run` publish-identity writes. With `--policy`:

- `--identity` is required, and `--identity` without `--policy` is refused (`readChannelInputs`);
- the identity file is read through the same hardened open as the policy (`openChannelPolicy`: O_NOFOLLOW, O_NONBLOCK, a regular file, at most 64 KiB), before the apply lock or any store read;
- once the release key is known it must verify with `release.VerifySystemIdentity`, be byte for byte the object at `release.IdentityKey(<its tag>)` in the bucket, and name the verified pointer's version and this platform's artifact sha256 (`channelIdentity`);
- a pointer that does carry a `release_tag` must name the same identity;
- that identity, never one found through the pointer's tag, is what the floor is checked against and what is kept for guard-arm (`channel-identity.json`).

Without `--policy` nothing changes (ruling 6): the no-policy branch of `checkFloor` reads the floor, then the identity the pointer's tag names, exactly as before.

## Units

| Unit | Change | Class | Executing identity |
|---|---|---|---|
| `internal/host/installchannel.go` `channelInstall.run` | digest, sites and class unchanged; basis corrected to name `--identity` | authority F,J4 (as ruled in census-ruling-claim-prev-rehearsal-fix1) | uid 0: a fresh box's start-up, or, with `--policy --identity`, the box's attended root shell. Its one read site opens root's apply lock. |
| `internal/host/installchannel_linux.go` `openChannelPolicy` | digest, sites and class unchanged; basis corrected: it now also reads the `--identity` file | authority F,J4 (as ruled in census-ruling-claim-prev-rehearsal-fix1) | uid 0 at the box's attended root shell, running `carlos system install-channel --policy --identity`. Reads each operator-staged file once, before the lock or any store read. |
| `readChannelInputs`, `channelInstall.channelIdentity`, `channelInstall.checkFloor`, `channelInstall.install`, `RunSystemInstallChannel`, `newChannelInstall`, the new flag and refusal declarations | new or changed, no read site of their own | envelope | the same root shell |
| `channelInstall.refreshPrev`, `slotState`, `var openat2`, `removeBeneath` | unchanged digests | their ruled rows stand | unchanged; not restated |

The `internal/host` envelope is re-pinned to `2dcf104b…3026c`. The seal stands: no accepted-legacy row. No box agent, update, recovery or edge path reaches any changed unit.

The published identity is a bucket read (`release.Store.Get` at `control/system/router/releases/<tag>.json`), not a root read of local data, as the no-policy path's identity read already was.

## 9B8

No new bucket writer. install-channel still writes only local files (`carlos.prev`, its version record, its judgement through `notePrev`, and `channel-identity.json`, now the `--identity` file's bytes). No 9B8 entry is proposed.

## 2b and claim rows carried over

No 2b row is re-pinned. The two re-pinned claim rows keep their class exactly: `channelInstall.run` F,J4 and `openChannelPolicy` F,J4.

## Test files

These are tests and are outside the census: the new `installchannel_identity_test.go`, the changes to `installchannel_policy_test.go`, `installchannel_policy_linux_test.go` and `installchannel_policy_rootrunner_linux_test.go`, the rewritten root-runner witness `activation_console_rootrunner_linux_test.go`, and the console's `apisystemupdate_test.go`.

## Fix round 1 (RULED)

Status: RULED. platform-1e accepted it as proposed on 2026-10-18 (census-ruling-claim-untagged-pointer-fix1): an envelope-only re-pin of internal/host, the seal unchanged, no 9B8 entry. Overlay `internal/provision/testdata/plan14-root-reads-claim-untagged-pointer-fix1.tsv`, loaded after the ruled overlay. Envelope only.

What changed, all on the `--policy` path or in comments:

- `channelInstall.channelIdentity`: when the bucket holds no identity object under the `--identity` file's tag, the refusal is now "no release identity is published for <tag>, so nothing was installed". "the --identity file is not the identity published for <tag>, ..." stays for an object that exists but differs.
- `openChannelPolicy`'s doc comment now names both files it reads. Its digest, which covers the declaration and not its doc comment, is unchanged.

No root-read unit's digest or sites change: `channelInstall.run` and `openChannelPolicy` stand at census-ruling-claim-untagged-pointer's rows. The `internal/host` envelope is re-pinned to `846d5194…d741a5`. The seal stands, and no 9B8 entry is proposed: nothing new writes to a bucket.

## Fix round 2 (RULED)

Status: RULED. platform-1e accepted it as proposed on 2026-10-18 (census-ruling-claim-untagged-pointer-fix2): an envelope-only re-pin of internal/host, the seal unchanged, no 9B8 entry. Overlay `internal/provision/testdata/plan14-root-reads-claim-untagged-pointer-fix2.tsv`, loaded after fix1. Envelope only.

What changed: Paul approved all nine strings verbatim on 2026-10-18, so `installChannelUsage` now carries the re-approved RHB-C19 usage, `usage: carlos system install-channel [--policy FILE --identity FILE]`. That constant is the only source change in `internal/host`. No root-read unit's digest or sites change. The `internal/host` envelope is re-pinned to `76aa9108…c9bae`. The seal stands, and no 9B8 entry is proposed.

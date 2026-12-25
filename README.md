# 🤖 CARLOS platform

> 🤖 This document was written by an LLM (Claude), on the ideas,
> instruction, and editing of humans, per
> [factor X](https://11factor.org/#x).

A black-box deployment platform for CARLOS apps: `carlos ship` publishes an
immutable, content-addressed release; the platform places it on instances,
routes to it through a shared edge, and surrounds it with platform-level
glue. One deployment is **one object-store bucket + N hosts running the
`carlos` binary + DNS** — the whole self-hosting story in one sentence. See
the `2026-08-01-carlos-platform-design.md` design spec (private `platform-infrastructure` repo)
for the full design.

## Build & test

    make build   # CGO_ENABLED=0 build of the carlos binary
    make test    # go vet, gofmt -l, go test ./...

One static binary plays every role, selected by subcommand: `carlos edge`,
`carlos agent` (edge + activator + release adoption + fleet status, one
process per host), `carlos ship`/`promote`/`rollback`, `carlos vet`. Run
`carlos` with no arguments for the full command list.

### Platforms

Linux and macOS run every role — box and workstation alike — and install
from apt (`sudo apt install carlos`) or Homebrew
(`brew install carlosframework/tap/carlos`).

**Windows is a client-only target.** A Windows workstation can `carlos
login`, `carlos ship`, `carlos deploy`, `carlos logs` — everything that
talks to a console or a bucket over the network — against a Linux fleet.
It cannot BE a box: `carlos agent` and the root-side passes need unix
sockets, `flock` and systemd, and the packages that provide them compile
on Windows (the CLI is the same binary) but refuse at their per-OS
boundary rather than pretending. See `internal/edge/purge_listen_windows.go`
and `internal/host/{statfs,flock}_windows.go` for what that refusal means
in each case.

Two consequences worth knowing before you install it:

- **`carlos update` does not self-replace on Windows.** It still checks the
  release feed and tells you when you are behind, then hands you the URL of
  the zip to unpack over your existing binary. Windows cannot rename a new
  binary over a running `.exe`, and a self-replace nobody here can test is
  worse than an honest manual step.
- **Your credentials file is not permission-protected on Windows.** On Linux
  and macOS `~/.carlos/credentials` is written `0600`; the equivalent mode
  on `%USERPROFILE%\.carlos\credentials` means nothing, so any other user
  of that machine can read your session. Do not `carlos login` on a shared
  Windows machine.

Install by downloading `carlos-windows-amd64.zip` (or `-arm64`) from
[carlosframework/releases](https://github.com/carlosframework/releases/releases),
unpacking `carlos.exe` somewhere on your `PATH`, and verifying its checksum
against the release's signed `SHA256SUMS.txt`.

## Accounts

An **account** is the tenancy primitive: a project or team that owns apps and
has members. Kass, Keymail and Woodstar each get their own rather than sharing
one flat list, and a self-hosted single-app deployment can give team A and
team B separate accounts that deploy independently.

An account is `{id, sqid, name}`. The **id** is the next free integer,
allocated at creation by a create-only write of `accounts/<sqid>/account.json`
in the deployment bucket; the registry only ever *materializes* what the
bucket says, never assigns. That is what makes account identity survive a
registry rebuild and be identical on every box: minted once, recorded in the
bucket, never reassigned. Sequential ids keep sqids short enough to live in a
hostname you can read out (`kass.bac.oncarlos.com`); they are not secret, and
never were — every platform hostname's certificate is published in
Certificate Transparency. The **sqid** is the frozen encoder over that id and
is the account's public identity, in every platform domain and every bucket
key. The **name** is free text and deliberately not unique: two accounts may
both be called "Blog", because identity is the sqid and there is nothing to
squat.

`ops` is the built-in operator account — id 1, sqid `bab` — created by
migration on every deployment. CLI-added apps live there by default, so a
console-less self-hoster is unaffected by any of this.

**Roles.** Exactly two:

| Role | Can |
|---|---|
| **owner** | everything a member can, plus invite, remove members, rename |
| **member** | deploy, promote, rollback, create/retire canaries, view everything |

Every account has at least one owner; the last one can be neither removed nor
demoted (transfer first).

**In the console.** The account switcher sits top left on every account page,
where the wordmark used to be: a dropdown whose trigger names the account you
are in, listing the accounts you are a member of and linking to the
**New account** screen at `/accounts/new`. It is a `<details>` disclosure, so
it is keyboard-operable and works with scripting off.
URLs are explicit and shareable — `/a/<sqid>/apps/<app>` — so a link a
teammate opens lands where you meant; `/` redirects to the account you were
last in (or your first membership, or one minted on the spot). A signed-in
non-member asking for an account URL gets the **same 404 a nonexistent page
gets**: account existence is not probeable.

**Invites** go into the addressee's Keymail Apps inbox — the platform never
emails anyone — as a single-use link that expires in 7 days and is revocable.
Clicking it while signed in as that address creates the membership.

**From the CLI.** Every app verb takes `--account`, a sqid or a name,
defaulting to `ops`:

    carlos auth login --console https://console.carloku.com
    carlos accounts create --name kass        # you own it
    carlos accounts create --name kass --owner paul@keymail.dev   # headless
    carlos accounts list                     # sqid, name, app count
    carlos apps create --account kass --app blog   # claim the name (rate limited;
                                             # the console's New app form is not)
    carlos ship --account kass --app blog ...
    carlos add --account kass --app blog blog.example.com

**Colour.** The CLI colours its output when — and only when — it is writing
to a terminal: a write that happened reads green, a dry run or a bypassed
rail yellow, a refusal red, and context you did not ask for (the `using
<console> as <you>` banner, "nothing to do" verdicts, follow-up hints) is
dimmed. Redirect it, pipe it, or run it in CI and every byte is what it
always was, so parsing scripts and test assertions are unaffected. Override
with `CARLOS_COLOR=always|never`; `NO_COLOR=1` and `TERM=dumb` are honoured.

**Who the CLI is.** `carlos auth login` gives the command line an identity,
and that identity owns the accounts it creates. It authenticates against the
**deployment's own console** — already a registered Keymail OAuth client and
already the authority on who belongs to what — rather than minting a second
OAuth client, so there is one consent screen, one place to revoke, and a
self-hoster's CLI trusts their own box.

It prints a code rather than opening a browser or listening on a local port,
because the machine that needs the credential is usually an SSH session where
neither works. You open `/auth/cli` in whatever browser you are already signed
in on and **type the code** the terminal printed.

Typing it is the point, not a nicety: a link that arrives one click from an
Approve button is the device-code phishing attack (the one run at scale against
Microsoft tenants) — an attacker starts the flow, sends you their link, and one
click hands them a credential that acts as you. So the console never approves
from a prefilled code, and the CLI never prints the ready-made link. When a
token is issued, a note goes to your Keymail inbox naming the terminal, where
it connected from, and how to revoke it.

The token lands in `~/.carlos/credentials` (mode 0600, one entry per console
origin), expires in 90 days, and is listed with a revoke button at
`/auth/cli/tokens`.

    carlos auth whoami                       # who this terminal is, per the console
    carlos auth logout                       # revokes the token, then forgets it

**Shipping from a logged-in laptop.** Once you're logged in, `ship`,
`promote`, `rollback`, `channels`, and `env`/`secrets` (issue #43) speak
through the console instead of the bucket directly — no
`CARLOS_DEPLOYMENT_BUCKET`/`_DIR` on a developer's machine at all:

    carlos ship --app blog --version $(git rev-parse --short HEAD) --target linux-arm64 blog-linux-arm64
    carlos promote --app blog abc1234 canary/my-branch
    carlos channels --app blog

Canary and edge promote exactly as before; **promoting onto `stable` is
refused** — the console names itself in the refusal, because moving `stable`
needs a passkey step-up only a browser can do. Finish it at the URL the
refusal prints.

**CI uses the console too.** Mint a deploy credential for the app, limited
to the rungs CI may move, and give CI the secret and the console's address:

    carlos services create --role deploy --app blog --rungs canary,edge ci
    # in CI:
    export CARLOS_SERVICE_TOKEN=... CARLOS_CONSOLE=https://console.example.com
    carlos deploy --app blog --version "$GITHUB_SHA" --channel edge blog-linux-arm64

`carlos deploy` ships, promotes and watches the app's hosts, the same as
from a laptop. The first deploy of a new app still needs a person: a deploy
credential cannot create the app or set up its first host. Every promote is
audited in the console and reaches the boxes within seconds. A deploy
credential can ship, and promote or roll back only its rungs. It cannot
reach stable, hotfix, delete the app, or change retention or domains.

**Direct bucket mode is for operators.** With `CARLOS_DEPLOYMENT_BUCKET`
(or `_DIR`) set, every verb goes straight to the bucket and the console
never sees it. Use it to set up a deployment before its console exists, to
run one that has no console, to recover when the console is down, and for
the platform's own releases. A scoped `CARLOS_RELEASE_KEY` limits that path
only. The CLI refuses to run with both `CARLOS_SERVICE_TOKEN` and a bucket
variable set.

**On a box, or in CI, don't log in.** There is no browser and no human, and a
long-lived token sitting on a box is a standing credential nobody is watching.
Name the owner outright instead — it needs no identity of its own and takes
precedence over any logged-in one:

    carlos accounts create --name kass --owner paul@keymail.dev

Either way an owner is named. `carlos accounts create` **refuses** with no
login and no `--owner`: an account with no owner materializes into the console
with no members, which means nobody can open it, invite to it, or see the apps
migrated into it.

An exact sqid wins; otherwise a unique name match; an ambiguous name lists the
candidates and refuses rather than guessing which tenant you meant.

`--owner` is required and is recorded in the account manifest, which the console
materializes into the account's first owner membership. Membership *is*
authorization here, so an account created without one exists, holds its apps,
and cannot be opened by anybody — a state the flagship reached for real during
the multi-account migration.

**Bucket layout, and the migration.** App objects live under
`apps/<account-sqid>/<app>/…`, and that key path *is* the app→account linkage
— there is no separate manifest. **Every read path resolves those qualified
keys and nothing else** (the legacy read-fallback was retired on 2026-08-03,
once both deployments were migrated). Moving an app is a verb:

    carlos accounts migrate --app kass --to <sqid> --dry-run   # prints the plan
    carlos accounts migrate --app kass --to <sqid>
    console migrate-app --app kass --to <sqid>                # on the console's box

It copies the objects and re-stamps the app's routes. It moves static sites
and services only. An app with an instance or sidecar that holds data is
refused before anything is copied. The console keeps its
own app→account row — console state is the console's authority, and the
carlos binary deliberately never opens its database — so `console
migrate-app` completes the move; `carlos accounts migrate` prints that exact
command when it finishes. Both halves are idempotent.

**Upgrading from a pre-accounts binary?** Your objects are all at the old
account-less `apps/<app>/…` keys, which nothing reads any more — so the apps
will go quiet rather than serve something stale, and every miss tells you so
by name:

    carlos accounts migrate --app <app> --from legacy --to bab   # --to <sqid> for a tenant

That `--from legacy` source is permanent. However long a deployment sits on an
old build, this is the way off those keys.

**It never deletes a legacy object.** Deleting them is a separate operator
step, and an unhurried one now that nothing resolves through them.

## Releasing the platform

A release is a `vX.Y.Z` tag on this repo plus signed binaries on [carlosframework/releases](https://github.com/carlosframework/releases). Everything downstream reads that one set of files: `carlos update`, the Homebrew tap, apt, and every deployment's `carlos system update`. Cut it from a green `main` and verify it from the public side, never from your build directory.

1. **Tag.** `git tag -a vX.Y.Z <sha> -m "carlos vX.Y.Z"` on the `main` commit you are releasing, then `git push origin vX.Y.Z` to the forge.
2. **Build.** Six targets, darwin, linux and windows on amd64 and arm64, each with `make build GOOS=<os> GOARCH=<arch> SHA=vX.Y.Z` from a clean checkout of the tag. Build with `TMPDIR` and `GOCACHE` on a real disk: `/tmp` is a shared tmpfs, and a full one fails the link with "no space left on device". Zip each Windows binary as a lone `carlos.exe`, in `carlos-windows-<arch>.zip`. Where `zip` is not installed, run `python3 -m zipfile -c carlos-windows-<arch>.zip carlos.exe` from the directory that holds the binary. Build the console the same way, with `make build-console GOOS=linux GOARCH=<arch> SHA=vX.Y.Z` for amd64 and arm64, and name the two `carlos-console-linux-<arch>`. Both targets stamp the tag's full commit into the binary. The console writes that commit into the hostname history's floor, and the console roll script refuses a floor with no commit. `console hosts-used activate` refuses a console that isn't a release build or doesn't name a full commit.
3. **Debs.** One per architecture, built with `dpkg-deb --root-owner-group`, holding `usr/bin/carlos`. Copy the last release's `control` and change the version and the description's last sentence. Wrap the description without breaking on hyphens, or apt shows "step- by-step".
4. **Runtime assets.** From the release tag's checkout, run `go run ./cmd/runsc-assets -out <existing-cut-artifact-directory>` with the existing release artifact directory. It verifies the pinned archives and extracts five runtime files for each Linux architecture: `runsc`, `gvisor-sentry`, `runsc-fd-parking`, `gvisor-proc-umounter` and `gvisor-sentry-prewarmer`, each suffixed with `-linux-amd64` or `-linux-arm64`. It also downloads the pinned image helper, `carlos-image-linux-amd64` and `carlos-image-linux-arm64`, and checks each file's sha256. Generate the checksums only after all twelve files are present.
5. **Sums and signature.** Write `SHA256SUMS.txt` over twenty files: six CLI downloads, two debs, ten runtime assets and the two image helper files. Sign it with the ed25519 seed in SSM `/carlos/cli-update-key`, passed on stdin and never in argv, and write the signature base64-encoded to `SHA256SUMS.txt.sig`. Before signing, check that the key's public half equals `cliUpdatePubKey` in `update.go`. A mismatch publishes a release nobody can update to. Write `CONSOLE_SHA256SUMS.txt` over the two console binaries and sign it the same way, to `CONSOLE_SHA256SUMS.txt.sig`. Keep the console out of `SHA256SUMS.txt`: `carlos update` reads that file. The public self-host guide downloads the console and checks this signature, so a release without it leaves the guide on an older console.
6. **Release notes.** Draft them, and put them through copy review before anything is published. Lead with what changed for people using the CLI. Add a short section for operators, based on the release-specific note below this recipe, about anything to check before rolling. Then read the release against the feature list on carlosframework.com/platform/, and put any bullet that needs adding or changing in the same review. If none does, say so in the review.
7. **Publish.** From the artifact directory, run `gh release create vX.Y.Z -R carlosframework/releases --latest --title vX.Y.Z --notes-file NOTES.md $(awk '{print $2}' SHA256SUMS.txt CONSOLE_SHA256SUMS.txt) SHA256SUMS.txt SHA256SUMS.txt.sig CONSOLE_SHA256SUMS.txt CONSOLE_SHA256SUMS.txt.sig` to attach all twenty-six files: the twenty assets, `SHA256SUMS.txt`, its signature and the console's four files. Confirm it is the latest with `gh api repos/carlosframework/releases/releases/latest -q .tag_name`.
8. **Homebrew.** In `carlosframework/homebrew-tap`, bump `Formula/carlos.rb`: the version, the four url and sha256 pairs from the published `SHA256SUMS.txt`, and the `carlos vX.Y.Z` test string. Open a PR, check each hash against the sums file, and squash-merge it.
9. **apt.** Download the live tree, `apps/bab/apt-carlosframework/releases/<last>/site.tar.gz` from the flagship bucket, and unpack it. Add the two debs under `pool/main/c/carlos/`, then delete every carlos deb there except the ten newest versions, and regenerate each architecture's `Packages` with `dpkg-scanpackages --multiversion`. apt serves the last ten releases. Each apt release ships the whole tree. Before pruning, it reached 3.5 GiB at v0.39.1, all staged on annie's disk. Delete `Release`, `InRelease` and `Release.gpg`, then rebuild `Release` with `apt-ftparchive release`, passing Origin and Label `CARLOS`, Suite and Codename `stable`, the architectures and the component. Write it outside the tree first, or it lists itself. Sign `InRelease` and `Release.gpg` with the SSM key `/carlos/apt-signing-key` in a throwaway `GNUPGHOME`, set `latest.txt` to the tag, and check both signatures with `gpgv` against the tree's own keyring.
10. **Ship apt.** Ship the directory and let `carlos ship` build the tarball. A hand-made tar with a leading `./` entry took apt down once. With `AWS_PROFILE=keymail` and `CARLOS_DEPLOYMENT_BUCKET` set to the flagship bucket, run `carlos ship -app apt-carlosframework -account-id bab -kind static -version vX.Y.Z-1 site/`, then `carlos promote -app apt-carlosframework -account-id bab vX.Y.Z-1 canary/apt` with `CARLOS_RELEASE_KEY` from SSM `/carlos/release-key` set for that one command. The channel is the literal `canary/apt`. The apt app has no retention policy, so old apt releases are not pruned. `carlos releases retention` works only through a console, but the console API cannot see apt, which lives only in the bucket. A supported road is requested in discussion #1288.
11. **Docs and changelog.** This has two parts. The docs sync is required for every release. Until 2026-11-06, it rode on the changelog and kept being put off, and the live site showed 4 of the 10 docs pages.
    - **11a. Docs.** In `carlosframework/website`, run `node hack/sync-docs.mjs <checkout>` with the platform checkout at the release tag, so the site shows only released behaviour, then `npm run check`. Open and merge the PR, and ship the site the way its AGENTS.md describes. Check that carlosframework.com/docs/ lists every page in `docs/site/nav.json`.
    - **11b. Changelog.** In a full checkout of `main`, with `gh` and `amadan` signed in, run `git fetch origin --tags '+refs/amadan/closed/*:refs/amadan/closed/*'`, then `go run ./cmd/changelog`, and land `docs/site/changelog.json` on a branch. Leave `docs/site/changelog-links.json` alone. It links a release's bullets to their branches only when the notes use the old bullet form, which starts with a `carlos vX.Y.Z (platform …)` line, and no release since v0.36.2 has. A link added for a newer release makes the command fail with "has no bullet whose lead is". The release tag predates the new `changelog.json`, so publish it by syncing from a detached checkout of the tag with that one file taken from `main`: `git checkout --detach <tag> && git checkout origin/main -- docs/site/changelog.json`, then `node hack/sync-docs.mjs <checkout>` and ship as in 11a. Restore the checkout afterwards (`git checkout <tag> -- docs/site`). The page is carlosframework.com/platform/changelog.
12. **Self-host template.** In `carlos/opentofu` on amadan, on a branch from `main`, run `scripts/bump-carlos vX.Y.Z`. It checks the signatures on the release’s `SHA256SUMS.txt` and `CONSOLE_SHA256SUMS.txt`, checks that they describe this release, and moves the hosts’ and the console’s pins and checksums in `modules/region/cloud-init.sh.tftpl` together. Then run `scripts/compare-upstream vX.Y.Z`. It shows what changed in the platform’s own host and bucket modules since the template was last compared, and the “For operators” notes. Anything a new host needs goes in the same branch: a new required `host.env` or console setting, a changed `carlos bootstrap`, or an IAM or bucket change. If the comparison shows a change to any of those, run `scripts/live-check` in the dev account. It installs the last release, updates it and deletes everything it made. When the template is ready, run `scripts/compare-upstream vX.Y.Z --done`. Run `scripts/check` and `scripts/check-pin`, then land it with `amadan branch merge carlos/opentofu <branch> -squash -expect <full sha> -message "<subject>"` once CI is green. Note the landed commit. Don’t skip it: CI fails on a pin nobody has compared, and on one more than a minor release behind.
13. **Platform page and self-host guide.** In `carlosframework/website`, run `node hack/bump-platform.mjs vX.Y.Z --template <commit>` with step 12’s landed commit. It moves every version on the Platform page and the guide, and the “Checked against” date. A version move alone needs no copy review; any other copy change does. Merge the PR and ship the site the way its AGENTS.md describes, in the same ship as step 11 if you can.
14. **Check the pages.** In the same checkout, run `node hack/check-current.mjs`. It compares the live Platform page, guide, changelog and template with the latest release. The release isn’t finished until it says they are current. A daily job runs the same check and fails if they fall more than two days behind.

Then verify from the public side:

```sh
v=vX.Y.Z; rel=https://github.com/carlosframework/releases/releases/download/$v
curl -sSLO $rel/carlos-linux-arm64; curl -sSLO $rel/SHA256SUMS.txt; curl -sSLO $rel/SHA256SUMS.txt.sig
printf '\x30\x2a\x30\x05\x06\x03\x2b\x65\x70\x03\x21\x00' > pub.der
echo 'R+EO3qQ47VsuKl9Qq/pkDXBucPYvzp5lU2ut4zpnJPc=' | base64 -d >> pub.der
base64 -d SHA256SUMS.txt.sig > sig.bin
openssl pkeyutl -verify -pubin -inkey pub.der -keyform DER -rawin -in SHA256SUMS.txt -sigfile sig.bin
sha256sum -c --ignore-missing SHA256SUMS.txt
curl -sS https://apt.carlosframework.com/latest.txt          # prints $v
```

Last, roll it: dev first, then flagship. Do not start on flagship until dev has been exercised on the new build. Within each deployment the order is fixed: the console first, then the boxes on `canary`, then the boxes on `stable`.

**Rolling a console.** Each deployment's console runs as the app `console` in account `bab`. That app lives only in the deployment bucket, and the console API does not know it (`carlos ship --console …` answers "not found"). So download the release's `carlos-console-linux-arm64`, check it against `CONSOLE_SHA256SUMS.txt`, and ship it straight to the bucket. Set `AWS_PROFILE` and `AWS_REGION` for the deployment and `CARLOS_DEPLOYMENT_BUCKET` to its bucket, then run:

```sh
carlos ship -app console -account-id bab -kind binary -version vX.Y.Z --target linux-arm64 --no-prompt carlos-console-linux-arm64
carlos promote -app console -account-id bab vX.Y.Z canary/console
```

Set `CARLOS_RELEASE_KEY` from the deployment's SSM `/carlos/release-key` for the promote command alone, as in step 10. The channel is the literal `canary/console`. The console's box picks up the new build and the console restarts itself onto it. The console is rolled when `curl -sS https://<console>/healthz` prints `ok vX.Y.Z`. Each deployment's profile, region, bucket and console address belong in its infrastructure repository: carloku-infrastructure for flagship, platform-infrastructure for dev.

Then roll the boxes, one channel at a time:

```sh
carlos system update --console <console> --channel canary --version vX.Y.Z
carlos system status --console <console> --channel canary
carlos system update --console <console> --channel stable --version vX.Y.Z --spread 30m
carlos system status --console <console>
```

Always pass `--channel`. Without it, `system update` rolls `stable` alone and leaves the canary boxes on the old release. Flagship's `stable` takes `--spread 30m`; on dev the default of 5 minutes is enough. Every box except the HA group members (below) should read `current` within the spread. A box that reads `rolled-back` or `refused` says why on the same line; fix that box, and do not re-cut the release.

**What a new box boots.** A new box starts from `bootstrap/carlos` in the deployment bucket, not from a channel. Once `stable` is rolled, `carlos system status` warns "bootstrap/carlos is not stable's build" until that object is replaced. Copy the release's build over it, then check that its SHA-256 matches the `carlos-linux-arm64` line in the release's `SHA256SUMS.txt`:

```sh
aws s3 cp s3://<bucket>/bootstrap/router/vX.Y.Z/carlos-linux-arm64 s3://<bucket>/bootstrap/carlos
aws s3 cp s3://<bucket>/bootstrap/carlos - | sha256sum
```

No `carlos` command does this yet.

**HA group members roll separately.** Boxes named `g-…` are members of a region's HA group, an AWS Auto Scaling group. `carlos system update` does not move them, so `carlos system status` lists them as `behind` after the roll. Roll each member with `carlos system group roll`, one at a time, as `docs/region-ha-runbook.md` describes. Re-pin the group's launch template to the release as well, in the deployment's infrastructure repository, so that a member the group launches later boots it too.

**Checking dev.** The check is `wakecheck`, a standing hibernating app on dev. Each request writes one SQLite row and replies with its build, the host name of the box that served it, and the row count (`hits=`). It runs in the Dublin region, nested on one box: `sophie-knitting`, the console's box, whose EC2 name is `carlos-dev-ie` and whose host name is `ip-172-31-14-16`. Once dev is rolled:

1. Confirm it is asleep. `carlos logs --app wakecheck --console https://platform.dev.carlosframework.com --since 30m` should end in "instance exited". Do not use `instances list --health` for this, because it always reads Asleep (#287). Idle is 15 minutes and bots can keep it awake, so wait it out.
2. Wake it through DNS: `curl -sS https://wakecheck.dev.carlosframework.com/`. A pass is a 200 whose `host=` is `ip-172-31-14-16`, and an "instance woke in" line under a second in `carlos logs --app wakecheck --console https://platform.dev.carlosframework.com --since 5m`. Judge the wake by that line, not by how long `curl` took: `curl` includes your own DNS lookup, which can add half a second.
3. Ask the other Dublin box for it by pinning that box's address: `curl -sS --resolve wakecheck.dev.carlosframework.com:443:18.200.150.210 https://wakecheck.dev.carlosframework.com/`. That box, `carlos-dev-ie-b`, passes the request on to the box running the instance. A pass is a 200 with the same `host=` and a higher `hits=`.
4. `carlos status --layout` shows `wakecheck` as `nested` on `sophie-knitting`, and on no other box.

Three things catch people out on the roll:

- **`system update` rolls a whole channel.** It rolls every box on the channel within the spread. It cannot canary one box. To put a release on one box first, roll that box by hand with `scripts/update-platform-binary.sh` in platform-infrastructure.
- **Old updaters need `carlos-instance-control` restarted.** A box whose updater predates v0.26.0 does not restart `carlos-instance-control` when it rolls. The moment the new edge serves, restart it by hand. Until then the new agent refuses isolated wakes as "running an older build". Use a one-off watcher to do the restart, not memory.
- **The dev console needs its release key first.** Before dev can be rolled with `system update`, its console must hold the release key. That is `/etc/carlos/release.env` (root:root, 0600) and a `console.service.d/release-key.conf` drop-in that loads it.

- Refresh the embedded timezone tables when a new IANA tzdata release is out:
  `scripts/update-tzgeo.sh <version>`, then `go test ./internal/geo`.

A release-specific note goes here when a release changes something an
operator needs to check or act on before rolling it. Read the note for
the release you are about to roll.

**Binary size (#275).** The linux/arm64 platform binary doubled to 77.7 MB in earlier builds because SDK clients were kept whole by the linker. That release was 45.7 MB again, so boxes downloaded about 32 MB less. CI fails a linux/arm64 build over a ceiling, 52 MB at first, 70 MB from 2026-11-14 (v0.41.0 is 65.5 MB) and 80 MB since 2026-12-16. `.amadan/checks/cross` holds the number and says why each raise was made.

**Pointer digests (#253): writers before readers.** Once a box has verified a channel pointer that carries manifest digests, it refuses pointers for that channel without them. So digests are turned on in order. First upgrade every writer: every console, and every CLI or deploy script that promotes, rolls back or fast-tracks. Then run `carlos channels digests on`. Then watch `carlos channels digests`: a channel marked as written by an old writer means one is still in use. Rolling a writer back below this release stops it writing pointers boxes accept; `carlos channels digests off` suspends digests while it is fixed, but does not clear the boxes that have already seen them. When `carlos channels digests` lists nothing, set `CARLOS_REQUIRE_POINTER_DIGEST=on` in every box's host.env, so a new box refuses old pointers too.

**Account binding and record-less heads: repair before rolling (hunt H3-M8, H3-M1).** From this release a new or replaced box refuses two kinds of channel head. One is a pointer signed before the account binding, which names no account. The other is a head that signs no manifest digest and has no promotion record to bind its bytes. Boxes that already run a build keep running it. Before the release rolls, run `carlos channels digests` against dev and against flagship. It lists both kinds under REPAIR, by account, app and channel, whether or not digests are on. It reads every account and app in the deployment bucket, including apps shipped straight to the bucket that the console has no record of, and gives no report at all if the bucket cannot be listed. Roll only when it lists nothing on both. Repair each line, then run the listing again:

- **no account.** Promote the version the channel already names, again: `carlos promote --app <app> --account <sqid> <version> <channel>`. A repeat promote re-signs the pointer with its account, with or without digests, and is the repair for an account whose digests are off. If the console refuses it (stable, or a channel that needs a passkey or an approval), run the same command against the bucket with the root key, as in step 10 above: `AWS_PROFILE` for the deployment, `CARLOS_DEPLOYMENT_BUCKET` set to its bucket, and `CARLOS_RELEASE_KEY` from SSM `/carlos/release-key` set for that one command. For an account whose digests are on, `carlos channels resign --app <app> --account <sqid> <channel>` also binds it. The console's resign door refuses stable and passkey channels too, so use the same bucket-and-root-key form for those.
- **no promotion record.** `carlos releases authorize --app <app> --account <sqid> <version>`. It shows the manifest and artifact digests and signs a record for them when you type yes. It signs whatever the bucket holds now, so check the digests against the build you shipped first.

**Instance update settings: the roll order.** Roll every box to the release that applies update settings before anyone turns on manual updates, a major hold or a pin: the console refuses those until every box reports it can protect the builds they name from pruning, and says how many boxes it is waiting on. Before rolling any box back below that release, turn retention off for the deployment (`carlos releases retention --off` for each app that has one), because an older housekeeper prunes builds a pin or a held instance still needs. After such a rollback the console shows *settings not enforced* for instances on the older boxes: they follow their channel until the box is rolled forward again.

**v0.25.0: instances move to the nested layout on their own.** This is
the first release on which an isolated (nested) instance wakes, and nested
is the default. On each box, migration starts unattended on the first
serial move after the release lands and the box's isolation probe passes:
every activator-managed instance that is asleep is moved into its own
directory and namespace at once; one that is awake gets an hour and is
then stopped for its move. An instance whose move is refused for a reason
a tenant could have planted (a file in its new directory, a second name
for its database) is held down automatically, and stays down across agent
restarts until the reason is cleared or the layout is reverted. An
operator who wants control over any of that acts BEFORE rolling: set
`CARLOS_LAYOUT_DEFAULT=flat` in each box's host.env to keep the fleet flat,
or record `carlos system layout migrate --box <label>` to move one box at
a time, or `carlos system layout revert` to opt the fleet out; a recorded
intent always wins over the default. Watch with `carlos status --layout`,
which marks a box `(nested by default)` and says why a box the default
has not reached is still flat. Cut v0.25.0 from a main that contains
7b7d3026 (plan 4's edge openat2 fix); without it nested instances cannot
wake.

**App regions rollback floor.** Once any app holds a region other than the
home, do not roll the console binary below the first release that
understands app regions: an older console places a no-region create at the
home. That release's version is named here, in its release notes, and in the
console roll recipe in carloku-infrastructure; check all three name the same
version before turning `CONSOLE_APP_REGIONS` on. If a rollback below the
floor happens anyway, write down when it started and ended: on its next
start the console logs "possible placement discrepancy" lines, and the
interval tells you which to review. Turning the switch off is the feature's
own rollback: it stops new non-home regions and keeps existing ones in force.

The first release that understands app regions is v0.23.0.

**Storage generations rollback floor.** Before the first group in a
deployment switches on region HA storage generations
(`CARLOS_HA_GENERATIONS`), the console must be at the release that
carries them or later. Never roll the console back below that release
while any host has `head.json`: an older console reads the host's root
folder, so its database door, backups, seed copies and drills return stale
data with no error for up to 7 days, and report no replica once the root
folder is deleted. Name the same release in the console roll recipe in
carloku-infrastructure. The runbook's Storage generations section
(docs/region-ha-runbook.md) has the rest of the floor.

**The hostname history.** Once app regions are on, a hostname that has
held an app's data is never given to a new instance again, in any region.
Its old data may still sit in a bucket or on a box, and a new instance with
the same name would read it. The console keeps a history of every hostname
that may hold data, under `control/hosts-used/`, and refuses to create one
again. Static sites and services hold no data and are not recorded.

The history has three modes. `carlos system hosts-used status` shows the
current mode:

- incomplete, from when this release is installed until the history is
  completed. New hostnames are recorded and nothing is refused. App
  regions stay off.
- active. A recorded hostname is refused everywhere, and app regions can
  be turned on.
- invalidated, when the console finds a record the history does not
  cover, or an operator invalidates it. New instances are refused until
  the history is completed again.

**Completing the history.** Complete the history once per deployment,
starting in dev, on the console's box with the console stopped. Announce
the work: nothing can be created, changed or deleted through the console
while it is stopped.

1. Stop the console.
2. Run `console hosts-used roster -o roster.json`. It lists every box and
   bucket the regions and fleets use.
3. Scan every target on the roster with `scripts/hosts-used-scan-aws.sh`.
   Pass a `--targets` file that lists each box's instance ID and region,
   and each bucket's prefix. See the script header for the file format.
4. Run `console hosts-used activate -roster roster.json -listings
   scan.jsonl`. A fleet that cannot be scanned can be closed instead, with
   `-close-fleet <fleet>`. A closed fleet takes no new instances. Regions
   cannot be closed. It refuses while the console is running, while
   anything is still settling or any target is unscanned or unreadable, or
   when the roster has changed since it was taken, and reports the problem.
   On success the mode is active and the floor is written.
5. Start the console. Before it serves a new instance it checks that the
   history covers every record. Until that check passes, new instances
   are refused and app regions stay off.

There are three limits. A deployment runs one console process: `console
serve` holds a lock beside its database, and a second process refuses to
start. A region or fleet added after completion takes no new instances
until the history is completed again. The same is true for a region that
a new box joins. A fleet in the history takes no new box. To grow a fleet,
stop the console, run `console hosts-used invalidate`, start the console,
add the box, then complete the history again.

**The history's floor.** Completing writes the floor to
`control/hosts-used/@floor`. The floor is the release that completed the
history and the commit it was built from, and `status` shows both.
Completing refuses a console that isn't a release build or doesn't name
its commit. From then on, never run a console or
`carlos accounts migrate` older than the floor: an older build creates
records without recording them. The roll script refuses a console below
the floor, and `carlos accounts migrate` refuses to run below it.

A floor written by a console that wasn't a release names only a commit.
`carlos accounts migrate` can't tell whether a release contains a commit,
so it refuses every release. Give the floor a release: with the deployment
bucket's credentials and the vX.Y.Z release console, run `console
hosts-used raise-floor -release vX.Y.Z -checkout <checkout>` in a platform
checkout with its tags fetched. It accepts only the running console's
release. The console's stamped commit identifies its source commit, and
the checkout's tag must agree; a local tag alone isn't trusted because it
can be moved. It checks that this commit contains the floor's commit, then
writes the release and commit as the floor. Builds older than that release
are refused from then on, so roll it out to every console and box first.

**Restores.** Restoring the console's database alone is safe. A restore of
the control bucket must keep every object under `control/hosts-used/`. If
any objects may have been dropped, stop the console, run `console
hosts-used invalidate`, and complete the history again.

**Turning app regions on.** In order:

0. Complete the hostname history (above). Until it is active,
   turning the switch on has no effect.
1. Stage the deployment's `CARLOS_SECRETS_KEY` on every box in every region
   that should take placed instances, and set `CARLOS_SECRETS_PUBKEY` on the
   console. A box without the key refuses to mint or wake placed exec instances
   whose config contains sealed secrets.
2. Roll the box release that publishes `serves_shared_pool`,
   `accepts_inbound` and `secrets_key_fp`. Check every region's
   `control/edges/*.json` carries them, and that each `secrets_key_fp` equals
   the console's.
3. Roll the console with the switch off.
4. On dev, turn the switch on. Create an app and an instance, read their
   region, and run the service gate below for every region.
5. On production, with the switch still off, create one probe instance per
   eligible region with an explicit `--region`, deploy a known build, and run
   `scripts/region-service-gate.sh <probe-host> <build> <every other edge EIP>`
   for each. Every region must pass. Delete the probes. Use new probe
   hostnames every run. A probe hostname is recorded once created, so it
   can never be created again.
6. Turn the switch on. Re-run step 5 after any period with the switch off,
   and whenever a new region becomes eligible.

**#292: instance-control changes.** The release carrying #292 changes
`carlos-instance-control`: it orders a host's legacy run starts against
its stops. So the service must restart on roll. A box whose updater is
v0.26.0 or later does that itself, so no manual step is needed; an older
updater needs the hand restart described under "Old updaters" above.

### Tenant email senders, plan 2 of 5 (2026-09-21)

This release turns the one implicit per-app email sender into an explicit
sender record (design spec `2026-09-15-tenant-email-senders-design.md`).

- SES event counts now attribute to the sender that sent them. an app
  sharing a domain with a sibling app stops being charged for the
  sibling's sends. a tenant watching their own numbers will see them move.
- the app's email record moved to
  `apps/<acct>/<app>/email/senders/app.json`, with a read fallback to the
  old `email.json`. a console rolled back after the first sender write
  loses any pause or rotation made in between. that has to be redone by
  hand.
- two prerequisites from the design spec (§4.2) before any release sends
  with a tenant header.
    - every domain provisioned before this release has no SES tenant
      association, and nothing will create one on its own. a backfill, or
      a re-run of `carlos email domains add` against every existing
      domain, is needed before any release that sends with a tenant
      header.
    - the control-plane role needs `ses:CreateTenantResourceAssociation`
      and `ses:DeleteTenantResourceAssociation` before this rolls.
- `CARLOS_MAIL_LEGACY_SWEEP=1` is off by default. it does two separate
  things. it deletes the bucket's legacy `email.json` objects, and it
  drops the database's `mail_counts` table. do not set it until the
  release after this one has been live for a while.

### Tenant email senders, plan 4 of 5 (2026-09-22)

This release adds the per-instance config layer (design spec
`2026-09-15-tenant-email-senders-design.md` §6.2): a third config bundle,
layered over an app's default and named-environment config, scoped to one
route's host rather than the whole app.

- a new failure mode comes with this layer. every config sweep now also
  lists `apps/<acct>/<app>/instances-config/` before it converges that
  app's routes. s3 throttling, an iam policy change that adds a prefix
  condition to `s3:ListBucket`, or a transient 503 on that call all look
  the same from a box: the listing fails, and every route of that app
  freezes on its last-good config file until the listing succeeds again.
  this holds for the whole app, not just routes with an overlay of their
  own, because the listing runs once per app regardless of who uses the
  layer.
- grep the box's log for `instance config unresolved` to find it. it
  prints once per app, naming the account, the app and one route the pass
  reached. every other route of that app is covered by the same line and
  the same cause.
- it clears itself. once the listing succeeds again, the next pass
  converges normally, with nothing to clean up by hand.
- the in-repo iam policies grant `s3:ListBucket` on the whole deployment
  bucket with no prefix condition, so a platform box is unaffected by this
  on its own account's policy. check a hand-edited or self-hosted
  deployment's policy before this rolls there, since a narrower grant is
  exactly what would trip it.

### Availability, and why the edge had no answer (2026-09-24)

This release moves every 502, 503 and 504 the edge sees from the Errors
tab to a new Availability tab, grouped by cause (errors spec
`2026-09-07-errors-and-analytics-design.md` §11), and adds replica
placements (#409).

- roll the boxes and the console together. the boxes record causes and the
  console shows them. the console alone gives the Availability tab, and
  502s already stored regroup there under "cause not recorded"; until the
  boxes roll, new 502s land there too. boxes alone, with an old console,
  file new records the old console lists on Errors, one row per cause,
  named like "502 · the instance refused the connection".
- rolling the console back is safe. nothing in the bucket is rewritten;
  the regrouping happens on read.
- the Errors tab and `carlos errors` show fewer rows. edge 502/503/504 and
  every platform-stream line (failed wakes, exits, sidecar restarts) are
  on Availability now. anyone watching Errors for wake failures should
  watch Availability instead.
- a request whose visitor gives up after waiting five seconds or more,
  before the instance has sent response headers, is now filed as an
  outage, as "the visitor gave up waiting for the instance". the five
  seconds count from when the edge received the request, so on a
  hibernating route they include the wake. an endpoint that holds its
  response headers longer than that by design, like a long poll, will
  show a standing row for it. that row is expected; it is not a
  regression. a slow export that sends its headers straight away does
  not.
- a visitor who leaves within five seconds is no longer filed at all.
  previously those were filed as a 502 on whatever path they were
  loading, so expect fewer single-count 502s on static assets.
- on a route this box proxies over a tunnel or to a fleet, the front box
  now files only its own hop failures. the box serving the app files the
  rest, so a tunnelled 500 is filed once, not twice. two edges follow from
  that: a visitor who leaves after five seconds can be filed as
  "gave up waiting" on both boxes, and a far agent whose status store
  failed to open files nothing, which the front box no longer covers.
- a new CLI against a console that has not been updated:
    - `carlos availability` fails with `not found: check --account and
      --app, and that your token's address is a member`. until the
      console rolls, that message means the console predates the
      command, not that the app or your membership is missing.
    - `carlos instances create --role replica` is silently ignored by an
      old console, which creates an ordinary home instance in that region
      instead. update the console before creating a replica.
- replica placements add two registry columns (`routes.replicas`,
  `routes.replica`) on each box's start, by an idempotent `ALTER TABLE`.
  there is no migration to run, and a box rolled back keeps two unused
  columns harmlessly. do not create a replica until every box is on this
  release: only this release's DNS steering leaves replicas out of
  latency routing.

### Seven days of history for sleeping instances (2026-10-08)

This release keeps seven days of database snapshots for instances that
sleep, the same as instances that stay awake (#263). `carlos db pull --at`
(#262) can then reach back a week on them, not a day.

- boxes only. the console is unaffected.
- the window fills in over the week after the roll. snapshots older than a
  day were already deleted under the old setting, so on the day of the roll a
  sleeping instance still reaches back about a day, and a week only seven
  days later.
- an instance's history moves only while it is awake. one that sleeps for
  several days takes no snapshot in that time, and loses none either:
  retention also runs only while it is awake.
- storage grows by up to six more daily snapshots per sleeping instance,
  plus the hourly files back to the oldest one. there are no extra s3
  requests.

### Bucket reads only when something changed (2026-10-22)

This release stops every box and the console from reading the whole deployment bucket on every pass (#336). Writers now record which app changed in `control/changes.json`, and readers re-read only those apps. A full read of the bucket still runs every 30 minutes as a safety net.

- roll every box and the console before you arm any reader. writers update the index as soon as they run the new build, and readers stay off until you arm them.
- arm a box by adding `CARLOS_CHANGE_INDEX=read` to its `host.env` and restarting it, and the console the same way in its environment. do dev first, and boxes before the console.
- to turn it off, remove the variable and restart. readers go back to reading the whole bucket, and writers keep updating the index, which does no harm.
- anyone using an older carlos CLI that writes straight to the bucket (promote, env set, trash) should update it. until they do, their changes reach boxes at the next 30-minute read, not within seconds.
- customer fleet boxes keep reading the way they do today.
- to see the effect, look at daily S3 ListBucket and GetObject requests for the deployment bucket in Cost Explorer. they should fall within a day of arming.

### Email sending users get a permissions boundary (2026-10-23)

This release creates every email sending user (IAM path `/carlos-mail/`) under a permissions boundary, the way store users already are. Without one, anything that can act as the console's role can create a user on that path, give it an administrator policy and mint it a key.

A console with `CARLOS_MAIL_REGION` set refuses to start on this release without `CARLOS_MAIL_USER_BOUNDARY`. Its value is the ARN of a customer managed policy in the same account, `arn:aws:iam::<12-digit account>:policy/<name>`, that allows `ses:SendRawEmail` and nothing else. A console without `CARLOS_MAIL_REGION` needs nothing.

Roll it in this order:

1. create the boundary policy. set `CARLOS_MAIL_USER_BOUNDARY` to its ARN in every console's environment before any console gets this release. an older console ignores the variable. this release refuses to start without it.
2. apply IAM step 1 to the console role. add `iam:PutUserPermissionsBoundary` on `user/carlos-mail/*`, conditioned on `iam:PermissionsBoundary` equal to the boundary ARN. without that condition the role can set any boundary it likes. add `iam:ListUsers` for the sweep in step 4. AWS does not scope `ListUsers` to a path, so it is granted on `Resource "*"`. it only reveals user names and paths, and the sweep asks only for `/carlos-mail/`. the role already has `iam:GetUser` on the path. never grant `iam:DeleteUserPermissionsBoundary`. nothing calls it.
3. roll the console. from now on every new sending user gets the boundary. an existing user gets it the next time the console touches it: enable, a standalone credential, a domain change, and key rotation too, since no key is minted for a user without the boundary.
4. run the sweep, which also reaches users nothing will touch again. set `CARLOS_MAIL_BOUNDARY_SWEEP=1` on one console and restart it. it logs `set the boundary on <user>` for each user it fixes. its last line is either `all N mail users bounded` or the users that are not, with why. fix any failure and run it again. then remove the variable.
5. check it yourself. for every user in `aws iam list-users --path-prefix /carlos-mail/`, `aws iam get-user --user-name <user>` must show `PermissionsBoundary` with the boundary ARN.
6. apply IAM step 2. condition the role's `iam:CreateUser` and `iam:PutUserPolicy` on `iam:PermissionsBoundary` equal to the boundary ARN. do this only after every console runs this release, because an older console creates users without the boundary and step 2 refuses them.
7. wait a few minutes for IAM to propagate, then run the check in step 5 again with your own operator credentials, not the console role. `iam:CreateAccessKey` cannot be conditioned on the boundary, so anyone holding the console role could have made an unbounded user between step 5 and step 2. delete any user without the boundary, or set the boundary on it. the gap is closed only when this second check is clean.

### SES events on a secret path (2026-11-16)

SES reports sends, bounces and complaints to the console through an SNS subscription to `POST /api/ses/events`. Anyone can post to that path, and a post naming a signing certificate the console has not seen makes it fetch one. Enough of those can use up the fetches a real notification needs after a restart or a certificate change. This release lets the path carry a secret, so only the SNS subscription can reach the code that reads the body or fetches anything.

- `CARLOS_SES_EVENTS_TOKEN` is optional. Unset, nothing changes: SNS keeps posting to `/api/ses/events`.
- Set, the console takes notifications only at `/api/ses/events/<token>`. The old path, and any other token, get the same 404 as a path that does not exist, before the console reads the body.
- The token is a secret. Keep it where the console's other secrets live, never in a repo, a ticket or a log. The console never logs it.
- A notification whose signing certificate the console cannot fetch right now gets a 503, which SNS retries. Before this release it got a 403, and SNS gives up on a 403.

Switch over in a window, one console at a time:

1. Roll the console to this release. Nothing changes yet.
2. Make a token: `openssl rand -hex 32`.
3. Set `CARLOS_SES_EVENTS_TOKEN` to it in the console's environment and restart the console. From now on it answers only the new path, so do steps 4 and 5 straight away. A notification sent in between gets a 404, and SNS does not retry a 404.
4. Subscribe the SES events topic (`CARLOS_MAIL_SNS_TOPIC_ARN`) to `https://<console origin>/api/ses/events/<token>` over HTTPS. The console confirms the subscription itself. Check that `aws sns list-subscriptions-by-topic --topic-arn <arn>` shows the new endpoint with a subscription ARN, not `PendingConfirmation`.
5. Delete the old subscription to `/api/ses/events` with `aws sns unsubscribe --subscription-arn <old arn>`.

The subscription is not in this repo's `infra/`. Make the change wherever the deployment's SES events topic and its subscription are managed. If that is Terraform, change the endpoint there instead of by hand, or the next apply puts the old one back.

### App policies: egress allows and sizes (2026-10-25)

This release adds the app policy (#328, #329). A system operator can let an app's instances reach named private addresses with `carlos apps set --egress-allow`, and choose the size they run at with `carlos apps set --size` and `carlos instances set --size`. `carlos apps show` reads it back. Each app's policy is one signed object in the deployment bucket, under `control/app-policy/`.

- with nothing granted, this release changes nothing. there is no policy until an operator sets one, and every box runs its instances as it does today.
- egress allows are meant for boxes where every tenant runs nested: on a box still running flat tenants the platform refuses them, and until host claims are on that check is a safeguard rather than a boundary.
- roll dev first, as always. within a deployment the usual order applies, the console and then the boxes: nothing changes until someone grants a policy, and the points below say what must run this release first.
- every console that writes the deployment bucket must run this release before anyone grants the first policy. an older console leaves the policy in place when it purges an app or creates one, so a new app with an old app's name could inherit its egress allow and size.
- one console per bucket writes policies. it holds a lease at `control/app-policy-lease/lock.json`, taken the first time it changes a policy and renewed every five minutes after that. an app create takes it too, but only when an earlier app's policy is still stored under the new name and has to be cleared first. a second console on the same bucket refuses those changes and creates, and names the console that holds the lease and when it expires.
- a console that stops cleanly gives the lease back. if it crashes, or its role may not delete objects in the bucket, the lease stays held for up to 15 minutes. until it lapses, the console that replaced it refuses policy changes, and app creates that would have to clear an earlier policy.
- to roll a console back below this release once any policy exists, first delete everything under `control/app-policy/` in the deployment bucket. that removes every egress allow and size, so note them first and set them again once the console is back on this release.
- every box must run this release before the first egress grant. a box that does not publish its addresses refuses every grant that adds one, and a box with no address list at all is named as not checked.
- a revoke takes effect at once when `carlos-instances.slice` holds the resolver allow, the normal case. on a box where it holds none, or cannot be read, a revoke that empties a host's allow restarts that host's running units, and `carlos status --layout` says `revoked (restarted)`.
- after every change to a host's allow, root writes an empty `IPAddressAllow=` on each running unit in the slice so the change reaches it. that leaves `/run/systemd/system.control/<unit>.d/50-IPAddressAllow.conf` until reboot. it is expected: the claim checks accept exactly that drop-in, so nothing needs clearing before claims are switched on.
- under host claims root writes no allow, and `carlos status --layout` says `not yet supported under claims`. switching claims on resets every allow granted before, and restarts the running units of each host that held one. an allow is honoured only on a box where every row is nested; otherwise `box not wholly nested` names the first row that is not.
- the console re-checks live allows against the boxes' addresses when a box's address list changes (with `CARLOS_CHANGE_INDEX=read`, and not under host claims), and otherwise every 30 to 33 minutes. it alerts through `CARLOS_ALERT_WEBHOOK` or `CARLOS_ALERT_SNS_TOPIC_ARN`, at most once a day per app and address. with neither set it only logs.
- memory never changes on a running instance. a larger size's memory applies at the instance's next start or deploy, and a smaller size waits for a cold start. cpu and io change at once. a size above standard is refused when a box the app can run on reports no memory total, or when it is more than a quarter of the smallest such box's memory.

### Seed files and the seeds floor (v0.41.0, 2026-11-21)

This release adds `carlos instances create --seed-file` (#1139), for apps in a region and for apps on a customer fleet. It raises the seeds protocol to 4, and a seeds floor published from this release's console asks protocol 4 of every box in the deployment, for every seed door.

- roll boxes first, everywhere: every region and every customer fleet. each box's `carlos.prev` must be on this release or later too. a box judges `carlos.prev` against the floor's minimum release, and one whose `carlos.prev` is older counts as below the floor.
- then roll the console, then run `carlos system seeds-floor publish --min-release v0.41.0`. until the floor is published, `--seed-file` is refused, and the old floor keeps `--from`, imports and demo claims working as before.
- the publish raises the floor to minimum 4 for the whole deployment. from then on the console refuses `carlos instances create --from`, `carlos instances import` and demo claims in any region that has a box below it, until that box rolls. this replaces the minimum 2 in the anonymous demo note below: the same door now publishes 4.
- a seed file on a customer fleet needs the fleet's one active box on this release, with a fresh heartbeat, keeping each instance in its own directory (the nested layout). a fleet with more than one active box refuses it. the store door now lets a fleet box read `control/seeds-protocol.json`, so it can arm the floor.
- held event streams: one host can now hold 1,000 streams on a box, up from 64. the box's total comes from its memory instead of a fixed 4,096: about 1,000 on a 1 or 2 GiB box, 2,000 at 4 GiB, 4,000 at 8 GiB, never more than its open-file limit allows. streams that arrive through a fleet or link channel are capped at 64 in all.
- platform accounts need nothing: a held customer create is retried at most once every 5 minutes, and expired app-bound customer credentials are swept except under `CARLOS_HOST_CLAIM`.

<!-- DEMO-OPERATOR-DOCS: approved by delegation, Luna copy pass, 2026-11-03 (R22). -->
### Anonymous demo apps in development

Anonymous demos accept a locked Go source archive and keep a local SQLite database for 24 hours. Updates keep the same expiry and database. There are no backups, and data cannot be recovered after box loss. Demos cannot send mail, use object storage or schedules, run sidecars, or use custom domains. With verified email proof, a claim can move the same binary and SQLite data into a permanent app in an account the person chooses.

Keep admission and serving off until the designated dev witness and branch review pass. Local protocol tests do not prove systemd isolation, public DNS, or TLS. Infrastructure work needs approval for its exact scope before anything is created or changed.

Use a dedicated non-ops holding account with no human members or service credentials. It must own only the demo fleet. The fleet must be empty when admission is first enabled. It must contain no ordinary apps or orphaned app objects. Demos stay on their assigned box. Run nested linux-arm64 boxes with host claims off. Root applies the small tier and denies outbound networking to every instance on a demo box. Do not share this fleet with ordinary apps.

Set these variables on the console:

| Variable | Setting |
| --- | --- |
| `CARLOS_DEMO_APPS` | `1` enables admission. Leave it unset to keep admission off. |
| `CARLOS_DEMO_CLAIM` | `1` enables new claims when readiness checks pass. Leave it unset to disable new claims. Other values are configuration errors. |
| `CARLOS_DEMO_ACCOUNT` | The dedicated holding account's sqid. |
| `CARLOS_DEMO_FLEET` | The fleet owned by that account. |
| `CARLOS_DEMO_DOMAIN` | Your bare demo domain, for example `demo.example.com`. It must not overlap the console, primary apps zone, or another domain claim. |
| `CARLOS_DEMO_CREATE_PER_IP_DAY` | Positive integer. Default `30`. IPv6 callers share their /64 budget. |
| `CARLOS_DEMO_CREATE_GLOBAL_DAY` | Positive integer. Default `100`. |
| `CARLOS_DEMO_MAX_LIVE` | Positive integer. Default `20`. Failed and retiring demos keep their place until cleanup completes. |
| `CARLOS_DEMO_EDGE_PROTECTIONS` | `1` enables protections. Leave it unset to keep demos closed. Set it on the console and every demo ingress and serving box. |
| `CARLOS_DEMO_REQUEST_CAP` | Lifetime requests, from `1` to `1000000`. Default `2000`. |
| `CARLOS_DEMO_BANDWIDTH_CAP_BYTES` | Lifetime body bytes, from `1` to `10000000000`. Default `200000000` (200 MB, with 1 MB = 1,000,000 bytes). |

Create the holding account and its demo fleet. Revoke all CLI and service tokens for the account through its service pages, including expired tokens. Only an owner can revoke them, so do this before removing the last owner. Then run `console member -remove <address> "$CARLOS_DEMO_ACCOUNT"` on the console box for each member, leaving the owner until last. Use the console's environment with valid demo settings. You can leave `CARLOS_DEMO_APPS` unset while preparing the account. Only the configured holding account can lose its last owner. It must own `CARLOS_DEMO_FLEET`. The command refuses to remove the last owner while any tokens remain unrevoked and lists them. It reports when no members remain.

Put each demo box's settings in its root-owned `/etc/carlos/host.env`. Set `CARLOS_DEMO_BOX=1` and the same `CARLOS_DEMO_ACCOUNT`, `CARLOS_DEMO_FLEET`, and `CARLOS_DEMO_DOMAIN` tuple as the console. Keep the box's existing `CARLOS_FLEET`, box identity, tunnel credentials, and release public key consistent with that fleet. These are per-box authority settings. Preserve them through host.env rewrites with the same per-box mechanism as `CARLOS_FLEET`. Do not deliver them through shared or regional parameters.

On each designated builder, also set `CARLOS_DEMO_BUILD_WORKER=1`, `CARLOS_DEMO_BUILD_CONCURRENCY=1`, `CARLOS_DEMO_TOOLCHAIN_DIR` to its absolute immutable bundle directory, and `CARLOS_DEMO_CONSOLE_URL` to the console's HTTPS origin, for example [https://console.example.com](https://console.example.com). Preserve these per-box values through rewrites. Concurrency accepts values from `1` through `4`. Each build needs a 1 GiB memory allowance, so keep it at `1` until the box has capacity for more. The console URL must be the console origin, not the tunnel hostname or the operator's CLI setting.

Build the toolchain bundle on the operator side before enabling a worker. Use native linux-arm64 Go 1.26.10 and the Rastrillo v0.30.2 dependency closure in `internal/demobuild/toolchain.lock.json`. Copy the Go distribution into the bundle root, the complete module cache into `mod/`, and a cache prewarmed by an offline build of `internal/console/testdata/demo` into `cache/`. Include Fiesta as embedded starter assets when needed. It is not a Go module. The starter contract permits only standard-library and pinned Rastrillo imports, exact locked module requirements and sums, and no vendor tree, toolchain directive, generator, or alternate dependency inputs.

Make the directory and its ancestors root-owned and safe from agent writes. Bundle files must be regular files with mode `0444` or `0555`. Symlinks, hard links, and unlisted files are refused. Write `MANIFEST` with LF endings and a final LF. Its first lines are `go<TAB>1.26.10` and `modules<TAB><Lock.ModulesDigest()>`. Follow them with one tab-separated row per file other than `MANIFEST`, sorted by relative path: relative path, four-digit octal mode, decimal size, lowercase SHA-256. `Lock.ModulesDigest()` hashes the canonical dependency lock. The worker's bundle digest separately hashes the exact manifest bytes. `host.CheckDemoToolchain` checks the entire bundle. Worker initialization must then pass the nested isolation check and compile its trusted probe in the disposable offline service. There is no download fallback. To replace a bundle, drain builds, install a new immutable directory, update the per-box path, and restart root control.

On every ingress box for the demo domain and every box that can become the housekeeper, set the same `CARLOS_DEMO_ACCOUNT`, `CARLOS_DEMO_FLEET`, and `CARLOS_DEMO_DOMAIN` in root-owned `/etc/carlos/host.env`, without `CARLOS_DEMO_BOX`. Preserve these per-box values through host.env rewrites. The housekeeper is the deployment's certificate issuer and orders the demo wildcard. Give every box that can hold that role the DNS-01 grant on the demo zone, even if it does not serve ingress traffic. The edge reads these settings at startup. Restart `carlos-edge` on each affected box after changing them.

For this protection rollout, keep admission off in the console drop-in and roll the console first. Old consoles reject the new worker heartbeat. Run `carlos system demos serving off`, then roll every public ingress, housekeeper, and demo serving box. Remove or drain any old ingress before opening serving. Confirm that the existing housekeeper wildcard certificate covers the demo names. Use the deployment's existing certificate workflow. This rollout needs no new DNS or certificate resources.

Set `CARLOS_DEMO_CONSOLE_URL` on every demo edge to the exact HTTPS origin in the console's `CONSOLE_ORIGIN`. A mismatched origin can break reporting. Preserve the per-box settings through host.env rewrites and restart affected edges. Verify the worker's `anonymous-demo-v1` readiness and bundle digest, policy lease, and change delivery.

Take down every existing Plan 1 demo through `carlos system demos takedown --host <host>`. Check `takedown-status` until cleanup is complete. Their earlier traffic was never counted, so they cannot be grandfathered or given fresh counters. Once every serving path runs the protected version, run `carlos system demos serving on` and restore admission. The intended first activation is the approved dev rollout when this slice lands. Wider activation waits for the later /start plans.

<!-- DEMO-API-SITE-ROUTE: approved by delegation, Luna copy pass, 2026-11-05. -->
#### Serve the demo API on the site origin

The site host can serve demo requests for create, update, status and claim operations. The alias is off by default. Confirm that the site host is already claimed by the intended account before enabling it. Once the console setting is enabled, only operators can change that host's claim.

Set `CARLOS_DEMO_API_ORIGIN` to the site's HTTPS origin and `CARLOS_DEMO_API_CONSOLE_ORIGIN` to the canonical `CONSOLE_ORIGIN`. Set both on every public ingress that can receive the site, including regions without a local console, and on the console's home edge. Both must be canonical HTTPS DNS origins without ports, paths, credentials, queries or fragments. They must differ. With valid, different values, setting both enables the alias. Setting only one, using a value that is not a valid origin, or setting equal values makes the host-env writer refuse the pair. An edge started with such values by another route also refuses to start.

Deliver both settings through root-owned `/etc/carlos/host.env`. For group boxes, update the operator parameters in every participating region and use the existing `system host-env write --group` workflow without `--install`. Confirm replacement bootstrap releases recognize both names first. Fixed boxes keep their existing host.env workflow. Do not rewrite a fixed box with the group writer.

Roll the edges before the console. Place settings immediately before each roll's restart. Stop at the first box until its startup, ordinary app traffic and alias checks pass. Every ingress needs current signing keys and a usable console route or exact console home. A remote ingress forwards over the existing authenticated backhaul. Missing keys, an unusable console target or a stale home refuse with an empty 503 and `Retry-After: 2`.

After all participating edges pass, set `CONSOLE_DEMO_API_ORIGIN` to the same site origin in root-owned `/etc/systemd/system/console.service.d/40-demo-api.conf`, using a `[Service]` section and `Environment=`. Reload systemd and restart the console as part of its roll. New `statusUrl` values use the site origin. Browser `claimUrl` values keep the console origin and private fragment. Give that link to the human without fetching it. Live app URLs keep their own origin. Claim API paths also use the alias. Browser claim pages and authenticated box callbacks stay on the console origin.

On every public ingress, verify the static `/start` page, an empty uncached 404 for `/api/demo/not-a-route`, and a JSON uncached 404 for a well-formed unknown job ID. Then use an authorized dev demo to check actual create, status and update, source limit and rate limit refusals, client-IP attribution, and absence of cookies or cacheable responses. Keep agent API requests restricted to the site host. Local integration tests do not prove a deployed worker journey.

To roll back, finish or stop active journeys and restore any website consumer that requires the alias. Clear `CONSOLE_DEMO_API_ORIGIN` and restart the console so new links use its original origin. Remove both edge parameters and host.env values, including replacement-box delivery, then restart participating edges with announced downtime. Check one before continuing. Existing returned URLs are not rewritten. The site regains its ordinary `/api/demo/*` behavior. Keep ordinary console and demo services running. No registry migration or worker cleanup is needed for this alias rollback.

#### Smoke check

For the smoke check, gzip a tar archive of the locked starter's files without a wrapper directory. Submit it without logging in to `POST /api/demo/apps` as `application/gzip`; the compressed limit is 5,000,000 bytes. Keep the returned claim token private. Both create and update return `202` with `jobId`, `name`, `statusUrl`, and `expiresAt` (Unix seconds). Create also returns `claimToken`, `claimUrl`, and `claimAvailable` (the current claim readiness result). Send your harness name in `X-Carlos-Client`; the stored value is trimmed to 100 bytes. Poll `statusUrl` (`GET /api/demo/jobs/<jobId>`) until its `state` is `live`. The other states are `building`, `starting`, `failed`, and `superseded`. An earlier job becomes `superseded` when a newer update is accepted, even if the earlier job was live. Use the new update's `statusUrl` to follow its progress. Then GET its exact HTTPS URL and check `X-Carlos-Version`. Write a SQLite value, submit changed source to the same POST endpoint with `Authorization: Bearer <claimToken>`, and verify that a new version serves the saved value. An update must not extend the 24-hour lifetime. An unavailable worker or failed policy check must refuse admission. If a worker has not reconnected after a console restart, create and update return `503` with `Retry-After: 15`. Retry after that many seconds. This refusal does not spend a create or update attempt.

Run `CARLOS_DEMO_DEV_WITNESS=1 go test ./internal/host -run '^TestDemoDevKernelAndPurge$' -count=1 -v` only on an explicitly designated disposable, idle linux-arm64 systemd sandbox. Install the built binary and this checkout's unit templates first. The application witness needs no pre-existing demo drop-ins. The builder witness needs root control active with its worker switch off, concurrency one, and `CARLOS_DEMO_TOOLCHAIN_DIR` pointing at the verified bundle. The root release/adoption gate must be available for the purge witness. The test exercises application and builder isolation, root stop-before-delete, and local protocol and durability checks. A skipped test is outstanding evidence, not a rollout pass. Real DNS, TLS, and fleet activation still need a separately recorded deployment check.

After the smoke check, unset `CARLOS_DEMO_APPS` unless persistent dev admission was approved. Retain the account, fleet, and domain settings, and keep cleanup workers running. The next healthy five-minute expiry pass retires demos at 24 hours. Protected edges refuse new requests at the original expiry and cancel active responses. Cleanup may take longer. Local DB, WAL, SHM, runtime, and build scratch must be removed before the assigned box acknowledges cleanup. Bucket content and the initialization marker must be gone before the place is released. A disconnected box keeps its cleanup obligation until it reconnects. It must not restart the expired demo. Confirm that the job is expired, the host no longer serves, and cleanup is complete before dismantling witness resources. Never reuse public demo hostnames. Keep minimal host tombstones after detailed history ages out.

#### Keeping a demo

Open the returned `claimUrl` in a browser, or use the claim API below. The browser removes the token fragment before exchanging it for a private cookie. Email proof signs a browser user in so they can confirm an account. Keymail addresses finish through browser sign-in; the page identifies the person actually signed in. The person must confirm where to keep the demo, including creation of a new personal account. No account is chosen from their last-used account.

For an agent, use these JSON endpoints on the console:

| Request | Result |
| --- | --- |
| `POST /api/demo/claims` with `claimToken` and `email` | `202` with `state:email_required`, `flowToken` and `expiresAt`. To resend, include the same `flowToken`. Keymail returns `200` with `state:browser_required` and `claimUrl`. |
| `POST /api/demo/claims/verify` with `flowToken` and `code` | Proves the email. Zero memberships creates a personal account under the normal free-account limit; one membership selects it. Several memberships return `state:account_required` and account IDs, names and roles. |
| `POST /api/demo/claims/select` with `flowToken` and `accountId` | Reserves a claim in that exact account if membership and plan limits allow it. Use its sqid, not its name. |
| `GET /api/demo/claims/status` with `Authorization: Bearer <flowToken>` | `202` with `state:claiming`, `phase` and `retryAfter:2`, or `200` with `state:claimed`, `accountId`, `app`, `url` and `next:cli_login`. |

Keep both tokens private. All responses are `no-store`. Proof lasts at most 15 minutes and never beyond the original demo expiry. Resending does not extend it. After reservation, the flow token can only read that operation's status, until the original expiry plus 24 hours. Successful commitment consumes the demo token. It does not issue a CLI or account credential. Use `carlos auth login --console <console URL>` and the ordinary account workflow to deploy subsequent changes.

The response that creates a claim operation also includes `kept_url`, a one-time link to its browser progress and completion page; retries and status polls do not repeat it. Give this link to the person who kept the app.

A claim counts as one app against the chosen account's limits. It briefly stops the source to copy committed SQLite data, including WAL contents. The destination stays gated until verification and commitment. DB plus WAL and the final snapshot each have a 256 MiB limit. Unsupported placement, a full plan or a failed copy cannot create a permanent serving app. Before commitment, recovery must confirm that the destination stopped before releasing the source. If that confirmation is missing, the source stays held. No retry extends the demo's original 24 hours.

After success, the old URL displays a link to the permanent app until the original demo expiry. It never forwards requests automatically. The original hostname is never reused. Generic move, copy and import tools still cannot transfer a demo, and demos have no backup.

#### Claim activation and recovery

The controller activates dev after the branch lands and the gated acceptance checks pass. Keep the production switch unset pending its separately scoped rollout. Set `CARLOS_DEMO_CLAIM=1` in the console's drop-in alongside the existing demo settings. Claims require a configured Keymail path, a connected export-capable demo worker, ordinary nested arm64 placement in the console's data region, no HA or host claims, a policy writer, streaming seed storage and change delivery. Enable the existing shared watch with `CARLOS_CHANGE_INDEX=read`. Every serving edge must report the moved-page and claim-seed capabilities. Without a ready mailer, only Keymail addresses can claim, in the browser; other addresses get `503 unavailable` when they start, so `claimAvailable` can be true while email codes are not. A failed readiness check gives the uniform `503 unavailable`; `claimAvailable` stays false. Readiness successes and failures are cached for 45 seconds, with a separate 10-second check deadline.

Before activation, publish the signed seeds floor with minimum protocol **2** and confirm acceptance on every reader, including rollback binaries. The existing `carlos system seeds-floor publish` door now republishes minimum 2. An old minimum-1 publication is insufficient even when all running binaries are new. Use the existing demo wildcard and housekeeper certificate path. New DNS, IAM or provisioning work requires its own scoped approval.

For rollback, unset `CARLOS_DEMO_CLAIM` and restart the console. New proof, selection, reservation and not-yet-frozen work stop. Retain the demo account, fleet, domain and storage settings. Status, box acknowledgments, committed recovery, abort, retirement and moved notices keep working even with `CARLOS_DEMO_APPS` unset. Do not remove the worker stream or cleanup services while an operation remains pending.

Build test binaries on the workstation. The controller runs the gated `TestDemoClaimDevAcceptance` witnesses with `CARLOS_DEMO_CLAIM_DEV_WITNESS=1` in the designated sandbox after merge. The host witness takes the absolute path to the prebuilt instance-control test binary in `CARLOS_DEMO_CLAIM_INSTANCECTL_TEST_BINARY` and runs its snapshot runtime witness. The console witness runs on the workstation using a private JSON file named by `CARLOS_DEMO_CLAIM_DEV_CONFIG`: `Console`, `SourceURL`, `ClaimToken`, `Email`, `CodeFile`, optional `AccountID`, `OperatorToken`, `ExpectedBody`, `ExpectedVersion` and the original Unix `ExpiresAt`. Prepare the starter with a known value and between two and ten minutes left; the mailbox harness writes the newly sent code to `CodeFile`. The test checks the transfer, old URL expiry and cleanup through APIs. Record email/account selection, plan refusal, actual WAL contents, the artifact digest, destination first replica, the source freeze, destination gate, old URL notice and expiry, root purge acknowledgment, interrupted-copy recovery and small-app claim time under one minute. A skip leaves that evidence outstanding. Local tests use fake root and seed paths and do not authorize activation.

#### Demo traffic and operator controls

Use your configured console as an ops account owner or listed system operator:

```sh
carlos system demos status
carlos system demos serving off
carlos system demos takedown --host shop.example.com
carlos system demos takedown-status --host shop.example.com
carlos system demos reports --limit 50
carlos system demos reports resolve --id <id>
```

Admission controls new creates and updates. Serving off also stops existing demos and refuses creates and updates. Cleanup and reporting remain available. Check serving confirmation separately from cleanup. A stop is pending until the box acknowledges it or its control expires. Protected workers renew through the existing authenticated stream every 10 seconds, with at most 30 seconds of validity from their probe. Output writes have a five-second bound, so confirmation can take 35 seconds. Bytes already handed to the network cannot be recalled. Old workers have no such bound. Keep them drained. Do not downgrade an offline box after it has acknowledged initialization.

Caps are saved when a lifetime is created. Changes affect new demos only. Updates, restarts, and serving off/on preserve counters and the original 24-hour expiry. The assigned box commits each request before dispatch and body bytes before output. Bytes include inserted markup and final compression, but exclude HTTP/TLS framing and uploads. App assets, errors, all app methods, and readiness requests count. HEAD and bodyless responses spend no body bytes. The fixed warning stylesheet, platform refusals, and console reports are excluded overhead.

Failed delivery and short writes can spend allowance that the visitor never receives. There are no refunds. This keeps crash overservice at zero requests and zero bytes. A stream that reaches the byte cap is cut without an appended page. Later requests receive 429. Status reports saved caps and lifecycle, not estimated usage. Exhaustion keeps data and the private token until the original expiry. Claiming is not available yet.

A missing or corrupt local traffic database refuses serving. Never delete or recreate counters to restore allowance. A corrupt traffic database also blocks local retirement, so cleanup can remain pending until storage is repaired. Confirm purge before treating the demo as removed. Data has no backup, and a replacement box cannot grant a fresh allowance.

The warning is removable by the app's own scripts or CSS. The Content Security Policy limits forms, connections, images, and scripts to the same origin. Inline scripts, eval, workers, upgrades, and active document types other than supported HTML are refused. Server cookie Domain attributes are removed. A cookie with an unparseable Expires attribute is dropped. Script-written parent-domain cookies remain a known limit. Keep the private claim link out of pages and reports.

Reports do not trigger automatic takedown or notifications. Review the queue and resolve each report separately. POST attempts have durable IP, host, and global limits. GET and HEAD form requests spend no report-attempt budget and still need ordinary ingress abuse protection. Forwarded reports use the login path's shared edge-proof key cache. A refresh reads two existing key objects at most once per 30 seconds after a successful load. Traffic, counters, status, and the serving switch add no bucket calls. Retirement keeps its existing receipt, tombstone, and cleanup work. Identifying report data is removed seven days after confirmed purge.

During the approved dev check, submit a fresh source fixture, check its version, banner, and policy through every ingress, and verify a saved SQLite value after an update. Use small caps on that fresh lifetime to check stream truncation and 429. Submit, list, and resolve a report. Switch serving off, then take the demo down and confirm purge. Check Chromium, Firefox, and Safari separately. An unrun browser is outstanding evidence. Verify an ordinary app too. If any check fails, leave serving off and admission off while keeping cleanup running. Never roll back to unprotected serving.

<!-- End DEMO-OPERATOR-DOCS. -->

## App config & secrets

Per-app config lives in the deployment bucket
(`apps/<acct>/<app>/config.json`): plain vars via `carlos env`, secrets
sealed client-side via `carlos secrets` — the bucket never sees plaintext.

    carlos secrets genkey                            # mint CARLOS_SECRETS_KEY / CARLOS_SECRETS_PUBKEY
    carlos env set --app keymail LOG_LEVEL=debug
    carlos secrets set --app keymail SES_SECRET=...   # sealed with CARLOS_SECRETS_PUBKEY before upload
    carlos secrets list --app keymail                 # key names only — a value is never readable again

Like `ship`/`promote` (see "From the CLI" above), `env` and `secrets` work
through a logged-in console with no `CARLOS_DEPLOYMENT_BUCKET`/`_DIR` on your
machine at all (issue #43) — `carlos auth login` alone is enough, including
for `secrets set`: with no `CARLOS_SECRETS_PUBKEY` in your own shell, it
seals against the console's own served public key instead (set via
`CARLOS_SECRETS_PUBKEY` in *the console's* environment; the private half
never leaves the hosts that hold it either way). Direct-bucket mode
(`CARLOS_DEPLOYMENT_BUCKET`/`_DIR` set) is unchanged.

The keypair is the mirror image of the release signing pair:
`CARLOS_SECRETS_PUBKEY` only encrypts and can be held widely (CI, laptops
— write-only credentials); `CARLOS_SECRETS_KEY` decrypts and belongs in
exactly two places, your secret manager and every host's
`/etc/carlos/host.env`.

An app on a fleet cannot hold a secret until the fleet has its own secrets key. The key is a pair. The private half stays on your fleet's boxes and the platform never sees it. The public half goes to the console, which seals every secret and credential for the fleet's apps to it.

Make the pair with `carlos secrets genkey`. Put the private half in `/etc/carlos/host.env` on every box as `CARLOS_SECRETS_KEY`, then restart the agent with `systemctl restart carlos-edge`. Register the public half with `carlos fleets secrets-key <name> <pubkey>`. Only an account owner can do that.

Register it with `carlos fleets secrets-key home <pubkey>`, or pass `--file` with a file that holds a `CARLOS_SECRETS_PUBKEY=` line or the bare key. The command prints the key's fingerprint.

`carlos secrets fingerprint` prints the fingerprint of the `CARLOS_SECRETS_KEY` in `/etc/carlos/host.env`, or in the file you name with `--file`. It runs on your machine, calls no console and never prints the key.

A region can have a secrets key of its own (`CONSOLE_REGION_SECRETS_PUBKEYS` on the console, which must stay unset for now: see its entry under the console's settings below). When an app's list of regions names such a region, `carlos secrets set` seals each secret for that region's key as well as the deployment's, and says so. `carlos secrets fingerprint --pubkey <public key>` prints the fingerprint of a public key, so you can compare the key the console holds for a region with the one on its box.

Hosts converge during the hourly root `carlos adopt` pass: with
`CARLOS_SECRETS_KEY` set, each pass materializes the manifest into
`/etc/carlos/apps/<route.Host>.env` (the file `carlos-app@.service`
already reads) and restarts routes whose file changed. With it unset,
config sync is inert — the same convention as every other optional loop.
A write also reaches exec-backed instances in seconds rather than waiting
for that hourly pass (issue #44) via the agent's own fast poll loop; run
`carlos env sync --app <a>` to request convergence on demand.

Operational notes:

- Delivery is split by backing: unit-backed routes (`Backing: "unit"`)
  materialize to `/etc/carlos/apps/<host>.env` via the hourly root
  `carlos adopt`; exec-backed instance routes (socket-upstream)
  materialize to `/data/<host>.config.env` via the agent's in-process
  hourly loop, which also bounces a running instance when its config
  changes. At spawn the instance's own `/data/<host>.env` is layered on
  top — it wins every conflict, so `CARLOS_ADMIN_TOKEN` and box-local
  overrides are never clobbered from the bucket. Addr-upstream
  (proxy-only) routes get no delivery — the process behind them is
  externally managed.
- Migrate an app's config into the bucket *before* enabling
  `CARLOS_SECRETS_KEY` on its hosts: once a manifest object exists for an
  app, the bucket is authoritative for its env files (fully unset ⇒
  converges to empty). An app with no manifest at all is left alone.
- Values are write-only. Rotating the keypair means re-entering every
  secret of every app from its source of record — there is no rewrap yet.

## Domains

Every app has domains as a first-class concept: a **platform domain** it is
born with, and any number of **custom domains** layered on top — each with
DNS and TLS health visible in the console, and point-your-DNS-here guidance
when a custom domain isn't connected yet. The scheme:

    <app>.<account-sqid>.<apps-domain>          kass.bab.oncarlos.com
    <canary>.<app>.<account-sqid>.<apps-domain> pricing.kass.bab.oncarlos.com

The account carries the sqid (base-23 over a frozen no-lookalike alphabet,
encoding the account's minted id — deliberately not configurable, so nobody
can squat a vanity label; custom domains are the vanity mechanism), the app
carries its name — app names are unique per account, not globally. Account #1
is `ops`, the deployment operator's built-in account, created by migration;
CLI-added apps live there, and its sqid (`bab`) is identical on every
deployment. The
console writes `apps/<app>/account.json` at claim time; the agent's
reconcile pass (riding the 5-minute tick) reads those manifests and mints
platform routes, and removes only routes it minted itself — **custom
domains are never touched by reconciliation**. DNS needs one wildcard A
record (`*.<apps-domain>` → edge; RFC 4592 wildcards match multiple
labels); certs come per-host from the edge's existing ACME machinery.

A platform domain is an **alias**: a second name for the app's canonical
route, pointing at the same backend. It is not a lifecycle host — release
adoption and the fleet status counts both skip minted routes, so a
deployment that turns this feature on does not double-stage artifacts or
publish an inflated instance count.

**Three honest limits**, none of them papered over:

- **Minting is additive — an app is never re-homed.** Once an app has a
  platform apex, changing its account does *not* mint a new one or remove
  the old: one app, one apex, and moving an app between accounts is a
  deliberate operator migration (delete the old apex route by hand, let the
  next pass mint the new one), never a silent side effect of editing a
  manifest.
- **A hibernating app's platform domain 502s while the app sleeps.** The
  activator arms on the canonical route only; minted routes deliberately do
  not copy the `hibernate` flag, because a minted route carrying it would
  make the activator spawn a *second* process for the same app against an
  empty `DBPath` — meaningfully worse than a 502. Wake the app through its
  canonical host; the platform domain serves normally once it's up.
- **Canary hosts are minted for static apps only.** For a static app the
  channel genuinely is the backend (the edge resolves the channel pointer
  to find that release's tar), so a canary host serves exactly the canary.
  An instance app's minted canary would only be able to alias the app's
  *stable* process — a URL claiming to serve the canary while proxying
  stable — so none is minted; spawning a real per-host canary instance is
  future work (`carlos canary`), and until it exists the pass logs the gap
  rather than faking it.

**Config surface:**

- `PLATFORM_APPS_DOMAIN` — the deployment's apps domain (flagship:
  `oncarlos.com`), read by `carlos agent`, the edge, and the console (the
  member-facing `carlos instances enable` pins manifests to
  `<sqid>.<this domain>`; the console refuses a malformed value at boot).
  **Unset = the whole feature is inert**: no minting, no manifests read,
  the enable door answers 503 — the same litestream convention as
  everything else here.
- `CONSOLE_RESERVE_PLATFORM_DOMAINS` — set to `true` on a deployment that
  hosts apps for other people (the flagship, carloku). `carlos domains
  attach` then refuses every name under `PLATFORM_APPS_DOMAIN` and under the
  console's own hostname. **Unset = false**: a self-hosted deployment can
  attach any name except the console's own hostname and
  `CONSOLE_DENY_DOMAINS`. A value that is not a boolean stops the console at
  boot.
- `CONSOLE_DENY_DOMAINS`: comma-separated hostnames in the deployment's own domains (flagship: `carloku.com`). `carlos domains attach` refuses each one, and every name under it, to members. An owner of the ops account, or an address on `CARLOS_SYSTEM_OPERATORS`, can still attach one to an app with `carlos domains attach --platform`, and after that only they can change or detach it. The console's own hostnames, the steering host, the tunnel host and, with `CONSOLE_RESERVE_PLATFORM_DOMAINS`, everything under the apps domain stay refused to everyone.
- `CONSOLE_DOMAIN_PROOF` — set to `true` to require proof of control before
  an attached hostname is served: a TXT record at `_carlos-challenge.<host>`
  (`carlos domains verify`). A deployment that hosts apps for other people
  must set it, after the fleet runs a build that knows pending claims.
  **Unset = false**: attach is first-writer-wins, as before. A value that is
  not a boolean stops the console at boot.
- `CONSOLE_SIGNUPS`: who can open an account. `open`, the default, gives every person who signs in an account of their own. `closed` lets only an operator open one: an address on `CARLOS_SYSTEM_OPERATORS`, an owner of the ops account, or somebody given `console grant --operator`. Everybody else can still sign in, and joins an account by invitation. Accounts that already exist are not affected. Any other value stops the console at boot.
- `CONSOLE_MODERATOR_POLICY`: what an agent with a `moderator` credential can suspend. It’s JSON, such as `{"daily_limit": 3, "protected": ["bcd", "ann@example.com"]}`. `daily_limit` counts accounts, people and apps together, over 24 hours. `protected` lists account ids and addresses it can never act on. If you don’t set it, or it can’t be read, agents can look but not suspend. Keep the value private.
- `CONSOLE_DB_BACKUP`: set to `on` to copy the console's own database to the
  deployment bucket as it changes. It holds the accounts, members, app
  records and sign-in keys, and so do its copies, so limit who can read
  `control/console-db/`. Unset or `off`, nothing is copied. Any other value
  stops the console at boot, and so does `on` without
  `CARLOS_DEPLOYMENT_BUCKET`. See
  [The console's database](#the-consoles-database).
- `PLATFORM_EDGE_IPS` — comma-separated edge IPs the DNS health checks
  compare against, read by both the agent (checks) and the console
  (guidance text), so the two can never name different addresses. Default:
  the box's public IP via IMDS, best-effort; if neither is knowable the
  checks stand down and health reads unknown, never a guess.
- `CONSOLE_APP_REGIONS`: `on` lets new apps be given a region other than the
  home. It needs `CONSOLE_HOME_REGION` set too. With the home unnamed, the
  console logs once and leaves app regions off. Default off. Automatic
  placement outside the home also needs `CARLOS_SECRETS_PUBKEY`, so the
  console can check that a box holds the deployment's secrets key.
- `CONSOLE_GEOIP_DB`: the path to an operator-supplied MaxMind-format `.mmdb`.
  DB-IP Lite is recommended, and it requires the attribution the new-app page
  shows. Unset or unusable turns the IP step of the region guess off, and the
  console starts either way. Replace the file by atomic rename, then restart.
  For the platform-wide GeoIP that every edge serves to apps, use
  `carlos system geoip publish` instead (docs/site/cli.md, "Platform GeoIP").
  Uploads are staged in `geoip-staging/` next to `CONSOLE_DB`, which the
  console clears at startup.
- `CONSOLE_REGION_SECRETS_PUBKEYS`: **do not set this yet, in any
  environment.** It is blocked until the console keeps a history of which
  keys each region was given and enforces it at start and when a fleet
  registers a key. Without that history, a key moved from one region to
  another gives the second region's boxes the first region's secrets, and
  nothing notices. The spec's "Before region keys are turned on" has the
  conditions. Once they hold: a secrets key of its own for a region
  other than the home, as `uk=<public key>,de=<public key>`. Make each pair
  with `carlos secrets genkey` and put the private half in that region's
  boxes' `host.env` as `CARLOS_SECRETS_KEY`. Those boxes can then open only
  the secrets of apps whose list of regions names their region. It needs
  `CARLOS_SECRETS_PUBKEY`, and the console refuses to start if a region is
  given the deployment's key or another region's. Unset by default: every
  box holds the deployment's key. The order to switch a region over is in
  `docs/superpowers/specs/2026-12-17-region-secrets-key-design.md`, section 11.
- `CARLOS_SIDECAR_ACCOUNTS`: comma-separated account sqids (not names) that
  may still enable and create native sidecars. Set, every other account gets
  403 `sidecars-paused` from `carlos sidecars enable` and `carlos sidecars
  create`. List, get, wake and delete still work, and existing sidecars keep
  running. Native sidecars run on the flat tier, outside the nested tenants'
  isolation, until nested sidecars land (discussion #370). **Unset or empty =
  no gate.** An entry that is not a sqid stops the console at boot.

**Canonical-host caveat**, stated honestly: an app that pins its own host
(e.g. keymail's `--host keymail.dev`) will redirect or 404 on its platform
domain — correct behavior. Rastrillo apps accept any granted host from day
one; for legacy apps the platform domain is the pre-custom-domain bootstrap
URL.

## Fleet status

Every deployment computes a fleet status view: how many instances are
running, how busy the boxes are, whether replication is healthy — the
CARLOS analogue of Eleven's own status pages. Each box's agent (`carlos
agent`) writes its own snapshot to the deployment bucket every 5 minutes;
whichever box holds the status lease that tick merges every snapshot into
`status/fleet.json` plus the embedded viewer (`status/index.html`,
`status/status.css`) and republishes all three. The edge serves them back
out through a `kind=status` route, bucket-backed with a short cache — no
release machinery involved, no CAS churn, just "read the key, cache it
briefly, serve it."

Three commitments hold end to end, enforced in the writer rather than the
page: the page publishes only fleet-wide aggregates and band words
(`comfortable`/`busy`/`critical`, `plenty`/`getting-full`/`at-capacity`) —
never raw ratios, hostnames, or machine ids. An unknown reading publishes
loudly as `null`, and a box that has stopped reporting renders `stale`,
never silently dropped. App names are opt-in only, via `carlos add
--status-named`, and everything else folds into one honest `apps_unlisted`
count, so the aggregate never lies by omission.

A route added this way is described by no bucket record, so nothing converges
it: its channel and environment are box-local until an instance record adopts
it. A provisioned route's channel is repointed through the record, not here.

**Config surface**: every env var this feature reads, gathered here since
no single reader owns the whole contract:

- `CARLOS_STATUS_BUCKET` / `CARLOS_STATUS_PREFIX` / `CARLOS_STATUS_REGION`
  — read by `carlos agent`'s status loop: the bucket each box writes its
  snapshot to and, when it wins the lease, publishes the merged feed to;
  region also feeds the cross-box status-lease election. **The serving side
  (the edge's `kind=status` route and the console's operator view) must be
  pointed at this same bucket** — nothing enforces that agreement
  automatically, publishing and serving are separately configured. To make
  the common case foolproof, an unset `CARLOS_STATUS_BUCKET` defaults to
  `CARLOS_DEPLOYMENT_BUCKET` (an explicit `CARLOS_STATUS_BUCKET` still
  always wins), so a single-bucket deployment needs only one env var for
  both release adoption and status. Both unset disables the whole loop —
  inert until configured, the same convention litestream replication uses.
  **Honest limitation**: that default only ever resolves to an S3 bucket —
  a deployment adopting from `CARLOS_DEPLOYMENT_DIR` (no bucket at all)
  does not publish fleet status yet; give it its own `CARLOS_STATUS_BUCKET`
  if it wants the page. `CARLOS_STATUS_PREFIX` does double duty: it
  namespaces the status-lease key, AND (customer-fleets plan, Task 5)
  rebases every key the status loop's AND the metrics loop's store
  touches — a fleet box set to `CARLOS_STATUS_PREFIX=fleets/<name>/` writes
  its own status snapshot at `fleets/<name>/status/boxes/<label>.json` and
  its raw/rollup metrics and alert state under `fleets/<name>/metrics/boxes/…`
  and `fleets/<name>/alerts/boxes/…`, instead of the shared paths a platform
  box uses — so neither leaks into the platform's own `fleet.json`,
  monitoring page, or alert webhook. Empty (every platform box today) is a
  pure passthrough. A **publishing** box with a prefix set would relocate
  `status/fleet.json` itself under that prefix too — moot today, since
  nothing sets a prefix on a publishing (non-fleet) box, and a fleet box
  never publishes at all (see `CARLOS_FLEET`, below).
- A box with `CARLOS_HIBERNATE_BUCKET` set but no deployment store
  (`CARLOS_DEPLOYMENT_BUCKET` or `CARLOS_DEPLOYMENT_DIR`) refuses placed exec
  instances, because it cannot tell whether their config is sealed. Set
  `CARLOS_NO_SEALED_CONFIG=1` to say this deployment has none.
- `CARLOS_FLEET` — read by `carlos agent`'s status loop (customer-fleets
  plan, Task 5). Set (to the fleet's name) marks this agent as a fleet box:
  it still self-reports its own snapshot every tick, but never contends for
  the cross-box publish lease and never merges/publishes `status/fleet.json`
  — that feed belongs to the platform's own boxes only. Unset (every
  platform box today) is unaffected.
- `CARLOS_FLEET_BOX` — this box's operator-chosen `fleet_boxes.label`
  (customer-fleets plan, Task 6 fix round). This — NOT the public status
  page's hashed machine-id pseudonym — is the box's real identity: the
  channel name the edge dials is `<fleet>/<label>`, so both the fleet
  binding a box publishes on wake and its own heartbeat filename
  (`fleets/<fleet>/status/boxes/<label>.json`) use it. Optional: defaults to
  `CARLOS_TUNNEL_NAME` with the `<fleet>/` prefix stripped, since a fleet
  box's tunnel name already has this shape. Both the fleet name and the
  resolved label are validated with `registry.ValidTunnelName`; a fleet box
  whose identity fails to resolve refuses (loudly) to arm binding-publish at
  all, and its heartbeat falls back to the hashed pseudonym instead of going
  dark.
- `STATUS_BOX_REGION` — also read by `carlos agent`'s status loop: an
  operator-set, coarse region word (e.g. `"EU · Ireland"`) carried onto
  this box's snapshot verbatim; unset omits the field. Free text the
  operator chooses, never derived from cloud metadata.
  Keep it geographically consistent with the region's place name in the
  console's region picker (for example "EU · Ireland" beside
  "Ireland · Dublin"); it may stay coarser.
- `STATUS_NAME_REGION`: a region code (2 to 8 lowercase letters, `ie`,
  `uk`) that gives this box a display name such as `seamus-minding-ie` on
  the status page and in the console. The name is for people to read.
  Nothing is keyed on it, and the box's label is unchanged. The code is
  public after it is set. If it is unset, the label appears alone, as
  before. Fleet boxes never get a display name.
- `STATUS_HOST` / `STATUS_PUBLIC` — not read by the agent process itself;
  consumed by ops/tofu to decide whether the edge fronts the bucket's
  `status/` prefix with a public hostname. `STATUS_PUBLIC=1` publishes the
  page at `STATUS_HOST`; leaving it unset keeps the feed private, visible
  only to console operators (`console grant --operator <address>`).

**Dry run.** Before pointing a binary at a real bucket, `carlos status
--dry-run <dir>` runs the whole publish pipeline — `CollectBox` →
`WriteBox` → `BuildFleet` → `PublishFleet` — against a scratch directory
stuffed with fixture secrets (hostnames, a machine id, mid-band fractions),
then reads every object it just published back out and fails loudly if any
of them leaked. There is no live-publish CLI verb; the 5-minute loop inside
`carlos agent` is the only publisher.

**Incident fallback, and its actual limits.** The page footer links "if this
page is unreachable" straight at the bucket's own copy of `fleet.json`, but
that link is built client-side from `location.origin` (see
`internal/status/assets/index.html`) — it is only meaningful once you are
*already* viewing the page served from the bucket's own origin (the public
`STATUS_HOST`, or the raw bucket URL). It is not a link that rescues you from
a *down* deployment; if the edge/console are unreachable you won't be looking
at this page's footer in the first place. The real operational fallback for
a down deployment is fetching the objects directly, either the raw bucket
URL in a browser or:

    aws s3 cp s3://<bucket>/status/fleet.json -
    aws s3 cp s3://<bucket>/status/index.html -

One current wrinkle: `index.html` fetched straight from S3 currently
**downloads instead of rendering** in a browser, because the store's `Put`
sets no `Content-Type` and S3 falls back to `application/octet-stream`. It
still opens fine as plain text in an editor, and `aws s3 cp ... - | less`
works, but "open the bucket URL in a browser and read it" doesn't work yet
for the HTML — see the design spec's rollout list (§5) for the queued fix
(setting content-type on publish). `fleet.json` is unaffected (any client
reading raw JSON already expects to view its own headers).

A fully-private deployment (`STATUS_PUBLIC` unset) whose console is down has
no page at all — the `aws s3 cp` fallback above is the entire story there;
nothing papers over it.

## Forwarding between boxes

When a request reaches a box that does not host its app, that box's edge
forwards it to the box that does. This is the backhaul. Every forwarded
request crosses the network twice, so each sending box limits how many it has
open toward any one destination box at a time. It keeps two separate limits:

- `CARLOS_BACKHAUL_MAX_INFLIGHT`: ordinary requests, 64 per destination box
  by default.
- `CARLOS_BACKHAUL_MAX_STREAMS`: WebSockets and other upgraded connections,
  128 per destination box by default. Once the destination box accepts the
  upgrade, the socket keeps its place until it closes, using the socket pool
  rather than ordinary-request capacity. The request to open it counts
  against ordinary-request capacity until acceptance. If the socket pool is
  full when the destination accepts it, the request gets `503` with
  `Retry-After: 2`.

Set either one in the sending box's `/etc/carlos/host.env`, or as a
`/carlos/<deployment>/<region>/` or `/shared/` parameter on a box launched by
its region's group. Restart `carlos-edge` after changing `host.env`. A value
that is not a positive whole number is logged and the default is used.
Neither limit can be turned off.

Keeping sockets in their own limit is what stops them crowding out ordinary
requests, so the defaults stay small. Raise either limit on a sending box if
its real traffic needs more. Each open socket costs about 100 KB of memory on
both the sending box and the destination box. A destination box carries the
sockets of every box that forwards to it, so its worst case is the sum of
their limits. A single limit on the destination box, across all senders, is
planned.

When the request limit is reached, `GET` and `HEAD` requests without a body
wait up to eight seconds for a place. This can happen while the destination
box restarts, or whenever it is busy. Uploads, WebSocket handshakes and other
kinds of request do not wait.

Up to 64 requests can wait for each destination box, and 128 in total on one
sending box. They take turns as places become free. The limit on open
requests stays the same.

When the socket limit is reached, or a request cannot wait or has waited too
long, the sending box returns `503` with `Retry-After: 2`. Its journal has a
line that starts `backhaul to <box>` and names the destination box. A full
pool always takes precedence over fair sharing.

Set `CARLOS_BACKHAUL_FAIR_SHARE` on the sending box in the same way as the
two limits. It controls fair sharing for requests and streams separately
from the rate limit on each app instance. Leave it unset to follow
`CARLOS_RATE_LIMIT` (which defaults to `observe`). The edge logs an invalid
setting and follows `CARLOS_RATE_LIMIT`.

- `off` skips fair sharing.
- `observe` counts what the edge would refuse and logs a sample. It lets
  those requests through.
- `enforce` returns `429` with `Retry-After: 1` for new requests over the
  visitor's share. Existing requests and sockets stay open.

When fair sharing is set to `enforce`, one visitor can hold up to 16 waiting
places for each destination box. Further requests from that visitor get `429`
while those places are taken. With `observe` or `off`, one visitor can fill
the queue.

To return the `503` straight away, set `CARLOS_BACKHAUL_QUEUE` to `off` on
the sending box and restart `carlos-edge`. The default is `on`. The edge logs
an invalid setting and leaves waiting on.

Each pool applies its share once it is at least half full. The edge groups
visitors by IPv4 address or IPv6 /64. The share is 8 requests or 64 sockets,
limited to a quarter of the pool with a minimum of one. At the default
limits that gives each address a share of 8 requests and 32 sockets.

Set `CARLOS_BACKHAUL_CRAWLER_LANE` on the sending box to give crawlers and
scanners a slow lane. Once a request pool is at least half full, all of them
together can hold a quarter of it, which is 16 requests at the default limit.
Below half full they have no limit. Other visitors are not affected.

This setting works separately from fair sharing, so you can enforce one
without the other. Restart `carlos-edge` after changing it.

- `off` skips the crawler limit.
- `observe` counts what the edge would refuse and logs a sample. It lets
  those requests through. This is the default.
- `enforce` returns `429` with `Retry-After: 1` for new crawler requests over
  the limit.

When it is set to `enforce`, crawlers together can also hold up to 16 of the
64 waiting places for each destination box. Further crawler requests get
`429` while those places are taken.

The edge has a list of well-known crawlers and scanners, such as Googlebot
and GPTBot, and looks for those names in the `User-Agent`. A bot that is not
on the list, or that poses as a browser, is not limited.

These are never in the slow lane: uptime and performance monitors such as
Pingdom and Lighthouse, pages an AI assistant fetches for one person such as
ChatGPT-User, and tools such as curl and OkHttp, which mobile apps and
integrations also use. WebSockets have no crawler limit.

The Metrics page does not show crawler counts yet. Look for lines with
`crawler limit` in the sending box’s `carlos-edge` journal. Those lines cover
the pool limit only. Crawlers refused a waiting place are counted under
`share` in the journal’s `forward queue` summary, together with fair sharing
refusals.

On the console's Metrics page, each sending box lists counts by destination
box and pool since its edge started. The counts show refusals at the pool
limit, refusals over a visitor's share and requests the edge would have
refused in `observe` mode. The edge lists up to 64 destinations and groups
any others under `(other)`.

The console shows a `backhaul_shed` warning when a box refuses more than 10
forwarded requests in a minute because a pool is full. The warning clears
after three minutes without a refusal at the pool limit. Refusals by fair
sharing or the crawler limit do not count toward the warning. The box does
not page for it. See [Fleet alerts](#fleet-alerts).

Server-sent events and long polls are ordinary requests here: they hold a
place under `CARLOS_BACKHAUL_MAX_INFLIGHT` for as long as they stay open.

## Host & process monitoring

Operator-grade monitoring layered on top of fleet status: real CPU, memory,
and disk numbers per host and per process, with history, alerting, and a
console dashboard — needles where the public status page shows only band
words. See
the `2026-08-02-host-process-monitoring-design.md` design spec (private `platform-infrastructure` repo)
for the full design.

**Bucket layout:**

- `metrics/boxes/<box>/raw/<YYYY-MM-DD-HH>.json`: 60-second host + per-unit
  samples, one object per UTC hour, retained 48 hours.
- `metrics/boxes/<box>/days/<YYYY-MM-DD>.json`: hourly min/avg/max rollups,
  kept forever (the capacity/trend history).
- `alerts/boxes/<box>.json`: on-box alert state (fire/clear, hysteresis),
  written only when a rule changes. The console's alert engine reads it
  every minute (see [Fleet alerts](#fleet-alerts)).

**Rules sent by the box.** The box's own sinks, the webhook and SNS topic
below, carry only the incident-level rules the console cannot deliver when it
is down: `disk` (the disk is full now) and `engine_silent` (the console's
alert engine has stopped). Every other rule, including the disk forecast,
memory, CPU, mail relay lag and location database, still goes into
`alerts/boxes/<box>.json` on every fire and clear. The console's alert engine
groups those rules and sends them to operators. The box's sinks are a
backstop, not the main channel. When the console is up, `disk` and
`engine_silent` reach people through both the box's sinks and the alert
engine.

**Config surface**, read by the box agent from `/etc/carlos/host.env`:

- `CARLOS_ALERT_WEBHOOK`: optional. The agent POSTs here when `disk` or
  `engine_silent` fires or clears. A Slack incoming-webhook URL (https on
  `hooks.slack.com`) gets Slack's own `{"text": ...}` body, carrying the
  same words as the email, because Slack refuses any other body. Set this
  variable to send those alerts to a Slack channel. Any other URL receives
  the alert event as JSON. Redirects are not followed. Unset skips the
  webhook channel.
- `CARLOS_ALERT_SNS_TOPIC_ARN`: optional. The agent publishes each `disk`
  and `engine_silent` fire and clear to this SNS topic as a plain-text
  email-sized message, signed with the box's instance role (which needs
  `sns:Publish` on the topic). The region is read from the ARN, not from
  `AWS_REGION`. Set it to the box's own region's alerts topic and anyone
  subscribed to that topic gets those two rules by email; every other rule
  reaches people through the console's alert engine instead. Either sink
  works alone and both may be set. A failed send is logged and counted,
  never fatal. The SDK tries a retryable failure up to three times within
  ten seconds. After that, a later tick does not send that alert again,
  unless the same tick's bucket write also failed, which repeats the whole
  transition on the next tick. A value that is not an SNS topic ARN (a
  subscription ARN, for example) is logged and the sink stays off. So does a
  client that cannot be built, which `carlos status --live` shows as
  `alerts=sns-unavailable`.
- With neither sink set, the box says so: the agent logs `NO SINK
  CONFIGURED` at start, and the box's private status snapshot carries
  `metrics.alerts` with both sinks false, which `carlos status --live` prints
  as `alerts=not-delivered`. The console's alert engine raises the
  `alert_delivery_broken` warning for such a box.
- `CARLOS_ALERT_DISK_PCT` / `CARLOS_ALERT_MEM_PCT` / `CARLOS_ALERT_CPU_PCT`:
  optional threshold overrides for the built-in disk / memory / host-CPU
  rules, as percent integers 0-100 (e.g. `95`). Anything else is ignored
  with a log line, and that rule keeps its built-in default.
- `CARLOS_ALERT_DISK_ETA_HOURS`: optional, the disk forecast's threshold in
  hours (default 72). The agent keeps one disk reading a minute for 6 hours
  and takes the trend as the median of the slopes between every pair of
  readings, so a single burst of writes does not read as a trend. The
  `disk_eta` rule fires when the disk is on course to fill within this many
  hours and has stayed so for 2 hours. It clears when the course passes 1.5
  times the threshold, or when the disk stops growing, so deleting files
  clears it. The forecast needs 2 hours of readings, so it says nothing for
  2 hours after the agent starts. Any positive number of hours is accepted;
  anything else keeps 72. While the disk is growing, the box's heartbeat
  carries the forecast as `disk_full_eta_hours`. The variable is read when
  the agent starts.
- `CARLOS_ALERT_ENGINE_BEAT`: set it only on the box that runs the console,
  to the beat file the console's alert engine rewrites after every pass
  that commits: `alert-engine.beat` beside console.db, so
  `/data/console/alert-engine.beat` by default. When that file is more than
  10 minutes old, or has not appeared within 10 minutes of the agent
  starting, the agent fires `engine_silent` through its own sinks. That is
  the one alert that still reaches someone when the console has stopped.
  The agent checks the file with lstat and never follows a symlink; a
  symlink, a directory or a time in the future counts as no beat. An agent
  running as root does not check it at all, because the file is the
  console's to write, and `carlos status --live` says `engine-beat=off
  (agent runs as root, so the backstop is off)`. A watching agent shows
  `engine-beat=on`. A relative path is refused too. When it is unset, the
  other boxes show no `engine-beat` field.

**Console surfaces:**

- `GET /fleet/metrics`: operator-only dashboard, with per-box needles and
  48-hour sparklines, a per-box per-unit table (ordered by CPU, busiest
  first), and active alerts at the top.
- `GET /fleet/alerts` and `/fleet/alerts/history`: operator-only pages for
  current and past fleet alerts (see [Fleet alerts](#fleet-alerts)).
- A "Resources" section on each app's own page: owner-facing, scoped to
  that app's own instances only (current CPU and memory plus 48-hour
  sparklines); never host-level totals or other tenants' units.

The `days/` rollups are written from the first flush onward but nothing
renders them yet — they are the history a later trend view will read.

## The console's database

With `CONSOLE_DB_BACKUP=on`, the console copies each change to its database
to `control/console-db/` in the deployment bucket within a second or two. It
keeps 7 days of history. `/fleet/backups` shows when it last copied, and the
`console_backup` alert tells you if it stops.

To put a copy back, stop the console and run `console restore` on its server,
as the user the console runs as:

```
systemd-run --uid=carlos -p EnvironmentFile=/etc/carlos/console.env \
  --wait --pipe <path to the console binary> restore
```

- `console restore` puts back the newest copy.
- `console restore -at 2026-12-23T14:00:00Z` puts the database back as it was
  at that time or a little before. It is usually less than an hour before, and
  never after.
- `console restore -check` tests that the copy restores, and changes nothing.
  The console can keep running.
- `console restore -if-missing` does nothing if the server already has a
  database or the bucket holds no copy. Run it on a new server before the
  console first starts.
- `console restore -adopt` keeps the database on this server and makes it the
  one the bucket copies. Use it after you move `console.db` by hand.

A restore keeps the database that was there, as
`console.db.before-restore-<time>`. It doesn't bring back
`alert-connectors.key`: on a new server, enter each Slack and webhook
connector again. If the deployment uses platform inference, start the console
and run `carlos inference authority recover`.

A console never copies over a copy that belongs to another database. A new
server that starts with an empty database serves, sends the alert and leaves
the good copy alone until you restore it.

Don't run a separate litestream on `console.db` as well. The console doesn't
start copying while it finds one.

## Fleet alerts

The console runs an alert engine. Once a minute it reads every box's alert
state and heartbeat, groups what is firing into incidents, and sends each
incident to the connectors operators have set up on `/fleet/alerts`. The
engine replaces the old watcher, which mailed each box alert to each
operator separately. The design is
`docs/superpowers/specs/2026-10-30-fleet-alerts-and-traffic-design.md`.

**One console runs it.** The engine runs on one console per deployment. It
starts only on a console without host claims, which is every console today. A
host-claim console logs why it did not start. The operator dashboard lists it
as the "Alert checks" job. A connector key it cannot read and an operator
with no usable connector appear as notes on that job, not as failures.

**Rules.** Each rule is one thing to watch across the fleet:

| Rule | Evaluated on | Level | Default |
|---|---|---|---|
| `disk_eta`, disk full forecast | box | warning | full within 72 hours, held 2 hours (`CARLOS_ALERT_DISK_ETA_HOURS`) |
| `disk`, disk full now | box | incident | 90 percent (`CARLOS_ALERT_DISK_PCT`) |
| `mem`, `cpu` | box | warning | 90 and 95 percent (`CARLOS_ALERT_MEM_PCT`, `CARLOS_ALERT_CPU_PCT`) |
| `lag`, mail relay lag | box | warning | 900 seconds, fixed |
| `geoip`, location database | box | warning | fixed |
| `engine_silent` | the console box's agent | incident | no beat for 10 minutes, fixed (`CARLOS_ALERT_ENGINE_BEAT`) |
| `backhaul_shed`, forwarded requests refused | box | warning (console only) | more than 10 refused at a limit in a minute, clears after three minutes with none, fixed (see [Forwarding between boxes](#forwarding-between-boxes)) |
| `box_silent` | console | incident | no heartbeat for 15 minutes, editable from 5 to 1440 |
| `service_down` | console | incident | a platform service the fleet summary reports down |
| `cert_expiring` | console | warning | a served host's certificate expires within 14 days, editable from 1 to 60 |
| `alert_delivery_broken` | console | warning | a box with no sink of its own (`alerts=not-delivered`) |
| `seal_key` | console | incident | the connector key cannot be used, or a connector needs its URL again |
| `console_backup` | console | incident | the console's database has not been copied for 20 minutes, or its copy belongs to another console, fixed (`CONSOLE_DB_BACKUP`) |

Box rules keep their thresholds in each box's `host.env`; the page shows
them read-only with the variable's name. Each rule is on or off. A rule
that is off still records incidents in History but sends nothing. Each
enabled rule sends to every confirmed connector unless the operator selects
a subset. The page shows how often it fired in the last 30 days and how
often it cleared within 10 minutes, which helps identify noisy rules.

If a source stops reporting, such as a box silent for over a day or a service
gone from the fleet summary, it leaves its open incidents. When an incident
has nothing left in it, it closes as "no further reports" rather than
"cleared".

**Connectors** are where alerts go. Each connector is verified before it
receives anything beyond its confirmation:

- **Slack**: an incoming-webhook URL on `https://hooks.slack.com/`. The
  console posts a test message carrying a confirm link. Opening the link
  and pressing Confirm turns the connector on, which proves someone in the
  channel saw it.
- **Email**: an address. The console sends a confirm link, valid for 7
  days, and nothing else goes to the address until it is used. Email goes
  through Keymail first and then SES, like the console's other mail.
- **Webhook**: an https URL on port 443. The console sends a signed test
  when it is added, and the connector is on once a test gets a 2xx answer.

Every email and Slack alert carries an unsubscribe link that turns that
connector off, and nothing else.

Confirmation messages are limited to 5 per hour and 20 per day. Test sends
are limited to 10 per hour for each connector. The first time the engine sees
an operator, it creates an already-confirmed email connector for that
operator's sign-in address. A deleted connector stays deleted. Revoking an
operator removes the connector and stops anything queued for it. Granting the
role again creates a new connector.

Slack and webhook URLs are secrets. The console seals them at rest and
never shows them again: the page shows the host and the last four
characters. Every send checks the URL again: https on port 443, Slack only
on `hooks.slack.com`, and the address actually dialled may not be loopback,
private, link-local, CGNAT (Tailscale's `100.64.0.0/10` among them) or a
cloud metadata address. No proxy is used, redirects are not followed, at
most 1 KiB of the answer is read, and a send gives up after 5 seconds. A
failed send is recorded as a category (timeout, refused, TLS, status 500
and so on), never with its URL.

A connector that fails is retried after 1 minute, then at doubling intervals
up to 12 hours. A connector that has failed for 24 hours is suspended, and
the operators are told once. A successful test reactivates a suspended
connector. A connector its recipient unsubscribed stays off until the
recipient opens a confirm link sent after the unsubscribe: a Slack
connector's test carries one, and an email connector gets one from "Send a
new confirm link".

**Messages.** Every message says what is wrong, how much time there is to
act, and what to do. It links to the incident and to a snooze page for that
rule on that box, service or host. Snooze periods are 1 hour, 1 day or 1
week. The noise rules:

- The first message waits until the incident is 5 minutes old and lists
  everything affected so far, so one rule firing on several boxes is one
  message. An incident that fires and clears inside those 5 minutes sends
  nothing.
- A box (or service, or host) joining an open incident sends nothing until
  the incident is 30 minutes old, then at most one "now also" message an
  hour.
- Nothing repeats while a condition holds, except one reminder a day for an
  incident open over 24 hours. A clear sends one message.
- A rule that fires 3 times in an hour on one box becomes one open incident
  marked as flapping. It stays marked as flapping until an hour passes with
  no firing.

The links in messages go to `/alerts/confirm/<token>`,
`/alerts/unsubscribe/<token>` and `/alerts/snooze/<token>`. The token is the
only credential: 32 random bytes, stored hashed, good for one action on one
connector or incident. Opening a link only shows a page with a button, and
only pressing it acts, so a mail scanner that opens every link changes
nothing. Snooze links last 30 days.

**Webhook body.** JSON with `"v":1`: `delivery_id`, `scope`, `rule`,
`level`, `kind` (fire, clear, update, reminder or verify), `subject`,
`members`, `what`, `how_long`, `what_to_do`, `at`, `incident_url` and
`snooze_url`. Each request carries the header
`Carlos-Signature: t=<unix seconds>,ed25519=<base64>`, an Ed25519 signature
over `carlos-alert`, a newline, `t`, a newline and the body. The
`carlos-alert` label prevents a mail event from passing as an alert. The
public key is on `/fleet/alerts` and served as bare base64 text at
`GET /alerts/signing-key`, so receivers outside CARLOS can check it.

**Delivery is at least once.** Each incident change and the messages it
queues are committed in one SQLite transaction, so a console that dies
mid-pass loses nothing. A console that dies after a send but before
recording it sends that one message again when it comes back. Webhook
receivers drop repeats by `delivery_id`. Slack and email do not deduplicate
them, so a rare duplicate can occur.

**The connector key and restores.** The seal key is a 32-byte AES-256-GCM
key in its own 0600 file beside console.db, `alert-connectors.key`
(`/data/console/alert-connectors.key` by default). It is kept out of the
database on purpose: console.db is replicated to the bucket, and a replica
or backup alone must not reveal a Slack URL. Back up the key file
separately. The console creates it on its first pass, and only when the
path does not exist at all. After a restore from the replica alone, the
console makes a fresh key, every Slack and webhook connector shows "Enter
the URL again" and is skipped, and `seal_key` fires. Email connectors keep
working, because addresses are not sealed. A key file that exists but
cannot be read, or is the wrong size, is never replaced: Slack and webhook
connectors are held, `seal_key` fires, and the "Alert checks" job says so
on every pass.

**When the engine took over** it read what the old watcher had already
mailed, so a rule that was already firing was not announced a second time.

**Current scope.** The engine sends no SMS, account alerts or app alerts. It
covers operator fleet alerts only. The console's one-off pages (moves
recovery, egress conflict, lifetimes, claim loss) still go through
`alerting.Page`, which is armed only on host-claim consoles, as before.

## App capabilities

A handful of apps need more from the platform than the `carlos-app@<host>`
template gives every instance for free — a subcommand other than `serve`, a
privileged port, the TLS certificate of its own hostname, the box's cloud
instance role, or the resource headroom a document-conversion engine needs.
Rather than hand-provision a bespoke unit per app, a release **declares** what
it needs and the platform decides how — and whether — to provide it, from a
closed vocabulary of nine names. See the
`2026-08-03-app-capabilities-design.md` design spec (private
`platform-infrastructure` repo) for the full design; this section is the
operator-facing summary.

**The manifest shape** — an optional `capabilities` object on the release
manifest, additive to schema 1 (a manifest with no `capabilities` key parses
as "none", today's behaviour byte for byte):

    "capabilities": {
      "v": 1,
      "command": "relay",
      "daemon": true,
      "children": true,
      "runtime_dir": "keymail",
      "ports": [ { "port": 25, "name": "mx" } ],
      "data": { "replicate": "app" },
      "host_role": true
    }

A document-conversion engine (Gotenberg, an OCR service) declares a different
shape — `host_role` and `doc_engine` are mutually exclusive and a manifest
carrying both is refused at ship, because `host_role` re-opens the cloud
metadata address and `doc_engine` exists to fence the engine's egress away
from private networks:

    "capabilities": {
      "v": 1,
      "daemon": true,
      "children": true,
      "doc_engine": true
    }

For most apps, the [platform PDF service](docs/site/pdfs.md) is simpler than running your own engine with `doc_engine`.

For video and audio, [media conversion](docs/site/media-conversion.md) runs in the region of the app's store, and a store in a region with no conversion engine is refused rather than converted elsewhere.

`command`, `daemon`, `children`, `runtime_dir` and `data` are self-service —
they shape only the app's own sandbox and materialize from the manifest alone.
`ports`, `host_role`, `doc_engine` and `tls_cert` are operator-consented:
declaring one asks for it, but nothing materializes until an operator has
granted it **on that specific box**, because the resource (a privileged port,
the box's IAM role, a hostname's private key, the private-network egress fence
that pays for a conversion engine's JIT and memory headroom) is box-local, not
fleet-wide.

**Declaring a capability** rides `carlos ship --capabilities <file.json>`,
where the file holds exactly the `capabilities` object above (not a whole
manifest). The same strict decoder and validation gate ship and adopt both
run: an unknown capability name or field, a bad charset, a reserved
`runtime_dir`, or an out-of-range/reserved port is refused at the ship
terminal, where a human is standing to read it — no per-capability flags,
because a flag vocabulary would drift from `internal/caps`'s own.

**Granting a capability** is `carlos route`, per route, per box:

    carlos route --host keymail.dev --backing unit      # first: grants need it
    carlos route --host keymail.dev --grant port:25
    carlos route --host keymail.dev --grant host-role
    carlos route --host gotenberg.docs.example.com --grant doc-engine
    carlos route --host mail.example.com --grant tls-cert
    carlos route --host keymail.dev --revoke port:25
    carlos route --host keymail.dev --hibernate=false

Each of `--backing`, `--grant`/`--revoke` and `--hibernate` is its own operation:
they require `--host` (never `--app` — a bulk grant is precisely the operation
nobody should be able to type by accident), and none of them combines with
another, or with `--channel`/`--environment`, in one invocation.

The order above is not cosmetic. **A grant requires unit backing**: a route
that is not a `kind=instance`, `backing=unit` row has nothing for a grant to
materialize into, so `--grant`/`--revoke` are refused there, and grants cannot
be staged ahead of a migration. `--backing unit` is the switch that moves a
route from an agent-run exec child onto a `carlos-app@<host>` systemd
instance; an exec-backed route that declares capabilities materializes
nothing and is advised once per pass until it is switched over (see the
design's §5 migration steps). Stamping it arms the **hourly**
`carlos-adopt.timer`, and `carlos adopt` for a `daemon` route enables and
STARTS the service — so the data copy comes before the stamp, not after it.

**Unit backing is for operator-trusted tenants only.** A `carlos-app@<host>`
tenant can reach loopback, the VPC and abstract unix sockets, so never set
`--backing unit` for a tenant you would not give a shell on the box.

A declared-but-ungranted capability does not fail the app or fail adoption:
the drop-in simply is not written, and the hourly adopt pass logs one line
naming the route, the capability, and the exact grant command. The mirror
line is there too — a token this box has granted that the live release no
longer declares materializes nothing, and is named with the revoke command
rather than left sitting in the registry looking like live authority.

**`doc-engine` carries two box preconditions** the platform cannot check for
you, which is what makes granting it an operator decision rather than a
checkbox. The grant buys the app JIT memory and a raised resource tier, and
in the same drop-in fences its egress away from every private network range —
RFC1918, link-local, CGNAT, IPv6 ULA and the NAT64 prefix — because a
conversion engine fetches whatever URLs the documents handed to it name, and
an unfenced one is an SSRF proxy into the VPC. Two consequences:

- **The box must hand the tenant a loopback DNS resolver.** The fence
  deliberately leaves 127.0.0.0/8 open — the engine drives its own Chromium
  and LibreOffice over loopback — but it closes 10.0.0.0/8, and on AWS the
  VPC resolver lives inside that range (VPC base + 2). A box running
  systemd-resolved on 127.0.0.53 resolves through loopback and the fence is
  transparent; a box pointing tenants straight at the VPC resolver gives them
  an engine that cannot resolve a hostname.
- **The box should be dedicated.** Loopback staying open means an SSRF'd
  engine can still reach anything listening on 127.0.0.1 on its own box — a
  co-tenant console, a co-tenant's loopback-bound upstream. The fence closes
  the network half of that risk; not co-locating tenants closes the rest.
  Run `doc-engine` routes on a box of their own.

**`tls-cert` gives an app the certificate for its own hostname.** The edge
handles TLS for web traffic, but a granted port goes straight to the app. An
app that speaks IMAP on 993 or SMTP on 465 has to do TLS itself, so it needs
the certificate the edge already holds.

The release declares `"tls_cert": true` and the operator grants `tls-cert`.
The app then finds a `CARLOS_TLS_FILE` environment variable naming one file:
the private key, followed by the certificate chain. Read the file once and
take both from it. Software that wants separate certificate and key files can
be given the same path twice.

- **Read the file again to pick up a renewal.** The platform swaps in the new
  file and does not restart the app. Software that opens the path twice can
  catch the swap halfway and see a key that doesn't match; loading again fixes
  it.
- **The file may not be there at first.** Right after a grant, the app can
  start before its certificate arrives. It should keep running and try again.
- **Only a certificate for exactly that hostname is handed over.** A hostname
  covered by a wildcard certificate gets nothing, because a wildcard's key
  would work for its sibling hostnames too. Aliases and imported certificates
  aren't included either.

Granting it hands the app a private key. If the app is compromised, someone
could impersonate that hostname, website included, until the certificate
expires or is revoked.

**Deploy order is pinned**, same rule and reason as scoped signing keys: the
platform binaries that understand a capability name have to be on the box
*before* a release declaring it, never after. An older binary meeting a
manifest it does not understand refuses the version on that box — not
staged, not pointed at — rather than materialize a unit missing something
the app says it needs.

**"Platform binaries" includes the console binary**, and on the flagship that
is the one that matters: `carlos ship` in API mode posts through the console,
so the console is what either understands the `capabilities` key or silently
drops it as an unknown JSON field — storing a manifest that declares nothing,
which on a box is the instruction to REMOVE the drop-ins. The ship response
therefore echoes the capability block it stored, and `carlos ship` fails hard
when it sent a block and gets no echo back ("this console does not understand
capability declarations — update the console binary first, or ship without
`--capabilities`"). Update the console before shipping a capability-bearing
release.

**What refuses vs what leaves alone** — the distinction that matters most:

- An unreadable or unresolved staged manifest **leaves every drop-in exactly
  as it is** and logs once per pass. A bucket hiccup must never strip `:25`
  off a running mail server.
- A manifest that actually resolves and no longer declares a capability (or
  a grant that gets revoked) **removes** the generated drop-in.
- A hand-edited drop-in — anything at the generated path without the
  `# GENERATED by carlos adopt — do not hand-edit` marker on its first
  line — is never overwritten and never deleted; it is reported and that
  unit's half is skipped while the other half still converges.
- An unknown capability name or an unsupported `"v"` refuses the *version on
  that box*, not the whole fleet — the box keeps serving what it already
  runs.

Console gets, at most, a read-only line beside each route's other facts —
"granted: host-role, port:25" for a route with grants, nothing at all
otherwise, and only on routes belonging to the account whose page it is.
There is no console UI for granting or revoking; grants stay a `carlos route`
operation on the box, and nothing about the console's
sign-in/session/CSRF/owner gates changes.

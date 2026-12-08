# Inference gateway, plan 3: approved box copy and docs text

Approved by delegated Luna pass per Paul's standing rule of 2026-10-24/25
(memory: large-copy-decks-delegated). Only the strings Luna flags go back
to Paul; this pass flagged none that needs him (below).

Luna (gpt-6-luna) reviewed 87 drafted strings (86 keyed strings plus the
`carlos inference` usage text), the `restore confirm` printout layout, the
`### carlos inference` reference section and the `docs/site/inference.md`
page on 2026-12-01. Brief:
`docs/superpowers/specs/LUNA-COPY-BRIEF-INFERENCE-BOX.md`; result, unedited:
`docs/superpowers/specs/LUNA-COPY-RESULT-INFERENCE-BOX.md`. Luna changed 40
keyed strings. 34 are taken as Luna wrote them; 6 keep the original, each
for a reason below. The usage text is unchanged. The printout takes Luna's
two semicolons. The docs text is Luna's, with three fact fixes (below).

**Docs fix 2, 2026-12-01.** Approved by a second delegated Luna pass per
the same standing rule. The Tasks 7 to 9 review (Astra r1, findings 1 and
2) found two inherited defects in the docs text: the Pi block told readers
to paste a task token into `apiKey`, which goes stale within 15 minutes,
against the coordinator's relay ruling; and "How long a stream can run"
advised renewing more often, which retires tokens and cuts their streams.
Luna (gpt-6-luna) reviewed five strings: the section body, the first Pi
bullet, a new paragraph on `apiKey` and the relay, and the nav label and
blurb. Brief: `docs/superpowers/specs/LUNA-COPY-BRIEF-INFERENCE-DOCS-2.md`;
result, unedited: `docs/superpowers/specs/LUNA-COPY-RESULT-INFERENCE-DOCS-2.md`.
All five are taken as Luna wrote them. Luna kept the nav label
("Inference") and blurb (the page's first sentence) unchanged, so
`docs/site/nav.json` is unchanged. The Pi block's `apiKey` placeholder is
now `API_KEY`. Luna flagged nothing. The page text below carries the fix;
spec §4.2 carries the matching revision 8.2 note.

Plan 3 tasks 1 to 4 and 9 use this text verbatim, and
`approved_inference_box_copy_test.go` pins it (Task 1 creates it for its own
refusals, tasks 2 to 4 extend it; preflight F25).

## How the strings are used

- **CLI refusals** are returned as errors and printed after the leaf's
  prefix: `carlos inference serve: `, `carlos inference replicate: ` or
  `carlos inference restore confirm: `. The approved text is what follows
  the prefix.
- **Journal lines** (`keyfile.alert`, `keyfile.restart`, `serve.label_*`,
  `serve.pending`, `replicate.waiting`, `replicate.confirm_error`,
  `flush.nothing`, `flush.shipped`) go through the unit's `Logf` exactly.
  `keyfile.alert` keeps the house `ALERT:` prefix (as the mailer's).
- **Restore reasons** (`reason.*`) fill `Evidence.Reason`, `serve.pending`
  and `print.header`. Ensure returns `reason.new` or `reason.restored`;
  Serve uses `reason.changed` when Ensure returned `""` (the file was
  present), which also covers a restart while pending (preflight F14).
  Task 10 matches the substrings "new database", "restored from the
  replica" and "file changed".
- **Confirm outcomes** (Task 2's protocol): 409 not pending,
  `confirm.not_pending`; 409 wrong fingerprint, `confirm.mismatch`; 200,
  `confirm.ok`, exit 0; 200 with `recovery_error`,
  `confirm.recovery_failed`, exit 1; 503 `confirmed:false`,
  `confirm.not_confirmed`, exit 1 (preflight F13); 503 `state:unknown`,
  `confirm.unknown`, exit 1. 403 from the socket, `confirm.forbidden`;
  not root before dialing, `confirm.not_root`; socket absent or refused,
  `confirm.gateway_down`.
- **The three `-flush` lines** (Task 3): `flush.nothing`, `flush.shipped`,
  `flush.behind`. `flush.confirm_error` is Flush's error on a `Confirmed`
  error (preflight F12); `replicate.confirm_error` is Replicate's log line
  for the same case, and it keeps waiting.
- **`env.root`** is the one euid-0 refusal for `serve`, `replicate` and
  `replicate -flush`. `env.no_store` and `env.fleet`: neither variable set,
  without and with `CARLOS_FLEET`. A bad `CARLOS_RELEASE_PUBKEY` uses
  `release.ParsePublicKey`'s own text with `src` `CARLOS_RELEASE_PUBKEY`.
- **`keyfile.syntax`** takes the decoder's byte offset only. Never wrap a
  `json.SyntaxError`'s text: it can quote a byte of the file, which may be
  a key byte. `keyfile.unknown_field` takes the field name as JSON quotes
  it.
- **`keyfile.bad_caps`** wraps `wire.Caps.Validate()`'s text (preflight F4).

## How the placeholders fill

- Key file strings: the file path first, then the vendor name where there
  is a second `%s`, never a key byte. `keyfile.mode`: path, then the mode
  as `fs.FileMode` prints it. `keyfile.owner`: path, then `uid:gid`.
  `keyfile.alert`: path, then the failed check in the refusal's own words.
- `serve.label_invalid`: the label as read. `serve.vendor`: vendor name,
  then the adapter's error.
- `replicate.old_litestream`: `inferencebox.LitestreamBin`, then the
  trimmed version output.
- `flush.shipped`: the final `write_seq` (`%d`, an `int64`, preflight F17).
  `flush.behind`: local `write_seq`, local marker, replica `write_seq`,
  replica marker; a missing marker prints as `none`.
- `print.fact_restored`, `print.fact_hb`: a time, then a revision.
  `print.object_expired`: revision, then a time. `print.refused`:
  `<account> <count>` pairs joined by `, `, accounts sorted.
- Every time in the printout is UTC, `2006-01-02 15:04:05Z`. Every amount
  is the micro-unit value with six decimals, a space and the currency code
  (`41.250000 eur`).

## The printout, as approved (Task 2)

The UX pass (Task 0 Step 1) ordered it: the state and why, this box's
label against `gateway_box`, the move hint; the facts, restored beside
heartbeats; balances; credits beside the signed object's entries; then the
one command, then the warning. Checked at 80 columns with three accounts.

Rules the code follows:

- `print.move_hint` and `print.not_move` print only when the signed
  object's `gateway_box` is not this box's label. With no verified object,
  `print.gateway_box_unknown` and no hint.
- Summary rows: `print.src_restored`, then one `print.src_hb` row for the
  `gateway_box`'s heartbeat, then one for this box's if its label differs.
  Labels sit in a 21-column field. A value that runs past column 80 wraps
  with a hanging indent to column 22.
- A heartbeat whose `authority_error` contains `restore_pending` shows
  `print.hb_pending` (preflight F9). Absent, `print.hb_missing`; a read
  error, `print.hb_unreadable`.
- The tables compare with one heartbeat: the newest readable one by
  `written_at` that is not `restore_pending`. Its row gets `print.newest`.
  If there is none, the heartbeat columns print `print.none` and
  `print.no_comparison` follows the summary.
- Balances list every account in the restored facts or in the compared
  heartbeat, sorted. Credits list every account in either or in the
  signed object, sorted; counts are ids. "signed, not restored" counts
  ids in the signed object that the restored facts lack.
  `print.signed_will_apply` prints only when that column has a non-zero
  value. `print.refused` (HeartbeatFacts' `CreditsRefused`, outside the
  fingerprint, preflight F15) prints only when non-empty.
- An expired object: `print.object_expired` after the credits table, and
  its credits are still counted (preflight F8). A bad signature:
  `print.object_bad`, and the signed-object columns print `print.none`.
- Not pending: `confirm.not_pending` instead of the printout.

```text
restore pending: restored from the replica
the gateway on this box serves nothing until this database is confirmed

this box       box-a1
gateway_box    box-old (the signed object names another box)
moving the gateway here? confirm, then set CONSOLE_INFERENCE_BOX to box-a1
otherwise, do not confirm on this box

restored database    last settlement 2026-11-30 14:02:11Z, revision 412
heartbeat box-old    written 2026-11-30 14:03:05Z, revision 412 (newest;
                     compared below)
heartbeat box-a1     none in the bucket

available balance, by account
  account    restored            heartbeat
  k3x9a      41.250000 eur       41.250000 eur
  p7q2m      0.000000 usd        0.000000 usd
  zz81c      1200.500000 eur     1180.500000 eur

credit ids applied, by account
             restored   heartbeat   signed    signed, not
  account    all time   90 days     object    restored
  k3x9a      12         12          12        0
  p7q2m      3          3           4         1
  zz81c      40         40          40        0
the gateway applies signed credits it has not restored once it serves
refused credit ids, not counted above: k3x9a 1

facts captured at 2026-11-30 14:05:40Z, when the gateway started

to serve this database, run:
  carlos inference restore confirm -accept 3f9a0c1d2e4b5a69
if anything looks wrong, do not confirm; stop carlos-inference.service and
restore again
```

## The usage text, as approved (Task 4, `usage.inference`)

Plan 4 Task 9 added its customer and operator verbs above these three
(preflight F1); the text is section A's of
`docs/superpowers/notes/inference-console-copy.md`, and
`TestApprovedUsageInference` pins this one copy.

```text
usage: carlos inference <command>

  enable -app <app>
      give an app a key to call models; it arrives as CARLOS_INFERENCE in
      the app's config
  disable -app <app>
      retire the app's key and remove CARLOS_INFERENCE from its config
  status [-app <app>]
      show the account's balance and apps, or one app's key and routes
  models
      list the models your account can call, with prices per million tokens
  credit -account <sqid> -amount <n> [-currency <c>] [-note <text>]
      operator: add credit to an account and wait for the gateway to apply
      it
  credit wait <id>
      operator: wait again for the gateway to apply a saved credit
  alias set <name> -vendor <v> -model <m> -input-cap <n> -max-tokens <n>
      -max-tokens-cap <n> [-reasoning -efforts <list> -reasoning-in-cap]
      operator: set a model name and its vendor model
  price set -alias <a> (-currency <c> | -vendor) -input <n> -output <n>
      [-cached-input <n>]
      operator: set an alias's price per million tokens, or its vendor cost
  authority recover [-confirm]
      operator: after a console restore or move, retire every app key and
      publish again; without -confirm, show the plan only
  restore confirm [-accept <fingerprint>]
      show what a new or restored database holds; with -accept, let the
      gateway serve it (as root, on the gateway box)
  serve
      run the gateway; carlos-inference.service runs this, not you
  replicate [-flush]
      run the gateway's replicator; carlos-inference-litestream.service
      runs this, and -flush as its stop step, not you

enable, disable, status and models also take -account <sqid|name> and
-json. credit, alias, price and authority need a system operator
(CARLOS_SYSTEM_OPERATORS).
```

## Approved strings

`status`: `Luna` is Luna's text; `unchanged` is the draft, which Luna kept;
`original kept` is the draft over Luna's change, for the reason below.

| key | task | where | status | approved |
|---|---|---|---|---|
| `usage.restore` | 2 | `carlos inference restore` with no verb | unchanged | usage: carlos inference restore confirm [-accept <fingerprint>] |
| `flag.accept` | 2 | `-accept` flag help | Luna | the fingerprint printed by restore confirm; the gateway then serves that database |
| `flag.flush` | 3 | `replicate -flush` flag help | Luna | wait for the replica to hold the database's final write, then exit (the replicator unit's stop step) |
| `env.no_store` | 1 | serve, replicate, flush refusal | Luna | neither CARLOS_DEPLOYMENT_BUCKET nor CARLOS_DEPLOYMENT_DIR is set; this gateway runs only on a platform box |
| `env.fleet` | 1 | same, when `CARLOS_FLEET` is set | Luna | CARLOS_FLEET is set; this gateway runs only on a platform box because its store must write to the deployment bucket |
| `env.no_pubkey` | 1 | same | unchanged | CARLOS_RELEASE_PUBKEY is not set; add it to /etc/carlos/host.env, then restart carlos-inference.service |
| `env.root` | 1 | same, as root | Luna | refusing to run as root: root-owned -wal or -shm files would lock carlos-inference out of its database; run this as carlos-inference |
| `keyfile.missing` | 1 | serve, no key file | Luna | %s does not exist; place the vendor key file there (mode 0640, owner root:carlos-inference), then start carlos-inference.service |
| `keyfile.too_large` | 1 | serve, and key reload | Luna | %s is over 64 KiB; check that the vendor key file contains only the required settings |
| `keyfile.mode` | 1 | same | original kept | %s has mode %s; it must be a regular file with mode 0640 |
| `keyfile.owner` | 1 | same | Luna | %s is owned by %s; set its owner to root:carlos-inference |
| `keyfile.syntax` | 1 | same | Luna | %s is not valid JSON (error at byte %d); fix the JSON at that position |
| `keyfile.unknown_field` | 1 | same | Luna | %s has an unknown field %s; remove it or use a supported field |
| `keyfile.version` | 1 | same | Luna | %s: v must be 1; set v to 1 |
| `keyfile.no_vendors` | 1 | same | Luna | %s names no vendor; add a vendor under vendors |
| `keyfile.bad_name` | 1 | same | Luna | %s: vendor name %s must be 1 to 32 lower-case letters, digits or hyphens; rename it |
| `keyfile.empty_key` | 1 | same | Luna | %s: vendor %s has an empty key; add its key |
| `keyfile.no_caps` | 1 | same | unchanged | %s: vendor %s has no caps; add the caps object for its provider |
| `keyfile.bad_caps` | 1 | same | unchanged | %s: vendor %s: caps: %s |
| `keyfile.bad_base_url` | 1 | same | Luna | %s: vendor %s: base_url must start with https://, or use http:// only for a loopback address |
| `keyfile.alert` | 1 | gateway journal, a bad rewrite of the key file | original kept | ALERT: vendor key file %s not reloaded: %s; the keys loaded before stay in use |
| `keyfile.restart` | 1 | gateway journal, a structural change | Luna | vendor key file %s: vendor %s was added or removed, or its base_url or caps changed; restart carlos-inference.service to apply the change |
| `serve.label_empty` | 4 | gateway journal, at start | Luna | waiting for this box's label; the gateway starts when the label is set |
| `serve.label_invalid` | 4 | gateway journal, at start | original kept | waiting for a valid box label: %s is not one |
| `serve.pending` | 4 | gateway journal, at start | unchanged | restore pending (%s): the gateway serves nothing until root runs carlos inference restore confirm on this box |
| `serve.vendor` | 4 | serve refusal | unchanged | vendor %s: %s |
| `serve.recover` | 4 | serve refusal (the unit restarts) | Luna | recovery at start failed: %s; the unit will restart and try again |
| `ensure.remove` | 3 | serve refusal, before a restore | Luna | cannot remove %s before restoring: %s; check the error, then retry the restore |
| `ensure.list` | 3 | serve refusal | Luna | cannot list the replica, so no database was created: %s; fix replica access, then retry |
| `ensure.restore` | 3 | serve refusal | Luna | restoring from the replica failed: %s; fix the error, then retry |
| `ensure.check` | 3 | serve refusal | Luna | the restored database failed its check and was not used: %s; fix the cause, then restore again |
| `replicate.waiting` | 3 | replicator journal, once | unchanged | waiting for carlos inference restore confirm: nothing is replicated until the database is confirmed |
| `replicate.confirm_error` | 3 | replicator journal | unchanged | cannot read whether the database is confirmed: %s; checking again in 10 s |
| `replicate.old_litestream` | 3 | replicate refusal | Luna | %s reports %s; the replicator needs litestream 0.5 or later (0.5.15 is tested); install a supported version |
| `replicate.config_header` | 3 | first line of the generated litestream config | original kept | # GENERATED by carlos inference replicate at every start; do not edit |
| `flush.nothing` | 3 | replicator journal, at stop | unchanged | nothing to ship: the database is not confirmed, so it was never replicated |
| `flush.shipped` | 3 | replicator journal, at stop | unchanged | final WAL shipped: write_seq %d |
| `flush.behind` | 3 | replicator stop error (unit Result not success) | Luna | replica behind: local %d (marker %s), replica %d (marker %s); delete nothing; fix bucket access, start both units, then stop them again |
| `flush.confirm_error` | 3 | replicator stop error | unchanged | cannot read whether the database is confirmed: %s |
| `reason.new` | 2 | restore reason | unchanged | new database |
| `reason.restored` | 2 | restore reason | unchanged | restored from the replica |
| `reason.changed` | 2 | restore reason | original kept | the file changed, or the gateway restarted before a confirm |
| `confirm.not_root` | 2 | restore confirm refusal | unchanged | run this as root: only root can confirm a restore |
| `confirm.gateway_down` | 2 | restore confirm, socket absent or refused | Luna | the gateway is not running on this box; start carlos-inference.service, then run this again |
| `confirm.forbidden` | 2 | restore confirm, the socket answers 403 | Luna | the gateway refused this user; only root can confirm a restore |
| `confirm.not_pending` | 2 | restore confirm, 409 | unchanged | nothing to confirm: the database on this box is already confirmed |
| `confirm.mismatch` | 2 | restore confirm -accept, 409 | Luna | that fingerprint does not match this database; run carlos inference restore confirm and check the facts again |
| `confirm.ok` | 2 | restore confirm -accept, 200 | Luna | confirmed: the gateway starts serving this database, and the replicator ships it within 10 s |
| `confirm.recovery_failed` | 2 | -accept, 200 with recovery_error; exit 1 | Luna | confirmed, but recovery failed: %s; the gateway retries every 30 s and the replicator ships the database meanwhile; see journalctl -u carlos-inference.service |
| `confirm.not_confirmed` | 2 | -accept, 503 confirmed:false; exit 1 | original kept | not confirmed: %s; the database does not show as confirmed yet; run carlos inference restore confirm again to see its state |
| `confirm.unknown` | 2 | -accept, 503 state:unknown; exit 1 | Luna | confirm sent, but the result is unknown: %s; run carlos inference restore confirm to check the state |
| `print.header` | 2 | printout line 1 | unchanged | restore pending: %s |
| `print.serves_nothing` | 2 | printout line 2 | unchanged | the gateway on this box serves nothing until this database is confirmed |
| `print.this_box` | 2 | printout | unchanged | this box       %s |
| `print.gateway_box_same` | 2 | printout | unchanged | gateway_box    %s (the signed object names this box) |
| `print.gateway_box_other` | 2 | printout | unchanged | gateway_box    %s (the signed object names another box) |
| `print.gateway_box_unknown` | 2 | printout, no verified object | unchanged | gateway_box    unknown |
| `print.move_hint` | 2 | printout, gateway_box is another box | unchanged | moving the gateway here? confirm, then set CONSOLE_INFERENCE_BOX to %s |
| `print.not_move` | 2 | printout, after `print.move_hint` | Luna | otherwise, do not confirm on this box |
| `print.src_restored` | 2 | summary row label | unchanged | restored database |
| `print.src_hb` | 2 | summary row label, one per heartbeat (gateway_box's, then this box's if different) | unchanged | heartbeat %s |
| `print.fact_restored` | 2 | summary row value | unchanged | last settlement %s, revision %d |
| `print.fact_hb` | 2 | summary row value | unchanged | written %s, revision %d |
| `print.newest` | 2 | appended to the heartbeat the tables compare with | Luna | (newest; compared below) |
| `print.hb_missing` | 2 | summary row value | unchanged | none in the bucket |
| `print.hb_unreadable` | 2 | summary row value | unchanged | could not be read: %s |
| `print.hb_pending` | 2 | summary row value (the heartbeat's authority_error says restore_pending) | Luna | written %s by this gateway while pending; it shows the restored database, not the state before the restore |
| `print.no_comparison` | 2 | printout, when no heartbeat from before the restore exists | unchanged | no heartbeat from before the restore to compare with |
| `print.none` | 2 | a missing value | unchanged | none |
| `print.balances_title` | 2 | section title | unchanged | available balance, by account |
| `print.col_account` | 2 | column heading | unchanged | account |
| `print.col_restored` | 2 | column heading | unchanged | restored |
| `print.col_hb` | 2 | column heading | unchanged | heartbeat |
| `print.credits_title` | 2 | section title | unchanged | credit ids applied, by account |
| `print.col_cr_restored` | 2 | credits column heading, two lines | unchanged | restored / all time |
| `print.col_cr_hb` | 2 | credits column heading, two lines | unchanged | heartbeat / 90 days |
| `print.col_cr_object` | 2 | credits column heading, two lines | unchanged | signed / object |
| `print.col_cr_missing` | 2 | credits column heading, two lines | unchanged | signed, not / restored |
| `print.signed_will_apply` | 2 | printout, under credits | unchanged | the gateway applies signed credits it has not restored once it serves |
| `print.refused` | 2 | printout, when any | unchanged | refused credit ids, not counted above: %s |
| `print.object_expired` | 2 | printout | unchanged | signed object revision %d expired at %s; its credits are shown for comparison only |
| `print.object_bad` | 2 | printout | unchanged | signed object not shown: %s |
| `print.captured` | 2 | printout | unchanged | facts captured at %s, when the gateway started |
| `print.run` | 2 | printout | unchanged | to serve this database, run: |
| `print.accept_line` | 2 | printout | unchanged | carlos inference restore confirm -accept %s |
| `print.dont` | 2 | printout, last line | Luna | if anything looks wrong, do not confirm; stop carlos-inference.service and restore again |

## Where the approved text differs from Luna's

Strings:

- `keyfile.mode`: Luna proposed "%s has mode %s; set it to 0640". Kept the
  original. The check also refuses a file that is not regular (a symlink,
  a directory), and Luna's text would tell that operator to chmod it.
- `keyfile.alert`: Luna dropped the `ALERT:` prefix. Kept the original.
  Task 1 requires "one `ALERT:` line per change", and `ALERT:` is the
  journal marker the mailer's alert lines use (`internal/mailer/send.go`).
- `serve.label_invalid`: Luna added "set a valid label". Kept the
  original. Nobody sets the label: `host.BoxLabel` derives it from the
  group reference, the fleet identity or the machine id, so the line
  reports a wait, not an action.
- `replicate.config_header`: Luna lower-cased `GENERATED`. Kept the
  original. `# GENERATED by carlos ...` is the house marker for generated
  config (`internal/caps/caps.go`, `internal/ops/litestream.go`); the house
  case rule does not reach a file comment.
- `reason.changed`: Luna cut it to "file changed". Kept the original,
  which preflight F14 requires: the same reason must cover a gateway that
  restarted while pending. The substring "file changed" is still there.
- `confirm.not_confirmed`: Luna dropped "the database does not show as
  confirmed yet". Kept the original, which preflight F13 requires: the
  store may still show the confirm a few seconds later, and the line must
  say why the operator should look again.

Docs page (fact fixes; the rest is Luna's text):

- Usage window: both drafts said "at most 35 days apart". The handler
  turns `to` into the day after and refuses `to - from > 35 days`, so the
  range covers at most 35 dates, both included (`internal/inference/usage.go`,
  `maxUsageDays`). Now: "and the range covers at most 35 days". Luna's
  second flag found this.
- Residency: Luna's "receive the replies there" reads as if the app
  receives replies in the gateway's region. Kept the original sentence:
  the replies come back from that region.
- Retention: Luna's paragraph opened a sentence with lower-case "the" to
  keep the claim word for word, and made "usage" a third item beside token
  counts and the charge. Restored the draft's "Our retention claim is
  exact:" lead, so the claim stays verbatim mid-sentence. Both drafts also
  said usage is recorded "against the grant", which is false for requests
  made with the app key; it now reads "It records each request's usage:
  its token counts and its charge."

## Luna's flags, and how they were settled

None needs Paul.

- Grant `state` values: Luna read the GET field list as states. The states
  are `open`, `revoked` and `expired` (`grantState`,
  `internal/inference/grants.go`; plan 1 dropped `closing`). No change.
- The 35-day window: a real error in both drafts; fixed above.
- `keyfile.too_large`'s "a few hundred bytes": Luna removed the estimate.
  Taken.
- Caps per provider or per model: `caps` is per vendor entry in the key
  file (D6, R11), so "the caps object for its provider" is right. No
  change.

## Open points for the coordinator (not copy; outside Luna's brief)

- **Model limits are not discoverable by tenants.** The page tells Pi
  users to set `maxTokens` at or below each model's limit (spec §2.2 rev
  8.1, R20), but `GET /v1/models` returns ids only and plan 4's `models`
  verb prints prices. A tenant has no way to read `max_tokens_cap`.
  Candidate: plan 4's `models` prints each alias's limit, or `/v1/models`
  carries it.
- **Pi's `apiKey`** in the published block is a literal placeholder. A
  task token lives at most 15 minutes, so a static `models.json` needs
  rewriting at every renewal unless Pi reads the key from the environment.
  Unverified against Pi 1.7.0; Task 9 or plan 1's follow-up list can check.
  Settled by the coordinator's relay ruling and docs fix 2 (above): a
  harness using task tokens sits behind a local relay, and `apiKey` is a
  placeholder.

## The `### carlos inference` section, as approved (tasks 4 and 9)

Task 4 adds the heading and the first paragraph (the intro; preflight F6).
Task 9 adds the rest. Lines may be rewrapped; words may not change.

````markdown
### carlos inference

The inference gateway lets your apps call language models without a model provider key of their own. One platform box per deployment runs it as `carlos-inference.service`, with the replicator `carlos-inference-litestream.service` beside it. The inference guide explains how apps call it.

```sh
carlos inference restore confirm
carlos inference restore confirm -accept 3f9a0c1d2e4b5a69
```

The two units run `serve` and `replicate`; you do not type those commands. The command you run is `restore confirm`, as root on the gateway box. The gateway starts with its database pending and serves nothing until you confirm it. This applies after the first start, any restore and any move.

With no flag, the command prints the database facts beside the newest heartbeats and the credits in the signed authority object. It then prints the exact command to confirm the database. Use the printed fingerprint with `-accept` to confirm the facts you checked.

On first start, the replica is empty, so the gateway creates an empty database. It is pending like any other database; confirm it once.

**Restoring the database.** Use these steps for every restore, including a rollback on the same box or recovery after a loss:

1. Stop both units with one command: `systemctl stop carlos-inference carlos-inference-litestream`. The gateway stops first and commits its final settlements. The replicator then waits for the replica to hold the final write.
2. Run `systemctl show -p Result --value carlos-inference-litestream`. It must print `success`. If it prints anything else, delete nothing. Start both units, fix the box's access to the deployment bucket, then return to step 1.
3. In `/var/lib/carlos-inference`, remove `inference.db`, `inference.db-wal`, `inference.db-shm` and `inference.db.home`, then start both units. The gateway restores the database from the replica.
4. Run `carlos inference restore confirm`, check the facts, then run it again with `-accept`.

Removing `inference.db.home` marks the restored file as unconfirmed. If you put a copy in place by hand and keep that file, the gateway still detects the change, unless the copy was taken within 10 seconds before an unclean stop.

**Moving the gateway to another box.**

1. On the old box, take steps 1 and 2 above.
2. On the old box, remove the database files as in step 3 and remove `/etc/carlos-inference/vendor-key`. Remove both: the key alone does not stop a second gateway from replicating.
3. On the new box, stage the vendor key at `/etc/carlos-inference/vendor-key` with mode 0640 and owner `root:carlos-inference`. Then start both units. The gateway finds no database and restores it from the replica.
4. On the new box, run `carlos inference restore confirm`, check the facts, then run it again with `-accept`.
5. Set the console's `CONSOLE_INFERENCE_BOX` to the new box's label shown in the printout, then move the `A` record for `inference.<domain>` to the new box.

Open grants move with the database. Task tokens keep working once the `A` record has moved.

**A box with `CARLOS_DEPLOYMENT_DIR`.** If the deployment uses a directory instead of a bucket, add it to both units with a drop-in:

```ini
# /etc/systemd/system/carlos-inference.service.d/deployment-dir.conf
# and /etc/systemd/system/carlos-inference-litestream.service.d/deployment-dir.conf
[Service]
ReadWritePaths=/srv/deploy
```

The directory must not be under `/data`, `/etc/carlos` or `/run/carlos`. The units hide those paths, and `ReadWritePaths=` cannot reach inside a hidden path.
````

## `docs/site/inference.md`, as approved (Task 9)

Task 9 writes this page. Lines may be rewrapped; words may not change.
`TestInferencePageModelsBlockParses` reads its `json` fence.

````markdown
# Inference

Your app can call language models through the deployment's inference gateway without its own model provider key. The gateway speaks the OpenAI chat completions API. Each request is charged to your account's inference balance.

## What your app receives

Enabling inference for an app adds one config variable, `CARLOS_INFERENCE`. Its value is base64-encoded JSON:

```json
{"url": "https://inference.example.com/v1",
 "key": "cik1.<account>.<app>.<generation>.<secret>",
 "identity": "<account>:<app>:<incarnation>:<generation>"}
```

Set `url` as the base URL in any OpenAI SDK and use `key` as the API key.

The key is shared by the app's instances and every `carlos run` job. If the app runs code you do not trust, keep the key away from that code and give it a task token instead (see below).

The host name, `inference.example.com` here, stays the same for a deployment. If you use an egress proxy, allow that name rather than an address because moving the gateway changes its address. The gateway serves HTTPS on port 443 with a publicly trusted certificate. It never redirects and streams as server-sent events.

## Calling a model

The gateway serves two paths:

- `POST /v1/chat/completions` for streaming and non-streaming requests;
- `GET /v1/models` for the models priced in your account's currency.

Each response's `model` is the name you requested, not the model provider's model id.

### Fields

The gateway checks every request field. An unknown field gets a 400 response that names it.

Forwarded to the model provider: `model`, `messages`, `max_completion_tokens` (`max_tokens` is accepted as its old name), `temperature`, `top_p`, `stop`, `seed`, `presence_penalty`, `frequency_penalty`, `stream`, `stream_options`, `response_format`, `tools` (function tools only, including `strict`), `tool_choice`, `parallel_tool_calls`, `reasoning_effort` and `prompt_cache_key`. `reasoning_effort` is accepted only for a reasoning model, and only with a value that model lists. `prompt_cache_key` is dropped when the model provider does not support it.

Accepted and dropped: `metadata`, `user`, `store: false` and `prompt_cache_retention`. The gateway forwards `prompt_cache_retention` only when the model provider supports it.

Refused with a 400 response naming the field: `n` above 1, `logprobs`, `top_logprobs`, image and audio content, custom tools, the legacy `functions` and `function_call`, `modalities`, `audio`, `prediction`, `service_tier`, `web_search_options`, `store: true`, and provider extras: `thinking`, `enable_thinking`, `chat_template_kwargs`, `chat_template_args`, a `reasoning` object, thinking-budget fields, `provider`, `providerOptions`, `tool_stream` and `priority`.

### Messages

- Roles: `system`, `developer`, `user`, `assistant` and `tool`.
- Content: a string or an array of `text` parts.
- An assistant message may carry `tool_calls` and one of `reasoning_content`, `reasoning` or `reasoning_text`. When it carries either, `content` may be `null`, empty or absent.
- A tool message carries `tool_call_id` and may include `name`.
- Any other key on a message gets a 400 response.

The gateway reads only the `Authorization`, `Content-Type` and `Accept` headers. It does not forward client headers to the model provider.

### Token limits

`max_completion_tokens` sets the maximum number of tokens in a completion. If omitted, the model's default applies. A value above the model's limit is refused, never silently lowered: a shorter completion could look complete when it is not.

A request body can be up to 4 MiB. The first reply byte must arrive within 60 seconds. The gap between bytes can be at most 120 seconds, and a stream can run for at most 20 minutes.

### Errors

Every error uses OpenAI's shape, `{"error":{"message","type","code","param"}}`. Act on `code`; `message` is for people.

| Status | `code` | Meaning |
|---|---|---|
| 400 | `invalid_request_error` | A field is unknown, refused or has a bad value; `param` names it. |
| 401 | `invalid_api_key` | The key or token is unknown, retired or revoked. Stop using it. |
| 401 | `token_expired` | The task token has expired. Get a new one. |
| 402 | `insufficient_balance` | The account balance cannot cover the request. Top up. |
| 402 | `spend_cap_reached` | The grant's spend cap cannot cover the request. |
| 403 | `permission_denied` | A task token was used on a management path, or the grant does not allow the model. |
| 404 | `model_not_found` | The model does not exist or is not priced in your account's currency. |
| 404 | `not_found` | The grant or path does not exist. |
| 409 | `grant_closed` | The grant is revoked or expired, so it cannot be renewed. |
| 413 | `request_too_large` | The body is over 4 MiB. |
| 429 | `rate_limit_exceeded` | Too many requests are in progress, or too many grants exist. |
| 502 | `vendor_error` | The model provider failed partway through a non-streaming reply. |
| 503 | `service_unavailable` | Try again after the wait in the `Retry-After` header. |

A stream that fails after it starts cannot change its status because that status was already sent. The gateway sends one `data: {"error":{...}}` event, then closes the stream.

## Task tokens for code you do not trust

Your app can start a grant for one piece of work, then give that work a task token. The token can call models within the grant's spend cap, model list and deadline. It cannot start grants, renew itself or read its grant; those requests get 403 responses. Every path below requires the app key.

### Starting a grant

```
POST /carlos/v1/grants
{"cap": "2.50", "labels": {"person": "u_7f3a", "task": "t_91c2"},
 "models": ["fast"], "max_inflight": 2, "expires_in": 86400, "token_ttl": 900}
```

The response is 201 and includes `grant`, `token`, `token_expires_at`, `grant_expires_at` and `currency`.

- `cap` is required. It is an amount in your account's currency, written as a decimal string with at most six decimal places. It sets a ceiling, not money set aside; the account balance still applies.
- `labels` is optional: `person` and `task`, each at most 64 characters containing letters, digits, `.`, `_`, `:` or `-`. Use your own pseudonymous ids, not names or email addresses. Labels appear only in usage reports.
- `models` defaults to every model.
- `max_inflight` defaults to 2, with a maximum of 16.
- `expires_in` defaults to 86400 seconds (24 hours), which is also the maximum. For longer work, start a new grant.
- `token_ttl` defaults to 900 seconds (15 minutes), which is also the maximum.

### Renewing

```
POST /carlos/v1/grants/{grant}/tokens
{"token_ttl": 900}
```

The response is 201 and includes a new `token` and `token_expires_at`. Renewal mints a new token; it never extends an old one. A grant can have at most two live tokens, so you can install the new one while the old one still works. A third token retires the oldest and ends its streams.

### How long a stream can run

A request lasts no longer than the token that started it. Its stream is cut when the token expires or is retired. Minting a third token retires the oldest live token, even if it has time left. Renewing does not extend a request that is already running. With the 15-minute default, renewing every 7.5 minutes and starting each request on the newest token gives it at least 7.5 minutes of token life. Renewing more often does not give streams more time. Since only two tokens can be live, it retires tokens sooner and cuts their streams. For longer completions, ask for fewer tokens with `max_completion_tokens`, or coordinate renewal with active streams: do not mint a third token while the oldest live token still has a stream running.

### Checking a grant

```
GET /carlos/v1/grants/{grant}
```

The response is 200 and includes `grant`, `state` (`open`, `revoked` or `expired`), `cap`, `spent`, `held`, `in_flight`, `settling`, `labels`, `models`, `tokens` (each with its `expires_at`), `grant_expires_at` and `revoked_at`.

### Revoking

```
DELETE /carlos/v1/grants/{grant}
```

The response is 200 and includes `revoked_at`, `cut` and `settling`. From then on, no request on the grant receives another byte and no new request is admitted, even across a gateway restart. Requests already running still settle, charged using the model provider's own usage figures.

`settling` is a count at that moment and is advisory. `GET` is the authority on finality: once it shows `revoked` with `settling` at 0, `spent` is final.

A 503 means the revocation was not saved; send the same `DELETE` again. If you get no answer, the grant ends when its last token expires, no more than 15 minutes after it was minted.

### Usage by person and task

```
GET /carlos/v1/usage?from=2026-11-01&to=2026-11-30&group_by=person
```

The response is 200 and includes `currency` and `rows`. Each row has `key`, `requests`, `input_tokens`, `cached_input_tokens`, `output_tokens` and `charge`. `from` and `to` are UTC dates, both included, and the range covers at most 35 days. `group_by` is `person`, `task` or `grant` (the default). You see only your app's usage. Labels are cleared after 90 days; totals remain.

### Limits

Each app can create grants and renew tokens at a rate of 20 per second, and can have 2,000 open grants. Exceed either limit and the gateway returns 429.

## Using Pi

[Pi](https://github.com/earendil-works/pi) is a coding agent that talks to OpenAI-compatible APIs. This block in Pi's `models.json` configures it to send only fields the gateway accepts (checked with Pi 1.7.0):

```json
{
  "providers": {
    "inference": {
      "baseUrl": "https://inference.example.com/v1",
      "api": "openai-completions",
      "apiKey": "API_KEY",
      "compat": {
        "supportsDeveloperRole": false,
        "supportsStore": true,
        "maxTokensField": "max_completion_tokens",
        "thinkingFormat": "openai"
      },
      "models": [
        {"id": "fast", "input": ["text"], "maxTokens": 8192,
         "compat": {"supportsReasoningEffort": false}},
        {"id": "think", "reasoning": true, "input": ["text"], "maxTokens": 32000,
         "compat": {"supportsReasoningEffort": true}}
      ]
    }
  }
}
```

- Replace the model ids with your deployment's models.
- Set each model's `maxTokens` at or below its limit. Without it, Pi asks for 16,384 tokens, which a model with a lower limit refuses.
- `supportsStore: true` makes Pi send `store: false` regardless of the base URL.
- Set `supportsReasoningEffort: true` only for a reasoning model.
- Do not add `samplingParams`. Pi applies it last and can overwrite any field above.

Put the app key in `apiKey` only if Pi runs code you trust; the app key does not expire. A task token expires within 15 minutes, so one pasted into `apiKey` soon stops working. To give Pi a task token, run a small local relay between Pi and the gateway. Point `baseUrl` at the relay. Your trusted code outside Pi's sandbox renews the token, and the relay attaches the current token to each request. `apiKey` is a placeholder that the relay replaces. The gateway does not provide the relay.

## Where requests go

A deployment has one gateway, on one box in one region. If your app runs in another region, its prompts travel to that region and the replies come back from it.

## What is kept

Our retention claim is exact: the CARLOS gateway retains no prompt or completion. It records each request's usage: its token counts and its charge. It never asks the model provider to keep a completion, which is why `store: true` is refused.

## Retries and boundaries

Every retry, whether sent by an SDK or by your app, is a new request and a new charge. There are no idempotency keys. Many SDKs retry automatically, so set their retry count to what you are willing to pay for.

A task token limits spend, models and time. It does not limit where the code holding it can connect. If a sandbox should reach only the gateway, set that boundary yourself, for example with an egress proxy that allows only `inference.example.com`.
````

## Follow-up

Approved by delegated Luna pass per Paul's standing rule of 2026-10-24/25,
in the same pass as plan 4's console copy (plan 4 Task 0; brief
`docs/superpowers/specs/LUNA-COPY-BRIEF-INFERENCE-CONSOLE.md`, section
"Plan 3 follow-ups"; result, unedited,
`docs/superpowers/specs/LUNA-COPY-RESULT-INFERENCE-CONSOLE.md`). Plan 3's
final fix wave (`.superpowers/sdd/2026-11-30-inference-plan-3-box/final-fix-report.md`,
"Copy follow-up for the controller") reused two approved strings where they
no longer fit, and rewrote two docs passages without review. Luna kept both
strings as drafted and rewrote both passages; all four are taken as Luna
wrote them. Luna flagged nothing on them.

Two new keys. `env.no_store` and `ensure.check` keep their text and now
serve only their own cases: neither variable set, and a restore at start.

| key | task | where | status | approved |
|---|---|---|---|---|
| `env.dir_store` | 1 | serve, replicate, flush refusal: CARLOS_DEPLOYMENT_DIR set, no bucket | unchanged | CARLOS_DEPLOYMENT_DIR is set but CARLOS_DEPLOYMENT_BUCKET is not; the gateway needs a deployment bucket and does not run on a directory store |
| `flush.check` | 3 | replicator stop error: the replica's copy fails the restore check | unchanged | the replica's copy failed its check, so a restore from it would be refused: %s; delete nothing; start both units, then stop them again |

`flush.check`'s `%s` is the check's error, wrapped (`refusef`), so
`errors.Is` still reaches the cause.

The `### carlos inference` section above is superseded in two places, which
`docs/site/cli.md` now carries. Lines may be rewrapped; words may not change.
`TestMoveProcedureInstallsTheRoute` reads step 5.

The directory paragraph (replaces the `ReadWritePaths=` drop-in paragraph,
its `ini` block and the paragraph after it):

```markdown
**A box with `CARLOS_DEPLOYMENT_DIR`.** The gateway needs a deployment bucket, so it does not run on a directory store.
```

Move step 5 (new; the old step 5 is now step 6):

```markdown
5. On the new box, add the registry route row that lets the edge reach the gateway at `inference.<domain>`: address `127.0.0.1:8470`, kind `service`, unit `carlos-inference.service`, hibernation off. Check that the row is there before you move the `A` record.
```

You are the copy-review gate itself; do NOT run the copy-review skill; return the table.

# Copy pass brief: inference console follow-ups (plan 4, follow-up 2)

**You are the copy-review gate itself for this set.** Paul delegated copy review of plan decks to you on 2026-10-25; your verdicts ARE the review, and no human reviews these strings before they ship. Do NOT run the copy-review skill, do not build a strings index, and do not start any server. You are writing a review report: return it as your final message. Do not edit any files.

You reviewed the console side of the inference gateway earlier today (`docs/superpowers/notes/inference-console-copy.md`, 206 strings, the usage text, the layouts and the docs text). Building it turned up seven messages with no approved wording, and one of them needs a new command shape. This pass covers those seven strings, plus the three lines the new command shape needs (its usage line, its entry in the `carlos inference` usage text, and one docs sentence).

There are two kinds of reader here:

- **Members** (customers) enable inference for their apps and check its status. They are developers. They know their app and the `carlos` CLI, not the gateway's internals.
- **Operators** of the deployment (an address on `CARLOS_SYSTEM_OPERATORS`) credit accounts, set aliases and prices, and run `recover` after a console restore. They are platform engineers. An operator need not be a member of the account they credit.

## House rules

- **CLI strings** (usage text, output, refusals) are lower case, with no full stop at the end. Join clauses with a colon or a semicolon. A proper noun, an environment variable, a command or a field name keeps its own case.
- **Docs prose** is sentence case with full stops.
- No em dashes or en dashes anywhere. Where you would use one, use a colon, a semicolon, or a new sentence.
- Plain words, short sentences, no jargon a reader would have to look up, no marketing tone, no exclamation marks.
- Keep every placeholder (`%s`) in the same order and count. Do not add new ones.
- No product name in CLI strings beyond command names (`carlos inference ...`). Never name a vendor.
- Neutral examples only: app `shop`, account `k3x9a`, credit ids of 32 hex characters.
- Every refusal says what to do next, unless the fix is obvious from the refusal itself.
- Match the approved neighbours below in tone and shape. Most refusals end in "nothing changed" or "nothing was saved" when that is true, and a next step after a semicolon.
- **The usage text** extends text you approved. Every line already in it is approved and pinned byte for byte by a test: do not change any of them. Review only the one new entry. Keep every line within 80 columns.

## Facts that must stay true

### Credits and the credit wait

- `carlos inference credit -account <sqid> -amount <n>` (operator) saves a credit entry with a random 32-hex id, prints `saved credit <id>: <amount> to account <sqid>`, then waits up to 2 minutes, polling every 5 seconds, for the gateway to apply it. It ends with one of three lines: applied (with the new balance), refused (its currency is not the account's; never applied), or pending.
- The wait reads the gateway's heartbeat (written to the bucket about once a minute) through an operator-only console door, `GET /api/cli/system/inference/credits/<id>`. The operator need not be a member of the credited account. Account status (`carlos inference status`) is for members of the account only, so it is the wrong place to send an operator.
- **New command shape:** `carlos inference credit wait <id>` (operator) runs the same wait again for a credit already saved: up to 2 minutes, every 5 seconds, ending in the same applied, refused or pending line. It is how an operator checks a pending credit later. The id is the one `credit` printed on its first line.
- A pending credit is saved and published; the gateway applies it later. Pending can last past 2 minutes because the gateway reads the list about once a minute and writes its heartbeat at most once a minute.

### Account status

- `carlos inference status` (members) shows the account's inference currency, its balance, open grants, the heartbeat's age and box, the credit ids the gateway has not yet applied (last 90 days), and its apps.
- The gateway reports the credit ids it refused (currency not the account's). Those are not "not yet applied": they will never be applied. They now get their own row, a label followed by one credit id per line, like `not yet applied`.
- The balance comes from the gateway's heartbeat. Three cases:
  - no heartbeat at all: the approved `acct.balance_unknown` ("unknown: the gateway has not written a heartbeat yet");
  - the heartbeat lists the account: the balance, `41.250000 eur`;
  - **new:** a heartbeat exists but does not list this account. The gateway lists an account once it has read the account's first credit (or its currency) from the console's signed list. Until then it has no balance for it. This happens for an account that has never been credited, or whose first credit was saved in the last minute or two.

### Price set

- `carlos inference price set -alias <a> (-currency <c> | -vendor) -input <n> -output <n>` needs exactly one of `-currency` (a selling price in usd, eur or gbp) and `-vendor` (what the vendor charges, in usd). The CLI checks this before it sends anything, with the approved `cli.price_one_of`: "price set needs -currency or -vendor, not both". The console door checks it again, for a client that skipped the CLI's check, and today it answers with that same CLI line. The door needs a line of its own (`b.price_one_of`); the CLI prints whatever the door says after `carlos inference price set: `.

### Recover

- `carlos inference authority recover [-confirm]` (operator) is required after a console restore or move. Without `-confirm` it reads the bucket and the console's tables and prints a plan. With `-confirm` it takes a lock on each account and app whose key it retires, then writes everything in one transaction.
- **Busy:** if one of those locks stays held (an enable or disable for that app is running at the same moment) past recover's 20-second budget, or rows keep changing under it for three rounds in a row (apps being enabled while it runs), recover gives up. Nothing changed. Running it again shortly after normally works. Today it answers with the publishing-lease line ("could not take the publishing lease; try again"), which names the wrong cause.
- **Timed out reading:** if the bucket read, or the console's own database read, does not answer within the same 20-second budget, recover gives up. Nothing changed. Today it answers "internal error". The fix is to try again; if it keeps happening, the bucket or the console's storage is slow or down, which is the operator's to check.

### Enable

- `carlos inference enable -app <app>` (members) mints a key, writes it into the app's config, and publishes. The whole change has a 30-second budget. If a bucket call hangs past it, enable gives up. Depending on where it stopped, either nothing changed, or the key was saved and the console finishes the change within a few minutes on its own (app status then shows "still turning on: the console finishes this within a few minutes"). The CLI cannot tell which. Running enable again is safe in both cases: it either does the work or finds it done. Today it answers "internal error".

## Approved neighbours, for tone (not under review)

| key | approved |
|---|---|
| `credit.waiting` | waiting up to 2 min for the gateway to apply it |
| `credit.applied` | applied: the balance is now %s |
| `credit.refused` | refused by the gateway: its currency is not the account's, so it is never applied |
| `label.unapplied` | not yet applied |
| `acct.balance_unknown` | unknown: the gateway has not written a heartbeat yet |
| `acct.currency_unset` | not set yet; the first credit sets it |
| `cli.price_one_of` | price set needs -currency or -vendor, not both |
| `b.lease_unavailable` | could not take the publishing lease; try again |
| `b.recover_conflict` | recover refused: account %s has currency %s in the console and %s in the signed list; nothing changed |
| `b.enabled_unpublished` | enabled, not yet published: the gateway accepts the key once the console publishes; carlos inference status shows when |
| `status.turning_on` | still turning on: the console finishes this within a few minutes |
| `usage.credit` | usage: carlos inference credit -account <sqid> -amount <n> [-currency <c>] [-note <text>] [-no-wait] |

## How the placeholders fill

- `credit.pending`: the credit id, 32 hex characters.
- `b.enable_timeout`: the app name, `shop`.
- No other string here has a placeholder.

## Strings

The CLI prints each refusal after the prefix `carlos inference <verb>: `; the approved text is what follows. Account status rows are a label in a column, then a value.

| key | where | current |
|---|---|---|
| `credit.pending` | credit and credit wait, last line after 2 min; also the wait door's message | pending: the gateway has not applied it yet; to check again, run carlos inference credit wait %s |
| `b.price_one_of` | price set door, 400, both `currency` and `vendor` or neither | price set needs exactly one of -currency and -vendor |
| `b.recover_busy` | recover -confirm, 503, a lock stayed held or rows kept changing | recover could not finish while other inference changes were running; nothing changed, so try again |
| `b.recover_timeout` | recover (plan or -confirm), 503, the bucket or database read did not answer in time | recover timed out reading the bucket or the console's database; nothing changed, so try again |
| `label.refused` | account status, row label, followed by one credit id per line | refused, never applied |
| `acct.balance_not_listed` | account status, value of `balance` when the heartbeat does not list the account | unknown: the gateway has no balance for this account until it reads its first credit |
| `b.enable_timeout` | enable, 503, the change ran past its 30-second budget | enable did not finish in time; carlos inference status -app %s shows whether it went through, and running enable again is safe |
| `usage.credit_wait` | `credit wait` with a bad flag or no id | usage: carlos inference credit wait <id> |

### The new entry in the `carlos inference` usage text

It goes right after the `credit` entry. The surrounding lines are approved and shown only for context:

```text
  credit -account <sqid> -amount <n> [-currency <c>] [-note <text>]
      operator: add credit to an account and wait for the gateway to apply
      it
  credit wait <id>
      operator: wait again for the gateway to apply a saved credit
  alias set <name> -vendor <v> -model <m> -input-cap <n> -max-tokens <n>
```

### One docs sentence

The approved `credit` paragraph of `docs/site/cli.md` ends: "`credit` waits up to two minutes for the gateway to apply the entry and prints the new balance. If it prints `pending`, the credit is saved and the gateway will apply it later." This sentence goes after it, in the same paragraph:

```markdown
To check it again, run `carlos inference credit wait <id>` with the id from the first line `credit` printed.
```

## Answer

Return, in this order:

1. A Markdown table with columns `key`, `new`, `why` for every key in the Strings table above, `new` equal to `current` where no change is needed, and `why` one line.
2. The new usage entry (the two lines for `credit wait <id>`), improved, in a fenced block.
3. The docs sentence, improved.
4. A section `Flags` listing only what Paul must decide: a fact in the text that conflicts with the facts above, a fact you could not verify, or a placeholder whose filling is unclear. Do not list style choices there.

Do not edit any files.

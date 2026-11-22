# Copy review brief: larger sizes on owned fleets (#892 S2)

You are the copy-review gate itself for this set. Paul delegated copy review for platform CLI, console and docs copy to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server. You are writing a review report, nothing else. Read no other files.

## The facts

An app's instances run at a named size that sets their memory limit (and CPU and IO). Today the sizes are small (256 MiB), standard (512 MiB), large (1 GiB) and xlarge (2 GiB), and a size may use at most a quarter of the memory of the smallest box the app can run on. Only system operators set sizes, with `carlos apps set --size` (the app's size) and `carlos instances set --size` (one instance), or `default`.

New: apps whose instances run on the operator's own fleet (boxes the account owns, not the shared platform) can also use 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g and 192g, measured in GiB. Rules:
- These sizes are refused for apps that can run anywhere other than the account's own fleet.
- A copy at one of these sizes must leave the box at least 1 GiB or one eighth of its memory, whichever is larger. So a 32 GiB box (which reports about 31.2 GiB) has room for 24g but not 32g. The smallest box the app could run on decides, including spare boxes in the fleet.
- Every box the app could run on, and the console, must run a platform release that knows these sizes, and must report its memory. Otherwise the size is refused until the boxes are updated.
- A size is a limit, not a reservation: two apps' sizes on one box may add up to more than the box can give. The console allows it but warns, naming the box.
- A deploy normally starts the new build beside the old one, then stops the old one. At these sizes, the box must have free memory for the new build's full size first. If it does not, the deploy does not start the new build, and the old build keeps serving.
- The small to xlarge sizes are unchanged everywhere.

Readers: system operators running their own fleets; CLI errors are lowercase, one or two short sentences, and placeholders are in angle brackets.

## The strings (drafts; ids and placeholders are fixed)

| id | where | draft |
|---|---|---|
| PS-2-C01 | console refusal (was SR-4-C19) | <size> leaves too little memory for the box on <box>. choose a smaller size |
| PS-2-C02 | console refusal | <size> is only for apps on your own fleet. choose xlarge or smaller |
| PS-2-C03 | console warning, after a size change succeeds | warning: sizes on <box> now add up to <committed> MiB, more than the <budget> MiB it can give. an instance there may run out of memory |
| PS-2-C04 | console refusal (was SR-4-C20) | this size needs a complete memory report and a platform release that knows it on every box the app can run on. update the boxes and try again |
| PS-2-C05 | deploy status reason | not enough free memory on <box> to start the new build beside the old one. the old build is still serving |
| PS-2-C06 | CLI flag help, carlos apps set --size | the size the app's instances run at: small, standard, large or xlarge, or on your own fleet 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g. default uses the build's size. system operators only |
| PS-2-C07 | CLI flag help, carlos instances set --size | this instance's size: small, standard, large or xlarge, or on your own fleet 4g to 192g. default follows the app's size. system operators only |
| PS-2-C08 | CLI error, apps set (instances set the same with "instances set") | apps set: --size is small, standard, large, xlarge, a fleet size from 4g to 192g, or default, not %q |
| PS-2-C09 | console error for a bad default_size | default_size must be small, standard, large, xlarge or a fleet size from 4g to 192g, or empty for the build's size |
| PS-2-C10 | docs/site/cli.md, a new paragraph after the one that lists the sizes (was SR-4-C29) | On your own fleet, an app can also use 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g, measured in GiB. These sizes are refused if the app can run anywhere else. A copy at one of them leaves its box at least 1 GiB or one eighth of the box's memory, whichever is larger, so a 32 GiB box takes 24g at most. Every box the app can run on must report its memory and run a release that knows these sizes. Sizes are limits, not reservations: the console warns when the sizes on one box add up to more than it can give. A deploy starts the new build beside the old one, so the box needs free memory for the new build's full size, or the deploy stops and the old build keeps serving. |
| PS-2-C11 | docs/site/one-instance-per-customer.md, replaces the size sentence | An operator can give that one instance a bigger size: `small` (256 MiB), `standard` (512 MiB), `large` (1 GiB) or `xlarge` (2 GiB), and on the operator's own fleet a size from `4g` to `192g`. See [carlos apps](/docs/cli#carlos-apps). |
| PS-2-C12 | docs/site/stateless-replicas.md, replaces the eligibility sentence | A box is eligible only if it has room for the instance's size. Up to xlarge, a size may use at most a quarter of a box's memory. The fleet sizes from 4g up may use all but 1 GiB or one eighth of it, whichever is larger. An app with no size set uses standard. |

## House rules (Paul's, all binding)

- No em dashes, ever. Use a full stop and a new sentence.
- Plain words. No jargon a reader would not know. Short.
- Neutral names only (shop, example.com). Never a tenant's name.
- Keep literal names: size names, `carlos apps set`, `--size`, default_size, placeholders.
- Do not change the facts. If a fact looks wrong or unclear, flag it.

## Output

1. A table of changes only: `id | current | new | why`.
2. A list of flagged rows: `id | problem`.
3. One line of counts: changed, flagged, left alone.

## Result (gpt-5.6-luna, 2026-11-22), applied verbatim

### Changes

| id | current | new | why |
|---|---|---|---|
| PS-2-C01 | `<size> leaves too little memory for the box on <box>. choose a smaller size` | `<size> leaves too little memory on <box>. choose a smaller size` | The current wording is unclear. |
| PS-2-C04 | `this size needs a complete memory report and a platform release that knows it on every box the app can run on. update the boxes and try again` | `this size needs a complete memory report and a platform release that supports it on every box the app can run on and in the console. update the boxes and try again` | “Knows it” is unclear, and the console requirement is missing. |
| PS-2-C06 | `the size the app's instances run at: small, standard, large or xlarge, or on your own fleet 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g. default uses the build's size. system operators only` | `the size the app's instances run at: small, standard, large or xlarge, or 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g on your own fleet. default uses the build's size. system operators only` | Improves the grammar while preserving the exact sizes. |
| PS-2-C07 | `this instance's size: small, standard, large or xlarge, or on your own fleet 4g to 192g. default follows the app's size. system operators only` | `this instance's size: small, standard, large or xlarge, or 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g on your own fleet. default follows the app's size. system operators only` | The range implies unsupported intermediate sizes. |
| PS-2-C08 | `apps set: --size is small, standard, large, xlarge, a fleet size from 4g to 192g, or default, not %q` | `apps set: --size is small, standard, large, xlarge, one of 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g, or default, not %q` | Lists the supported fleet sizes instead of implying a continuous range. |
| PS-2-C09 | `default_size must be small, standard, large, xlarge or a fleet size from 4g to 192g, or empty for the build's size` | `default_size must be small, standard, large, xlarge, one of 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g, or empty for the build's size` | Lists the supported fleet sizes instead of implying a continuous range. |
| PS-2-C10 | `On your own fleet, an app can also use 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g, measured in GiB. These sizes are refused if the app can run anywhere else. A copy at one of them leaves its box at least 1 GiB or one eighth of the box's memory, whichever is larger, so a 32 GiB box takes 24g at most. Every box the app can run on must report its memory and run a release that knows these sizes. Sizes are limits, not reservations: the console warns when the sizes on one box add up to more than it can give. A deploy starts the new build beside the old one, so the box needs free memory for the new build's full size, or the deploy stops and the old build keeps serving.` | `On your own fleet, an app can also use 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g, measured in GiB. These sizes are refused if the app can run anywhere else. An instance at one of them leaves its box at least 1 GiB or one eighth of the box's memory, whichever is larger, so a 32 GiB box can use 24g at most. Every box the app can run on must report its memory and run a release that supports these sizes. The console must also run that release. Sizes are limits, not reservations. The console warns when the sizes on one box add up to more than it can give. A deploy starts the new build beside the old one. The box needs free memory for the new build's full size. If it does not, the deploy does not start the new build and the old build keeps serving.` | Adds the console requirement and makes the deploy failure behavior precise. |
| PS-2-C11 | `An operator can give that one instance a bigger size: \`small\` (256 MiB), \`standard\` (512 MiB), \`large\` (1 GiB) or \`xlarge\` (2 GiB), and on the operator's own fleet a size from \`4g\` to \`192g\`. See [carlos apps](/docs/cli#carlos-apps).` | `An operator can give that one instance a bigger size: \`small\` (256 MiB), \`standard\` (512 MiB), \`large\` (1 GiB) or \`xlarge\` (2 GiB), and on the operator's own fleet one of \`4g\`, \`6g\`, \`8g\`, \`12g\`, \`16g\`, \`24g\`, \`32g\`, \`48g\`, \`96g\` or \`192g\`. See [carlos apps](/docs/cli#carlos-apps).` | The range implies unsupported intermediate sizes. |
| PS-2-C12 | `A box is eligible only if it has room for the instance's size. Up to xlarge, a size may use at most a quarter of a box's memory. The fleet sizes from 4g up may use all but 1 GiB or one eighth of it, whichever is larger. An app with no size set uses standard.` | `A box is eligible only if it has room for the instance's size. Up to xlarge, a size may use at most a quarter of a box's memory. The fleet sizes 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g and 192g may use all but 1 GiB or one eighth of the box's memory, whichever is larger. An app with no size set uses standard.` | The range implies unsupported intermediate sizes and “it” is unclear. |

### Flagged rows

| id | problem |
|---|---|
| PS-2-C01 | “for the box on” is unclear. |
| PS-2-C04 | “knows it” is unclear, and the console release requirement is omitted. |
| PS-2-C06 | The fleet-size clause is grammatically awkward. |
| PS-2-C07 | “4g to 192g” implies unsupported intermediate sizes. |
| PS-2-C08 | “4g to 192g” implies unsupported intermediate sizes. |
| PS-2-C09 | “4g to 192g” implies unsupported intermediate sizes. |
| PS-2-C10 | The console release requirement is omitted, and “the deploy stops” could imply that the old build stops serving. |
| PS-2-C11 | “4g to 192g” implies unsupported intermediate sizes. |
| PS-2-C12 | “from 4g up” implies unsupported intermediate sizes, and “it” has no clear referent. |

Changed: 9. Flagged: 9. Left alone: 3.
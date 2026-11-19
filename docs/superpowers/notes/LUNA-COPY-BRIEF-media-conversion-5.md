# Copy pass 5: media conversion, operator strings (plan 3 and the branch review)

You are the copy-review gate itself for this set. Paul delegated copy review of platform UI, CLI, email and docs copy inside a plan to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server. You are writing a review report.

Same feature, house rules and rulings as `docs/superpowers/notes/LUNA-COPY-BRIEF-media-conversion.md` (read it). The spec is `docs/superpowers/specs/2026-11-16-video-conversion-design.md` (plan 3's engine, §11 A1-A6) if a fact needs checking; the code is in the tree and you may read it.

In `docs/superpowers/notes/media-conversion-copy-deck.md`, review ONLY the rows marked "(pending Luna pass ...)" in the tables listed below. Every string has been checked against the code at this commit. The README, `description` and README-section rows (`image.readme`, `infra.media_engine.readme*`, `infra.modules_readme.media_engine`, `infra.media_engine.descriptions`, `infra.region_host.readme.*`, `infra.region_host.*.description`) are in the docs pass, not this one; skip them.

Readers are the deployment's operator and whoever builds and rolls the engine, reading a task's log, a terminal or a plan's output. Nobody's app shows these strings to an end user.

## The rows, in five groups

1. **The engine binary** ("The engine binary (plan 3)"): `engine.usage` and every `engine.codec.*`, `engine.download.*`, `engine.probe.*`, `engine.child.*`, `engine.encode.*`, `engine.loudness.*`, `engine.version.*`, `engine.collect.*`, `engine.upload.*` and `engine.result.*` row. These are a Fargate task's log lines.
2. **The image tool** ("Image tool: `mediaimage`"): every `image.*` row except `image.readme`. Stderr of a release tool, including its flag help.
3. **Rollout checks** ("Rollout checks: `selftest`, `drill` and the endpoint drill script"): every `engine.selftest.*`, `engine.drill.*`, `engine.harden.failed`, `engine.loudness.reason.lra` and `script.endpoint_drill.*` row.
4. **AWS adapter and console log** ("AWS adapter diagnostics"): every `engine.aws.*` row, the three boot and retry lines `console.media.off_at_boot`, `console.media.on_after_retry` and `console.media.retry_refused`, and the new `console.media.launch_cancelled` (spec A5).
5. **Infra refusals and the reaper**: `infra.media_engine.refused.*` (and every `error_message` in `infra/modules/media-engine/variables.tf`, which `infra.media_engine.refused.variables` names), `engine.reaper.*`, and the `infra.region_host.store_conversion.refused*` and `infra.region_host.managed_fleets.refused_*` rows.

## Rules for this set, on top of pass 1's house rules

- Log and CLI lines: lower case after any prefix, no trailing full stop, as the rows already are. Plan-time refusals (`error_message`) are whole sentences ending with a full stop; keep each one's opening word as it is (some start with a variable name).
- Keep every prefix as it is: `codec:`, `mediaimage:`, `carlos-media:`, `media:`, `media jobs:`, `console:`, `media-endpoint-drill:`, `hostile child:`, `carlos media reaper:`, `usage:`, and the category prefixes before a colon (`bad lock file:`, `bad deb:`, `sha256 mismatch:`, `push refused:` and the like); tests and operators match on them.
- Scripts and tests read these words, so leave them exactly: `PASS`, `FAIL`, `ok`, `refused`, `missing`, `malformed`, `cleaned`, `NOT CLEANED`, the selftest case names, the endpoint names (`s3`, `ecr-api`, `ecr-docker`, `logs`), the drill subcommand names, the phase letters A, B and C, and the column layout of the `engine.drill.verdict` table head.
- Not copy, leave them: ECS's own reason words in `engine.aws.failure.known` (`MISSING`, `RESOURCE:CPU` and so on; only `RESOURCE (a resource this console does not name)` and `Capacity is unavailable` are ours), AWS operation names (`ecs RunTask`, `sts AssumeRole`), API and error codes, job codes, file names, flag names, environment variable and OpenTofu variable names, `ENOSPC`, `EDQUOT`, `SIGKILL`, `SIGTERM`.
- Keep every placeholder (`%s`, `%d`, `%q`, `%v`, `%T`, `%.1f`, `%.2f`, `%t`) in the same order and count. Placeholders are never filled with a URL, a header, a credential or a payload value; don't add wording that would need one.
- Change a row only when the change helps an operator act: a sentence that misleads, can't be parsed, contradicts its sibling, or doesn't say what to do when the reader can do something. Consistency across a group matters more than polish on one line. Don't rewrite for taste.

## What to return

A table `key | new | why`, with only the rows you change. Where a row holds several strings, give the full new text of each string you change, in the row's own form, and say in "why" which string it replaces. Unchanged rows are approved as they are. Then `## Flags` with only what Paul must decide or a fact you could not verify against the code or spec, each with your recommendation, or "none".

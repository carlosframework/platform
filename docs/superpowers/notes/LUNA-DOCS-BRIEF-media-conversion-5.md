# Docs pass 5: media conversion, the engine's READMEs and variable descriptions

You are the copy-review gate itself for this set. Paul delegated copy review of platform UI, CLI, email and docs copy inside a plan to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server. You are writing a review report.

Read `docs/superpowers/notes/LUNA-COPY-BRIEF-media-conversion.md` for the feature and Paul's house rules. Check facts against the code beside each file (the `.tf` files of the module, `cmd/mediaimage`, `scripts/media-endpoint-drill.sh`) and `docs/superpowers/specs/2026-11-16-video-conversion-design.md` (plan 3's engine, §11 A1-A6).

Readers are the operators who deploy the platform: they build the engine image, apply the OpenTofu modules and roll them out. Plain, direct, no em or en dashes, no filler, no marketing tone. These files use curly quotes and apostrophes in prose (keep them); code, paths, commands and variable names stay as they are. Neutral examples only (`carlos-example-…`, `shop`); never a customer name.

Review ONLY these passages, the deck rows in `docs/superpowers/notes/media-conversion-copy-deck.md` marked "(pending Luna pass ...)":

1. `image.readme`: the whole of `deploy/media-image/README.md`.
2. `infra.media_engine.readme`, `infra.media_engine.readme.rollout`, `infra.media_engine.readme.transfers_gate` and `infra.media_engine.readme.console_policy`: the whole of `infra/modules/media-engine/README.md`.
3. `infra.modules_readme.media_engine`: the `## media-engine` section of `infra/modules/README.md`.
4. `infra.media_engine.descriptions`: every variable and output `description` in `infra/modules/media-engine/variables.tf` and `outputs.tf`. (Their `error_message`s are in the copy pass, not this one.)
5. `infra.region_host.readme.store_conversion` and `infra.region_host.readme.managed_fleets_move`: the `## Media conversion and browser uploads` and `## Moving the managed fleet grant` sections of `infra/modules/region-host/README.md`.
6. `infra.region_host.store_conversion.description` and `infra.region_host.managed_fleets_inline_retired.description`: the `description` of `variable "store_conversion"` and of `variable "managed_fleets_inline_retired"` in `infra/modules/region-host/variables.tf`.

Change a passage when it is wrong against the code or spec, when an operator could misread a step, or when it is hard to follow. Don't rewrite for taste.

## What to return

A table `key | new | why`, with only the passages you change. In `new`, write the file, then the exact current text you replace and its replacement: `file: “<exact current text>” → “<new text>”`, so it can be applied verbatim (keep the current text exact, including its curly quotes and backticks; a sentence or paragraph is enough, not the whole file). Unchanged passages are approved as they are. Then `## Flags` with facts you could not verify or Paul must decide, each with your recommendation, or "none".

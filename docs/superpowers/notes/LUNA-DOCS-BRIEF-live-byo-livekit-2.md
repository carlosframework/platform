# Docs and copy pass: live streams on your own LiveKit, round 2 (fixes from the live test)

You are the copy-review gate itself for this change. Paul delegated copy review of platform UI, CLI, email and docs copy to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server. Do not modify any file. You are writing a review report.

## What changed

A live test on dev on 2026-11-26 found four things the page got wrong or left out. Review only the sentences this branch changes or adds, which you can see with `git diff origin/main -- docs/site/`:

- `docs/site/live-streams-bring-your-own-livekit.md`: the "Before you start" bullets on write credentials and the CLI version; the first paragraph of "Recording into your store"; the manifest paragraph; the new "Until write credentials are on" subsection with its Go sample; the `manifest_location` sentence in "When an upload fails"; the last sentence of the privacy section's first paragraph.
- `docs/site/cli.md`: the last two paragraphs of `#### carlos store credential`.

Everything else on the page was confirmed correct by the test and is out of scope: the file naming, `Filename` as the store key, instances reaching LiveKit with no egress setting, the region with no tags, conversion of LiveKit's MP4, the `StartEgress` samples and the webhook handler. Do not propose changes there.

Readers are app builders on the platform who want a live stream with chat on their own LiveKit Cloud project, recorded into their app's store. Compare the voice with the rest of the page and with `docs/site/media-conversion.md`.

## House rules (Paul's)

- No em or en dashes used as dashes. Use a full stop and a new sentence.
- Plain, direct, calm. No exclamation marks, no marketing tone, no "simply", no "please" padding, no filler.
- Say what happened, then what to do. If the reader cannot fix it themselves, say who can.
- Developer-facing, so technical words (Egress, webhook, manifest, credential, prefix) are fine where the reader needs them. Undefined jargon is not.
- Neutral examples only (`shop`, `shop.example.com`, `recordings/a1b2/...`). Never a customer or tenant name.
- Code samples stay in Go. Do not rewrite code unless a comment or string in it breaks a rule above or is wrong. The new sample compiles against `github.com/livekit/server-sdk-go/v2` v2.20.1 and `github.com/livekit/protocol` v1.54.1; any change to code must still compile.

## Facts to check against

These are established; flag any changed sentence that contradicts or overstates them.

- The refusal codes are in `internal/console/apistorecredentials.go` (`wcCodeNotConfigured`, `wcCodeNotReleased`, `writeCredentialsGates`). Both answer `503`. The deployment switch (`CARLOS_STORE_WRITE_CREDENTIALS`) is checked first and answers `write_credentials_not_configured`; with the switch on, a phase 1 release answers `write_credentials_not_released`. Dev answers the first today. The v0.43.8 entry in `docs/site/changelog.json` says the same.
- `carlos store credential` first shipped in v0.43.8: `git tag --contains 2cadcb43` starts at v0.43.8, and `store.go` at v0.43.8 dispatches `credential`. An older CLI prints the `carlos store` usage for an unknown sub-verb.
- The app's store variables are `EnvNames` in `internal/objstore/objstore.go` with `DefaultEnvPrefix` `CARLOS_STORE`, and `carlos store create --env-prefix` (`store.go`) changes the prefix. `writeEnv` in `internal/objstore/walk.go` delivers the bucket and region as plain env and both key halves sealed, into the bundle the app's instances read. `carlos store status` prints the key ID, not the secret.
- The store's own credential is a long-lived key under `storePolicyJSON` (`internal/objstore/aws.go`): it can get, put, delete and list every object in the bucket; it cannot tag. `carlos store rotate` leaves the old key live until `--finish` (`docs/site/cli.md`, the rotate paragraph), so finishing a rotation ends the key LiveKit was given.
- LiveKit writes a manifest `<egress_id>.json` beside the file in the store on a normal completed recording, and `manifest_location` points to it; with backup storage used, it points to a manifest at LiveKit. The test saw the first on dev.
- Under the media roadmap (`docs/superpowers/specs/2026-09-07-media-platform-roadmap-design.md` §8), the recipient of an egress is the app's decision, never the platform's. Handing LiveKit the whole store's credential is the app's decision too, and the page must say so without promising anything on the platform's behalf.

## What to return

1. A table `location | old | new | why`, with only the sentences you change, quoting the old text exactly so it can be applied verbatim. Rows you leave alone are approved as they are.
2. A `## Flags` section with only what Paul must decide, or a fact you could not verify. Keep it short and give your recommendation for each. Write "none" if there are none.

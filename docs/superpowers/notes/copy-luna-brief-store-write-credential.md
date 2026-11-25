# Docs and copy pass: store write credentials

You are the copy-review gate itself for this change. Paul delegated copy review of platform UI, CLI, email and docs copy to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server. Do not modify any file. You are writing a review report.

## What is new

A write credential: a temporary credential that can only upload files under one folder of an app's store, for 15 minutes to 24 hours, for an app to hand to a service such as a LiveKit recorder. Design: `docs/superpowers/specs/2026-11-25-store-write-credential-design.md`. Review only the human text in:

1. `docs/site/cli.md`, the new `#### carlos store credential` section, and the one changed sentence beginning "`create`, `status`, `grant`, `rotate` and `credential` all take `--environment`".
2. `docs/site/live-streams-bring-your-own-livekit.md`, the parts that changed against `origin/main` (`git diff origin/main -- docs/site/live-streams-bring-your-own-livekit.md`): "Before you start", "What the platform needs", "How it fits together", "Recording into your store" (prose, and comments and strings inside the code), "When an upload fails", "Privacy", "Not yet supported". The code samples were compile-checked against `github.com/livekit/server-sdk-go/v2` v2.20.1 and `github.com/livekit/protocol` v1.54.1: do not change identifiers.
3. `store_credential.go`, the map `storeCredentialCopy` (CLI usage, flag help, output lines and refusals). Output lines are label and value pairs aligned in columns; keep the labels short and the alignment.
4. `store.go`, the `storeUsage` header line (the verb list) only.
5. `internal/console/apistorecredentials.go`, the map `writeCredentialsCopy` and the two 502 sentences in the handlers.
6. `cmd/console/writecredentials.go`, the three error strings (operator-facing, at console boot).
7. `infra/modules/region-host/variables.tf`, the `store_write_credentials` description (operator-facing).
8. `internal/release/consolefloor.go`, the refusal sentence `consoleFloorRefusal` returns (operator-facing, printed by an adopting box).
9. `internal/objstore/writecred.go`, the `ValidWritePrefix` refusal sentences (shown to members through the CLI and the door).

## House rules (Paul's)

- No em or en dashes used as dashes. Use a full stop and a new sentence.
- Plain, direct, calm. No exclamation marks, no marketing tone, no "simply", no "please" padding, no filler.
- Say what happened, then what to do. If the reader cannot fix it themselves, say who can.
- Developer-facing, so technical words (credential, session token, prefix, multipart, Egress) are fine where the reader needs them. Undefined jargon is not.
- CLI output leads with the state (here, when the credential expires), then the values. A person should know what it shows after about a dozen words.
- Neutral examples only (`shop`, `shop.example.com`, `recordings/<id>/`). Never a customer or tenant name.

## Facts to check against

Flag any sentence that contradicts or overstates these.

- Scope: `writeSessionPolicy` and `writerPolicyJSON` in `internal/objstore/writecred.go`. A write credential may PutObject (which includes uploading in parts), AbortMultipartUpload and ListMultipartUploadParts under its prefix, and nothing else: no read, head, list, delete, tag, ACL or bucket call, no other prefix, store or bucket. It can replace an object already under its prefix.
- Prefix rules: `ValidWritePrefix`. 1 to 200 bytes ending in `/`; letters, digits, dots, underscores, hyphens and `/`; not `derived/` or under it.
- Lifetime: `ValidWriteTTL`, 15 minutes to 24 hours, whole seconds.
- Revocation: `claimRawRevokeWriteCredentialsIn` and `revocationInstant`. It takes effect when IAM's policy change propagates, which AWS says can take a few minutes. A new mint is refused until about two minutes after a revocation (`clockBound` twice), with 409 `revocation_settling` and a Retry-After header.
- Rotation: the app's own key (`carlos store rotate`) and write credentials are separate IAM users; rotating does not affect write credentials (spec §2.4).
- Availability: AWS S3 only; a store with an endpoint is refused (`write_credentials_unsupported`). The operator turns it on with `store_write_credentials` in region-host and `CARLOS_STORE_WRITE_CREDENTIALS=1` on the console. This release is phase 1: both doors answer 503 `write_credentials_not_released` whatever is set; a later release opens them (spec §10). The docs describe the feature as it will be once turned on; flag it if you think the page needs to say anything about the phase.
- LiveKit (from LiveKit's own docs, read 2026-11-25): `StartEgress` is the unified call; a template source records the room; a media source with a single video track and the PASSTHROUGH preset records it without re-encoding, picks the container from the codec, and an explicit file type is rejected; a filepath ending in `/` gets a generated `{room_name}-{time}` name with the right extension; LiveKit Cloud stops a file output at 3 hours and a raw single track at 12 hours, and uploads the file when the recording stops.
- The answer's field names (`access_key`, `secret`, `session_token`, `region`, `bucket`) are the ones LiveKit's `S3Upload` takes.

## What to return

1. A table `location | old | new | why`, with only the strings you change, quoting the old text exactly so it can be applied verbatim. Rows you leave alone are approved as they are.
2. A `## Flags` section with only what Paul must decide, or a fact you could not verify. Keep it short and give your recommendation for each. Write "none" if there are none.

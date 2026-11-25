# Docs and copy pass: live streams on your own LiveKit

You are the copy-review gate itself for this page. Paul delegated copy review of platform UI, CLI, email and docs copy to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server. Do not modify any file. You are writing a review report.

## The page

`docs/site/live-streams-bring-your-own-livekit.md`, a new docs site page, and its one entry in `docs/site/nav.json` (label and blurb). Readers are app builders on the platform who want a live stream with chat on their own LiveKit Cloud project, recorded into their app's store and converted for playback. Compare the voice and shape with `docs/site/media-conversion.md` and `docs/site/scan-callbacks.md`, the two pages it sits beside.

## House rules (Paul's)

- No em or en dashes used as dashes. Use a full stop and a new sentence.
- Plain, direct, calm. No exclamation marks, no marketing tone, no "simply", no "please" padding, no filler.
- Say what happened, then what to do. If the reader cannot fix it themselves, say who can.
- Developer-facing, so technical words (Egress, webhook, multipart, token, grant) are fine where the reader needs them. Undefined jargon is not.
- Neutral examples only (`shop`, `shop.example.com`, `recordings/a1b2/...`). Never a customer or tenant name.
- Code samples stay in Go. Do not rewrite code unless a comment or string in it breaks a rule above or is wrong.

## Facts to check against

These are established; flag any sentence on the page that contradicts or overstates them.

- Instances reach public addresses with no setting. The fence denies only loopback, private, link-local, CGNAT, multicast, reserved ranges and the metadata service (`internal/host/units/carlos-instance@.service`, the `IPAddressDeny=` line and its comment; `internal/egressaddr/egressaddr.go` `FenceDeny`). `carlos apps set --egress-allow` takes private IP addresses and ranges only (`docs/site/cli.md`, the `--egress-allow` paragraph).
- A host behind `carlos gate` asks every request for the password (`internal/gate/gate.go` header; `docs/site/cli.md` "carlos gate"; the email events push paragraph says such an app cannot receive pushes).
- The store user's policy is `storePolicyJSON` in `internal/objstore/aws.go`: GetObject, PutObject, DeleteObject, GetObjectTagging and the two multipart actions on objects, ListBucket on the bucket, an explicit Deny on PutObjectTagging, a Deny on PutObject carrying a platform tag key, and a PutObject Deny past the storage grace. There is no GetBucketLocation in it. AWS requires s3:PutObjectTagging for a PutObject that sets tags, so any tagged upload is refused.
- LiveKit's S3 uploader (github.com/livekit/storage s3.go) asks for the bucket's location only when region and endpoint are both empty; it sends no ACL and no encryption header; it uploads files over 16 MiB in parts.
- Media conversion: `docs/site/media-conversion.md` (classes and limits, refusals, Serving, the allowance). Conversion does not wait for a scan; it refuses an object only when a HEAD is denied (`internal/console/apimedia.go`, `handleAPIMediaSubmit` step 9).
- Scanning skips objects above `CARLOS_CLAMD_MAX_BYTES`, 25 MiB by default (`docs/site/cli.md`, carlos store scan).
- Under the media roadmap (`docs/superpowers/specs/2026-09-07-media-platform-roadmap-design.md` §8), the recipient of an egress is the app's decision, never the platform's. The privacy section must leave the decision with the app and must not promise that the platform discloses anything.

## What to return

1. A table `location | old | new | why`, with only the sentences you change, quoting the old text exactly so it can be applied verbatim. Rows you leave alone are approved as they are.
2. A `## Flags` section with only what Paul must decide, or a fact you could not verify. Keep it short and give your recommendation for each. Write "none" if there are none.

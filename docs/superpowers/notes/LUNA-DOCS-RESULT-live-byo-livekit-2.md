| location | old | new | why |
|---|---|---|---|
| `docs/site/cli.md:2400` | “While they're off, both commands return `503` with one of two codes.” | “While write credentials are off, the `--write` and `--revoke` forms and their API routes return `503` with one of two codes.” | Names the two forms and avoids implying two separate CLI commands. |
| `docs/site/live-streams-bring-your-own-livekit.md:14` | “While they're off, `carlos store credential` and its API return `503` with one of two codes.” | “While write credentials are off, the `--write` and `--revoke` forms and their API routes return `503` with one of two codes.” | The current wording is imprecise. |
| `docs/site/cli.md:2400`, `live-streams-bring-your-own-livekit.md:14` | “`write_credentials_not_released` means it has, but its release can't issue them yet.” | “The deployment has them turned on, but this console release cannot issue them yet.” | “Its release” is ambiguous. |
| `live-streams-bring-your-own-livekit.md:225` | “The platform puts it in the app's environment as `CARLOS_STORE_ACCESS_KEY` and `CARLOS_STORE_SECRET_KEY`, beside `CARLOS_STORE_REGION` and `CARLOS_STORE_BUCKET`.” | “The platform puts it in the app's environment as `CARLOS_STORE_ACCESS_KEY`, `CARLOS_STORE_SECRET_KEY`, `CARLOS_STORE_REGION` and `CARLOS_STORE_BUCKET`, and as `CARLOS_STORE_ENDPOINT` when the store has an endpoint.” | The sample must cover the endpoint variable. |
| `live-streams-bring-your-own-livekit.md:225` | “If you made the store with `--env-prefix`, the names start with that prefix instead.” | “If you made the store with `--env-prefix`, use that prefix in every variable name in the sample.” | The sample currently hard-codes `CARLOS_STORE_*`, so it fails for custom prefixes. |
| `live-streams-bring-your-own-livekit.md:237-248` | The sample reads only `CARLOS_STORE_*` bucket, region and key variables. | Read all variables from the selected prefix, including the endpoint, and set `S3Upload.Endpoint` and `ForcePathStyle` when an endpoint is present. | Otherwise endpoint-backed stores and custom prefixes cannot use the documented fallback. |
| `live-streams-bring-your-own-livekit.md:252` | “In `startRecording`, call `storeUpload()` in place of `recordingUpload`. The rest of this page stays the same.” | “In each recording example, call `storeUpload()` in place of `recordingUpload`. The rest of this page stays the same.” | The page has more than one recording example. |
| `live-streams-bring-your-own-livekit.md:333` | “Until write credentials are on, LiveKit holds the store's own credential instead, and that one can read, list and delete every file in your store.” | “If you use the fallback above, LiveKit receives the store's own credential. It can read, list and delete every file in your store.” | Keeps the credential decision with the app. |

All other in-scope changed sentences are approved.

## Flags

none
## Applied (added by the author, not part of Luna's report)

Rows 1, 2, 5, 7 and 8 were applied verbatim. Row 3 was applied verbatim after the code name it describes: "`write_credentials_not_released` means the deployment has them turned on, but this console release cannot issue them yet."

Rows 4 and 6 (the endpoint variable, `S3Upload.Endpoint` and `ForcePathStyle`) were not applied. This page requires media conversion, and the console refuses to start media conversion while `CARLOS_STORE_ENDPOINT` is set (`cmd/console/media.go`). So an app that meets this page's prerequisites never gets an endpoint. LiveKit Cloud uploading to an S3-compatible server was also not tested. The brief left this fact out.

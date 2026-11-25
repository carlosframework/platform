| location | old | new | why |
|---|---|---|---|
| `docs/site/live-streams-bring-your-own-livekit.md:13` | “The same credential gets your app a write credential for each recording.” | “Use that credential to get a write credential for each recording.” | States the action clearly. |
| `docs/site/cli.md:2304` | “`create`, `status`, `grant`, `rotate` and `credential` all take `--environment`” | “`create`, `status`, `grant`, `rotate` and `credential` all take `--environment`.” | Completes the sentence cleanly. |
| `store_credential.go:store_usage` | `credential --write --prefix <folder/> --ttl <duration> --app <a> [--json]` | `credential --write --prefix <folder/> --ttl <duration> --app <a> [--environment <e>] [--json]` | The usage omits a supported flag. |
| `docs/site/cli.md:2336` | “it can't be `derived/`, where media conversion writes.” | “it can't be `derived/` or a folder under it, where media conversion writes.” | Matches the prefix rule. |
| `internal/console/apistorecredentials.go:55` | “this store is on an S3-compatible server, and write credentials need AWS S3” | “this store uses an S3-compatible endpoint; write credentials need AWS S3 and STS” | States the actual unsupported condition and dependency. |
| `internal/console/apistorecredentials.go:59` | “write credentials were just revoked; try again in a minute” | “write credentials were just revoked; try again after the retry time” | Revocation settling is about two minutes and the response supplies `Retry-After`. |
| `internal/objstore/writecred.go:185` | “at most 200 characters” | “at most 200 bytes” | The validation limit is byte-based. |

## Flags

- The documentation presents write credentials as usable, but this branch is phase 1 and both doors always return `write_credentials_not_released`. Recommendation: state that limitation or defer publishing the usage section until phase 2.
- No files were modified and no network services were called.
---

Applied by the author, 2026-11-25, with two departures:

- `docs/site/cli.md:2304`: not applied. The brief quoted only the start of a longer sentence ("... all take `--environment`, and each acts on that store alone."), so a full stop there would break it.
- `apistorecredentials.go:59`: applied as "write credentials were just revoked; try again in about two minutes". The CLI prints this sentence and never shows the Retry-After header, so the time is in the words.
- Flag (phase 1): left for Paul. The docs describe write credentials as they work once phase 2 ships.

---

2026-11-25, phase 1 line (Paul chose to land phase 1 first). Delegated Luna check of the one added sentence in `docs/site/cli.md` and the LiveKit page. Luna replaced "They arrive in a later release: this release refuses them with `write_credentials_not_released`." with "This release returns `503` with `write_credentials_not_released`; wait for a later release before using write credentials." Applied verbatim.

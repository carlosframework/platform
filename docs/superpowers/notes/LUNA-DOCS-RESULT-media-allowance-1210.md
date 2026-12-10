| key | new | why |
|---|---|---|
| `docs/site/media-conversion.md: Before you start` | `docs/site/media-conversion.md: “Until then, every request is refused with \`not_configured\`.” → “docs/site/media-conversion.md: “Until then, a request to start a conversion is refused with \`not_configured\`.”` | Only conversion submission requests use `not_configured`. Browser upload requests use `uploads_not_configured`, and status requests do not take this gate. |

## Facts

- `docs/site/live-streams-bring-your-own-livekit.md:14`: “Write credentials turned on for your deployment. Your operator does that.” The current release still refuses both write-credential routes with `write_credentials_not_released`, even when the deployment switch is on. See `internal/console/apistorecredentials.go:26-36, 87-101` and `cmd/console/main.go:59-63`. Describe write credentials as coming, not available today.
- `docs/site/live-streams-bring-your-own-livekit.md:321`: The `carlos store credential --revoke` behavior is not usable in this release because the revoke route is phase-gated and returns `503`. See `internal/console/apistorecredentials.go:184-191`.

## Flags

none
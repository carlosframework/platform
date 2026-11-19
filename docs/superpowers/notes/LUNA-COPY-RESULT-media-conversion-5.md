Review report. No files modified.

| key | new | why |
|---|---|---|
| `engine.encode.failed_unlogged` | `codec: ffmpeg (%s) failed; its diagnostics are not logged` | “Its output” can be read as the converted file. This identifies the missing data as diagnostics. |
| `engine.selftest.reason.tls` | `no root trusted by this binary can verify S3's certificate` | The current wording is difficult to parse. |
| `image.base.refused` | `bad base image: the image is %s/%s, want linux/arm64` | Tells the operator which platform the image must use. |
| `engine.aws.rejected` | `engine rejected the launch: %s`; `engine rejected the launch (retryable): %s` | Includes the retryable form emitted by `media.Rejected.Error()`. |

## Flags

- `image.http`: `%s` is filled with a full URL by the current code, violating the brief’s no-URL rule. Recommendation: sanitize the operation before approving this row.
- `engine.aws.cause.no_credentials`: the current adapter converts this case to the generic request-failure text, so this row is not emitted. Recommendation: preserve the safe cause or remove the row.
- `console.media.retry_refused`: `%v` can include account IDs and bucket-prefix values, despite the deck saying it names only the setting. Recommendation: sanitize the configuration error before logging it.
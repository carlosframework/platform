| key | new | why |
|---|---|---|
| `docs.media.nav_blurb` | Turn an uploaded video or audio file into files for browser playback, and serve them from your app. | “Every browser plays” overpromises compatibility. |
| `docs.media.intro.2` | Replace “turns it into a file every browser plays” with “produces files for browser playback” | Same compatibility issue. |
| `docs.media.what.2` | Say “an H.264 video, with AAC sound when the source has audio” | The spec permits video output without audio. |
| `docs.media.what.6` | Remove “at an even loudness”: “makes one AAC file. It raises or lowers the volume as a whole and never compresses the dynamics.” | The spec applies one gain, but peak limits can leave quiet sources below the loudness target. |
| `docs.media.example.6` | `With your console at [https://shop.example.com](https://shop.example.com), step 2 is:` | `example.com` is not the required neutral example. |
| `docs.media.allowance.3` | A done job is charged for the length of its source. A failed job is charged for the engine time it used, or the full reserved time if the engine loses the task record. A job that never starts is uncharged. While a job runs, the most it could cost is held against the allowance. | Lost-task jobs are charged their full bound, not measured engine time. |
| `docs.media.uploads.8` | The current design assumes a single presigned `PUT` carries up to 5 GB. Above that, the upload must be multipart, and for anything over a few hundred megabytes from a phone it should be: | The spec marks the 5 GB figure unverified. |
| `media.job.engine_unavailable` | `the conversion engine could not start. upload the file under a new key to try again` | Re-uploading to the same key returns the same job. |
| `media.job.engine_lost` | `the conversion engine lost track of this job. upload the file under a new key to try again` | A new key is required to derive a new job id. |

## Flags

- The 5 GB single-upload limit is marked unverified in spec §5.6. Keep the qualification until the spike confirms it.
- The plan allowance values are proposed starting points, not live catalog values. Keep “As a starting point” and do not present them as final.
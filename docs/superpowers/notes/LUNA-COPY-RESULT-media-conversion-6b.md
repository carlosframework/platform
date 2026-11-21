| key | new | why |
|---|---|---|
| `docs.media.allowance.3` | A done job is charged for the length of its source: 1 media minute per minute for video up to 1080p, 2 for video above 1080p, and 0.1 for audio. A failed job is charged for the engine time it used: 1 media minute per minute for video, or 0.1 for audio. A failed long video job whose result says the video is above 1080p is charged at 2 media minutes per minute. If the engine loses the task record, the job is charged the full time it was allowed to run, at 1 media minute per minute for video or 0.1 for audio. A job that never starts is uncharged. While a job runs, the most it could cost is held against the allowance. A long video job is held at 2 media minutes per minute because nothing is known of the picture until the engine reads the file. | Correctly distinguishes ordinary failed jobs, the above-1080p long-video exception, and lost-task-record charges. It also includes the audio weight for lost records. |

## Flags

none
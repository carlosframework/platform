Review report. No files modified.

| key | new | why |
|---|---|---|
| `media.claims_console` | `media conversion and browser uploads are not available on this console while it runs in host-claim mode. ask this deployment's operator` | Gives the developer an owner for an unfixable deployment state. |
| `media.not_configured` | `media conversion is not set up on this deployment. ask this deployment's operator` | Adds the next step for a deployment-level problem. |
| `media.no_engine_in_region` | `conversion runs in %s, but this store is in %s. use a store in the conversion region` | States the mismatch clearly and gives an action. |
| `media.store_writes_denied` | `this store refuses new objects because the account is past its storage allowance. delete objects or add storage, then try again` | Explains how to restore output writes. |
| `media.source_unreadable` | `that object cannot be read for conversion. a scan may have found it infected` | Removes the awkward passive construction. |
| `media.job.unsupported_container` | `the file is not a format conversion can read: MP4, MOV, 3GP, WebM or MKV; for audio, it also reads MP3, WAV, FLAC and Ogg` | Fixes the ungrammatical “a format conversion reads” phrasing. |
| `media.job.unsupported_video_codec` | `the video codec is not one conversion can read: H.264, HEVC, VP8, VP9 or AV1` | Fixes the ungrammatical “not one conversion reads” phrasing. |
| `media.job.unsupported_audio_codec` | `the audio codec is not one conversion can read: AAC, Opus, Vorbis, MP3, FLAC or PCM` | Same grammar fix. |
| `media.job.source_frame_rate` | `the video has more than %d frames a second` | More natural and direct than “is over … frames”. |
| `media.job.source_too_long` | `the file is longer than %s, the maximum for this preset` | Replaces the awkward fragment “the most this preset converts”. |
| `media.job.output_too_large` | `a converted file would be over 5 GB, the maximum for one output` | Clearer description of the limit. |
| `media.job.store_changed` | `the store was replaced while this job waited. submit it again` | Tells the developer what to do after the store incarnation changes. |
| `media.job.engine_failed` | `the conversion engine failed on this file. ask this deployment's operator` | Identifies the operator as the next owner of an engine failure. |
| `docs.cli.media` | `Convert an object from a terminal and follow the job. Apps call the same API with a Service token. See the Media conversion page.` | Removes internal “door” jargon and leads with the user action. |
| `docs.cli.store_uploads` | `Lets browsers on the origins you name upload large files in parts straight to the app's store. With no --origin, it uses and prints the app's hostnames today. disable removes the rules again.` | Fixes the dangling “large files in parts” construction and clarifies the default behavior. |

## Flags

- `usage.label.media`: Keep `Media minutes` rather than shortening it to `Media`. It matches the plan, usage value, and allowance wording, and makes the unit clear at a glance.
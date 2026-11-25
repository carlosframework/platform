| key | new | why |
|---|---|---|
| `docs.livekit.convert.2` | Ask for `"class": "long"` when the recording is longer than 10 minutes. A short job converts up to 10 minutes and reports `needs_long_class` for anything longer. A video track above 1080p also needs the long class. A long job converts up to 3 hours of SDR video at or below 1080p. LiveKit Cloud limits a room-composite file to 3 hours. A room composite recording is 720p SDR at 30 frames a second, with Opus sound, unless you ask for other encoding options. Media conversion reads that MP4. | States the SDR condition and restores LiveKit Cloud’s file limit, which the removed item previously explained. |
| `docs.livekit.unsupported.long` | removed | The remaining item reads correctly, and no 2-hour statement or implication remains on the page. |

## Flags

- Whether a recording stopped at LiveKit’s 3-hour limit reports a duration at or below 3 hours is unverified. Recommend keeping the page from promising that every such recording converts.
- Recommend not duplicating the `360` held and `180` charged media-minute figures here. The page already links to the media allowance section that explains them.
# Radio Desktop Transcript Contract & Output Templates

## `get_transcript` / `ctl transcript` Parameters

| Parameter (MCP) | CLI Flag (`radio-desktop ctl transcript [episode_id]`) | Constraints & Notes |
| --- | --- | --- |
| `episodeId` | Positional `[episode_id]` | Defaults to active subscribed episode. **If set, backend does NOT read current `positionMs`**, so also pass `fromMs`/`toMs` or `aroundMs` when querying near a timestamp. |
| `fromMs` | `--from <TIME>` | `>= 0`; CLI accepts `90s`, `01:30`, `01:02:03.5`, or seconds |
| `toMs` | `--to <TIME>` | Must satisfy `fromMs < toMs` (else `invalid_time_range`) |
| `aroundMs` | `--around <TIME>` | Ignored if `fromMs` or `toMs` is set; defaults to `positionMs` **only when `episodeId` is omitted** (otherwise `0`) |
| `windowMs` | `--window <TIME>` | `1000..600000` ms (default `30000` ms when `aroundMs` is set) |
| `limit` | `--limit <N>` | `1..1000` (default `100`) |
| `offset` | `--offset <N>` | `>= 0` (default `0`) |

## `TranscriptPage` Schema & `source` Values

```json
{
  "id": "ep-123",
  "kind": "podcast",
  "source": "whisper-tiny:auto:5:clip1",
  "coverage": "partial",
  "status": "ok",
  "requested_from_ms": 0,
  "requested_to_ms": 120000,
  "covered_ranges_ms": [[0, 90000], [600000, 900000]],
  "items": [
    { "start_ms": 12400, "end_ms": 16800, "text": "..." }
  ],
  "total": 42,
  "offset": 0,
  "limit": 100,
  "has_more": false
}
```

Actual `source` values emitted by Radio Desktop:
- Complete cache (`coverage == "complete"`): `"feed"` (RSS `<podcast:transcript>`),
  `"import"` (user-imported `.vtt`/`.srt` — note `"import"`, not `"imported"`),
  or `"local-asr"` (finished on-device transcription).
- Partial checkpoint (`coverage == "partial"`): typically a speech config key
  from `SpeechConfig.SourceKey()` such as `"<model>:<language>:<maxSegmentSecs>:clip1"`
  (falls back to `"local-asr"` only if empty).
- Missing cache (`coverage == "none"`): `null`.

## `coverage` × `status` Decision Matrix

| `coverage` | `status` | Meaning | Required Agent Behavior |
| --- | --- | --- | --- |
| `complete` | `ok` (`items` non-empty) | Full episode captions cached with matching cues | Summarize/search normally with `[MM:SS]` citations. |
| `complete` | `ok` (`items` empty) | Covered window for `source: "feed"` or `"import"` containing 0 cues (e.g., music/gap) | Report that the full transcript is cached and has no caption lines in that interval (do **not** claim missing cache). |
| `complete` | `no_speech` | `source: "local-asr"` covered the window and detected no speech | Report silence / music / no speech detected. |
| `complete` | `uncovered` | Requested `fromMs >= endMs` (past EOF of the cached transcript) | Report that the requested timestamp is past the end of the episode; do **not** suggest re-transcribing. |
| `partial` | `ok` (`items` non-empty) | At least one cue matched, **even if only part of the requested window is covered** | Answer from returned cues **and** compare `[requested_from_ms, requested_to_ms]` against `covered_ranges_ms` to disclose any uncovered sub-ranges. |
| `partial` | `ok` (`items` empty) | Requested window is fully covered by a partial checkpoint whose `source` is a speech config key (not literal `"local-asr"`), with 0 cues | Report no cues detected in that covered interval (not a cache miss), and note overall `coverage` is `partial`. |
| `partial` | `no_speech` | Requested window is fully covered with literal `source: "local-asr"` and 0 cues | Report silence / no speech detected in that covered interval, and note overall `coverage` is `partial`. |
| `partial` | `uncovered` | Requested window is not covered by `covered_ranges_ms` (or is past `endMs`) | Check `covered_ranges_ms`: if past episode end, say so; otherwise report the uncovered gap and list which ranges *are* cached. |
| `none` | `missing` | No cached transcript exists for this episode | Inform the user clearly; suggest opening the episode in Radio Desktop and enabling **CC** / local transcription or importing `.vtt`/`.srt`. |

## Structured Output Templates

### A. "What Did They Just Say?" Recap
- **Episode & Position**: `<Show> — <Episode>` at `[MM:SS]` (pinned window `[from–to]`)
- **Coverage Check**: `complete` or covered subset of `covered_ranges_ms`
- **Summary**: 2–3 sentences answering the immediate question
- **Key Quote**: `[MM:SS]` verbatim or lightly cleaned excerpt
- **Optional Next Step**: Offer to explain a term further, check related docs/code, or jump back (`seek_to` after verifying `episodeId` + `expectedSessionId`, if playback control is enabled).

### B. Full-Episode Structured Notes
- **Metadata**: Show (`feedTitle`), Episode (`title`), Duration, Transcript `source` & `coverage`
- **TL;DR**: 3–5 crisp bullets
- **Chapter / Topic Breakdown**: `[MM:SS]` Topic heading + concise takeaways
- **Notable Quotes & Entities**: People, papers, books, repositories, or tools mentioned with `[MM:SS]`
- **Gaps / Caveats**: Explicitly list any uncovered ranges if `coverage == "partial"`.

### C. Language Shadowing Card (per phrase)
- **Timestamp**: `[MM:SS]` (`start_ms` noted for optional `seek_to`)
- **Original Line**: Verbatim caption
- **Expression & Nuance**: Meaning, tone, and usage note
- **Practice Tip**: Optional offer to jump to `start_ms` (verifying `episodeId` + `expectedSessionId`) and slow playback, remembering the user's original `rate` so it can be restored afterward (`set_rate` persists `podcastSpeed`).

# Radio Desktop Transcript Contract & Output Templates

## `get_transcript` / `ctl transcript` Parameters

| Parameter (MCP) | CLI Flag (`radio-desktop ctl transcript [episode_id]`) | Constraints & Notes |
| --- | --- | --- |
| `episodeId` | Positional `[episode_id]` | Defaults to the currently active subscribed podcast episode |
| `fromMs` | `--from <TIME>` | `>= 0`; CLI accepts `90s`, `01:30`, `01:02:03.5`, or seconds |
| `toMs` | `--to <TIME>` | Must satisfy `fromMs < toMs` (else `invalid_time_range`) |
| `aroundMs` | `--around <TIME>` | Ignored if `fromMs` or `toMs` is set; defaults to current `positionMs` |
| `windowMs` | `--window <TIME>` | `1000..600000` ms (default `30000` ms when `aroundMs` is set) |
| `limit` | `--limit <N>` | `1..1000` (default `100`) |
| `offset` | `--offset <N>` | `>= 0` (default `0`) |

## `TranscriptPage` Schema

```json
{
  "id": "ep-123",
  "kind": "podcast",
  "source": "local-asr",
  "coverage": "partial",
  "status": "ok",
  "requested_from_ms": 0,
  "requested_to_ms": 120000,
  "covered_ranges_ms": [[0, 300000], [600000, 900000]],
  "items": [
    { "start_ms": 12400, "end_ms": 16800, "text": "..." }
  ],
  "total": 42,
  "offset": 0,
  "limit": 100,
  "has_more": false
}
```

## `coverage` × `status` Decision Matrix

| `coverage` | `status` | Meaning | Required Agent Behavior |
| --- | --- | --- | --- |
| `complete` | `ok` | Full episode captions cached (`feed`, `imported`, or `local-asr`) | Summarize/search normally with `[MM:SS]` citations. |
| `partial` | `ok` | Requested range has cached cues, but episode is only partially transcribed | Answer from returned cues and explicitly state `covered_ranges_ms`. |
| `partial` | `uncovered` | Episode has partial cache, but requested range is outside `covered_ranges_ms` | Report the uncovered gap and list which ranges *are* cached. |
| `complete` or `partial` | `no_speech` | Local ASR covered the requested range and detected no speech | Report silence / music / no speech detected; do not treat as missing cache. |
| `none` | `missing` | No cached transcript exists for this episode | Inform the user clearly; suggest opening the episode in Radio Desktop and enabling **CC** / local transcription or importing `.vtt`/`.srt`. |

## Structured Output Templates

### A. "What Did They Just Say?" Recap
- **Episode & Position**: `<Show> — <Episode>` at `[MM:SS]` (window `[from–to]`)
- **Summary**: 2–3 sentences answering the immediate question
- **Key Quote**: `[MM:SS]` verbatim or lightly cleaned excerpt
- **Optional Next Step**: Offer to explain a term further, check related docs/code, or rewind (`seek_to`) if playback control is enabled.

### B. Full-Episode Structured Notes
- **Metadata**: Show, Episode, Duration, Transcript Source & Coverage
- **TL;DR**: 3–5 crisp bullets
- **Chapter / Topic Breakdown**: `[MM:SS]` Topic heading + concise takeaways
- **Notable Quotes & Entities**: People, papers, books, repositories, or tools mentioned with `[MM:SS]`
- **Gaps / Caveats**: Explicitly list any uncovered ranges if `coverage == "partial"`.

### C. Language Shadowing Card (per phrase)
- **Timestamp**: `[MM:SS]` (`start_ms` noted for optional `seek_to`)
- **Original Line**: Verbatim caption
- **Expression & Nuance**: Meaning, tone, and usage note
- **Practice Tip**: Optional offer to jump to `start_ms` and slow playback (noting that `set_rate` persists `podcastSpeed`).

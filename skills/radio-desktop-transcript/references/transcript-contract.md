# Radio Desktop Transcript Contract & Output Templates

## `get_transcript` / `ctl transcript` Parameters

| Parameter (MCP) | CLI Flag (`radio-desktop ctl transcript [episode_id]`) | Constraints & Notes |
| --- | --- | --- |
| `episodeId` | Positional `[episode_id]` | Defaults to active subscribed episode. Ephemeral unsubscribed auditions (`ephemeral:<hex>`) are not stored in SQLite and return `not_found`. **If set, backend does NOT read current `positionMs`**, so also pass `fromMs`/`toMs` or `aroundMs` when querying near a timestamp. |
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
  "source": "local-asr",
  "coverage": "partial",
  "status": "ok",
  "requested_from_ms": 0,
  "requested_to_ms": 120000,
  "covered_ranges_ms": [[0, 90000], [600000, 900000]],
  "items": [
    { "start_ms": 12400, "end_ms": 16800, "text": "..." }
  ],
  "total": 1,
  "offset": 0,
  "limit": 100,
  "has_more": false
}
```

Actual `source` values emitted by Radio Desktop:
- Complete cache (`coverage == "complete"`): `"feed"` (RSS `<podcast:transcript>`),
  `"import"` (user-imported `.vtt`/`.srt` — note `"import"`, not `"imported"`),
  or `"local-asr"` (finished on-device transcription).
- Partial checkpoints use `"local-asr"`. Older desktops may return a speech configuration key.
- Missing cache (`coverage == "none"`): `null`.

## `coverage` × `status` Decision Matrix

Note: `status` is decided from `total` (all cues matching `[fromMs, toMs]`), not
`len(items)`. If `status == "ok"` with `items: []` and `total > 0`, your
`offset >= total` — adjust pagination instead of treating the window as empty.

| `coverage` | `status` | Meaning | Required Agent Behavior |
| --- | --- | --- | --- |
| `complete` | `ok` (`total > 0`) | Full episode captions cached with matching cues | Summarize/search normally with `[MM:SS]` citations (if `items` is empty, re-check `offset < total`). |
| `complete` | `ok` (`total == 0`) | Covered window for `source: "feed"` or `"import"` containing 0 cues (e.g., music/gap) | Report that the full transcript is cached and has no caption lines in that interval (do **not** claim missing cache). |
| `complete` | `no_speech` | `source: "local-asr"` covered the window and detected no speech | Report silence / music / no speech detected. |
| `complete` | `uncovered` | Requested `fromMs >= endMs` (past EOF of the cached transcript) | Report that the requested timestamp is past the end of the episode; do **not** suggest re-transcribing. |
| `partial` | `ok` (`total > 0`) | At least one cue matched, **even if only part of the requested window is covered** | Answer from returned cues (re-checking `offset < total` if `items` is empty) **and** compare `[requested_from_ms, requested_to_ms]` against `covered_ranges_ms` to disclose any uncovered sub-ranges. |
| `partial` | `ok` (`total == 0`) | Requested window is fully covered by a partial ASR checkpoint with zero matching cues | Report no cues detected in that covered interval (not a cache miss), and note overall `coverage` is `partial`. |
| `partial` | `no_speech` | Requested window is fully covered with literal `source: "local-asr"` and 0 cues | Report silence / no speech detected in that covered interval, and note overall `coverage` is `partial`. |
| `partial` | `uncovered` | `total == 0` and requested window is past `endMs` or not fully covered by `covered_ranges_ms` (may be completely uncovered or only partially covered with 0 cues) | Check `covered_ranges_ms` and episode duration first: if past EOF, report past-EOF without suggesting transcription; otherwise report the uncovered gap alongside cached ranges and mention **CC** or `.vtt`/`.srt` import. |
| `none` | `missing` | No cached transcript exists for this episode | Check for feed captions and native ASR before suggesting in-app CC or import. |

## Caption acquisition and progress

Use `get_capabilities` or `ctl capabilities --json` to check app support.
All MCP tools are enabled by default. All episode tools
below take only `episodeId`. For speech model operations use the `modelId` from `list_speech_models`.

| MCP | CLI after `ctl` | App capability | Effect |
| --- | --- | --- | --- |
| `resolve_link` | `resolve "$link" --json` | `links.resolve` | Local lookup by `link` |
| `speech_doctor` | `speech doctor --json` | `speech.doctor` | Check `ready`, `modelId`, `modelOk`, `platformSupported`, `runtimeOk`, `runtimeUnchecked` and optional `ffmpegOk` |
| `list_speech_models` | `speech models --json` | `speech.models` | Selectable models in `items`. `present` includes shared VAD files. Check readiness separately. |
| `get_speech_task` | `speech task status --json` | `speech.task.status` | Latest runtime or model task, initially `idle` |
| `cancel_speech_task` | `speech task cancel --json` | `speech.task.cancel` | Request cancellation of the current task. Returns `changed` and the targeted `task` snapshot |
| `setup_speech_runtime` | `speech runtime setup --json` | `speech.runtime.setup` | Start runtime setup only |
| `prepare_speech_model` | `speech model prepare [ID] --json` | `speech.model.prepare` | Start runtime and model preparation. Omitting `modelId` uses the selected model |
| `install_speech_model` | `speech model install ID --json` | `speech.model.install` | Start a resumable model and shared VAD download |
| `verify_speech_model` | `speech model verify ID --json` | `speech.model.verify` | Synchronous local SHA-256 verification including VAD. Returns `verified: true` on success |
| `remove_speech_model` | `speech model remove ID --json` | `speech.model.remove` | Delete model files and partial downloads. Check `changed` and `selected` |
| `get_transcription_status` | `transcription status ID --json` | `transcription.status` | Local coverage, supported feed caption flag and latest job progress |
| `fetch_feed_transcript` | `transcription fetch ID --json` | `transcription.fetch` | Fetch VTT/SRT and cache it. No ASR fallback. |
| `start_transcription` | `transcription start ID --json` | `transcription.start` | Async ASR, no playback changes |
| `cancel_transcription` | `transcription cancel ID --json` | `transcription.cancel` | Request cancellation for this episode |

For the final three, inspect `action` and `changed`.
`fetched`, `started` and `cancel_requested` indicate a change. `already_complete`,
`already_transcribing` and `not_running` leave the episode unchanged.
`busy_transcribing` or `busy_downloading` means wait. Do not cancel unrelated work.

Runtime setup, preparation and installation return `running: true` with
`stage: "starting"`. The desktop owns the task after the client disconnects.
Track the same `taskId` within this desktop session. `revision` increases with
updates. `doneBytes` and `totalBytes` describe progress when the size is known.
Wait for `done`, `cancelled` or `failed` and inspect `errorCode` on failure.
Only the latest task is retained. Cancellation targets the current maintenance
task, even if another client started it. It leaves episode ASR running.

Report `busy_speech` for resource conflicts and `busy_transcribing` during
ASR. `integrity_failed` includes missing or corrupt files. Check available
space after `insufficient_space`. Removal preserves the selected model ID,
shared `silero-vad` and transcript caches. A repeat returns `changed: false`.

The desktop tracks one episode transcription job separately. Its `status` can be `idle`, `preparing`, `loading`,
`generating`, `done`, `failed` or `cancelled`. `busyElsewhere` signals a different
active episode. Job position is independent of playback progress. Even a
successful silent job may have no captions. Use `transcriptCoverage` for the
persisted result and `get_transcript` for time ranges and text.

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

## Cached keyword search

`search_transcripts` maps to `transcripts search QUERY [--scope all|queue|recent]
[--feed-id ID] [--episode-id ID ...] [--max-episodes N] [--limit N] [--offset N] --json`.
Repeat `--episode-id` for individual IDs. Filters intersect within subscriptions.
Search is case-insensitive and literal within each cue. The scan covers up to
25 episodes by default (maximum 200), in publication, queue or listening
history order. Hit pages default to 20 (maximum 100).

`total` counts matching cues within the scan. `has_more` refers to hits.
`truncated` refers to episodes beyond the scan. Report `scannedEpisodes`,
`matchedEpisodes`, `uncachedEpisodes`, `partialEpisodes` and `unreadableEpisodes`.
Hit timestamps use `startMs` and `endMs`. Check surrounding context before
quoting a bounded snippet.

# Radio Desktop Control Protocol & Error Reference

## MCP tools

All MCP tools are enabled by default. `tools/list` returns the full catalog.
The operating system user and the host that starts the server control access.
Legacy `--allow-*` flags have no effect. Older configurations also get all tools.

| Operation | Tools |
| --- | --- |
| Radio catalog | `get_catalog_status`, `sync_catalog`, `get_station`, `list_station_countries`, `list_station_languages`, `list_station_tags` |
| Radio library | `add_custom_station`, `remove_custom_station`, `remove_station_history`, `clear_station_history` |
| Podcast discovery | `list_podcast_categories`, `get_podcast_charts`, `list_channel_shows`, `discover_podcast` |
| Temporary playback | `play_url`, `play_transient_episode` |
| App preferences | `get_settings`, `update_settings` |
| Queries | `get_playback`, `get_sleep_timer`, `search_stations`, `list_favorites`, `search_episodes`, `list_queue`, `list_bookmarks`, `list_downloads`, `get_download`, `get_transcript`, `search_transcripts`, `get_capabilities`, `list_feeds`, `get_feed`, `get_episode`, `resolve_link`, `speech_doctor`, `list_speech_models`, `get_transcription_status` |
| Playback | `play`, `pause`, `stop`, `seek_relative`, `seek_to`, `set_rate`, `set_volume`, `set_muted`, `set_sleep_timer`, `cancel_sleep_timer`, `play_station`, `play_episode` |
| Library writes | `add_favorite`, `remove_favorite`, `save_episode`, `mark_episodes`, `dismiss_inbox`, `queue_add`, `queue_play_next`, `queue_move`, `queue_remove`, `queue_clear`, `add_bookmark`, `edit_bookmark`, `delete_bookmark` |
| Public search and feed preview | `search_podcasts`, `preview_podcast` |
| Subscription maintenance | `refresh_feeds`, `unsubscribe_feed`, `get_feed_settings`, `update_feed_settings` |
| Subscribe by preview ID | `subscribe_podcast` |
| Speech maintenance | `get_speech_task`, `cancel_speech_task`, `setup_speech_runtime`, `prepare_speech_model`, `install_speech_model`, `verify_speech_model`, `remove_speech_model` |
| Transcription | `fetch_feed_transcript`, `start_transcription`, `cancel_transcription` |
| Downloads | `get_download_stats`, `download_remove`, `download_enqueue`, `download_pause`, `download_cancel` |

The CLI additionally supports `toggle` and streaming `status --follow`.
Bookmark notes preserve user-entered URLs and paths in full, including for
local episodes retained after unsubscribing. Download results and errors
omit private media URLs and filesystem paths.

## CLI ↔ MCP Command Mapping

| Action | MCP Tool & Key Arguments | Idempotent? | CLI Equivalent (`radio-desktop ctl` or `radioctl`) |
| --- | --- | --- | --- |
| Temporary stream | `play_url` with `url` | No | `stations play-url URL --if-idle --json` |
| Podcast sample | `play_transient_episode` with `playbackId` or `url` | No | `episodes play-transient --playback-id ID --start-at-ms 0 --json` |
| Read app preferences | `get_settings` | Read-only | `settings get --json` |
| Patch app preferences | `update_settings` with `patch` | Yes | `settings update --patch '{"appearance":"dark"}' --json` |
| Capability check | `get_capabilities` | Local | `capabilities --json` (app only) |
| Resolve a share link locally | `resolve_link` with `link` | Read-only | `resolve 'radiodesktop://...' --json` |
| Inspect ASR | `speech_doctor` and `list_speech_models` | Read-only | `speech doctor --json`, `speech models --json` |
| Inspect captions and job | `get_transcription_status` with `episodeId` | Read-only | `transcription status ID --json` |
| Fetch RSS captions | `fetch_feed_transcript` with `episodeId` | Protects complete cache | `transcription fetch ID --json` |
| Start local ASR | `start_transcription` with `episodeId` | Async, skips complete or active episodes | `transcription start ID --json` |
| Cancel matching ASR | `cancel_transcription` with `episodeId` | Yes | `transcription cancel ID --json` |
| Play episode | `play_episode` with `episodeId` and optional start and session guards | Async start | `episodes play ID [--start-at-ms N or --from-start] [--session-id ID] [--if-idle] --json` |
| Current playback | `get_playback {}` | Read-only (prefers WebView, Go fallback) | `status --json` (or `status --follow --json`) |
| Play / resume | `play {expectedSessionId?, ifIdle?}` | Yes | `play [--session-id ID] [--if-idle] --json` |
| Pause | `pause {expectedSessionId?}` | Yes | `pause [--session-id ID] --json` |
| Stop | `stop {expectedSessionId?}` | Yes | `stop [--session-id ID] --json` |
| Relative seek | `seek_relative {deltaMs, expectedSessionId?}` | **No** (relative delta) | `seek <+15s\|-15s> [--session-id ID] --json` |
| Absolute seek | `seek_to {positionMs, expectedSessionId?}` | Yes | `seek-to <90s\|01:30> [--session-id ID] --json` |
| Playback speed | `set_rate {rate, expectedSessionId?}` | Yes (persists `podcastSpeed`) | `rate <0.5..3.0> [--session-id ID] --json` |
| Volume | `set_volume {volume, expectedSessionId?}` | Yes (persists volume) | `volume <0..100> [--session-id ID] --json` |
| Mute / unmute | `set_muted {muted, expectedSessionId?}` | Yes | `mute [--session-id ID] --json`, `unmute [--session-id ID] --json` |
| Sleep timer status | `get_sleep_timer {}` | Read-only | `sleep get --json` |
| Set sleep timer | `set_sleep_timer {minutes? \| endOfEpisode?, expectedSessionId?}` | Replaces active timer | `sleep set --minutes <1..1440> --json`, `sleep set --end-of-episode [--session-id ID] --json` |
| Cancel sleep timer | `cancel_sleep_timer {expectedGeneration?}` | Yes | `sleep cancel [--generation N] --json` |
| Play station | `play_station {stationUuid, expectedSessionId?, ifIdle?}` | Async start | `stations play <uuid> [--session-id ID] [--if-idle] --json` |

Note:
- `seek_relative` and `seek_to` in MCP accept either `expectedSessionId` or the
  alias `sessionId`.
- `ifIdle` rejects `playing` and `connecting` (`busy_playing`), but does **not**
  treat `paused` as busy. Check `state` before opportunistic switching.
- `sessionId` can be `null` while `idle`, during pending playback handoff, or
  when armed before a session ID is assigned (`state == "connecting"` may still
  carry a non-null integer `sessionId` once playback starts — check the actual
  field). Never pass `null` as `expectedSessionId`.

## Temporary playback arguments

Both commands take `expectedSessionId` and `ifIdle`. Only episodes accept
`startAtMs` (nonnegative integer including zero). Use either `playbackId`
with these options or `url` with optional metadata. Supported fields include
`title`, `feedTitle`, `feedAuthor`, `feedImage`, `feedUrl`, `subscriptionUrl`,
`localFeedId`, `guid`, `published`, `description`, `website`, `mime`, `bytes`,
`durationMs`, `chapters` (objects with `positionMs` and optional `title`)
and `chaptersUrl`. CLI metadata flags use kebab case, such as `--feed-url`,
`--local-feed-id`, `--duration-ms` and `--chapters` with a JSON array.
An expired or wrong token returns `expired_token`. Search or preview again.

## `PlaybackStatus` Shape

```json
{
  "mediaKind": "podcast",
  "stationUuid": null,
  "episodeId": "ep-123",
  "title": "Episode Title",
  "showTitle": "Show Name",
  "state": "playing",
  "positionMs": 542000,
  "durationMs": 3600000,
  "rate": 1.25,
  "volume": 80,
  "muted": false,
  "capabilities": {
    "canPlay": false,
    "canPause": true,
    "canStop": true,
    "canSeek": true,
    "canSetRate": true
  },
  "sessionId": 42,
  "requestId": "ctl-7",
  "sampledAt": "2026-12-20T02:00:00Z",
  "source": "frontend"
}
```

- `state`: `"idle" | "ready" | "connecting" | "playing" | "paused" | "failed"`.
- `source`: `"frontend"` (live WebView audio clock, preferred) or
  `"backend_snapshot"` (Go fallback while WebView reloads or times out).
- `volume` and `muted`: live WebView output level (`0..100`) and mute flag when
  `source == "frontend"`, or `null` when unavailable (`backend_snapshot`). Do not
  treat `null` as `0` or unmuted.

## Stable Error Codes & Recovery

Shell errors precede IPC. For `command not found`, check the installation path.
For a non-executable file or an OS execution denial, report the path and the
restriction. Do not change permissions, launch the GUI, or try another client
after execution. Pre-v0.7.0 builds may open the GUI even for `ctl --help`.

Only a client response can report `not_running`. Check the running app, OS user,
sandbox access and matching `XDG_RUNTIME_DIR` or temp directories. A development
GUI can use a separate `.dev` identity. Check intentional overrides below
without changing them. Different releases can share a protocol version. Where
available, `ctl capabilities --json` reports the running app's version and
features. MCP `get_capabilities` keeps all six legacy `permissions` fields
set to `true`. Use `capabilities` for running app support.

| Code | Meaning | Agent Recovery |
| --- | --- | --- |
| `not_running` | Local IPC unreachable | Check the instance and environment above. Ask the user to open v0.7.0+ if needed. |
| `unsupported` | Platform lacks IPC (Windows), radio rejects seek/rate, or running app predates the requested capability (e.g. `downloads.*`) | Do not retry. Explain the platform/media-kind limit, or ask the user to upgrade and restart the running Radio Desktop app so it matches the CLI/MCP binary. |
| `rate_limited` | Directory or query slots busy | Wait before retrying a read. |
| `expired_token` | Invalid, evicted or expired candidate or preview | Repeat search or preview and verify the same target. |
| `invalid_feed` | Invalid, oversized or blocked public feed | Report the failed verification. For policy blocks, check whether DNS returns real public addresses for every feed hop, even with a proxy. |
| `no_public_feed` | No usable public source | Report the directory lead only. |
| `feed_conflict` | Aliases point to different feeds | Stop and inspect the subscriptions. |
| `response_too_large` | Reply exceeds the encoded budget | Request a smaller page. |
| `stale_session` | Playback changed or stopped since `sessionId` was read | Re-read `get_playback` and report the change before acting. |
| `busy_playing` | `ifIdle` was set while playback is `playing` or `connecting` | Respect active listening; tell the user what is playing and ask. |
| `busy_speech` | An operation holds the runtime or model files | Check the current task and wait for resource operations to finish. |
| `integrity_failed` | Missing, incomplete or corrupt speech files | Check the model and shared VAD installation. |
| `insufficient_space` | Too little disk space for speech setup | Check free space before retrying. |
| `busy_downloading` | An audio download holds the episode | Wait for it to finish before requesting ASR or deleting audio. |
| `transcript_unreadable` | Cannot inspect the existing cache safely | Report the problem and preserve the cache. |
| `feed_transcript_missing` | No supported RSS captions | Check speech readiness for native transcription. |
| `feed_transcript_failed` | Fetch, parse or cache failed | Report the failure. Avoid automatic CPU-intensive retries. |
| `busy_transcribing` | A transcription or caption import is in progress | Wait for on-device transcription to finish before enqueuing, pausing, or cancelling its download; do not spin in a tight retry loop. |
| `not_ready` | Playback frontend or speech resources unavailable | Check `speech_doctor` for ASR failures. Retry playback after the frontend loads. |
| `not_found` | Station UUID, episode ID, or active subscribed episode missing (including `ephemeral:` unsubscribed auditions) | Re-query with `search_stations` / `search_episodes` / `get_playback`; for `ephemeral:` auditions, note that transcripts and queue require subscribing first. |
| `invalid_argument` | Malformed offset, rate outside `0.5..3.0`, or missing field | Fix parameter format (e.g. signed offset, ms integers) and retry. |
| `invalid_time_range` | Transcript `from >= to` or negative bounds | Correct time bounds so `0 <= fromMs < toMs`. |
| `version_mismatch` | CLI/MCP binary protocol differs from running desktop app | Check for multiple installations. Align the client and app, then restart after updating. |
| `timeout` | Operation exceeded its deadline | Check `get_transcription_status` before repeating ASR requests.  Re-check `get_playback` before retrying; **never** blindly retry `seek_relative`. |
| `internal_error` | Backend, storage or Apple directory failure | Report the safe message. For directory request failures, check the desktop network and proxy settings. Directory redirects are rejected. |

## Local IPC Transport Details

- Linux / macOS: per-user private Unix domain socket (`0700` directory, `0600`
  socket) under `$XDG_RUNTIME_DIR/radio-desktop/` (fallback: private per-UID
  temp dir).
- Overrides (advanced/testing): `RADIO_DESKTOP_CONTROL_SOCKET` and
  `RADIO_DESKTOP_IDENTITY`.
- CLI exit codes: `0` success, `1` runtime/IPC error, `2` usage/argument error.
  With `--json`, CLI writes `{"ok":false,"error":{"code":"...","message":"..."}}`
  to stdout on failure.

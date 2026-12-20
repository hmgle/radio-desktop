# Radio Desktop Control Protocol & Error Reference

## Permission Tiers (`radio-desktop mcp`)

| Tier | Startup Flag | Exposed MCP Tools |
| --- | --- | --- |
| Read-only (default) | *(none)* | `get_playback`, `search_stations`, `list_favorites`, `search_episodes`, `list_queue`, `get_transcript` |
| Playback | `--allow-playback` | `play`, `pause`, `stop`, `seek_relative`, `seek_to`, `set_rate`, `play_station` |
| Library writes | `--allow-library-writes` | `add_favorite`, `remove_favorite`, `queue_add`, `queue_play_next`, `queue_move`, `queue_remove` |

MCP deliberately omits `toggle`. All read-only tools omit private stream URLs
and local filesystem paths.

## CLI ↔ MCP Command Mapping

| Action | MCP Tool & Key Arguments | CLI Equivalent (`radio-desktop ctl` or `radioctl`) |
| --- | --- | --- |
| Current playback | `get_playback {}` | `status --json` (or `status --follow --json` for NDJSON stream) |
| Play / resume | `play {expectedSessionId?, ifIdle?}` | `play [--session-id ID] [--if-idle] --json` |
| Pause | `pause {expectedSessionId?}` | `pause [--session-id ID] --json` |
| Stop | `stop {expectedSessionId?}` | `stop [--session-id ID] --json` |
| Relative seek | `seek_relative {deltaMs, expectedSessionId?}` | `seek <+15s\|-15s> [--session-id ID] --json` |
| Absolute seek | `seek_to {positionMs, expectedSessionId?}` | `seek-to <90s\|01:30> [--session-id ID] --json` |
| Playback speed | `set_rate {rate, expectedSessionId?}` | `rate <0.5..3.0> [--session-id ID] --json` |
| Play station | `play_station {stationUuid, expectedSessionId?, ifIdle?}` | `stations play <uuid> [--session-id ID] [--if-idle] --json` |

Note: `seek_relative` and `seek_to` in MCP accept either `expectedSessionId` or
the alias `sessionId`.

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
- `source`: `"frontend"` (live audio clock) or `"backend_snapshot"` (fallback
  snapshot while WebView reloads).

## Stable Error Codes & Recovery

| Code | Meaning | Agent Recovery |
| --- | --- | --- |
| `not_running` | App is not running or lacks local IPC | Inform the user to open Radio Desktop (v0.7.0+). |
| `unsupported` | Platform lacks IPC (Windows), or radio rejects seek/rate | Do not retry. Explain the platform or media-kind limitation. |
| `permission_denied` | MCP tool requires `--allow-playback` or `--allow-library-writes` | Stop and report the needed MCP flag; do not bypass via `ctl`. |
| `stale_session` | Playback changed or stopped since `sessionId` was read | Re-read `get_playback` and report the change before acting. |
| `busy_playing` | `ifIdle` was set while playback is active or connecting | Respect active listening; tell the user what is playing and ask. |
| `not_ready` | Main WebView is still loading or reloading | Retry once after a short delay or report temporary unavailability. |
| `not_found` | Station UUID, episode ID, or active podcast episode missing | Re-query with `search_stations` / `search_episodes` / `get_playback`. |
| `invalid_argument` | Malformed offset, rate outside `0.5..3.0`, or missing field | Fix parameter format (e.g. signed offset, ms integers) and retry. |
| `invalid_time_range` | Transcript `from >= to` or negative bounds | Correct time bounds so `0 <= fromMs < toMs`. |
| `version_mismatch` | CLI/MCP binary protocol differs from running desktop app | Ask the user to restart Radio Desktop so binary and app match. |
| `timeout` | Frontend did not reply within timeout | Re-check `get_playback` before retrying any mutating action. |
| `internal_error` | Unexpected backend or storage failure | Surface error message cleanly to the user. |

## Local IPC Transport Details

- Linux / macOS: per-user private Unix domain socket (`0700` directory, `0600`
  socket) under `$XDG_RUNTIME_DIR/radio-desktop/` (fallback: private per-UID
  temp dir).
- Overrides (advanced/testing): `RADIO_DESKTOP_CONTROL_SOCKET` and
  `RADIO_DESKTOP_IDENTITY`.
- CLI exit codes: `0` success, `1` runtime/IPC error, `2` usage/argument error.
  With `--json`, CLI writes `{"ok":false,"error":{"code":"...","message":"..."}}`
  to stdout on failure.

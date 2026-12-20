---
name: radio-desktop-control
description: >-
  Inspect and safely control a running Radio Desktop player in the background
  without stealing window focus, via MCP (`radio-desktop mcp`) or CLI
  (`radio-desktop ctl` / `radioctl`). Use when the user asks what is currently
  playing, wants to play, pause, stop, rewind, skip, seek to a timestamp, adjust
  podcast playback speed, switch to a radio station, or wire Radio Desktop into
  desktop status bars and window-manager shortcuts.
---

# Radio Desktop Control

Operate a running Radio Desktop instance safely in the background. Read-only
queries execute directly in Go with zero WebView focus or UI side effects;
playback actions must protect the user's active listening session from races
and accidental interruptions.

## Channel Selection & Trust Boundary

1. **Prefer MCP tools** (`get_playback`, `play`, `pause`, `stop`,
   `seek_relative`, `seek_to`, `set_rate`, `play_station`) whenever the
   `radio-desktop` MCP server is connected.
2. **Fall back to CLI** (`radio-desktop ctl <cmd> --json` or
   `radioctl <cmd> --json`) only when no MCP server is configured and shell
   execution is available.
3. **Respect MCP permission tiers.** If an MCP call returns `permission_denied`,
   do **not** silently bypass it by shelling out to `radio-desktop ctl` for
   mutating playback or library writes. Report which flag is required
   (`--allow-playback` or `--allow-library-writes`) and let the user decide.

## Non-Interference Protocol

Follow these rules on every playback interaction:

1. **Inspect before mutating.** Call `get_playback` (or
   `radio-desktop ctl status --json`) first to capture `state`, `mediaKind`,
   `sessionId`, `positionMs`, `durationMs`, `rate`, and `capabilities`.
2. **Never use `toggle` as an agent.** MCP intentionally omits `toggle`. Even
   when using CLI, always issue explicit idempotent `play` or `pause` so a
   concurrent user click cannot invert the intended state.
3. **Guard every session-scoped action.** Pass `expectedSessionId` (CLI:
   `--session-id <id>`) on `pause`, `stop`, `seek_relative`, `seek_to`,
   `set_rate`, `play`, and `play_station` whenever acting on an observed
   session.
   - If the player returns `stale_session`, **stop and re-read status**; do not
     blindly retry on the user's newly started item.
4. **Protect active listening when starting playback.** Pass `ifIdle: true`
   (CLI: `--if-idle`) on `play` or `play_station` whenever starting playback
   opportunistically (e.g., "play a jazz station if I'm not listening to
   anything" or automated routines).
   - If the player returns `busy_playing`, report what is currently playing and
     ask before interrupting.
5. **Respect media-kind limits.**
   - Live radio (`mediaKind: "radio"`) rejects `seek_relative`, `seek_to`, and
     `set_rate` with `unsupported`. Check `capabilities.canSeek` /
     `capabilities.canSetRate` first.
   - Podcast episodes cannot be started directly by episode ID via CLI/MCP yet;
     control only the active podcast session, or use the
     `radio-desktop-library` skill to queue episodes (`queue_play_next` /
     `queue_add`).
6. **Be transparent about persistent speed changes.** `set_rate` / `ctl rate`
   persists the user's saved `podcastSpeed` preference (matching UI `[` / `]`).
   Only change rate when explicitly asked; if lowering speed temporarily (e.g.,
   to replay a tough phrase), note the previous `rate` and offer to restore it.

## Common Workflows

### 1. Answer "What am I listening to?"

1. Call `get_playback` (CLI: `radio-desktop ctl status --json`).
2. Report cleanly based on `state` and `mediaKind`:
   - `idle`: state that nothing is currently playing.
   - `radio`: station/track `title`, `showTitle`, `state`, and `stationUuid`
     (optionally include a clickable `radiodesktop://station/<stationUuid>` link
     for directory stations).
   - `podcast`: episode `title`, `showTitle`, formatted `positionMs` /
     `durationMs`, `rate`, and `state`.
3. If `source` is `"backend_snapshot"`, mention that the snapshot came from the
   Go backend while the UI was reloading, so exact clock position may lag by a
   moment.

### 2. Rewind, Skip, or Jump to a Timestamp (Podcasts)

1. Call `get_playback` to verify `mediaKind == "podcast"` and capture
   `sessionId` and `positionMs`.
2. Choose the right seek primitive:
   - Relative move ("back 30 seconds", "skip ahead 2 minutes"):
     - MCP: `seek_relative` with signed `deltaMs` (e.g. `-30000`, `120000`) and
       `expectedSessionId`.
     - CLI: `radio-desktop ctl seek -30s --session-id <id>` (leading `+` or `-`
       is required).
   - Absolute timestamp ("jump to 14:20"):
     - MCP: `seek_to` with `positionMs` (`860000`) and `expectedSessionId`.
     - CLI: `radio-desktop ctl seek-to 14:20 --session-id <id>`.
3. Confirm the resulting position from the returned `status`.

### 3. Switch to a Radio Station Safely

1. Obtain a verified `stationUuid` (via `search_stations` / `list_favorites` or
   the `radio-desktop-library` skill — never guess a UUID).
2. Inspect `get_playback` first.
   - If the user did not explicitly authorize interrupting current playback,
     pass `ifIdle: true`.
   - If the user explicitly asked to replace the current session, pass
     `expectedSessionId` from the observed status.
3. Call `play_station` (CLI: `radio-desktop ctl stations play <uuid> ...`).
4. Note that playback starts asynchronously (`accepted: true`); if you need to
   confirm stream connection, check `get_playback` once after a short beat.

### 4. Status Bar & Window-Manager Integrations

When the user asks for status bar widgets or WM keybindings:

- Prefer streaming NDJSON with `radio-desktop ctl status --follow --json`
  instead of polling `status` in a loop.
- Human-triggered WM keybindings may use `radio-desktop ctl toggle`,
  `seek -15s`, `seek +15s`, and `rate <0.5..3.0>`.
- Do not recommend spawning GUI instances for background control; `ctl` exits
  immediately without touching the single-instance lock or window focus.

## Error Recovery & Verification

Consult [references/protocol-and-errors.md](./references/protocol-and-errors.md)
for the complete CLI ↔ MCP mapping, JSON response shapes, and error code
recovery table.

Quick checks when commands fail:

- `not_running`: Radio Desktop is not open (or is older than v0.7.0). Ask the
  user to launch Radio Desktop instead of launching GUI apps silently.
- `unsupported` on IPC connect: Local control IPC currently supports Linux and
  macOS only (Windows transport is not yet implemented).
- `permission_denied`: MCP server was started without `--allow-playback` (or
  `--allow-library-writes`). Explain the exact flag needed.
- `not_ready`: Frontend WebView is still initializing or reloading; wait briefly
  and re-check `get_playback`.

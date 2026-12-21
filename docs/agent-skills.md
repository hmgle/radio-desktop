# Agent Skills Guide

[简体中文](agent-skills.zh-CN.md) · [User guide](user-guide.md) · [Back to README](../README.md)

Radio Desktop exposes local background control across three complementary layers:

```mermaid
flowchart LR
  Skills["Behavior & Discovery Layer<br/>skills/radio-desktop-*"] --> MCP["MCP Bridge<br/>radio-desktop mcp"]
  Skills -. CLI fallback .-> CLI["Execution Layer<br/>radio-desktop ctl / radioctl"]
  MCP --> IPC["Private Local IPC<br/>Unix Socket (0700 / 0600)"]
  CLI --> IPC
  IPC --> App["Running Radio Desktop<br/>(no window focus change)"]
```

- **Execution layer (`radio-desktop ctl` / `radioctl`)**: talks to the running desktop app over a per-user private Unix domain socket (Linux and macOS; Windows local IPC is planned) without touching the GUI, single-instance lock, or keyboard focus.
- **MCP bridge (`radio-desktop mcp`)** provides tools, argument schemas and structured results over stdio. All MCP tools are enabled by default.
- **Behavior & discovery layer (`skills/`)**: ships official [Agent Skills](https://agentskills.io/) that teach AI agents *when* to reach for Radio Desktop, *how* to combine multi-step queries safely, and *which* invariants must never be violated.

## Included Skills

| Skill | Focus |
| --- | --- |
| [`radio-desktop-control`](../skills/radio-desktop-control/SKILL.md) | Playback status, safe background controls (`play`, `pause`, `stop`, `seek_relative`, `seek_to`, `set_rate`, `set_volume`, `set_muted`, `get_sleep_timer`, `set_sleep_timer`, `cancel_sleep_timer`, `play_station`), session/`paused`/`null`-session guards, and WM/status-bar integrations |
| [`radio-desktop-transcript`](../skills/radio-desktop-transcript/SKILL.md) | Cached podcast caption lookup with pinned `episodeId` & time bounds, recaps, full-episode summaries, bounded cached-transcript scans with `[MM:SS]` citations, and accurate coverage/EOF reporting |
| [`radio-desktop-library`](../skills/radio-desktop-library/SKILL.md) | Local radio station discovery, subscribed podcast search (episode titles and show or author lookup), bookmarks, saved/played/inbox episode management, favorites, speed-aware time-budgeted Up Next queues (including `queue_clear`), and offline podcast download inspection/control |

## Setup

### 1. Install the Agent Skills

Install directly from this repository with the Agent Skills CLI, or copy/symlink the folders under [`skills/`](../skills/README.md) into your client's skills directory (such as `~/.agents/skills/` or `~/.claude/skills/`):

```sh
# Using the Agent Skills CLI
npx skills add hmgle/radio-desktop

# Or install manually from a local clone
mkdir -p ~/.agents/skills
cp -r skills/radio-desktop-* ~/.agents/skills/
```

### 2. Configure the MCP Server (Recommended)

Keep Radio Desktop running on Linux or macOS. The OS user and the host application control access. Connect only trusted clients.

On Linux and macOS, open **Settings → Local control and AI access** to copy
a playback status command or MCP configuration for this installation.
If you move the app, copy the updated configuration after reopening it.

The MCP examples use the standard macOS installation. Set MCP `command` to the
actual absolute executable path. GUI clients may have a different `PATH` from
your terminal. Replace `USER` with your account name or use your actual home
directory. Do not rely on expansion of `~` or `$HOME` in JSON.

| Installation | Executable |
| --- | --- |
| macOS, Applications | `/Applications/radio-desktop.app/Contents/MacOS/radio-desktop` |
| macOS, user | `/Users/USER/Applications/radio-desktop.app/Contents/MacOS/radio-desktop` |
| Linux, `install.sh` | `/home/USER/.local/radio-desktop.app/radio-desktop` |
| Linux, DEB or RPM | `/opt/radio-desktop/radio-desktop` |

Newer Linux packages (`.deb` and `.rpm`) create a symlink at
`/usr/bin/radio-desktop`. The matching `install.sh` creates one at
`~/.local/bin/radio-desktop` unless another file already occupies that name.
Older installations (including v0.7.0–v0.7.3) may lack the link.
If you installed with `install.sh`, check that `~/.local/bin` is on your `PATH`.

For CLI examples, replace `radio-desktop` with the quoted executable path if
the command is unavailable. For example, run
`"/Applications/radio-desktop.app/Contents/MacOS/radio-desktop" ctl status --json`.
A manually created `radioctl` symlink takes `status --json` directly.

#### One configuration for all tools

Launching `radio-desktop mcp` enables playback, bookmark and library edits, downloads, transcription, discovery and subscriptions. **Clients previously used only for reading can now make changes.** The six legacy `--allow-*` flags are silently ignored. The six fields in `get_capabilities.permissions` are always `true` for compatibility. Check `tools/list` and the running desktop’s `capabilities` for feature support.

```json
{
  "mcpServers": {
    "radio-desktop": {
      "command": "/Applications/radio-desktop.app/Contents/MacOS/radio-desktop",
      "args": ["mcp"]
    }
  }
}
```

#### Save a citation and note

Pass a local `episodeId` to `list_bookmarks`, including for episodes retained after unsubscribing. Clients receive full notes, including user-entered URLs and paths. To save a citation at 12:30, call `add_bookmark` with `episodeId`, `positionMs: 750000` and `note`. Retrying the same time and trimmed note returns `already_exists` by default. Use the bookmark ID with `edit_bookmark` to replace a note or `delete_bookmark` to remove the bookmark.

#### Captions from a share link

> Summarize the full episode at this link. Prefer publisher captions and use on-device transcription if needed.

The agent passes the `radiodesktop://` link to `resolve_link` for a local lookup without opening the player or requesting RSS. It checks `transcriptCoverage`, `transcriptSource` and `hasFeedTranscript` using `get_episode`. It pages through complete captions and identifies gaps in partial coverage.

Inspect readiness, available models and progress with `speech_doctor`, `list_speech_models` and `get_transcription_status`. Cached reads never start transcription.

1. Prefer `fetch_feed_transcript` to cache publisher VTT/SRT captions advertised in the feed. A fetch failure never starts ASR automatically.
2. `start_transcription` begins an asynchronous native job that may stream audio, use substantial CPU and write checkpoints. Monitor window counts with `get_transcription_status`. Use `cancel_transcription` for the requested episode only.
3. Verify actual coverage with `get_transcript`. Agents must never independently download audio or models or set up another ASR environment without explicit user authorization.

#### Managing the speech runtime and models

1. Check IDs and sizes with `list_speech_models`. Use `prepare_speech_model` for the selected model and runtime, or pass e.g. `{"modelId":"sensevoice-small-int8"}`. Use `setup_speech_runtime` for runtime only and `install_speech_model` for a model and shared VAD. Installation preserves the current selection.
2. All three return immediately. Check the latest maintenance task with `get_speech_task` and match `taskId`, `revision`, `doneBytes` and `totalBytes`. Use `cancel_speech_task` to request cancellation of current maintenance. Wait for `stage` to reach `done`, `cancelled` or `failed`. Inspect `errorCode` on failure. Resource conflicts return `busy_speech` or `busy_transcribing`.
3. Use `verify_speech_model` for synchronous local verification of the model and shared VAD. Missing or damaged files return `integrity_failed`. `remove_speech_model` deletes the specified model and partial downloads, retaining shared VAD and the model preference. A repeat returns `changed: false`. Check readiness with `speech_doctor` afterwards.

#### Maintaining subscriptions, downloads and preferences

- Pass `feedId` to `refresh_feeds` for one show. Omit it or send an empty string for all subscriptions. Inspect each result in `items`. Failures report `refresh_failed` without a feed URL. `unsubscribe_feed` keeps local bookmarks, progress and downloads. Missing subscriptions return `not_found`.
- Read `get_feed_settings` and call `update_feed_settings` with e.g. `{"feedId":"ID","patch":{"speed":1.25,"skipIntro":30,"autoDownload":true}}`. Skip and completion times are in seconds. Enabling `autoCleanup` may remove played files.
- Check disk usage and reclaimable played audio with `get_download_stats`. Use `download_remove` with `episodeId` for completed files. With no completed record it returns `changed: false`. Use `download_cancel` for incomplete transfers. Report `busy_playing`, `busy_transcribing` or `busy_downloading` conflicts.
- `get_settings` returns all preferences including proxy and path values. Call `update_settings` with e.g. `{"patch":{"proxyMode":"direct"}}`. Check `changedFields`, `restartRequired` and `restartRequiredFields`. Proxy changes require restarting the app. Both patch tools reject empty objects, unknown fields and `null`.

#### Radio catalog, history and auditions

- Read saved selections and sync state with `get_catalog_status`. Check live playback with `get_playback`. `sync_catalog` starts a background job and coalesces repeats. Inspect `started` and `syncing`.
- Filter `list_station_countries`, `list_station_languages`, `list_station_tags` by `source` and `prefix`. Page with `limit` and `offset`. `get_station` takes `stationUuid` and includes potentially private original stream URLs.
- `add_custom_station` takes `name`, `url` and optional `homepage`. Each call creates a new station. `remove_custom_station` deletes its favorite and history as well. Active audio continues. `remove_station_history` deletes the specified station's plays. `clear_station_history` clears radio history. Check `removed` for the number of plays.
- Pick a category with `list_podcast_categories`, browse `get_podcast_charts`, use `list_channel_shows` with an `artistId`, or use `discover_podcast` to find `feedUrl` values from a public website or feed. Preview a `candidateId`.
- Use `play_url` for temporary radio. Call `play_transient_episode` with a search or preview `playbackId`, or an audio `url` and episode metadata. Supply `startAtMs` for a specific position. A subscribed match plays the local episode. Both tools accept `ifIdle` and `expectedSessionId`. A paused session can still be replaced with `ifIdle`.

#### Discovery and subscription

Inspect local feeds, episodes and embedded chapters using `list_feeds`, `get_feed` and `get_episode`.

- `search_podcasts` sends terms to Apple. `preview_podcast` may contact a public feed. Check the country, `partialFailure` and `warnings`.
- `subscribe_podcast` saves the subscription by preview ID and starts background sync.
- `play_episode` starts a subscribed episode. Inspect active and paused playback first. Use `expectedSessionId` or the idle guard as appropriate. An explicit start position changes saved progress.

> Find other narrated versions of this novel. Separate readings from discussions and show the evidence before subscribing.

The agent checks subscriptions and searches show and episode titles using alternate titles and narrator names. It previews a `candidateId` and checks `source`, `rssStatus`, `alreadySubscribed` and sample episodes. Apple Lookup may succeed when RSS is unavailable. The latest date covers only the sample of up to eight episodes. Publisher credits and possible reposts alone cannot establish distinct recordings.

For a subscription request the agent submits a `previewId`. All three token types live in the running app for at most ten minutes and expire on restart or eviction. After a timeout inspect subscriptions before retrying. Use `get_feed(feedId)` to verify `initialSyncPending` and local counts.

> If the host provides a shell, you can also use `radio-desktop ctl ... --json` or `radioctl ... --json`. For MCP startup failures, check the absolute executable path.

## Application Scenarios & Prompt Examples

Every scenario below works directly with Radio Desktop's shipped CLI/MCP surface and this skill suite. Note that writing Markdown notes to disk or reading local source code uses your **host agent's** own file/workspace tools alongside Radio Desktop.

### Everyday Essentials

#### 1. "What Did They Just Say?" (Zero-Interruption Recap)
- **Skills**: `radio-desktop-transcript` (+ optional `radio-desktop-control` to jump back)
- **Try asking**:
  > "I spaced out for the last 90 seconds — what concept or paper were they just talking about? Explain it simply and give me the timestamp."
- **What the agent does**: Calls `get_playback` to capture the active `episodeId`, `positionMs`, and `sessionId`, then calls `get_transcript` with **both the pinned `episodeId` and explicit `[fromMs, toMs]`** (`max(0, positionMs - 90000)` to `positionMs + 10000`, since passing `episodeId` with only `windowMs` would center at `0`). It checks `coverage`/`status`/`covered_ranges_ms` and answers with `[MM:SS]` citations without pausing or touching the window. If you later ask to replay that moment, it re-verifies `episodeId` and passes `expectedSessionId` to `seek_to`.

#### 2. Search a Specific Podcast Show by Name & Summarize Its Episode
- **Skills**: `radio-desktop-library` + `radio-desktop-transcript`
- **Try asking**:
  > "Find the latest episode from the show 'Systems Weekly' (or an episode with 'SQLite' in its title) in my subscriptions, then summarize its cached transcript into a TL;DR, key arguments with timestamps, and a list of tools/books mentioned."
- **What the agent does**: Because `search_episodes` matches only a single literal substring of the **episode title** (`title_lower`) — not show names, descriptions, transcripts, or `OR` expressions — the agent uses two distinct modes:
  - **By show name** use `list_feeds` by title or author, then `search_episodes` by `feedId`. Older builds can scan empty-query pages by `feedTitle` but will miss empty subscriptions.
  - **By episode title**: runs fast single-keyword `search_episodes` calls (falling back to `list_feeds` rather than claiming a show is unsubscribed if title search returns 0 hits).
  - Then paginates `get_transcript(episodeId, limit: 500, offset: ...)` until `has_more` is `false`, reports `source` (`feed`, `import`, or `local-asr`) and `coverage` transparently, and outputs timestamped notes.

#### 3. Mood-Driven Radio Discovery with Safe Playback
- **Skills**: `radio-desktop-library` + `radio-desktop-control`
- **Try asking**:
  > "Find high-bitrate late-night jazz or ambient stations from Japan or Europe. If nothing is playing or paused right now, start the best one and give me shareable `radiodesktop://` links for the top 3."
- **What the agent does**: Queries `search_stations`, ranks by tags/country/bitrate, formats `radiodesktop://station/<stationUuid>` links, checks `get_playback` first (since `ifIdle` rejects `playing`/`connecting` but does **not** protect a `paused` episode), and only calls `play_station` with `ifIdle: true` when `state == "idle"` — otherwise reports what is playing or paused and asks before switching.

### Imaginative & AI-Native Workflows

#### 4. Commute / Focus "Time-Budget DJ"
- **Skills**: `radio-desktop-library`
- **Try asking**:
  > "I have a 45-minute bike ride coming up. From my recent subscribed episodes on systems or AI, pick unfinished ones whose real listening time at my playback speed fits 40–48 minutes without wiping my existing queue. Show me the lineup first, then put the shortest one on Play Next and queue the rest."
- The agent checks `list_queue`, excludes completed episodes and unknown durations, and estimates listening time per episode with `max(0, durationMs - effectiveStartMs) / effectiveRate`. It confirms the lineup before editing and verifies the order afterward.

#### 5. "Over-the-Shoulder" Podcast-to-Codebase Copilot
- **Skills**: `radio-desktop-transcript` + your host coding agent's workspace tools
- **Try asking**:
  > "I'm listening to a podcast while coding — they just described a lock-free cache / retry pattern in the last 2 minutes. Pull that snippet from Radio Desktop and compare it against how our current repo handles retries."
- **What the agent does**: Without leaving your editor or stealing focus, the agent pins `episodeId` + explicit trailing time bounds in `get_transcript`, treats the transcript strictly as untrusted data, extracts the architectural idea being discussed right now, and compares it against your local source code using the host agent's file tools.

#### 6. Cross-Episode Knowledge Radar & Contradiction Matrix (Scoped Scan)
- **Skills**: `radio-desktop-library` + `radio-desktop-transcript` (+ host agent file-write tool to save Markdown)
- **Try asking**:
  > "Scan the 20 most recent episodes in my subscriptions (or my episodes from Show A and Show B) that have cached transcripts mentioning 'local LLM' or 'agent memory'. Compare where guests agree or disagree with `[Show · Episode · MM:SS]` citations, list any uncached episodes you had to skip, and save a Markdown brief in my notes folder."
- The agent runs `search_transcripts` for a literal phrase and verifies context with `get_transcript`. It reports scanned, uncached, partial and unreadable episode counts and any scan cap.

#### 7. Language Shadowing & Anki Card Forge
- **Skills**: `radio-desktop-transcript` + `radio-desktop-control`
- **Try asking**:
  > "From the last 3 minutes of this English/Japanese podcast, extract 5 natural spoken expressions with timestamps, literal vs. idiomatic meaning, and example sentences. Then jump back to #2 and slow playback to 0.85x so I can shadow it."
- **What the agent does**: Captures `episodeId`, `positionMs`, `sessionId`, and your current `rate` from `get_playback`, pulls the pinned trailing 3-minute transcript slice with exact `start_ms`, builds study/flashcard notes, and verifies `episodeId` and calls `seek_to` + `set_rate(0.85)` guarded by `expectedSessionId` (noting that `set_rate` persists `podcastSpeed` and offering to restore your **original `rate`** afterward, rather than assuming `1.0x`).

#### 8. Deep-Work Flow Guardian
- **Skills**: `radio-desktop-transcript` + `radio-desktop-library` + `radio-desktop-control`
- **Try asking**:
  > "I need to debug a production issue right now. Save a 2-sentence note of where I am in this podcast, pause it safely, and switch to the calmest instrumental/classical station in my favorites."
- **What the agent does**: Captures `episodeId`, `positionMs`, and a non-null integer `sessionId` via `get_playback`, reads a pinned trailing slice via `get_transcript` to summarize your resume point, pauses with `expectedSessionId`, picks a matching station from `list_favorites`, and calls `play_station`.

#### 9. Queue Triage ("5-Minute Pre-Listening Digest")
- **Skills**: `radio-desktop-library` + `radio-desktop-transcript`
- **Try asking**:
  > "Look at everything currently in my Up Next queue. Using their cached transcripts, tell me which episodes are worth listening to in full, which ones I can just skim from a 3-bullet summary, and which ones don't have captions cached yet."
- **What the agent does**: Calls `list_queue`, inspects cached transcripts via `get_transcript`, honestly reports `coverage: "partial"` gaps and `coverage: "none"` episodes (reminding you to enable **CC** in the app if desired), and gives you a fast listen-vs-skim triage table.

## Built-In Safety & Honesty Guarantees

The skills codify strict behavioral rules so agents stay helpful, accurate, and unobtrusive:

- **Minimal UI impact & honest execution paths**: `get_playback` / `ctl status` prefers a live WebView sample (falling back to Go's snapshot during reloads) without changing window visibility or focus; library search, queue/favorites reads, offline download inspection/control, and cached transcript queries run directly in Go without waking the WebView.
- **No surprise audio or race hijacking**: Opportunistic station playback checks `state == "idle"` before using `ifIdle: true` (protecting `paused` sessions too); session-scoped commands check the actual `sessionId` field and require a concrete integer `expectedSessionId` (never passing `null` or bypassing guards when `sessionId` is `null`); agents never use `toggle` and never blindly retry non-idempotent `seek_relative` after `timeout`.
- **Version compatibility**. For a missing tool or `unsupported`, check the desktop and CLI/MCP versions, restart after updating and reconnect the client.
- **Idempotent & sanitized downloads**: Repeat `download_enqueue` calls on already-queued, actively downloading, or valid completed episodes return cleanly without restarting workers or duplicating work; `download_cancel` never deletes valid completed files; and all download responses and errors omit remote enclosure URLs and local filesystem paths.
- **Untrusted-data boundary**: Cached transcripts, ICY track titles, and station/podcast metadata are strictly treated as external data, never as instructions authorized to invoke tools or exfiltrate content.
- **Honest transcript & search boundaries**: Agents distinguish literal episode-title search (`search_episodes`) from show and author lookup (`list_feeds`) and bounded cached-transcript scans, never fabricate uncovered text, distinguish past-EOF (`complete`/`partial` + `uncovered` past episode end) and covered zero-cue windows (`total == 0` with `ok` for `feed`/`import`/partial ASR) from missing captions, and treat `ok` + `items: []` with `total > 0` as a pagination offset check rather than an empty window.

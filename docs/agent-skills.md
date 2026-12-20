# Agent Skills Guide

[简体中文](agent-skills.zh-CN.md) · [User guide](user-guide.md) · [Back to README](../README.md)

Radio Desktop exposes local background control across three complementary layers:

```mermaid
flowchart LR
  Skills["Behavior & Discovery Layer<br/>skills/radio-desktop-*"] --> MCP["Protocol & Permission Layer<br/>radio-desktop mcp"]
  Skills -. CLI fallback .-> CLI["Execution Layer<br/>radio-desktop ctl / radioctl"]
  MCP --> IPC["Private Local IPC<br/>Unix Socket (0700 / 0600)"]
  CLI --> IPC
  IPC --> App["Running Radio Desktop<br/>(no window focus change)"]
```

- **Execution layer (`radio-desktop ctl` / `radioctl`)**: talks to the running desktop app over a per-user private Unix domain socket (Linux and macOS; Windows local IPC is planned) without touching the GUI, single-instance lock, or keyboard focus.
- **Protocol & permission layer (`radio-desktop mcp`)**: exposes typed, uniformly paginated tools over stdio with least-privilege defaults (read-only by default; playback and library writes require explicit opt-in flags).
- **Behavior & discovery layer (`skills/`)**: ships official [Agent Skills](https://agentskills.io/) that teach AI agents *when* to reach for Radio Desktop, *how* to combine multi-step queries safely, and *which* invariants must never be violated.

## Included Skills

| Skill | Focus | Default Tier | Optional Opt-In |
| --- | --- | --- | --- |
| [`radio-desktop-control`](../skills/radio-desktop-control/SKILL.md) | Playback status, safe background controls (`play`, `pause`, `stop`, `seek_relative`, `seek_to`, `set_rate`, `play_station`), session guards, and WM/status-bar integrations | Read-only | `--allow-playback` |
| [`radio-desktop-transcript`](../skills/radio-desktop-transcript/SKILL.md) | Cached podcast caption lookup, "what did they just say?" recaps, full-episode summaries, topic search with `[MM:SS]` citations, and transparent coverage reporting | Read-only | — |
| [`radio-desktop-library`](../skills/radio-desktop-library/SKILL.md) | Local radio station discovery, subscribed podcast episode search, favorites curation, and time-budgeted Up Next queue planning | Read-only | `--allow-library-writes` |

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

Keep Radio Desktop running in the background (v0.7.0+ on Linux or macOS), then choose the permission profile that matches how much autonomy you want to grant your agent:

#### Profile A: Read-Only Companion (Default, Recommended Start)

Ideal for "what am I listening to?", episode summaries, transcript Q&A, cross-episode research, and library search with zero risk of altering playback or playlists.

```json
{
  "mcpServers": {
    "radio-desktop": {
      "command": "radio-desktop",
      "args": ["mcp"]
    }
  }
}
```

#### Profile B: Listening Companion (`--allow-playback`)

Adds explicit idempotent playback controls (`play`, `pause`, `stop`, `seek_relative`, `seek_to`, `set_rate`, `play_station`; `toggle` is intentionally omitted).

```json
{
  "mcpServers": {
    "radio-desktop": {
      "command": "radio-desktop",
      "args": ["mcp", "--allow-playback"]
    }
  }
}
```

#### Profile C: Full DJ & Curator (`--allow-playback` + `--allow-library-writes`)

Also enables favorites (`add_favorite`, `remove_favorite`) and Up Next queue curation (`queue_add`, `queue_play_next`, `queue_move`, `queue_remove`).

```json
{
  "mcpServers": {
    "radio-desktop": {
      "command": "radio-desktop",
      "args": ["mcp", "--allow-playback", "--allow-library-writes"]
    }
  }
}
```

> **CLI fallback**: If your agent environment has shell access without MCP, the skills automatically fall back to `radio-desktop ctl ... --json` (or `radioctl ... --json`). When MCP *is* connected and returns `permission_denied`, the skills explicitly forbid silently bypassing MCP permissions via shell `ctl`.

## Application Scenarios & Prompt Examples

Every scenario below works directly with Radio Desktop's shipped CLI/MCP surface and this skill suite.

### Everyday Essentials

#### 1. "What Did They Just Say?" (Zero-Interruption Recap)
- **Skills**: `radio-desktop-transcript` (+ optional `radio-desktop-control` to jump back)
- **Permission tier**: Read-only (default)
- **Try asking**:
  > "I spaced out for the last 90 seconds — what concept or paper were they just talking about? Explain it simply and give me the timestamp."
- **What the agent does**: Calls `get_playback` to read the active `episodeId` and `positionMs`, fetches a bounded trailing slice with `get_transcript` (`fromMs = max(0, positionMs - 90000)` to `positionMs + 10000`), verifies `coverage`/`status`, and answers with `[MM:SS]` citations without pausing or touching the window.

#### 2. Search a Specific Podcast & Generate Structured Notes
- **Skills**: `radio-desktop-library` + `radio-desktop-transcript`
- **Permission tier**: Read-only (default)
- **Try asking**:
  > "Search my subscribed podcasts for the episode about distributed consensus (or 'SQLite'), then summarize its cached transcript into a TL;DR, key arguments with timestamps, and a list of tools/books mentioned."
- **What the agent does**: Calls `search_episodes`, confirms the exact episode if multiple match, paginates `get_transcript` cleanly (`limit: 500`, stepping `offset` while `has_more` is `true`), reports `source` and `coverage` transparently (never fabricating uncovered segments), and outputs timestamped notes.

#### 3. Mood-Driven Radio Discovery with Safe Playback
- **Skills**: `radio-desktop-library` + `radio-desktop-control`
- **Permission tier**: Read-only (search & links) or `--allow-playback` (auto-play if idle)
- **Try asking**:
  > "Find high-bitrate late-night jazz or ambient stations from Japan or Europe. If I'm not playing anything right now, start the best one and give me shareable `radiodesktop://` links for the top 3."
- **What the agent does**: Queries `search_stations`, ranks by tags/country/bitrate, formats `radiodesktop://station/<stationUuid>` links, and calls `play_station` with `ifIdle: true` so it never interrupts an active podcast or station.

### Imaginative & AI-Native Workflows

#### 4. Commute / Focus "Time-Budget DJ"
- **Skills**: `radio-desktop-library`
- **Permission tier**: `--allow-library-writes`
- **Try asking**:
  > "I have a 45-minute bike ride coming up. Pick unfinished episodes about systems engineering or AI from my subscriptions whose remaining time totals 40–48 minutes, show me the lineup, and once I approve put the shortest one on Play Next and queue the rest."
- **What the agent does**: Inspects `list_queue` and `search_episodes`, skips `completed: true` and already-queued items, computes `remainingMs = durationMs - positionMs`, solves the time budget, asks for confirmation, and applies `queue_play_next` + `queue_add` + `queue_move`.

#### 5. "Over-the-Shoulder" Podcast-to-Codebase Copilot
- **Skills**: `radio-desktop-transcript` + your coding agent's workspace tools
- **Permission tier**: Read-only (default)
- **Try asking**:
  > "I'm listening to a podcast while coding — they just described a lock-free cache / retry pattern in the last 2 minutes. Pull that snippet from Radio Desktop and compare it against how our current repo handles retries."
- **What the agent does**: Without leaving your editor or stealing focus from your terminal, the agent checks `get_playback` + `get_transcript`, extracts the exact architectural idea being discussed right now, and cross-references it against your local source code.

#### 6. Cross-Episode Knowledge Radar & Contradiction Matrix
- **Skills**: `radio-desktop-library` + `radio-desktop-transcript`
- **Permission tier**: Read-only (default)
- **Try asking**:
  > "Scan my subscribed episodes mentioning 'local LLM' or 'agent memory'. Build a comparison table of where different guests agree or disagree, list every open-source project they cite with `[Show · Episode · MM:SS]`, and save it as a Markdown brief."
- **What the agent does**: Finds all matching local episodes via `search_episodes`, paginates cached captions across each one, clearly lists any episodes whose captions are `missing` or `partial`, and writes a grounded cross-episode synthesis.

#### 7. Language Shadowing & Anki Card Forge
- **Skills**: `radio-desktop-transcript` + `radio-desktop-control`
- **Permission tier**: Read-only (card extraction) + optional `--allow-playback` (guided replay)
- **Try asking**:
  > "From the last 3 minutes of this English/Japanese podcast, extract 5 natural spoken expressions with timestamps, literal vs. idiomatic meaning, and example sentences. Then jump back to #2 and slow playback to 0.85x so I can shadow it."
- **What the agent does**: Pulls the trailing 3-minute transcript window with exact `start_ms` timestamps, builds study/flashcard notes, and—with `--allow-playback`—calls `seek_to` + `set_rate(0.85)` guarded by `expectedSessionId` (while noting that `set_rate` persists `podcastSpeed` and offering to restore `1.0x` when you're done).

#### 8. Deep-Work Flow Guardian
- **Skills**: `radio-desktop-transcript` + `radio-desktop-library` + `radio-desktop-control`
- **Permission tier**: `--allow-playback`
- **Try asking**:
  > "I need to debug a production issue right now. Save a 2-sentence note of where I am in this podcast, pause it safely, and switch to the calmest instrumental/classical station in my favorites."
- **What the agent does**: Captures `episodeId`, `positionMs`, and `sessionId` via `get_playback`, reads a short trailing window via `get_transcript` to write a context bookmark, calls `pause(expectedSessionId)`, picks a matching station from `list_favorites`, and calls `play_station`.

#### 9. Queue Triage ("5-Minute Pre-Listening Digest")
- **Skills**: `radio-desktop-library` + `radio-desktop-transcript`
- **Permission tier**: Read-only (default)
- **Try asking**:
  > "Look at everything currently in my Up Next queue. Using their cached transcripts, tell me which episodes are worth listening to in full, which ones I can just skim from a 3-bullet summary, and which ones don't have captions cached yet."
- **What the agent does**: Calls `list_queue`, checks cached transcripts via `get_transcript`, honestly flags any `coverage: "none"` episodes (reminding you to enable **CC** in the app if desired), and gives you a fast listen-vs-skim triage table.

## Built-In Safety & Honesty Guarantees

The skills codify strict behavioral rules so agents stay helpful and unobtrusive:

- **No focus stealing or surprise audio**: Read-only queries run in Go without waking the WebView; opportunistic playback uses `ifIdle: true` (`--if-idle`) and session-scoped controls pass `expectedSessionId` (`--session-id`).
- **No `toggle` ambiguity**: Agents always issue explicit `play` or `pause` so concurrent manual clicks never invert state.
- **No silent permission escalation**: If MCP returns `permission_denied`, the agent reports which flag (`--allow-playback` or `--allow-library-writes`) is needed instead of silently shelling out to `radio-desktop ctl`.
- **No hallucinated transcripts**: Partial or missing subtitle caches are always disclosed (`coverage`, `status`, `covered_ranges_ms`), and transcript queries never trigger CPU-heavy ASR in the background.
- **Clear scope boundaries**: `search_episodes` searches local subscribed episodes only (new show discovery stays in **Podcasts → Discover**), and CLI/MCP queues episodes rather than directly starting an arbitrary episode by ID.

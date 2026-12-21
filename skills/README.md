# Radio Desktop Agent Skills

Official [Agent Skills](https://agentskills.io/) for **Radio Desktop**, providing the behavioral norms, safety guards, and discovery layer on top of Radio Desktop's local IPC CLI (`radio-desktop ctl` / `radioctl`) and stdio MCP server (`radio-desktop mcp`).

## Included Skills

| Skill | Purpose | Default MCP Tier | Optional Opt-In |
| --- | --- | --- | --- |
| [`radio-desktop-control`](./radio-desktop-control/SKILL.md) | Inspect playback status, safely control play/pause/stop/seek/rate/stations/subscribed episodes with `expectedSessionId` & `ifIdle` guards (including `paused` and `sessionId: null` safety), and respect MCP permission boundaries | Read-only (`get_playback`) | `--allow-playback` |
| [`radio-desktop-transcript`](./radio-desktop-transcript/SKILL.md) | Read cached podcast captions, recap recent speech with pinned `episodeId` & time bounds, summarize episodes, run bounded cached-transcript scans with `[MM:SS]` citations, and report coverage/EOF honestly | Read-only (`get_playback`, `search_episodes`, `search_transcripts`, `get_transcript`, `resolve_link`, ASR checks and progress) | `--allow-transcription` (feed captions, ASR start/cancel) |
| [`radio-desktop-library`](./radio-desktop-library/SKILL.md) | Search local radio stations, find subscriptions by title or author, verify directory candidates, manage personal bookmarks and favorites, build speed-aware time-budgeted Up Next queues, and inspect or control offline podcast downloads | Read-only (`list_feeds`, `get_feed`, `get_episode`, `search_stations`, `list_favorites`, `search_episodes`, `list_queue`, `list_bookmarks`, `list_downloads`, `get_download`) | `--allow-library-writes` (favorites/queue/bookmarks), `--allow-downloads` (enqueue/pause/cancel), `--allow-discovery` (online search/preview), `--allow-subscriptions` (subscribe) |

Default read access includes personal bookmark notes for subscribed episodes.
Redaction and length limits can hide text. Never write back a note marked
`noteRedacted` or `noteTruncated`. Existing `--allow-library-writes` grants
include creating, editing and deleting bookmarks on supported builds.

Use `get_capabilities` to check the running app and enabled MCP permissions.
Directory searches send terms to Apple. Previewing a candidate may contact
a third-party feed. Subscriptions persist locally and can refresh in the
background. Add both `--allow-discovery` and `--allow-subscriptions` for
the full search → review → approved subscription workflow.

## Installation

Install directly from this repository with the Agent Skills CLI, or copy the folders under `skills/` into your agent's skills directory (for example `~/.agents/skills/` or `~/.claude/skills/`):

```sh
# Install via the skills CLI
npx skills add hmgle/radio-desktop

# Or copy/symlink locally from a checkout
mkdir -p ~/.agents/skills
cp -r skills/radio-desktop-* ~/.agents/skills/
```

On Linux and macOS, open **Settings → Local control and AI access** to copy
a playback status command or read-only MCP configuration for this installation.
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

Pair with the MCP server in your client configuration (read-only by default; unauthorized tools are hidden from `tools/list` and rejected with `permission_denied`):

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

Pass `--allow-playback`, `--allow-library-writes`, and/or `--allow-downloads` in `args` only when you want the agent to control playback, edit favorites/queue/bookmarks, or enqueue/pause/cancel offline podcast downloads. Podcast download inspection and `--allow-downloads` require a Radio Desktop app and CLI/MCP build that includes download control (older builds such as v0.7.0–v0.7.1 do not recognize `--allow-downloads`).

To enable publisher captions and on-device transcription on supported builds,
add `--allow-transcription` to the MCP arguments. Cached reads and progress
checks stay read-only. This permission excludes model management. Never
download external models or set up a parallel ASR environment without
explicit user authorization.

## Full Documentation & Use-Case Examples

See the bilingual guides for setup details, architecture, and real-world workflows:

- English: [Agent Skills Guide](../docs/agent-skills.md)
- 简体中文：[Agent Skills 使用指南](../docs/agent-skills.zh-CN.md)

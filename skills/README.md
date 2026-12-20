# Radio Desktop Agent Skills

Official [Agent Skills](https://agentskills.io/) for **Radio Desktop**, providing the behavioral norms, safety guards, and discovery layer on top of Radio Desktop's local IPC CLI (`radio-desktop ctl` / `radioctl`) and stdio MCP server (`radio-desktop mcp`).

## Included Skills

| Skill | Purpose | Default MCP Tier | Optional Opt-In |
| --- | --- | --- | --- |
| [`radio-desktop-control`](./radio-desktop-control/SKILL.md) | Inspect playback status, safely control play/pause/stop/seek/rate/stations with `expectedSessionId` & `ifIdle` guards (including `paused` and `sessionId: null` safety), and respect MCP permission boundaries | Read-only (`get_playback`) | `--allow-playback` |
| [`radio-desktop-transcript`](./radio-desktop-transcript/SKILL.md) | Read cached podcast captions, recap recent speech with pinned `episodeId` & time bounds, summarize episodes, run bounded cached-transcript scans with `[MM:SS]` citations, and report coverage/EOF honestly | Read-only (`get_playback`, `search_episodes`, `get_transcript`) | — |
| [`radio-desktop-library`](./radio-desktop-library/SKILL.md) | Search local radio stations, search subscribed podcasts by title or paginated `feedTitle`/`feedId`, curate favorites, and build speed-aware time-budgeted Up Next queues | Read-only (`search_stations`, `list_favorites`, `search_episodes`, `list_queue`) | `--allow-library-writes` |

## Installation

Install directly from this repository with the Agent Skills CLI, or copy the folders under `skills/` into your agent's skills directory (for example `~/.agents/skills/` or `~/.claude/skills/`):

```sh
# Install via the skills CLI
npx skills add hmgle/radio-desktop

# Or copy/symlink locally from a checkout
mkdir -p ~/.agents/skills
cp -r skills/radio-desktop-* ~/.agents/skills/
```

Pair with the MCP server in your client configuration (read-only by default; unauthorized tools are hidden from `tools/list` and rejected with `permission_denied`):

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

Pass `--allow-playback` and/or `--allow-library-writes` in `args` only when you want the agent to control playback or edit favorites/queue.

## Full Documentation & Use-Case Examples

See the bilingual guides for setup details, architecture, and real-world workflows:

- English: [Agent Skills Guide](../docs/agent-skills.md)
- 简体中文：[Agent Skills 使用指南](../docs/agent-skills.zh-CN.md)

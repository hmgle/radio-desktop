# Radio Desktop Agent Skills

Official [Agent Skills](https://agentskills.io/) for **Radio Desktop**, providing the behavioral norms, safety guards, and discovery layer on top of Radio Desktop's local IPC CLI (`radio-desktop ctl` / `radioctl`) and stdio MCP server (`radio-desktop mcp`).

## Included Skills

| Skill | Purpose |
| --- | --- |
| [`radio-desktop-control`](./radio-desktop-control/SKILL.md) | Inspect playback, control stations and episodes, use session guards and integrate status bars. |
| [`radio-desktop-transcript`](./radio-desktop-transcript/SKILL.md) | Read and search cached captions, fetch feed captions, manage speech models, use native ASR and cite timestamps. |
| [`radio-desktop-library`](./radio-desktop-library/SKILL.md) | Search stations and podcasts, subscribe, edit favorites, bookmarks and queues, and manage offline downloads. |

All MCP tools are enabled by default. The OS user and host determine access.
Connect only trusted clients. Existing clients can make changes, initiate
network requests and read complete personal bookmark notes, including URLs
and paths. The six legacy `--allow-*` flags are silently ignored.

Use `tools/list` and `get_capabilities` to check bridge and app support.
Directory searches send terms to Apple. Previews may contact publishers.
Subscriptions persist locally and can refresh in the background.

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

Use this configuration in the MCP host.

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

Prefer cached and publisher captions before using on-device transcription.
Use `prepare_speech_model` for native setup and `get_speech_task` for progress. Avoid installing a separate ASR
environment or downloading external models unless specifically requested.

## Full Documentation & Use-Case Examples

See the bilingual guides for setup details, architecture, and real-world workflows:

- English: [Agent Skills Guide](../docs/agent-skills.md)
- 简体中文：[Agent Skills 使用指南](../docs/agent-skills.zh-CN.md)

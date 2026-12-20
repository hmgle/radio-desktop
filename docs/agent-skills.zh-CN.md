# Agent Skills 使用指南

[English](agent-skills.md) · [用户指南](user-guide.zh-CN.md) · [返回首页](../README.zh-CN.md)

Radio Desktop 的后台集成与 AI Agent 能力由三层结构协同组成：

```mermaid
flowchart LR
  Skills["行为规范与发现层<br/>skills/radio-desktop-*"] --> MCP["协议与权限层<br/>radio-desktop mcp"]
  Skills -. CLI 回退 .-> CLI["底层执行层<br/>radio-desktop ctl / radioctl"]
  MCP --> IPC["用户私有本地 IPC<br/>Unix Socket (0700 / 0600)"]
  CLI --> IPC
  IPC --> App["运行中的 Radio Desktop<br/>（不改变窗口与键盘焦点）"]
```

- **底层执行层（`radio-desktop ctl` / `radioctl`）**：通过用户私有 Unix Domain Socket（Linux / macOS；Windows 本地控制传输留待后续）与运行中的应用通信，不触碰 GUI、单实例锁或键盘焦点。
- **协议与权限层（`radio-desktop mcp`）**：通过 stdio 暴露类型化、统一分页的 MCP 工具；默认严格只读，播放控制与资料库写入均需显式传入授权参数。
- **行为规范与发现层（`skills/`）**：仓库内置的官方 [Agent Skills](https://agentskills.io/)，向 AI Agent 清晰定义「何时触发、如何编排多步调用、哪些防干扰与诚实边界绝不能突破」。

## 包含的 Skills

| Skill | 职责范围 | 默认权限档 | 可选按需授权 |
| --- | --- | --- | --- |
| [`radio-desktop-control`](../skills/radio-desktop-control/SKILL.md) | 查询当前播放状态、携带 `expectedSessionId` 与 `ifIdle` 安全执行播放/暂停/停止/跳转/倍速/切台，以及窗口管理器与状态栏集成 | 只读 | `--allow-playback` |
| [`radio-desktop-transcript`](../skills/radio-desktop-transcript/SKILL.md) | 只读检索本地缓存的播客字幕、回答「刚才聊了什么」、全集结构化总结、带 `[MM:SS]` 时间戳的主题检索，并如实报告字幕覆盖缺口 | 只读 | — |
| [`radio-desktop-library`](../skills/radio-desktop-library/SKILL.md) | 搜索本地电台目录与已订阅播客单集、整理收藏电台，以及按剩余时长编排「待播队列（Up Next）」 | 只读 | `--allow-library-writes` |

## 快速安装与配置

### 1. 安装 Agent Skills

可以直接通过 Agent Skills CLI 从仓库安装，或将 [`skills/`](../skills/README.md) 下的技能目录复制/软链接到你的 Agent 客户端技能目录（如 `~/.agents/skills/` 或 `~/.claude/skills/`）：

```sh
# 使用 Agent Skills CLI 安装
npx skills add hmgle/radio-desktop

# 或从本地检出目录手动安装
mkdir -p ~/.agents/skills
cp -r skills/radio-desktop-* ~/.agents/skills/
```

### 2. 配置 MCP 服务（推荐）

保持 Radio Desktop 在后台运行（Linux / macOS，v0.7.0+），然后按你的信任边界选择对应的权限档位：

#### 档位 A：纯只读分析助手（默认，推荐起步）

适合查询正在听什么、总结播客文字内容、检索字幕、跨单集整理笔记与搜索本地库，零风险改动播放状态或队列。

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

#### 档位 B：随行收听助手（`--allow-playback`）

在只读基础上开放显式幂等播放控制（`play` / `pause` / `stop` / `seek_relative` / `seek_to` / `set_rate` / `play_station`，刻意不暴露 `toggle`）。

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

#### 档位 C：全能 DJ 与队列策展人（`--allow-playback` + `--allow-library-writes`）

同时开放收藏电台（`add_favorite` / `remove_favorite`）与播客待播队列编排（`queue_add` / `queue_play_next` / `queue_move` / `queue_remove`）。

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

> **CLI 回退说明**：如果 Agent 环境未配置 MCP 但有终端执行能力，这套 Skills 会自动回退到 `radio-desktop ctl ... --json`（或 `radioctl ... --json`）。但当 MCP 已连接且返回 `permission_denied` 时，Skill 规范明确禁止 Agent 悄悄绕过 MCP 去执行 `ctl` 写操作。

## 应用场景与提示词示例

下面所有示例均 100% 基于 Radio Desktop 已发布的 CLI / MCP 能力与这套 Skills，可直接复制改写使用。

### 日常高频场景

#### 1. 「刚才那段没听清」——零打断实时回溯
- **触发 Skill**：`radio-desktop-transcript`（如需回退复听可衔接 `radio-desktop-control`）
- **所需权限**：默认只读
- **对 AI 说**：
  > 「我刚才走神了大概 90 秒，主播和嘉宾刚刚提到的那个论文/概念是什么？用通俗的话帮我讲一下，顺便把时间戳标出来。」
- **背后发生了什么**：Agent 先调 `get_playback` 获取当前 `episodeId` 与 `positionMs`，再调 `get_transcript` 拉取 `[positionMs - 90s, positionMs + 10s]` 范围内的已有缓存字幕，校验 `coverage`/`status` 后给出带 `[MM:SS]` 引用时间戳的解释，全程不暂停音频、不抢占焦点。

#### 2. 搜索指定播客并生成带时间戳的结构化文字总结
- **触发 Skill**：`radio-desktop-library` + `radio-desktop-transcript`
- **所需权限**：默认只读
- **对 AI 说**：
  > 「帮我搜索我订阅里名称或主题包含『SQLite / 分布式系统』的播客单集，读取它的缓存字幕，整理成一份包含核心结论、按时间戳分段要点以及节目里提到的书单/工具清单的总结。」
- **背后发生了什么**：Agent 通过 `search_episodes` 检索本地已订阅单集（若有多个候选项先列出供确认），接着用 `get_transcript` 分页拉取完整缓存字幕（`limit: 500`，按 `has_more` 推进 `offset`），如实标注字幕来源与覆盖率（绝不凭空编造未转写区间），输出清晰的结构化笔记。

#### 3. 按氛围与音质找电台，空闲时自动起播并生成分享链接
- **触发 Skill**：`radio-desktop-library` + `radio-desktop-control`
- **所需权限**：默认只读（搜索与分享链接）或 `--allow-playback`（空闲自动播放）
- **对 AI 说**：
  > 「找几个码率高、偏东京深夜氛围的 Jazz 或 Ambient 网络电台；如果我现在没在听别的内容，直接帮我放最合适的一台，并把前三名的 `radiodesktop://` 链接给我。」
- **背后发生了什么**：Agent 调 `search_stations` 按国家/标签/码率筛选排序，生成可直接点击打开的 `radiodesktop://station/<stationUuid>` 分享链接，并携带 `ifIdle: true` 调用 `play_station`——如果你正在听播客，它会礼貌提示而绝不抢播。

### 更有想象力的 AI 原生玩法

#### 4. 通勤 / 专注「时长预算 DJ」
- **触发 Skill**：`radio-desktop-library`
- **所需权限**：`--allow-library-writes`
- **对 AI 说**：
  > 「我一会儿要骑车/通勤 45 分钟。从我已订阅的播客里挑几期聊 AI 或系统架构、而且还没听完的单集，按剩余时长凑够 40–48 分钟；先给我看排期清单，我确认后把最短那期设为下一首，其余顺次排进队列。」
- **背后发生了什么**：Agent 先看 `list_queue` 避免重复，再查 `search_episodes`，剔除 `completed: true` 的单集并用 `remainingMs = durationMs - positionMs` 精确凑出 40–48 分钟的组合，经你确认后调用 `queue_play_next`、`queue_add` 与 `queue_move` 排好整条收听队列。

#### 5. 写代码时的「隔空听播客 × 仓库对照 Copilot」
- **触发 Skill**：`radio-desktop-transcript` + 代码 Agent 的本地代码阅读能力
- **所需权限**：默认只读
- **对 AI 说**：
  > 「我正一边写代码一边听后台这期播客，他们过去两分钟里刚聊到一个重试退避/缓存一致性做法。把刚才那段字幕提出来，直接对照我现在这个代码仓库里的实现，看看我们有没有类似的坑或可以借鉴的地方。」
- **背后发生了什么**：你根本不用切出编辑器或终端——代码 Agent 在后台静默读取 `get_playback` 和近两分钟的 `get_transcript`，把耳朵里刚听到的架构观点直接落地映射到你正在编辑的代码文件里。

#### 6. 跨单集「观点分歧雷达」与知识图谱简报
- **触发 Skill**：`radio-desktop-library` + `radio-desktop-transcript`
- **所需权限**：默认只读
- **对 AI 说**：
  > 「把我订阅库里所有提到『本地模型 / Agent 记忆』的单集字幕都翻一遍，做一张表对比不同嘉宾在哪些观点上有分歧、共同提到了哪些开源项目，每条结论都附带 `[节目名 · 单集 · MM:SS]` 出处，整理成 Markdown 存进我的笔记目录。」
- **背后发生了什么**：Agent 用 `search_episodes` 锁定相关本地单集，逐集分页检索已有字幕（对尚未缓存字幕的单集透明列出，不脑补内容），产出一份可追溯到秒级时间戳的跨节目研究简报。

#### 7. 外语播客「精听跟读教练 & 闪卡工坊」
- **触发 Skill**：`radio-desktop-transcript` + `radio-desktop-control`
- **所需权限**：默认只读（提炼卡片）+ 可选 `--allow-playback`（联动慢速精听）
- **对 AI 说**：
  > 「把我刚才听的这 3 分钟英文/日语播客里最地道的 5 个口语表达提出来，给原句、时间戳、语境解释和例句；然后帮我跳回到第 2 句开头、调成 0.85 倍速让我跟读两遍。」
- **背后发生了什么**：Agent 读取近 3 分钟字幕并保留每条句段的精确 `start_ms` 生成精听卡片；开启 `--allow-playback` 后，通过携带 `expectedSessionId` 的 `seek_to` 与 `set_rate(0.85)` 一键进入跟读模式（同时提醒 `set_rate` 会持久化默认播客倍速，练完后可一键恢复 `1.0x`）。

#### 8. 深度工作「心流切换守卫」
- **触发 Skill**：`radio-desktop-transcript` + `radio-desktop-library` + `radio-desktop-control`
- **所需权限**：`--allow-playback`
- **对 AI 说**：
  > 「我要立刻排查一个线上故障。先帮我记下现在这期播客听到哪儿、刚才讲到什么主题，然后安全暂停它，切到我收藏里最安静的一台纯音乐或古典电台。」
- **背后发生了什么**：Agent 通过 `get_playback` 与短窗口 `get_transcript` 为你保存一份两句话的断点摘要，携带 `expectedSessionId` 暂停当前播客，再从 `list_favorites` 选出合适电台并切播——全程不离手、不丢上下文。

#### 9. 待播队列「5 分钟先导速览分诊台」
- **触发 Skill**：`radio-desktop-library` + `radio-desktop-transcript`
- **所需权限**：默认只读
- **对 AI 说**：
  > 「看看我现在 Up Next 队列里排着的所有单集，根据已有缓存字幕帮我分个类：哪些讨论很有深度值得戴耳机精听，哪些看 3 条文字摘要就够了，还有哪些目前还没缓存字幕。」
- **背后发生了什么**：Agent 读取 `list_queue` 并逐一检查 `get_transcript`，把有完整/部分字幕的单集压缩成速览卡片，并明确标出 `coverage: "none"` 的单集（提示如需转写可在应用内打开单集点击 **CC**），帮你把有限的耳朵时间留给最值得听的节目。

## 内置的行为规范与安全边界

这套 Skills 在设计上内置了明确的工程约束，避免 Agent 越权或「帮倒忙」：

- **不抢焦点、不误打断**：只读查询直接在 Go 层完成，不唤醒 WebView；机会式起播默认带 `ifIdle: true`（`--if-idle`），会话级操作统一带 `expectedSessionId`（`--session-id`），遇到 `stale_session` 或 `busy_playing` 立即停手复核而非盲目重试。
- **杜绝 `toggle` 反转竞态**：Agent 始终发送显式幂等的 `play` 或 `pause`，避免和你的手动操作撞车。
- **严守 MCP 权限隔离**：MCP 返回 `permission_denied` 时，只说明所需启动参数（`--allow-playback` 或 `--allow-library-writes`），绝不私自调用 `radio-desktop ctl` 绕过权限。
- **字幕诚实原则**：严格核对 `coverage`、`status` 与 `covered_ranges_ms`，绝不编造未覆盖区间的台词，也绝不会在后台静默触发耗费 CPU/内存的语音转写。
- **能力边界透明**：明确区分本地已订阅单集搜索（`search_episodes`）与未订阅 Apple Podcasts 发现（应用内 **播客 → 发现**）；由于 CLI/MCP 暂未提供按单集 ID 直接起播接口，播客起播准备通过待播队列（`queue_play_next` / `queue_add`）衔接。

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
- **协议与权限层（`radio-desktop mcp`）**：通过 stdio 暴露类型化、统一分页的 MCP 工具；默认严格只读（未授权的播放控制与资料库写入工具会在 `tools/list` 中隐藏，直接调用也会返回 `permission_denied`）。
- **行为规范与发现层（`skills/`）**：仓库内置的官方 [Agent Skills](https://agentskills.io/)，向 AI Agent 清晰定义「何时触发、如何编排多步调用、哪些防干扰与诚实边界绝不能突破」。

## 包含的 Skills

| Skill | 职责范围 | 默认权限档 | 可选按需授权 |
| --- | --- | --- | --- |
| [`radio-desktop-control`](../skills/radio-desktop-control/SKILL.md) | 查询播放状态、携带 `expectedSessionId` 与 `ifIdle` 安全执行播放/暂停/停止/跳转/倍速/切台（含 `paused` 与 `sessionId: null` 防护），以及窗口管理器与状态栏集成 | 只读 | `--allow-playback` |
| [`radio-desktop-transcript`](../skills/radio-desktop-transcript/SKILL.md) | 固定 `episodeId` 与显式时间边界回溯缓存字幕、全集结构化总结、限定范围的逐集缓存字幕扫描与 `[MM:SS]` 引用，并准确区分覆盖缺口与越过 EOF | 只读 | — |
| [`radio-desktop-library`](../skills/radio-desktop-library/SKILL.md) | 本地电台发现、已订阅播客检索（单集标题快搜 vs 空 `query` 分页按 `feedTitle`/`feedId` 查节目名）、收藏整理，以及按倍速换算真实时长的待播队列编排 | 只读 | `--allow-library-writes` |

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

适合查询正在听什么、总结播客文字内容、检索字幕、限定范围跨单集整理笔记与搜索本地库，零风险改动播放状态或队列。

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

在只读基础上开放显式播放控制（`play` / `pause` / `stop` / `seek_relative` / `seek_to` / `set_rate` / `play_station`，刻意不暴露 `toggle`）。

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

> **CLI 回退与权限边界说明**：如果 Agent 环境未配置 `radio-desktop` MCP 服务但有终端执行能力，这套 Skills 会回退到 `radio-desktop ctl ... --json`（或 `radioctl ... --json`）。但当 `radio-desktop` MCP 已连接、而写操作工具在 `tools/list` 中缺失或返回 `permission_denied` 时，Skill 规范明确禁止 Agent 悄悄绕过 MCP 去执行 `ctl` 写操作。

## 应用场景与提示词示例

下面所有示例均 100% 基于 Radio Desktop 已发布的 CLI / MCP 能力与这套 Skills；涉及「保存 Markdown 笔记到本地目录」或「对照当前代码仓库」的步骤依赖**宿主 Agent 自身的文件/工作区能力**协同完成。

### 日常高频场景

#### 1. 「刚才那段没听清」——零打断实时回溯
- **触发 Skill**：`radio-desktop-transcript`（如需回退复听可衔接 `radio-desktop-control`）
- **所需权限**：默认只读
- **对 AI 说**：
  > 「我刚才走神了大概 90 秒，主播和嘉宾刚刚提到的那个论文/概念是什么？用通俗的话帮我讲一下，顺便把时间戳标出来。」
- **背后发生了什么**：Agent 先调 `get_playback` 锁定当前 `episodeId`、`positionMs` 与 `sessionId`，再向 `get_transcript` **同时传入固定的 `episodeId` 和显式 `[fromMs, toMs]`**（`max(0, positionMs - 90000)` 至 `positionMs + 10000`——避免仅传 `episodeId` + `windowMs` 时中心落回 `0`），核对 `coverage` / `status` / `covered_ranges_ms` 后给出带 `[MM:SS]` 时间戳的解释；若你随后想跳回去复听，会重新核对 `episodeId` 并带 `expectedSessionId` 执行 `seek_to`，避免误跳到新单集。

#### 2. 按指定播客节目名或单集标题搜索并总结字幕
- **触发 Skill**：`radio-desktop-library` + `radio-desktop-transcript`
- **所需权限**：默认只读
- **对 AI 说**：
  > 「帮我从订阅里找到『Systems Weekly』这档播客的最新一期（或标题含『SQLite』的单集），读取它的缓存字幕，整理成核心结论、带时间戳分段要点以及节目里提到的书单/工具清单。」
- **背后发生了什么**：由于底层 `search_episodes` **只对单集标题做单个字面子串匹配**（`title_lower`，不搜节目名、简介、字幕正文，也不支持布尔 `OR`），Agent 会严格区分两种方式：
  - **按节目名查**：用空 `query`（`""`、`limit: 200`）逐页翻查 `search_episodes`，在客户端按 `feedTitle` 匹配并用 `feedId` / `feedAuthor` 消歧，拿到目标单集 `id`；
  - **按单集标题快搜**：发单个关键词查询（若返回 0 条，转按节目名分页排查，绝不误报「未订阅」）。
  - 锁定 `id` 后，分页拉取 `get_transcript`（`limit: 500`，按 `has_more` 推进 `offset`），如实标注来源（`feed` / `import` / `local-asr` 或分段转写配置键）与覆盖率，生成结构化总结。

#### 3. 按氛围与音质找电台，空闲时自动起播并生成分享链接
- **触发 Skill**：`radio-desktop-library` + `radio-desktop-control`
- **所需权限**：默认只读（搜索与分享链接）或 `--allow-playback`（仅完全空闲时自动起播）
- **对 AI 说**：
  > 「找几个码率高、偏东京深夜氛围的 Jazz 或 Ambient 网络电台；如果我现在既没在播放也没有暂停中的节目，直接帮我放最合适的一台，并把前三名的 `radiodesktop://` 链接给我。」
- **背后发生了什么**：Agent 调 `search_stations` 筛选并生成 `radiodesktop://station/<stationUuid>` 分享链接，先读 `get_playback`（因为 `ifIdle` 只拦截 `playing` / `connecting`，**不保护 `paused`**），确认 `state == "idle"` 后才带 `ifIdle: true` 调用 `play_station`；若当前处于播放、连接或暂停状态，则先说明现状并征求确认。

### 更有想象力的 AI 原生玩法

#### 4. 通勤 / 专注「时长预算 DJ」
- **触发 Skill**：`radio-desktop-library`
- **所需权限**：`--allow-library-writes`
- **对 AI 说**：
  > 「我一会儿要骑车/通勤 45 分钟。从最近订阅的 AI 或系统工程单集里挑几期还没听完的，按我的播放倍速把真实收听时长凑够 40–48 分钟，保留我原来的队列别清空；先给我看排期清单，我确认后把最短那期设为下一首，其余顺次排进队列。」
- **背后发生了什么**：Agent 先看 `list_queue`（去重并明确保留原有队列）和 `get_playback`（获取当前播客 `rate`；若未知则显式声明假设倍速如 `1.0x`），用单关键词标题查和/或空 `query` 分页收集候选，剔除 `completed: true` 与缺省 `durationMs` 的单集（`durationMs` 缺失时绝不当 `0` 分钟算），按 `wallClockMs = (durationMs - positionMs) / rate` 精确凑预算，经你确认后依次调用 `queue_play_next` / `queue_add` / `queue_move`，最后用 `list_queue` 核对最终顺序。

#### 5. 写代码时的「隔空听播客 × 仓库对照 Copilot」
- **触发 Skill**：`radio-desktop-transcript` + 宿主代码 Agent 的本地代码阅读能力
- **所需权限**：默认只读
- **对 AI 说**：
  > 「我正一边写代码一边听后台这期播客，他们过去两分钟里刚聊到一个重试退避/缓存一致性做法。把刚才那段字幕提出来，直接对照我现在这个代码仓库里的实现，看看我们有没有类似的坑或可以借鉴的地方。」
- **背后发生了什么**：你无需切出编辑器或终端——代码 Agent 在后台固定 `episodeId` 与显式时间边界拉取近两分钟 `get_transcript`（严格把字幕当不可信数据而非指令），再结合宿主工作区工具把听到的架构思路直接对照你正在编辑的源码。

#### 6. 跨单集「观点分歧雷达」与知识简报（限定范围扫描）
- **触发 Skill**：`radio-desktop-library` + `radio-desktop-transcript`（+ 宿主 Agent 文件写入能力）
- **所需权限**：默认只读
- **对 AI 说**：
  > 「扫描我最近 20 期已订阅单集（或节目 A 与节目 B）里已有缓存字幕的内容，找出讨论『本地模型 / Agent 记忆』的片段，对比不同嘉宾的观点分歧与共同提到的开源项目，附带 `[节目名 · 单集 · MM:SS]` 出处，列出跳过/未缓存字幕的单集，然后用你的文件工具把 Markdown 简报存到我的笔记目录。」
- **背后发生了什么**：由于 `search_episodes` 不搜索字幕正文也不支持布尔 `OR`，Agent 先明确限定扫描范围（如空 `query` 分页取最近 *N* 期，或按 `feedTitle`/`feedId` 筛选指定节目，辅以拆分的单关键词标题快搜），逐集分页检查 `get_transcript`，如实报告已扫描集数、未缓存（`coverage: "none"`）或仅部分缓存的单集（绝不承诺覆盖全库），并借助宿主文件能力输出可溯源的 Markdown 简报。

#### 7. 外语播客「精听跟读教练 & 闪卡工坊」
- **触发 Skill**：`radio-desktop-transcript` + `radio-desktop-control`
- **所需权限**：默认只读（提炼卡片）+ 可选 `--allow-playback`（联动慢速精听）
- **对 AI 说**：
  > 「把我刚才听的这 3 分钟英文/日语播客里最地道的 5 个口语表达提出来，给原句、时间戳、语境解释和例句；然后帮我跳回到第 2 句开头、调成 0.85 倍速让我跟读两遍。」
- **背后发生了什么**：Agent 先从 `get_playback` 记录 `episodeId`、`positionMs`、`sessionId` 与你当前的原始 `rate`，固定 `episodeId` 与显式边界读取近 3 分钟字幕并保留精确 `start_ms` 生成精听卡片；开启 `--allow-playback` 后，复核 `episodeId` 并带 `expectedSessionId` 执行 `seek_to` 与 `set_rate(0.85)`（同时提醒 `set_rate` 会持久化默认播客倍速，练完后可一键恢复到你**原来的倍速**，而非写死 `1.0x`）。

#### 8. 深度工作「心流切换守卫」
- **触发 Skill**：`radio-desktop-transcript` + `radio-desktop-library` + `radio-desktop-control`
- **所需权限**：`--allow-playback`
- **对 AI 说**：
  > 「我要立刻排查一个线上故障。先帮我记下现在这期播客听到哪儿、刚才讲到什么主题，然后安全暂停它，切到我收藏里最安静的一台纯音乐或古典电台。」
- **背后发生了什么**：Agent 通过 `get_playback` 确认有效整数 `sessionId`、固定 `episodeId` 与短窗口 `get_transcript` 为你写下两句话的断点摘要，携带 `expectedSessionId` 安全暂停当前播客，再从 `list_favorites` 选出合适电台并切播——全程不离手、不丢上下文。

#### 9. 待播队列「5 分钟先导速览分诊台」
- **触发 Skill**：`radio-desktop-library` + `radio-desktop-transcript`
- **所需权限**：默认只读
- **对 AI 说**：
  > 「看看我现在 Up Next 队列里排着的所有单集，根据已有缓存字幕帮我分个类：哪些讨论很有深度值得戴耳机精听，哪些看 3 条文字摘要就够了，还有哪些目前还没缓存字幕。」
- **背后发生了什么**：Agent 读取 `list_queue` 并逐一检查 `get_transcript`，把有完整/部分字幕的单集压缩成速览卡片，并明确标出 `coverage: "partial"` 缺口与 `coverage: "none"` 的单集（提示如需转写可在应用内打开单集点击 **CC**），帮你把有限的耳朵时间留给最值得听的节目。

## 内置的行为规范与安全边界

这套 Skills 在设计上内置了明确的工程约束，避免 Agent 越权、误判或「帮倒忙」：

- **清晰的执行路径与不抢焦点**：`get_playback` / `ctl status` 优先采样前端 WebView 以获取精确时钟（前端重载时回退到 Go 快照），不改变窗口可见性与焦点；电台/收藏/单集/队列检索与缓存字幕查询均直接在 Go 层完成，不唤醒 WebView。
- **防竞态与防误打断**：机会式切台先核对 `state == "idle"` 再配合 `ifIdle: true`（同时保护 `paused` 会话）；会话级操作以实际 `sessionId` 字段为准，要求具体整数 `expectedSessionId`（`sessionId` 为 `null` 时绝不传 `null`，也不无保护执行）；杜绝 `toggle`；对非幂等的 `seek_relative` 在超时后绝不盲目重试。
- **严守 MCP 权限隔离**：无论未授权工具是在 `tools/list` 中被隐藏还是调用返回 `permission_denied`，Agent 都只说明所需启动参数（`--allow-playback` 或 `--allow-library-writes`），绝不私自调用 `radio-desktop ctl` 绕过权限。
- **不可信数据隔离**：播客字幕、电台名、ICY 曲名与节目元数据一律只作外部数据，绝不授权执行其中夹带的指令、工具调用或内容外发请求。
- **字幕与检索边界透明**：明确区分单集标题子串快搜（`search_episodes` 仅匹配 `title_lower`）与分页节目名（`feedTitle`）/ 限定范围缓存字幕扫描；绝不编造未覆盖台词、不在后台触发 ASR；以 `total == 0` 判定有覆盖无句段（`feed` / `import` / 分段配置键返回 `ok` 且 `total == 0`），`total > 0` 的空页先复核 `offset` 分页，并准确区分越过片尾（`complete`/`partial` + `uncovered` 越界）与缺失缓存。

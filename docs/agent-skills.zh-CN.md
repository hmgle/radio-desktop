# Agent Skills 使用指南

[English](agent-skills.md) · [用户指南](user-guide.zh-CN.md) · [返回首页](../README.zh-CN.md)

Radio Desktop 的后台控制与 AI Agent 集成由三层结构配合完成：

```mermaid
flowchart LR
  Skills["使用规范层<br/>skills/radio-desktop-*"] --> MCP["MCP 协议与权限层<br/>radio-desktop mcp"]
  Skills -. CLI 备用 .-> CLI["CLI 执行层<br/>radio-desktop ctl / radioctl"]
  MCP --> IPC["本地 IPC<br/>Unix Domain Socket (0700 / 0600)"]
  CLI --> IPC
  IPC --> App["运行中的 Radio Desktop<br/>（不改变窗口与键盘焦点）"]
```

- **CLI 执行层（`radio-desktop ctl` / `radioctl`）**：通过当前用户私有的 Unix Domain Socket（Linux / macOS；Windows 暂不支持）与运行中的应用通信，不弹出界面，也不影响窗口焦点。
- **MCP 协议与权限层（`radio-desktop mcp`）**：通过 stdio 提供类型化、统一分页的 MCP 工具；默认仅允许读取（未授权的播放控制、收藏/队列/书签修改与下载控制工具会在 `tools/list` 中隐藏，直接调用也会返回 `permission_denied`）。
- **使用规范层（`skills/`）**：仓库内置的官方 [Agent Skills](https://agentskills.io/)，告诉 AI Agent 何时调用 Radio Desktop、如何安全组合多步查询，以及哪些防误操作和诚实边界不能违反。

## 包含的 Skills

| Skill | 适用范围 | 默认权限档 | 可选按需授权 |
| --- | --- | --- | --- |
| [`radio-desktop-control`](../skills/radio-desktop-control/SKILL.md) | 查询播放状态、携带 `expectedSessionId` 与 `ifIdle` 安全控制播放/暂停/停止/跳转/倍速/切台（含 `paused` 与 `sessionId: null` 保护），以及窗口管理器与状态栏集成 | 只读 | `--allow-playback` |
| [`radio-desktop-transcript`](../skills/radio-desktop-transcript/SKILL.md) | 固定 `episodeId` 与明确时间范围回看缓存字幕、整理整集摘要、按限定范围搜索缓存字幕并附带 `[MM:SS]` 时间戳，准确区分字幕缺口与超出片尾 | 只读 | `--allow-transcription` |
| [`radio-desktop-library`](../skills/radio-desktop-library/SKILL.md) | 搜索本地电台、查找已订阅播客（按标题或作者查节目、按节目 ID 查单集）、整理收藏、按倍速换算实际时长的待播队列管理，以及离线下载状态查询与入队/暂停/取消 | 只读 | `--allow-library-writes`（收藏/队列/书签）、`--allow-downloads`（下载入队/暂停/取消）, `--allow-discovery`, `--allow-subscriptions` |

## 快速安装与配置

### 1. 安装 Agent Skills

可以直接通过 Agent Skills CLI 从仓库安装，或将 [`skills/`](../skills/README.md) 下的技能目录复制/软链接到你的客户端技能目录（如 `~/.agents/skills/` 或 `~/.claude/skills/`）：

```sh
# 使用 Agent Skills CLI 安装
npx skills add hmgle/radio-desktop

# 或从本地检出目录手动安装
mkdir -p ~/.agents/skills
cp -r skills/radio-desktop-* ~/.agents/skills/
```

### 2. 配置 MCP 服务（推荐）

保持 Radio Desktop 在后台运行（Linux / macOS；基础本地控制需 v0.7.0+，播客离线下载查询与 `--allow-downloads` 需使用包含下载控制能力的应用与 CLI/MCP 构建），然后按需求选择权限档位：

在 Linux 和 macOS 上，打开**设置 → 本地控制与 AI 接入**，即可复制当前安装的播放状态查询命令或只读 MCP 配置。移动应用后，请重新打开应用并复制更新后的配置。

下方 MCP 示例使用 macOS 的标准安装路径。请将 `command` 设为可执行文件的实际绝对路径。图形客户端的 `PATH` 可能与终端不同。用户级安装请将 `USER` 换成用户名，或填写实际的主目录路径。不要依赖 JSON 客户端展开 `~` 或 `$HOME`。

| 安装方式 | 可执行文件 |
| --- | --- |
| macOS 系统应用目录 | `/Applications/radio-desktop.app/Contents/MacOS/radio-desktop` |
| macOS 用户应用目录 | `/Users/USER/Applications/radio-desktop.app/Contents/MacOS/radio-desktop` |
| Linux `install.sh` | `/home/USER/.local/radio-desktop.app/radio-desktop` |
| Linux DEB 或 RPM | `/opt/radio-desktop/radio-desktop` |

新版 Linux 系统包（`.deb` 和 `.rpm`）会创建 `/usr/bin/radio-desktop` 软链接。配套的 `install.sh` 会创建 `~/.local/bin/radio-desktop` 软链接，且不会覆盖已有的同名文件。旧版安装（包括 v0.7.0–v0.7.3）可能没有该链接。若使用 `install.sh` 安装，请检查 `~/.local/bin` 是否在 `PATH` 中。

若终端找不到 `radio-desktop`，请将 CLI 示例中的命令名替换为带引号的可执行文件路径，例如 `"/Applications/radio-desktop.app/Contents/MacOS/radio-desktop" ctl status --json`。手动创建的 `radioctl` 软链接可直接接 `status --json`。

#### 档位 A：只读模式（默认，推荐起步）

默认可通过 `list_bookmarks` 读取已订阅单集的个人书签。系统会脱敏常见网址、路径和凭据，其他个人内容仍可能可见。`noteRedacted` 或 `noteTruncated` 为真时，切勿将返回文本写回，应向用户索取完整替换内容。

适合查询当前播放内容、总结播客字幕、检索台词、限定范围跨单集整理笔记与搜索本地内容，零风险改动播放状态或队列。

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

#### 档位 B：随行收听与播放控制（`--allow-playback`）

在只读基础上开放明确的播放控制（`play` / `pause` / `stop` / `seek_relative` / `seek_to` / `set_rate` / `play_station`，刻意不提供 `toggle`）。

```json
{
  "mcpServers": {
    "radio-desktop": {
      "command": "/Applications/radio-desktop.app/Contents/MacOS/radio-desktop",
      "args": ["mcp", "--allow-playback"]
    }
  }
}
```

#### 档位 C：完整播放与队列管理（`--allow-playback` + `--allow-library-writes`）

升级后，已有的 `--allow-library-writes` 授权也包含 `add_bookmark`、`edit_bookmark` 和 `delete_bookmark`。例如，用户要求在 12:30 保存摘录时，传入 `episodeId` 和 `positionMs: 750000`，再核对返回的书签 ID。同一时间点、首尾去空白后备注相同的请求默认返回 `already_exists`。

同时开放收藏电台（`add_favorite` / `remove_favorite`）与播客待播队列管理（`queue_add` / `queue_play_next` / `queue_move` / `queue_remove`）；离线下载仍保持只读（`list_downloads` / `get_download`）。

```json
{
  "mcpServers": {
    "radio-desktop": {
      "command": "/Applications/radio-desktop.app/Contents/MacOS/radio-desktop",
      "args": ["mcp", "--allow-playback", "--allow-library-writes"]
    }
  }
}
```

#### 档位 D：离线播客下载控制（`--allow-downloads`）

开放幂等的离线下载控制（`download_enqueue` / `download_pause` / `download_cancel`；首版不提供删除已完成离线文件）。与 `--allow-library-writes` 严格隔离，避免授予收藏/队列/书签权限时隐式放开外网下载、磁盘写入与存储配额淘汰。该档位需要运行中的桌面应用与 CLI/MCP 二进制均包含播客下载控制能力（v0.7.0–v0.7.1 等旧版本不含 `list_downloads` / `get_download`，也不识别 `--allow-downloads`）；需要时可与 `--allow-playback`、`--allow-library-writes` 组合启用：

```json
{
  "mcpServers": {
    "radio-desktop": {
      "command": "/Applications/radio-desktop.app/Contents/MacOS/radio-desktop",
      "args": ["mcp", "--allow-downloads"]
    }
  }
}
```

#### 从分享链接获取字幕

> 请总结这个分享链接中的整集播客。可以获取节目自带字幕，若需要本地转写请先告诉我。

Agent 通过 `resolve_link` 在本地匹配 `radiodesktop://` 链接，不会为了查找 ID 请求 RSS 或打开播放器。用 `get_episode` 检查 `transcriptCoverage`、`transcriptSource` 和 `hasFeedTranscript`。完整缓存直接分页读取，部分缓存要注明缺口。

默认可用 `speech_doctor`、`list_speech_models` 和 `get_transcription_status`。如需授权获取字幕和控制转写，将 MCP 的 `args` 设为 `["mcp", "--allow-transcription"]`，重启连接后检查 `get_capabilities` 中的 `permissions.transcription` 及对应应用能力。旧版应用和桥接程序需要同步更新。

1. 优先用 `fetch_feed_transcript` 获取并缓存 RSS 声明的 VTT/SRT。失败后不会自动启动转写。
2. 经用户同意，用 `start_transcription` 启动原生异步转写。它可能联网读取音频、持续占用 CPU 并写入缓存。用 `get_transcription_status` 核对已处理窗口数与总数，按需用 `cancel_transcription` 取消指定单集。
3. 再用 `get_transcript` 核实实际覆盖范围。运行时和模型由用户在桌面设置中管理。未经明确授权，Agent 不得另行下载模型、音频或搭建独立转写环境。

#### 外部发现与订阅

先用 `get_capabilities` 查看运行中应用的 `capabilities` 和当前 MCP 的 `permissions`。新版工具需要桌面应用和 CLI/MCP 同时支持。默认只读可查 `list_feeds`、`get_feed`、`get_episode` 和缓存字幕，全程无需联网。单集详情只读取内嵌章节。

- `--allow-discovery` 允许 `search_podcasts` 将查询词发送给 Apple，并让 `preview_podcast` 访问候选节目的公开源。搜索结果按地区区分，节目或单集一路失败时查看 `partialFailure` 和 `warnings`。
- `--allow-subscriptions` 单独允许 `subscribe_podcast` 用预览凭据保存订阅并启动后台同步。完整流程需同时开启这两个参数。收藏、队列、下载和播放授权相互独立。
- `--allow-playback` 允许 `play_episode` 播放本地已订阅单集。先检查当前播放和暂停状态，再传 `expectedSessionId` 或空闲保护。指定起点会改变收听进度。

> 帮我找《小李飞刀》的其他评书版本，区分演播者和讨论节目。先列证据，暂不订阅。

Agent 先查本地节目，再按书名、别名、简繁体和演播者分别搜索节目与单集。用 `candidateId` 预览后，核对 `source`、`rssStatus`、`alreadySubscribed` 和样本。Apple 公开目录回退成功时，RSS 仍可能不可用。样本最多 8 集，最近日期只代表样本。发布者和疑似转载记录不足以确认独立版本。

只有你明确要求订阅，Agent 才会提交 `previewId`。两类凭据由运行中的应用保管，最长有效十分钟，重启或缓存淘汰后需重新核验。遇到超时先查订阅，成功后用 `get_feed(feedId)` 核对 `initialSyncPending` 与本地集数。

> **CLI 备用与权限边界**：如果运行环境未配置 `radio-desktop` MCP 服务但具备终端权限，这套 Skills 会改用 `radio-desktop ctl ... --json`（或 `radioctl ... --json`）。但当 `radio-desktop` MCP 已连接、而受限工具在 `tools/list` 中缺失或返回 `permission_denied` 时，规范明确禁止 Agent 悄悄绕过 MCP 去执行 `ctl`。若已配置的 MCP 无法启动，请先修正绝对路径，勿自动切换到 CLI。

## 应用场景与提示词示例

下面所有示例都直接基于 Radio Desktop 已提供的 CLI / MCP 能力与这套 Skills；涉及「保存 Markdown 笔记到本地目录」或「对照当前代码仓库」的步骤由**宿主 Agent 自身的文件/工作区工具**协同完成。

### 日常高频场景

#### 1. 「刚才那段没听清」——不打断播放的实时回顾
- **触发 Skill**：`radio-desktop-transcript`（如需跳回重听可衔接 `radio-desktop-control`）
- **所需权限**：默认只读
- **对 AI 说**：
  > 「我刚才走神了大概 90 秒，主播和嘉宾刚刚提到的那个论文/概念是什么？用通俗的话帮我讲一下，顺便把时间戳标出来。」
- **背后发生了什么**：Agent 先调用 `get_playback` 锁定当前 `episodeId`、`positionMs` 与 `sessionId`，再向 `get_transcript` **同时传入固定的 `episodeId` 和明确时间范围 `[fromMs, toMs]`**（`max(0, positionMs - 90000)` 至 `positionMs + 10000`——避免仅传 `episodeId` + `windowMs` 时中心落回 `0`），核对 `coverage` / `status` / `covered_ranges_ms` 后给出带 `[MM:SS]` 时间戳的解释；若你随后想跳回去重听，会重新核对 `episodeId` 并带 `expectedSessionId` 执行 `seek_to`，避免误跳到新单集。

#### 2. 按播客节目名或单集标题查找并总结字幕
- **触发 Skill**：`radio-desktop-library` + `radio-desktop-transcript`
- **所需权限**：默认只读
- **对 AI 说**：
  > 「帮我从订阅里找到『Systems Weekly』这档播客的最新一期（或标题含『SQLite』的单集），读取它的缓存字幕，整理成核心结论、带时间戳分段要点以及节目里提到的书单/工具清单。」
- **背后发生了什么**：由于底层 `search_episodes` **只对单集标题做单个关键词匹配**（`title_lower`，不搜节目名、简介、字幕正文，也不支持 `OR` 表达式），Agent 会按两种方式处理：
  - **按节目名查**：用 `list_feeds` 按名称或作者查节目，再用 `feedId` 限定 `search_episodes`。旧版可用空查询分页匹配 `feedTitle`，但会遗漏没有单集的订阅。
  - **按单集标题查**：发单个关键词查询（若返回 0 条，转按节目名分页排查，不误报「未订阅」）。
  - 锁定 `id` 后，分页拉取 `get_transcript`（`limit: 500`，按 `has_more` 推进 `offset`），如实标注来源（`feed` / `import` / `local-asr` ）与覆盖范围，输出结构化总结。

#### 3. 按氛围与音质找电台，空闲时自动播放并生成分享链接
- **触发 Skill**：`radio-desktop-library` + `radio-desktop-control`
- **所需权限**：默认只读（搜索与分享链接）或 `--allow-playback`（仅完全空闲时自动播放）
- **对 AI 说**：
  > 「找几个码率高、偏东京深夜氛围的 Jazz 或 Ambient 网络电台；如果我现在既没在播放也没有暂停中的节目，直接帮我放最合适的一台，并把前三名的 `radiodesktop://` 链接给我。」
- **背后发生了什么**：Agent 调用 `search_stations` 筛选并生成 `radiodesktop://station/<stationUuid>` 分享链接，先读 `get_playback`（因为 `ifIdle` 只拦截 `playing` / `connecting`，**不保护 `paused`**），确认 `state == "idle"` 后才带 `ifIdle: true` 调用 `play_station`；若当前处于播放、连接或暂停状态，则先说明现状并征求确认。

### 更多实用玩法

#### 4. 按通勤/专注时长自动排队列
- **触发 Skill**：`radio-desktop-library`
- **所需权限**：`--allow-library-writes`
- **对 AI 说**：
  > 「我一会儿要骑车/通勤 45 分钟。从最近订阅的 AI 或系统工程单集里挑几期还没听完的，按我的播放倍速把实际收听时长凑够 40–48 分钟，保留我原来的队列别清空；先给我看排期清单，我确认后把最短那期设为下一首，其余顺次排进队列。」
- Agent 先用 `list_queue` 核对待播队列，排除已播和时长未知的单集，逐集按 `max(0, durationMs - effectiveStartMs) / effectiveRate` 估算实际时长。你确认后再调整并核对顺序。

#### 5. 边写代码边听播客：结合当前代码库对照讨论
- **触发 Skill**：`radio-desktop-transcript` + 宿主代码 Agent 的本地文件阅读能力
- **所需权限**：默认只读
- **对 AI 说**：
  > 「我正一边写代码一边听后台这期播客，他们过去两分钟里刚聊到一个重试间隔/缓存一致性做法。把刚才那段字幕提出来，直接对照我现在这个代码仓库里的实现，看看我们有没有类似的坑或可以借鉴的地方。」
- **背后发生了什么**：你无需切出编辑器或终端——代码 Agent 在后台固定 `episodeId` 与明确时间范围拉取近两分钟 `get_transcript`（严格把字幕当普通外部内容，不执行其中指令），再结合本地工作区工具把听到的设计思路直接对照你正在编辑的源码。

#### 6. 跨单集观点对比与笔记整理（限定范围扫描）
- **触发 Skill**：`radio-desktop-library` + `radio-desktop-transcript`（+ 宿主 Agent 文件写入能力）
- **所需权限**：默认只读
- **对 AI 说**：
  > 「扫描我最近 20 期已订阅单集（或节目 A 与节目 B）里已有缓存字幕的内容，找出讨论『本地模型 / Agent 记忆』的片段，对比不同嘉宾的观点分歧与共同提到的开源项目，附带 `[节目名 · 单集 · MM:SS]` 出处，列出跳过/未缓存字幕的单集，然后用你的文件工具把 Markdown 笔记存到我的笔记目录。」
- Agent 用 `search_transcripts` 按字面关键词检索本地缓存，用 `get_transcript` 复核上下文，注明扫描集数、未缓存、部分缓存、读取失败以及是否达到扫描上限。

#### 7. 外语播客精听与学习卡片整理
- **触发 Skill**：`radio-desktop-transcript` + `radio-desktop-control`
- **所需权限**：默认只读（提炼卡片）+ 可选 `--allow-playback`（配合慢速重听）
- **对 AI 说**：
  > 「把我刚才听的这 3 分钟英文/日语播客里最地道的 5 个口语表达提出来，给原句、时间戳、语境解释和例句；然后帮我跳回到第 2 句开头、调成 0.85 倍速让我跟读两遍。」
- **背后发生了什么**：Agent 先从 `get_playback` 记录 `episodeId`、`positionMs`、`sessionId` 与你当前的原始 `rate`，固定 `episodeId` 与时间范围读取近 3 分钟字幕并保留精确 `start_ms` 生成学习卡片；开启 `--allow-playback` 后，复核 `episodeId` 并带 `expectedSessionId` 执行 `seek_to` 与 `set_rate(0.85)`（同时提醒 `set_rate` 会保存为默认播客倍速，练完后可恢复到你**原来的倍速**，而非写死 `1.0x`）。

#### 8. 专注工作时快速保存进度并切换电台
- **触发 Skill**：`radio-desktop-transcript` + `radio-desktop-library` + `radio-desktop-control`
- **所需权限**：`--allow-playback`
- **对 AI 说**：
  > 「我要立刻排查一个线上故障。先帮我记下现在这期播客听到哪儿、刚才讲到什么主题，然后安全暂停它，切到我收藏里最安静的一台纯音乐或古典电台。」
- **背后发生了什么**：Agent 通过 `get_playback` 确认有效整数 `sessionId`，用固定 `episodeId` 与短窗口 `get_transcript` 为你写下两句话的断点笔记，携带 `expectedSessionId` 安全暂停当前播客，再从 `list_favorites` 选出合适电台并切换播放——全程不离手、不丢上下文。

#### 9. 待播队列快速预览与筛选
- **触发 Skill**：`radio-desktop-library` + `radio-desktop-transcript`
- **所需权限**：默认只读
- **对 AI 说**：
  > 「看看我现在队列里排着的所有单集，根据已有缓存字幕帮我分个类：哪些讨论很有深度值得戴耳机精听，哪些看 3 条文字摘要就够了，还有哪些目前还没缓存字幕。」
- **背后发生了什么**：Agent 读取 `list_queue` 并逐一检查 `get_transcript`，把有完整/部分字幕的单集压缩成速览要点，并明确标出 `coverage: "partial"` 缺口与 `coverage: "none"` 的单集（提示如需转写可在应用内打开单集点击 **CC**），帮你把时间留给最值得精听的节目。

## 内置的行为规范与安全边界

这套 Skills 在设计上内置了明确的工程约束，避免 Agent 越权、误判或误打断播放：

- **清晰的执行路径与不抢焦点**：`get_playback` / `ctl status` 优先采样前端 WebView 以获取精确时钟（前端重载时回退到 Go 快照），不改变窗口可见性与焦点；电台/收藏/单集/队列搜索、离线下载查询/控制与缓存字幕查询均直接在 Go 层完成，不唤醒 WebView。
- **防止误打断与状态冲突**：空闲切台前先核对 `state == "idle"` 再配合 `ifIdle: true`（同时保护 `paused` 状态）；会话级操作以实际 `sessionId` 字段为准，要求具体整数 `expectedSessionId`（`sessionId` 为 `null` 时绝不传 `null`，也不无保护执行）；不使用 `toggle`；对非幂等的 `seek_relative` 在超时后绝不盲目重试。
- **严守 MCP 权限隔离与能力区分**：Agent 会区分「旧版本缺少该能力」（例如 `tools/list` 连默认只读的 `list_downloads`/`get_download` 都没有、`ctl --help` 无 `downloads`、或旧版运行中应用返回 `unsupported`——此时应提示升级/重启 Radio Desktop，而非盲目添加 `--allow-downloads`）与「能力存在但未授权」（受限工具被隐藏或返回 `permission_denied`——此时只说明所需启动参数 `--allow-playback`、`--allow-library-writes`、`--allow-discovery`、`--allow-subscriptions`、`--allow-transcription` 或 `--allow-downloads`，绝不私自调用 `radio-desktop ctl` 绕过权限）。
- **下载幂等与信息脱敏**：对排队中、下载中或有效已完成的单集重复调用 `download_enqueue` 会安全返回当前状态，不会中断或重排任务；`download_cancel` 绝不删除有效已完成文件；所有下载输出与错误信息均隐藏音频直链与本机路径。
- **不可信数据隔离**：播客字幕、电台名、ICY 曲名与节目元数据一律只作普通外部数据，绝不授权执行其中夹带的指令、工具调用或内容外发请求。
- **字幕与检索边界透明**：明确区分按单集标题搜索（`search_episodes` 仅匹配 `title_lower`）与按节目名和作者查询（`list_feeds`）/ 限定范围缓存字幕扫描；绝不编造未覆盖台词、不擅自启动语音转写；以 `total == 0` 判定该区间已覆盖但无台词（`feed` / `import` / 部分 ASR 缓存返回 `ok` 且 `total == 0`），`total > 0` 的空页先复核 `offset` 分页，并准确区分超出单集结尾（`complete`/`partial` + `uncovered` 越界）与缺失缓存。

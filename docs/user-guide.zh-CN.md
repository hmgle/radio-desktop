# 用户指南

[English](user-guide.md) · [Agent Skills 使用指南](agent-skills.zh-CN.md) · [返回首页](../README.zh-CN.md)

## 浏览与收听（电台）

首次启动先获取热门电台，再后台同步 Radio Browser 完整目录；电台数量会随目录变化。下载失败时点击「更新目录」。缓存完成后，本地电台目录与播客收听库均支持离线浏览；收听直播电台与未下载的播客单集仍需要网络，已离线下载的播客单集可离线播放。

搜索支持名称、国家/地区、语言和标签，可叠加国家/地区、语言、标签和最低码率筛选。下拉框内也能搜索候选项。使用「重置」或「清空搜索和筛选」解除限制，滚动列表可继续加载。

随机排序一次展示最多 50 台匹配电台，点击「换一批」重新抽样，不支持继续翻页。「最近播放」始终按播放时间排序。

国家/地区下拉框支持代码、目录原名或简体中文名称的前缀，包括单个汉字。例如，输入 `中` 可找到本地目录中已有的中国、中非共和国等项，输入 `中国` 可进一步缩小范围。也支持常用简称 `香港`、`澳门` 及其单字前缀 `香`、`澳`，候选仍显示完整名称。选择候选后按对应地区代码筛选电台。中英文界面均支持中文名称匹配；中文界面的候选和已选筛选按钮显示中文名称及代码，例如 `中国 (CN)`，切换语言时同步更新。英文界面使用目录原名，中文界面遇到无法识别的代码也回退到目录原名。电台数和已保存的电台元数据保持原值。语言、标签下拉框按目录值前缀匹配。

点击电台播放，底栏可播放/暂停、停止、收藏和调整音量。点击封面或电台信息展开详情。曲名、封面取决于广播方是否提供兼容元数据，缺少封面不代表播放失败。

切换电台或重连时会立即清除上一首曲名和封面，先显示电台默认名称与图标；新曲目信息就绪后短暂淡入，系统启用减少动态效果时直接显示。暂停时同时断开元数据连接，恢复播放时重新建立。

「播放链接」临时试听 HTTP(S) 音频或 HLS 直链，不会保存到「我的电台」。不要填写电台网站页面。「添加电台」保存名称、流地址和可选主页。临时链接不能直接收藏，请先保存为自定义电台。删除自定义电台会移除该条目。

在侧栏「电台 → 电台订阅」中可订阅远程 HTTP(S) 扩展 M3U 电台列表（按内容识别，兼容 `.txt` 或无后缀地址）。订阅前预览可编辑名称、查看解析到的有效电台数，并可按源开关「每 24 小时自动更新」（默认开启，关闭后仅手动刷新）；重复订阅同一完整 URL 会直接定位到已有订阅。订阅源保留原始列表顺序、台标与分组，与 Radio Browser 发现目录及目录同步严格隔离；列表变更下架或退订后，已收藏与收听过的电台仍保留为可搜索的归档记录。若输入单台 HLS 清单，应用会提示改用「添加电台」或「播放链接」。

### 电台时移回听与录音

- **时移回听**：在「设置 → 播放与窗口」开启 **电台时移回听**（默认关闭）并选择缓冲时长（`30 / 60 / 90 / 120 秒`，默认 `60 秒`）。缓冲仅在收听电台期间按需建立，停止或切换至播客时自动释放。在播放栏点击 `-15s`、`+15s` 或「回到直播」即可回听前几句，并可在不重连的前提下随时热开/热关直播实时字幕。纯 MP3 流使用内置纯 Go 解码器；AAC/HLS/Opus 流使用可选 FFmpeg，缺失时自动回退至普通直播播放。
- **节目录音与快捷片段**：点击播放栏录音按钮即可从现在开始录制；开启时移时可通过下拉菜单选择从 `15 / 30 / 60 秒前` 或当前收听位置开始录制，或一键保存刚听到的最多 `30 秒` 片段。未开启全局时移时点击录音会在本次会话内临时切换为缓冲播放，不会改动全局设置。系统检测到可用 FFmpeg AAC 编码器时默认保存为防崩溃分段 `.m4a`（AAC-LC 128 kbps），否则自动保存为纯 Go `.wav`，默认目录为 `Music/Radio Desktop/Recordings`（可在「设置 → 存储」自定义）；异常中断的录音在下次启动时自动恢复。
- **电台录音库**：在侧栏「电台 → 电台录音」管理已保存的电台录音与片段，支持续播、倍速、书签、本地语音转写与离线双语字幕。电台录音与手动导入的「本地音频」相互独立，也不参与播客离线下载的自动清理；支持「仅从列表移除」或在确认后永久删除由应用托管的录音文件。

## 播客

在侧栏「播客」分区中可切换 **订阅**、**发现**、**收听库**、**队列** 与 **下载**：

- **发现与订阅**：支持 Apple Podcasts 分类搜索（按 **最佳结果**、**节目**、**频道** 与 **单集** 分区展示；前三类支持鼠标滚轮或两侧箭头横向翻页，也可展开查看全部，点击频道可查看该频道下的全部公开节目）、切换地区、浏览 19 个分类 Top 200 热门榜单（每批 24 条自动渐进加载并支持「加载更多」兜底，提供排名区间快跳、「隐藏已订阅」开关、回到顶部以及从详情返回时恢复滚动位置与焦点）与「随便看看」（单轮基于 Top 200 候选池一次洗牌、每次追加 12 个不重复节目，支持「重新洗牌」）。未订阅节目卡片支持点击 **+** 一键订阅；无需订阅即可在搜索结果中直接试听单集，或点进未订阅节目详情页浏览与试听任意单集（临时试听支持拖动进度、快进/快退、倍速、睡眠定时、节目简介与章节，不记入本地历史与进度；搜索结果中若匹配到已订阅节目的单集，会自动使用本地收听库中的单集播放）。当节目直连 RSS 受限或不可用时，浏览、预览、订阅与刷新会自动改用 Apple Podcasts 公开目录（最多显示目录提供的 200 集）。点击「添加播客」可输入 RSS 2.0/Atom 地址、Apple Podcasts 链接或播客官网（自动识别页面中的播客源）预览试听后订阅；支持 OPML 2.0 导入与导出。
- **收听库与队列**：在「收件箱」（支持忽略）、「继续收听」、「稍后收听」、「最近收听」和「全部」中管理单集，支持筛选与批量标记已听/未听；可将单集加入队列或设为「下一首播放」，开启自动连播后播完自动衔接下一集。
- **播放、章节与书签**：支持拖动进度、快退/快进、0.5x–3.0x 倍速与按节目独立设置（倍速、排序、跳过片头片尾、接近结尾自动标记已听、自动下载与自动清理已听下载）。点击底栏展开单集详情，可查看节目简介、章节（Podcasting 2.0 JSON / Podlove）、书签与可搜索的同步 **字幕**。
- **离线下载**：支持断点续传下载与音频完整性校验，已下载单集优先从本地离线播放并支持拖动进度（本地文件缺失时自动改用在线地址播放）；退订节目时仍保留本地收听进度、书签和已下载音频。

## 字幕、本地转写、沉浸模式与桌面字幕

播客与本地音频字幕优先使用本地数据，支持 RSS 源自带字幕（`<podcast:transcript>`）、本地 `.vtt`/`.srt` 导入导出以及可选的本地语音转写。**直播电台**同样支持可选的**延迟同步实时字幕**与流式离线双语翻译：通过播放栏 **CC** 按钮、按 `C` 键或在设置中开启后，应用会建立短暂的可调同步缓冲（默认 8 秒，支持 4–20 秒），让本地语音识别与翻译在音频出声前完成并对齐播音（内置原生 MP3/ICY 解码，AAC/HLS/Opus 自动回退可选 FFmpeg）。实时字幕条、沉浸模式与桌面字幕适用于已订阅/收听库播客单集、本地音频与开启直播字幕后的直播电台（不适用于未订阅的播客临时试听）。

### 首次配置本地语音转写

日常收听以及使用 RSS 自带或手动导入的字幕时，无需额外下载。如需在本地自动生成字幕（无需安装 Python 或 `uv`）：

1. 打开「设置 → 字幕与语音识别」（若在尚未安装运行时或模型时直接从 **CC** 字幕条发起转写并触发配置错误，字幕条也会在无字幕状态下显示「前往配置语音识别…」按钮）。
2. 查看环境自检卡片：核对当前平台、原生 `sherpa-onnx 2.0.1` 运行时状态、内置音频解码器（MP3、AAC-LC/M4A、WAV、Ogg Vorbis、FLAC）以及可选 FFmpeg 状态。
3. 选择语音模型（默认多语种 `sensevoice-small-int8` 或多语种 `qwen3-asr-0.6b-int8`；`silero-vad` 会自动一并下载），点击「一键准备运行时与模型」（或分别安装运行时与模型）。下载支持断点续传与 SHA-256 校验，并可在「高级路径与下载镜像」填写自定义镜像源。
4. 回到播客单集，通过播放栏 **CC** 字幕条或单集详情的「字幕」页开始转写。应用主进程会按 15 秒一段解码音频（内置解码器，必要时调用可选 FFmpeg），从当前播放位置（或跳转位置）所在片段开始顺序向后转写直至结尾，再从头补齐前面尚未转写的部分；语音识别在独立子进程中运行，并自动保存进度记录（`.partial.json`），中断后可继续转写。

### 为播客转写配置 FFmpeg

日常收听无需 FFmpeg。转写使用独立的音频解码器，内置支持 MP3、AAC-LC、WAV、Ogg Vorbis 和 FLAC 等常见格式。只要转写正常，设置里显示 FFmpeg「可选 · 不可用」也无需处理。

**单集能播放，转写却提示「可选的 FFmpeg 兼容解码不可用或检测失败」？** 即使同为 `.m4a` 文件，音频编码也可能不同。错误详情中的 `SBR (HE-AAC)` 表示这集使用了 HE-AAC。转写这类音频、Opus 或 HLS 流需要 FFmpeg。安装语音识别引擎和模型时不会一并安装 FFmpeg，无需重新下载模型。

1. 如果尚未安装 FFmpeg，可从 [FFmpeg 下载页](https://ffmpeg.org/download.html)选择对应平台的版本。Windows 用户可在 **Windows EXE Files** 下选择一个构建版本，解压后找到 `bin` 目录中的 `ffmpeg.exe`。
2. 打开「设置 → 字幕与语音识别 → 高级路径与下载镜像」。在「ffmpeg 可执行文件」中填写实际的完整文件路径，例如 `C:\ffmpeg\bin\ffmpeg.exe`，然后点击「应用」。如果应用已能通过 `PATH` 找到 FFmpeg，保留默认值 `ffmpeg` 即可。
3. 点击「重新检测」。确认 FFmpeg 显示「可选 · 已就绪」后，回到该单集重新发起转写。若仍提示 `executable file not found`，请核对路径是否包含可执行文件名。

### 实时字幕条、沉浸模式与桌面字幕

- **实时字幕条**：点击播放栏 **CC** 按钮（或在播放已订阅/收听库播客、本地音频或直播电台时按 `C`）在底栏上方显示悬浮实时字幕条，可开关直播电台延迟字幕（含延迟徽章与「跳回直播」）、开始/取消播客转写，或一键打开完整字幕、沉浸模式与桌面字幕。
- **沉浸模式（Zen Mode）**：播放已订阅/收听库播客、本地音频或已开启直播字幕的电台时按 `Z`、点击菜单 **视图 → 沉浸模式** 或字幕条中的「沉浸模式」，在主窗口内进入大字号自动跟随字幕视图。点击任意一行字幕即可跳转（播客/本地音频）；按 `F` 或双击背景切换系统全屏；按 `Esc` 先退出全屏再退出沉浸模式；可选开启「保持屏幕常亮」（仅在播放中生效）。
- **桌面悬浮字幕**：可通过字幕条、托盘菜单、**视图 → 桌面字幕**、**设置 → 字幕与语音识别** 或自定义全局快捷键手动开关，并记住显示/锁定状态、位置、字号、透明度、背景板与显示行数。未锁定时鼠标悬停可拖动位置、调整字号/透明度与控制播放；锁定后进入鼠标穿透模式（仅保留右上角小解锁把手，也可通过托盘、菜单或快捷键解锁）。
- **逐字 / 逐词跟读高亮（SenseVoice）**：可在**设置 → 字幕与语音识别**中开启「逐字 / 逐词跟读高亮（SenseVoice）」，在实时字幕条、完整字幕（单集详情）、沉浸模式与桌面字幕中对 SenseVoice 生成的原文字幕渐进高亮已朗读字词（中文按字、英文按词）。使用 Qwen3、RSS/本地导入字幕、仅译文模式、长句截断或开启系统「减少动态效果」时自动回退为整句高亮。

#### 平台说明（桌面悬浮字幕）

| 平台 | 窗口置顶 | 透明背景 | 鼠标穿透 | 说明 |
| --- | --- | --- | --- | --- |
| macOS | 支持 | 支持 | 支持 | 弹出时不抢占当前应用焦点（`ShowInactive`） |
| Windows 10/11 | 支持 | 支持 | 支持 | 置顶分层 WebView2 窗口 |
| Linux X11 | 支持 | 需 Compositor | 支持 | 未开启 Compositor（窗口合成器）时可在设置中选择「纯色」背景板 |
| Linux Wayland（wlroots/KDE） | 支持（`wlr-layer-shell`） | 支持 | 支持 | 建议安装 `libgtk-layer-shell0` |
| Linux Wayland（GNOME） | 受限 | 支持 | 支持 | GNOME Mutter 限制普通应用自主置顶与定位 |

## 分享链接与应用直达链接（`radiodesktop://`）

打包版本会自动注册 `radiodesktop://` 协议链接，方便你从笔记、浏览器或聊天软件里直接打开指定电台、播客节目，或跳到播客单集的某个时间点：

- **目录电台**：`radiodesktop://station/<stationuuid>`
- **自定义电台**（播放/保存前弹出确认）：`radiodesktop://station/custom?name=<名称>&url=<http/https地址>`
- **播客节目**：`radiodesktop://podcast/show?feed=<RSS地址>[&fallback=<Apple链接>]`
- **播客单集（可选时间点）**：`radiodesktop://podcast/episode?feed=<RSS地址>&guid=<guid>[&t=754]`（无 GUID 时改用 `&enclosure=<音频地址>`；时间点支持 `754`、`12m34s`、`00:12:34`）

可在「正在播放」详情页与播客节目页使用「复制链接」「复制当前时间链接」和「复制分享文本」。通过 `radiodesktop://` 链接直接启动 Radio Desktop 时，应用会**优先打开该链接**，不会先恢复播放上次离开时的内容。

出于安全考虑，指向本机或局域网地址的外部链接会被自动拦截；未订阅的外部播客源与自定义流地址会先显示目标域名供你确认，再发起请求或播放。

## 后台控制（CLI、MCP 与 Agent Skills）

当 Radio Desktop 正在运行时（即使最小化或隐藏在托盘中），你可以通过 CLI 在后台控制播放、查看状态、搜索本地内容，或通过 MCP 接入 AI Agent，整个过程不会弹出窗口，也不会打断你当前的键盘输入焦点。

> **平台支持说明**：本地后台控制（`radio-desktop ctl` / `radioctl` 与 `radio-desktop mcp`）目前支持 **Linux 与 macOS**，使用当前用户私有的 Unix Domain Socket（`0700` 目录、`0600` 权限）。**Windows 暂不支持此功能**，调用会返回 `unsupported`。

在 Linux 和 macOS 上，打开**设置 → 本地控制与 AI 接入**，即可复制当前安装的播放状态查询命令或MCP 配置。移动应用后，请重新打开应用并复制更新后的配置。

下方 MCP 示例使用 macOS 的标准安装路径。请将 `command` 设为可执行文件的实际绝对路径。图形客户端的 `PATH` 可能与终端不同。用户级安装请将 `USER` 换成用户名，或填写实际的主目录路径。不要依赖 JSON 客户端展开 `~` 或 `$HOME`。

| 安装方式 | 可执行文件 |
| --- | --- |
| macOS 系统应用目录 | `/Applications/radio-desktop.app/Contents/MacOS/radio-desktop` |
| macOS 用户应用目录 | `/Users/USER/Applications/radio-desktop.app/Contents/MacOS/radio-desktop` |
| Linux `install.sh` | `/home/USER/.local/radio-desktop.app/radio-desktop` |
| Linux DEB 或 RPM | `/opt/radio-desktop/radio-desktop` |

新版 Linux 系统包（`.deb` 和 `.rpm`）会创建 `/usr/bin/radio-desktop` 软链接。配套的 `install.sh` 会创建 `~/.local/bin/radio-desktop` 软链接，且不会覆盖已有的同名文件。旧版安装（包括 v0.7.0–v0.7.3）可能没有该链接。若使用 `install.sh` 安装，请检查 `~/.local/bin` 是否在 `PATH` 中。

若终端找不到 `radio-desktop`，请将 CLI 示例中的命令名替换为带引号的可执行文件路径，例如 `"/Applications/radio-desktop.app/Contents/MacOS/radio-desktop" ctl status --json`。手动创建的 `radioctl` 软链接可直接接 `status --json`。

### CLI（`radio-desktop ctl` / `radioctl`）

`radio-desktop ctl`（或指向 `radio-desktop` 的 `radioctl` 软链接）会直接执行并返回，不会启动新窗口：

```sh
radio-desktop ctl status --json
radio-desktop ctl status --follow --json       # 持续输出状态变更（NDJSON），适合状态栏组件
radio-desktop ctl toggle                       # 也支持 play / pause / stop
radio-desktop ctl seek -15s                    # 播客相对跳转（必须带 + / - 符号）
radio-desktop ctl seek +30s
radio-desktop ctl seek-to 01:30                # 播客跳到指定时间
radio-desktop ctl rate 1.25                    # 0.5–3.0；与界面 [ / ] 一致，保存为默认倍速
radio-desktop ctl stations search "jazz" --limit 10 --json
radio-desktop ctl stations play <station_uuid> --if-idle
radio-desktop ctl favorites list --json        # 也支持 favorites add|remove <uuid>
radio-desktop ctl capabilities --json
radio-desktop ctl feeds list "science" --json
radio-desktop ctl episodes search "science" --json
radio-desktop ctl episodes save <episode_id> --json    # 也支持 episodes unsave|mark|dismiss-inbox
radio-desktop ctl volume 60                    # 0–100；也支持 mute、unmute
radio-desktop ctl sleep set --minutes 25       # 也支持 sleep get、sleep set --end-of-episode、sleep cancel
radio-desktop ctl transcripts search "science" --scope queue --json
radio-desktop ctl podcasts search "science" --country US --json
radio-desktop ctl podcasts preview <candidate_id> --json
radio-desktop ctl podcasts subscribe <preview_id> --json
radio-desktop ctl feeds get <feed_id> --json
radio-desktop ctl feeds refresh --json
radio-desktop ctl feeds refresh <feed_id> --json
radio-desktop ctl feeds settings get <feed_id> --json
radio-desktop ctl feeds settings update <feed_id> --patch '{"speed":1.5,"skipIntro":15}' --json
radio-desktop ctl feeds unsubscribe <feed_id> --json
radio-desktop ctl downloads stats --json
radio-desktop ctl downloads remove <episode_id> --json
radio-desktop ctl settings get --json
radio-desktop ctl settings update --patch '{"appearance":"dark"}' --json
radio-desktop ctl queue list --json            # 也支持 queue add|play-next|move|remove|clear
radio-desktop ctl downloads list --json        # 也支持 downloads status|add|pause|cancel <episode_id>
radio-desktop ctl transcript --around 90s --window 60s --json
radio-desktop ctl resolve "$link" --json
radio-desktop ctl transcription status <episode_id> --json
radio-desktop ctl speech doctor --json
radio-desktop ctl speech models --json
radio-desktop ctl speech model prepare --json
radio-desktop ctl speech task status --json
radio-desktop ctl speech task cancel --json
radio-desktop ctl speech runtime setup --json
radio-desktop ctl speech model install <model_id> --json
radio-desktop ctl speech model verify <model_id> --json
radio-desktop ctl speech model remove <model_id> --json
```

与界面内 `[` / `]` 倍速快捷键一致，`ctl rate` 会更新并保存默认播客倍速（`podcastSpeed`）。播放直播电台时会直接拒绝 `seek`、`seek-to` 与 `rate`，且不会修改任何设置。

#### 窗口管理器示例（awesome WM / Wayland）

若窗口管理器或状态栏找不到命令，请将参数数组中的 `"radio-desktop"` 替换为上表中的实际绝对路径。

```lua
-- awesome WM 快捷键绑定（不抢占焦点）
awful.key({ modkey }, "Left",  function() awful.spawn({"radio-desktop", "ctl", "seek", "-15s"}, false) end),
awful.key({ modkey }, "Right", function() awful.spawn({"radio-desktop", "ctl", "seek", "+15s"}, false) end),
awful.key({ modkey }, "p",     function() awful.spawn({"radio-desktop", "ctl", "toggle"}, false) end),
```

状态栏可通过 `awful.spawn.with_line_callback({"radio-desktop", "ctl", "status", "--follow", "--json"}, ...)` 实时接收状态变化，无需定时轮询。Linux 下系统 MPRIS 媒体键（如 `playerctl`）继续可用；由于 MyGo 的 MPRIS 倍速属性为只读，调整倍速请使用 `ctl rate`。

### 电台目录、播客发现与临时播放

下表中的命令会直接操作运行中的桌面应用。请把 UUID 和各类 ID 替换为实际值。删除和清空命令会立即生效。

| CLI 示例 | MCP 工具 | IPC 方法 |
| --- | --- | --- |
| `radio-desktop ctl catalog status --json` | `get_catalog_status` | `catalog.status` |
| `radio-desktop ctl catalog sync --json` | `sync_catalog` | `catalog.sync` |
| `radio-desktop ctl stations get UUID --json` | `get_station` | `stations.get` |
| `radio-desktop ctl stations countries --prefix de --source all --json` | `list_station_countries` | `stations.countries` |
| `radio-desktop ctl stations languages --source favorites --json` | `list_station_languages` | `stations.languages` |
| `radio-desktop ctl stations tags --limit 20 --offset 0 --json` | `list_station_tags` | `stations.tags` |
| `radio-desktop ctl stations custom add "Studio" https://radio.example/live --homepage https://radio.example --json` | `add_custom_station` | `stations.custom.add` |
| `radio-desktop ctl stations custom remove UUID --json` | `remove_custom_station` | `stations.custom.remove` |
| `radio-desktop ctl history remove UUID --json` | `remove_station_history` | `history.remove` |
| `radio-desktop ctl history clear --json` | `clear_station_history` | `history.clear` |
| `radio-desktop ctl podcasts categories --json` | `list_podcast_categories` | `podcasts.categories` |
| `radio-desktop ctl podcasts charts --country US --category arts --limit 10 --random --json` | `get_podcast_charts` | `podcasts.charts` |
| `radio-desktop ctl podcasts channel-shows ARTIST_ID --country US --limit 10 --json` | `list_channel_shows` | `podcasts.channel_shows` |
| `radio-desktop ctl podcasts discover https://show.example/ --json` | `discover_podcast` | `podcasts.discover` |
| `radio-desktop ctl stations play-url https://radio.example/live --if-idle --json` | `play_url` | `stations.play_url` |
| `radio-desktop ctl episodes play-transient --playback-id PLAYBACK_ID --start-at-ms 30000 --if-idle --json` | `play_transient_episode` | `episodes.play_transient` |

**目录与历史**。用 `catalog status` 查询目录大小、上次成功同步时间（Unix 秒，0 表示尚无记录）、同步状态以及保存的音量、列表、媒体类型、电台、单集和播客倍速。实时播放请用 `status`。`catalog sync` 立即返回，`started` 表示本次是否启动了新任务，`syncing` 表示当前是否在同步。重复触发会合并。

国家、语言和标签均支持 `--prefix`、`--source all|favorites|history|custom`、`--limit`（默认 50，最多 200）和 `--offset`。按电台数降序排列，`has_more` 表示还有下一页。电台详情和新增结果含原始流地址，分享前请检查私有信息。每次新增都会生成新的 UUID。删除自定义电台会同时清理收藏、历史和对应的上次选择，正在播放的音频作为临时流继续播放。查询不存在的电台或删除非自定义电台返回 `not_found`。历史操作只影响电台，`removed` 是删除的播放记录数，重复执行返回 `changed: false`。

**发现与试听**。分类在本地读取。榜单支持分类 ID 或英文短名，`--random` 从榜单中抽样。频道使用搜索结果中的数字字符串 `artistId`。榜单和频道的 `limit` 范围为 1–100，默认分别为 25 和 50。网页、Apple 节目页或 RSS/Atom 源可以用 `discover` 查找 `feedUrl`，请求沿用公网目的地校验，结果超过数量或大小限制时标明 `truncated`。将选中的 `items[].candidateId` 交给 `podcasts preview`，订阅使用返回的 `previewId`。

搜索与预览的单集可带 `playbackId`。这些 ID 用途不同，最长有效十分钟，重启或缓存淘汰后失效。也可直接执行 `radio-desktop ctl episodes play-transient https://show.example/a.mp3 --feed-url https://show.example/feed --guid A --start-at-ms 0`。临时流不改上次电台，试听不保存订阅、历史或进度。匹配已订阅的本地单集时自动按本地单集播放并记录进度。两种起播均支持 `--session-id` 和 `--if-idle`，后者只拦截播放中和连接中。收到 `accepted` 后用 `status` 核实实际播放。

### MCP 服务与 Agent Skills

在可信的 MCP 客户端中配置 `radio-desktop mcp`。**全部 MCP 工具默认开放**。旧配置升级后也能执行写操作，访问范围由操作系统用户和启动服务的宿主管理。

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

- **升级兼容**。旧版六个 `--allow-*` 启动参数仍可使用，但不再改变可用工具。新配置只需 `["mcp"]`。通过 `tools/list` 查看工具，通过 `get_capabilities` 核对运行中的应用支持哪些操作。
- **播放与媒体库**。客户端可控制播放（含音量、静音和睡眠定时）、修改收藏、单集收藏/已播/收件箱状态和待播队列（含清空队列）、添加订阅，以及将离线下载入队、暂停或取消。取消任务会移除临时文件。
- **订阅维护**。用 `refresh_feeds` 刷新一个或全部订阅，逐项检查 `ok`、`newEpisodes` 和 `error`。用 `get_feed_settings` 和 `update_feed_settings` 查询或局部修改节目设置。倍速和跳过时长在下次开始播放时使用。`unsubscribe_feed` 保留书签、进度和下载。重复取消返回 `not_found`。
- **离线空间**。`get_download_stats` 汇总已完成、活跃及已播可回收的数量和字节数，不含目录路径。`download_remove` 删除指定单集的已完成下载，保留进度。播放、转写或下载期间会返回冲突。
- **应用偏好**。`get_settings` 和 `update_settings` 可读写全部偏好，包括代理和本地路径。CLI 的 `--patch` 和 MCP 的 `patch` 使用非空 JSON 对象，省略的字段保持原值，模型切换可能联动语言。返回的 `changedFields` 列出实际变化。若 `restartRequired` 为真，请完全退出再打开应用，使 `restartRequiredFields` 中的代理变更生效。
- **个人书签**。只要单集仍在本地库中，即使已取消订阅，也能查询、新增、修改和删除书签。客户端能读取完整备注，包括写入的网址和本地路径。用 `radio-desktop ctl bookmarks list EPISODE_ID --json` 查询，用 `radio-desktop ctl bookmarks add EPISODE_ID --at 12:30 --note "要点" --json` 添加。相同时间和去掉首尾空白后相同的备注默认复用书签，不影响播放。
- **分享链接与字幕**。`resolve_link` 在本地解析分享链接。`get_transcript` 和 `search_transcripts` 只读缓存。可先用 `fetch_feed_transcript` 获取节目自带字幕，再按需用 `start_transcription`、`get_transcription_status` 和 `cancel_transcription` 管理原生转写。转写可能联网读取音频并持续占用 CPU。
- **语音运行时和模型**。用 `list_speech_models` 查可用 ID。用 `prepare_speech_model` 一次准备运行时和模型，省略 `modelId` 默认使用当前选择。也可分开调用 `setup_speech_runtime` 和 `install_speech_model`。三者在后台下载，返回 `taskId`。用 `get_speech_task` 查询最新任务，核对 `stage` 和失败时的 `errorCode`。用 `cancel_speech_task` 请求取消当前维护任务，单集转写不受影响。
- **校验与清理**。用 `verify_speech_model` 对指定模型和共享 VAD 进行本地 SHA-256 校验。`remove_speech_model` 删除指定模型和未完成下载，保留共享 `silero-vad`、字幕缓存和当前模型选择。删除选中模型后，需重装或切换模型才能继续转写。
- **发现与订阅**。`search_podcasts` 会将搜索词发送至 Apple，`preview_podcast` 可能访问候选节目源。`subscribe_podcast` 使用预览 ID 保存订阅并启动后台同步。
- **Agent Skills（`skills/`）**：安装官方 [Agent Skills](../skills/README.md)（`npx skills add hmgle/radio-desktop`），为 AI Agent 提供避免误打断播放、按节目名分页查找单集、如实说明字幕覆盖情况等使用规范。完整工具说明与场景示例见 [Agent Skills 使用指南](agent-skills.zh-CN.md)。

## 收藏、历史、睡眠定时与设置

最新目录中已下架的电台仍保留在收藏和历史中，并显示「已下架」徽标，仍可尝试播放或取消收藏。在「最近播放」点击 × 可删除该电台的全部播放记录，不会停止当前播放。下架台仍可按语言和标签筛选；国家/地区、语言和标签的计数按当前列表统计。

点击列表或播放器中的爱心切换收藏。「最近播放」最多保留 1000 条收听记录。「设置 → 清除播放历史」经确认后删除历史，不影响收藏、自定义电台和当前播放。

操作失败时会显示提示条，4 秒后自动消失，可展开错误详情并在适用时点击重试。鼠标悬停、键盘聚焦或展开详情时提示会保持显示，也可手动关闭，不影响播放或当前对话框。自动目录同步失败会等当前操作的提示关闭后再显示。

睡眠定时到期后停止播放，切换电台后仍有效；播放播客期间还可选择「本集结束时」（优先于队列自动连播）。退出应用后定时会重置。

默认关闭窗口后隐藏到托盘继续播放，可从托盘重新打开、控制播放或退出。在 macOS 上，关闭主窗口后 **Cmd+Tab** 可切回应用但保持主窗口隐藏；点击程序坞图标，或在切回应用后按 **Cmd+0** 可重新显示主窗口；使用 **Cmd+H** 会隐藏整个应用（包括桌面字幕浮窗），通过 **Cmd+Tab** 切回时会自动恢复此前可见的窗口。没有可用托盘时关闭窗口会直接退出。媒体键和 Now Playing 的支持取决于系统和桌面环境。

系统唤醒或网络恢复后，正在播放或连接中的电台会按既定间隔与备用地址自动重连。网络恢复不会自动拉起已暂停、停止或失败的播放；重试用尽后请点击播放手动重试。设备已联网不代表目标电台一定可达。

设置保存在本地；网络代理在完全退出并重新打开应用后生效，其余设置即时生效：

| 设置 | 行为 |
| --- | --- |
| 界面语言 | 跟随系统、英文、简体中文，同时更新菜单和托盘 |
| 关闭窗口时 | 隐藏并继续播放（默认），或退出应用 |
| 外观模式 | 跟随系统、浅色、深色 |
| 播放动效 | 默认开启；关闭可降低 CPU 占用 |
| 睡眠定时与启动时恢复 | 倒计时或本集结束停止；启动时全新开始、恢复选择（默认）或恢复并播放（始终记忆音量；通过分享链接直接启动时优先打开链接） |
| 播客 | 默认目录地区、默认播放倍速、队列自动连播、自动刷新间隔以及 OPML 2.0 导入导出 |
| 字幕与语音识别 | 应用内按需安装原生 `sherpa-onnx` 引擎与模型、可选 FFmpeg 路径、模型与语言、线程数、单条字幕最大时长（2–8 秒）、语音检测灵敏度（默认 SenseVoice 采用高召回，可选标准保守模式应对音乐/噪声较多节目）、直播电台实时字幕（开关、4–20 秒同步延迟、可选直播专用模型）、自定义镜像源、实时字幕条开关、字幕字号（12–24 px）与字体预设（系统默认 / 衬线体 / 等宽体）、离线双语字幕翻译（显示模式、自动/英→简中/简中→英方向、Mozilla Firefox Translations `base-memory` 完整词表 MPL-2.0 模型包管理与可选镜像源），以及桌面字幕与沉浸模式外观、保持屏幕常亮和可选全局快捷键 |
| 存储空间与缓存 | 查看离线播客音频、语音模型与引擎、字幕缓存、翻译模型与翻译缓存的实际磁盘占用；可设置离线音频缓存上限（超出时自动按时间清理最早的已听单集，绝不自动删除未听单集），并支持按规则一键清理已听单集、未完成缓存、字幕缓存（含确认）、翻译缓存与清空全部离线音频（始终保护正在播放、正在转写的任务与用户导入的本地音频原件） |
| 网络代理 | 自动（默认）、手动代理、直连；应用更改后重启生效 |
| 目录与数据 | 清除播放历史、启动时目录更新间隔（默认 7 天；0 禁用自动更新，首次下载除外）与手动更新目录 |
| 软件更新 | 手动检查更新、开关每日后台自动检查与自动下载安装（适用于可写目录安装） |

## 快捷键

macOS 使用 Cmd，Linux 和 Windows 使用 Ctrl。在输入框或其他交互控件中操作时，部分页面快捷键（如空格播放/暂停）不会触发；原生菜单快捷键（如 **Cmd/Ctrl+W**、**Cmd+0**、**Cmd+H**）仍可使用。

### 主窗口

| 快捷键 | 操作 |
| --- | --- |
| 空格 | 在非交互控件中播放/暂停（设置页与正在播放详情关闭时） |
| ↑ / ↓、Home / End、Enter | 在电台列表中选择电台并播放选中项 |
| Cmd/Ctrl+F | 聚焦当前页面搜索框（自动关闭详情或设置） |
| Alt+← / Alt+→ | 播客快退或快进 |
| `[` / `]` | 播客倍速减 / 加 0.25x（非交互控件中） |
| C | 切换实时字幕条（播放已订阅/收听库播客、本地音频或直播电台，非交互控件且设置页关闭时） |
| Z | 切换沉浸模式（播放已订阅/收听库播客、本地音频或已开启直播字幕的电台，非交互控件且设置页关闭时） |
| Cmd/Ctrl+N | 添加自定义电台 |
| Cmd/Ctrl+L | 播放链接 |
| Cmd/Ctrl+, | 打开设置 |
| Cmd/Ctrl+W | 关闭当前窗口（默认将主窗口隐藏到托盘；焦点在桌面字幕浮窗时则关闭字幕浮窗） |
| Cmd+0（macOS） | 显示并聚焦主窗口 |
| Cmd+H（macOS） | 隐藏 Radio Desktop（含桌面字幕浮窗；通过 Cmd+Tab 切回时自动恢复此前可见的窗口） |
| Esc | 关闭对话框、电台/单集详情或设置 |

### 沉浸模式（Zen Mode）内

仅在播放播客并打开沉浸模式时生效：

| 快捷键 | 操作 |
| --- | --- |
| 空格 | 播放 / 暂停（非输入控件中） |
| ← / → | 快退 / 快进（非输入控件中） |
| ↑ / ↓ | 暂停字幕自动跟随（非输入控件中） |
| F 或双击背景 | 切换系统全屏（非输入控件与按钮区域） |
| Esc | 先退出系统全屏，再退出沉浸模式 |

筛选下拉框支持方向键、Home/End、Enter 和 Esc。桌面字幕的全局开关与锁定快捷键可在「设置 → 字幕与语音识别」中按需配置。系统或桌面环境可能拦截部分快捷键。

## 网络与本地数据

### 离线存储与备份

无需注册 Radio Desktop 账号。本地数据按 SQLite 数据库与大文件目录分开存放，默认位于用户数据目录：

| 系统 | 默认数据目录 |
| --- | --- |
| macOS | `~/Library/Application Support/radio-desktop/` |
| Linux | `${XDG_CONFIG_HOME:-~/.config}/radio-desktop/` |
| Windows | `%APPDATA%\radio-desktop\` |

目录结构说明：

- `radio.db`（以及可能残留的 `radio.db-wal`、`radio.db-shm`）：SQLite **schema v10** 数据库，保存电台目录、远程 M3U 电台订阅（`station_sources`）、收藏、自定义电台、播放历史、播客订阅/进度/队列/书签、本地音频与电台录音元数据/进度/书签、音量与偏好设置。
- `podcasts/`：默认的离线播客音频目录（下载中的临时文件位于 `.staging/*.part`）。如果你在保存的配置中指定了自定义下载目录（`podcastDownloadDir`），离线音频会存放在该自定义路径下——**请记得将该目录单独一并备份**。用户通过「本地音频」导入的文件保留在原磁盘路径只读访问，不会复制到此处，也不会被下载清理删除。
- `podcasts/transcripts/`：缓存的 RSS、导入及本地转写字幕（`.json` 与 `.partial.json` 转写进度文件）。
- `podcasts/translations/`：按字幕时间戳、文本摘要及模型版本缓存的离线译文（`.json`）。
- `speech/`：按需安装的原生 `sherpa-onnx` 运行时与语音模型（如需减小备份体积可排除，之后可重新下载）。
- `translation/`：按需下载的 Mozilla Firefox Translations `base-memory` 模型包（`en-zh` v3.0 与 `zh-en` v3.1，MPL-2.0，完整词表），下载时执行压缩与解压后双重 SHA-256 校验。

**升级至 schema v10** 后首次启动会自动迁移 `radio.db`，为 `local_audio_items` 新增 `origin` 来源字段以区分电台录音与手动导入的本地音频，并记录应用托管文件归属（`managed`）。此升级为**单向升级**：旧版 Radio Desktop（schema v9 及更早版本）会拒绝打开已升级的 v10 数据库。如需保留回退能力，请在升级前先完整退出应用并备份数据目录。恢复旧备份会丢失备份之后的更改。

### 离线双语翻译与本地音频边界

- **离线翻译**：在随包内置的独立原生 Rust Worker（`fxtranslate 0.5.0`）中完全本地运行。运行时按实际 CPU 指令集检测自动选择 SIMD 版本（x86_64 检测 AVX2，arm64 检测 `FEAT_I8MM`），不支持时自动回退至通用标量版 Worker。字幕原文立即显示，译文围绕当前播放位置及跳转位置优先生成（直播电台随新字幕流式生成）；缺包、未译出或出错时自动回退显示原文，导出双语或译文字幕时不会静默丢弃未译出的句子。翻译适用于已订阅播客、本地音频文件与开启实时字幕的直播电台（不覆盖未订阅的播客临时试听）。
- **本地音频隐私与原件保护**：原音频文件通过单次会话签名回环令牌以只读方式访问，播放与本地转写均复核文件大小与修改时间。从「本地音频」移除条目仅清理 Radio Desktop 内的进度、书签与字幕缓存，**绝不**修改或删除磁盘上的原音频文件。本地音频的真实路径、字幕与书签不向 CLI/MCP 播客查询接口或 `radiodesktop://` 分享链接暴露。

备份或恢复前，先**完全退出应用**（隐藏窗口到托盘不等于退出），再复制整个数据目录——包括可能残留的 `radio.db-wal`、`radio.db-shm`，以及你单独指定的自定义播客下载目录（如有）。播客订阅列表也可通过 OPML 2.0 导入导出。

### 网络请求与隐私

网络请求包括 Radio Browser 服务器发现与目录下载、目录电台开始播放后的点击上报、远程 M3U 电台列表预览与刷新（遵循应用内网络代理设置，阻止公网地址重定向至内网或本机，且不预抓条目流或 EPG）、音频流、适用时的额外 ICY 元数据连接、台标和曲目封面、浏览播客发现时的 Apple Podcasts 搜索/榜单请求、播客 RSS/Atom 刷新与音频/章节/字幕下载、按需触发的本地语音运行时/模型下载，以及（启用自动更新或手动检查更新时的）GitHub Releases 更新检查与下载。hls.js 加载的 HLS 资源通过 Go 后端获取。

上述服务方可看到你的 IP 地址和相应请求。缓存电台目录与本地播客收听库支持离线浏览，已下载的播客单集支持离线播放。部分音频流使用未加密的 HTTP。目录由 Radio Browser 社区维护，电台可用性、信息准确性和广播内容权利由相关提供方负责。

可写目录安装（macOS `.app`、Windows 每用户安装以及通过 `install.sh` 安装在 `~/.local/` 下的 Linux 应用）可通过应用菜单「检查更新…」或「设置 → 软件更新」直接检查并安装经过 Ed25519 签名校验的更新（遵循应用内网络代理设置）。系统包管理器安装（如 `/opt` 下的 Linux `.deb` 或 `.rpm`）不支持应用内自更新，请继续通过包管理器更新，或先完全退出后从 [GitHub Releases](https://github.com/hmgle/radio-desktop/releases/latest) 下载同平台、同架构的新版安装包安装。正常升级保留上述数据目录，必要时请先备份。

### 网络代理

在「设置 → 网络」中选择代理模式并点击「应用」。**更改后请完全退出并重新打开应用**；仅关闭窗口可能只是隐藏到托盘。默认使用自动模式，无需代理的用户可以直接收听。

| 模式 | 行为 |
| --- | --- |
| 自动 | 跟随系统代理；Go 请求优先读取显式代理环境变量 |
| 手动代理 | 目录、播放、图片、曲目信息使用指定代理，覆盖系统代理与代理环境变量；连接失败时不回退直连 |
| 直连 | 上述请求不使用应用层代理，仍遵守系统路由、防火墙及 VPN 等网络策略 |

手动地址支持带端口的 `http://`、`https://`、`socks5://` 和 `socks5h://`，例如 `http://proxy.example:8080`。HTTP 代理也可通过 CONNECT 传输 HTTPS 电台；SOCKS5 由代理解析电台域名。目前不支持手动代理用户名、密码或 PAC 地址；需要自动代理配置时，请使用自动模式及操作系统设置。地址保存在本地偏好中，分享诊断信息前请移除私人代理地址。

自动模式下，Go 请求读取 `HTTP_PROXY`、`HTTPS_PROXY` 和 `NO_PROXY`（也支持小写形式），本机地址（localhost / 127.0.0.1）始终直连；不要仅设置 `ALL_PROXY`。从桌面图标启动时，不一定继承终端里的变量。普通音频、原生 HLS 和界面图片使用系统 WebView 或媒体组件，其自动代理行为取决于平台；仅配置环境变量不能保证这些请求采用同一代理。需要应用内统一指定出口时，可使用手动模式。通过默认浏览器打开的电台主页遵循浏览器自己的代理设置。

手动与直连模式支持普通音频、标准 HLS 播放列表及其分片、密钥和封面。已识别的 HLS 在支持 hls.js 时优先使用它，否则使用原生 HLS；两者都遵循所选网络模式。部分高级播放列表依赖 hls.js 与兼容的系统解码器，不支持的流会报错，不会绕过指定代理。自动模式下的系统代理更改可能缓存约 5 秒，已有连接需重新连接。若只有部分电台失败，还需检查代理规则、出口地区及广播方的地区限制。

**Fake-IP DNS 下的播客发现。** Apple 播客搜索和查询使用桌面应用的网络设置，并拒绝重定向。通过 CLI 或 MCP 预览、订阅的外部 Feed 会在本机逐跳校验目标地址，使用 HTTP 或 SOCKS 代理时也一样。只要解析结果中包含私有地址或 `198.18.0.0/15` 等保留地址，应用就会阻止该次 Feed 请求。有 Apple 节目 ID 时，仍可能通过 Apple Lookup 预览和同步，最多获取 200 集，部分元数据可能缺失。

如需完整 RSS，请让 DNS 为订阅源及其重定向、网页发现和迁移目标返回真实公网地址。使用 Mihomo 时，请检查当前的 `fake-ip-filter` 模式。仅切换到 SOCKS5H 仍会执行本机地址校验。上述公共 Feed 校验也会阻止通过 HTTP 或 HTTPS 正向代理获取明文 HTTP 订阅源。在桌面应用中手动添加订阅源仍支持局域网地址。

## 常见问题

| 现象 | 建议 |
| --- | --- |
| 目录为空 | 检查网络、点击更新目录、清空搜索与筛选；如有错误详情可展开查看。 |
| 单个电台无法播放 | 尝试其他电台或广播方最新直链，部分流有地区限制。 |
| 大量电台无法播放 | 检查音量、输出设备、网络与 WebView 编解码器；确认使用音频直链。 |
| HLS 失败 | 需要原生 HLS，或 MediaSource 与兼容解码器；hls.js 无法补足缺失的系统解码器。 |
| 播客能播放，但转写提示 FFmpeg 不可用 | 查看错误详情。若出现 `SBR (HE-AAC)`，请[为播客转写配置 FFmpeg](#为播客转写配置-ffmpeg)。 |
| 已下载单集无法离线播放 | 前往「设置 → 存储空间与缓存」确认文件未被上限规则清理或移走，必要时在「播客 → 下载」重新下载。 |
| 按 `C` 或 `Z` 没有反应 | 确认当前加载的是已订阅/收听库播客单集、本地音频或直播电台（直播电台按 `Z` 需先开启直播字幕；未订阅播客临时试听不适用），焦点不在输入框内且设置页已关闭。 |
| Linux 下桌面悬浮字幕不透明或无法置顶 | 未开启 Compositor（窗口合成器）的 X11 请将背景板设为「纯色」；GNOME Wayland 受 Mutter 策略限制；wlroots/KDE Wayland 需安装 `libgtk-layer-shell0`。 |
| Windows 下 `ctl` 或 `mcp` 返回 `unsupported` | 本地后台控制目前仅支持 Linux 与 macOS，Windows 暂不支持。 |
| Linux 无法启动 | 安装 WebKitGTK 4.1、GTK 3 和 libpulse，在图形会话中从终端启动查看错误。 |
| Linux 无法播放 MP3/AAC | 检查发行版的 GStreamer 编解码插件，通常涉及 plugins-good、plugins-bad、libav，名称和可用性因发行版而异。 |
| 关闭窗口仍有声音 | 默认为隐藏到托盘，请选择退出或修改关闭行为。 |
| 缺少托盘或媒体控制 | 检查桌面环境的托盘/MPRIS 支持及扩展。 |
| 播放时 CPU 占用高 | 在设置中关闭播放动效，并尝试其他流格式。 |
| 目录更新被拒绝 | 新目录数量骤降超过 25% 时保留旧目录，请稍后重试。 |

反馈问题请附系统、架构、应用版本、复现步骤与错误详情。分享前移除令牌、私有流地址和个人信息，详见[贡献指南](../CONTRIBUTING.md)（英文）。

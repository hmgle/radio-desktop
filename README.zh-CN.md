<p align="center"><img src="resources/icon.svg" width="104" alt="Radio Desktop 标志"></p>
<h1 align="center">Radio Desktop</h1>
<p align="center">在桌面上，收听网络电台与播客，支持离线音频与实时字幕。</p>
<p align="center">
  <a href="LICENSE"><img alt="GPL v3 许可证" src="https://img.shields.io/badge/license-GPL--3.0-blue"></a>
  <img alt="macOS、Linux 和 Windows" src="https://img.shields.io/badge/platforms-macOS%20%7C%20Linux%20%7C%20Windows-238636">
  <img alt="Go 和 React" src="https://img.shields.io/badge/built_with-Go%20%2B%20React-00ADD8">
</p>
<p align="center"><a href="README.md">English</a> · 简体中文</p>

在一个轻量桌面应用中浏览全球网络电台、订阅并离线下载播客、查看本地实时字幕与沉浸视图，并可通过系统托盘、分享链接、命令行或 MCP 在后台控制播放。Radio Desktop 是 [radio-cli](https://github.com/hmgle/radio-cli) 的 GUI 姊妹项目，采用 Go、React 和 [MyGo](https://github.com/egoist/mygo)，日常收听使用系统 WebView 播放音频，无需安装外部播放器、mpv 或 FFmpeg。

![Linux 浅色主题的电台列表](docs/images/stations-zh-CN.png)

## 功能

- **网络电台、时移回听与录音**：同步 [Radio Browser](https://www.radio-browser.info/) 目录到本地 SQLite，离线快速按名称、国家/地区、语言、标签、码率筛选或随机抽样（单次最多 50 台）；支持收藏、最近播放（保留已下架电台）、自定义电台、远程扩展 M3U 电台列表订阅（每日自动更新）、直链试听以及实时 ICY 曲名与封面；可选开启**电台时移回听**（`30–120 秒` 按需内存缓冲，`-15s`/`+15s`/回到直播）与**电台节目录音 / 片段保存**（支持从现在、15/30/60 秒前或当前收听位置开录，一键保存刚听到的最多 30 秒；FFmpeg 分段 M4A 与纯 Go WAV 回退、崩溃自动恢复，以及专属「电台录音」列表，复用续播、书签、本地转写与离线双语字幕）。
- **播客与离线收听**：支持 Apple Podcasts 分类搜索、19 个地区分类 Top 200 热门榜单（渐进滚动加载、排名区间快跳、隐藏已订阅与返回定位恢复）与单轮不重复随机发现；支持 RSS/Atom（可流畅解析大型订阅源，直连受限时自动改用 Apple 目录）、Apple 链接或官网订阅；提供收件箱、继续收听、稍后收听、最近收听与队列；支持断点续传下载与本地离线播放、离线存储上限与一键清理，以及 0.5x–3.0x 倍速、章节、书签、按节目独立设置和 OPML 2.0 导入导出。
- **实时字幕、离线双语翻译、沉浸模式与桌面字幕**：支持 RSS 源自带字幕、本地 `.vtt`/`.srt` 导入导出、播客与本地音频的渐进式本地语音转写，以及**直播电台延迟同步实时字幕**（默认 8 秒、支持 4–20 秒缓冲，内置原生 MP3/ICY 解码，AAC/HLS/Opus 自动回退可选 FFmpeg），均通过独立原生 `sherpa-onnx` + Silero VAD Worker 本地运行（无需 Python 或 `uv`）；支持通过随包内置的原生 Rust 翻译 Worker（`fxtranslate 0.5.0`）与按需下载的 Mozilla Firefox Translations `base-memory` 模型（MPL-2.0、完整词表、压缩/解压双 SHA-256 校验）为播客、本地音频与直播电台提供完全离线的英↔简中双语字幕与原文/双语/仅译文展示及导出；支持可选 SenseVoice 逐词高亮，并在悬浮实时字幕条（`C`）、单集详情完整字幕、窗口内大字号沉浸模式（`Z`，支持全屏与可选屏幕常亮）及可置顶、鼠标穿透的独立桌面字幕窗口中同步呈现。
- **本地音频播放**：在侧栏「本地音频」导入 MP3、M4A、WAV、OGG、FLAC、Opus 等本地文件即可直接播放（原件只读，绝不修改或删除，也不纳入播客下载清理），完整复用续播进度、书签、倍速、睡眠定时、本地录音转文字和离线双语字幕。
- **桌面集成、分享链接与后台控制**：支持系统托盘、媒体键、Now Playing、睡眠定时（含本集结束停止）及 `radiodesktop://` 分享链接（自动拦截本机或内网地址，打开未知来源链接前会先显示域名供确认）。在 **Linux 与 macOS** 上可通过 `radio-desktop ctl` / `radioctl` 在后台控制播放、订阅 NDJSON 状态流与搜索本地内容（不打断当前窗口焦点），也可通过 `radio-desktop mcp` 搭配内置 [Agent Skills](docs/agent-skills.zh-CN.md)（`skills/radio-desktop-*`）接入 AI Agent。（*Windows 暂不支持本地 CLI / MCP 控制。*）
- **网络代理、更新与个性设置**：支持自动跟随系统、手动 HTTP/HTTPS/SOCKS5 代理或直连（覆盖目录、播放、封面与曲目信息，应用后重启生效）；中英文界面、浅色/深色/跟随系统主题、键盘导航，以及面向可写目录安装的签名应用内更新。

MP3、AAC、HLS 的支持取决于系统 WebView 和编解码器。HLS 优先使用系统支持，否则尝试内置 hls.js；手动代理与直连模式在支持时优先使用 hls.js。部分电台可能失效或有地区限制。代理配置与平台限制见[网络代理说明](docs/user-guide.zh-CN.md#网络代理)。

<details>
<summary>更多截图：播客与实时字幕、设置界面</summary>

![Linux 中文播客收听库、离线播放与实时字幕条](docs/images/podcasts-zh-CN.png)

![Linux 中文设置界面](docs/images/settings-zh-CN.png)

截图来自 Linux 桌面应用，原生窗口控件因平台而异。见[截图说明](docs/images/README.md)。
</details>

## 安装

日常使用直接从 [GitHub Releases](https://github.com/hmgle/radio-desktop/releases/latest) 下载对应平台的预编译安装包即可，**无需安装 Go、Bun 或任何开发工具**。预编译包支持 **macOS（Apple Silicon 与 Intel）**、**Linux x86_64** 和 **Windows x64**；其他架构可[从源码构建](#从源码构建可选)。

- **macOS**：Apple Silicon 下载 `radio-desktop-<版本>-arm64.dmg`，Intel 下载 `radio-desktop-<版本>-amd64.dmg`，将 `radio-desktop.app` 拖入「应用程序」。
  - **首次启动**：未使用 Developer ID 签名、未经 Apple 公证的版本首次打开时，可能提示「Apple 无法检查其是否包含恶意软件」。仅在信任来源且 DMG 校验值一致时，才按 [Apple 的说明](https://support.apple.com/zh-cn/102445)，在尝试打开后前往「系统设置 → 隐私与安全性 → 仍要打开」。如果校验值不符，或系统明确报告恶意软件或文件损坏，请停止安装。
- **Linux（x86_64）**：运行以下命令前，将 shell 变量 `version` 设为下载的版本号，去掉开头的 `v`。
  - **Debian / Ubuntu（`.deb`）**：`sudo apt install ./radio-desktop_${version}_amd64.deb`（通过系统包管理器更新，运行依赖会自动安装）。
  - **Fedora / RHEL 系（`.rpm`）**：`sudo dnf install ./radio-desktop-${version}-1.x86_64.rpm`（通过系统包管理器更新，运行依赖会自动安装）。
  - **用户目录安装（支持应用内自动更新）**：同时下载 `install.sh` 和对应 tarball，审阅脚本后运行 `sh ./install.sh ./radio-desktop-${version}-linux-amd64.tar.gz`。使用 tarball 安装时，请先确认系统已安装运行库：
    ```sh
    # Debian / Ubuntu
    sudo apt install libwebkit2gtk-4.1-0 libgtk-3-0 libpulse0
    # Fedora
    sudo dnf install webkit2gtk4.1 gtk3 pulseaudio-libs
    ```
- **Windows（x64）**：运行未签名的 `radio-desktop-setup-<版本>-amd64.exe` 安装包（或使用 `install.ps1`）。Windows 图形界面播放和安装仍需实机验证。
  - **运行依赖**：Windows 需要 [Microsoft Edge WebView2 Runtime](https://developer.microsoft.com/microsoft-edge/webview2/)（Evergreen Runtime）；安装包不内置，若系统缺失请先安装。

**文件校验与更新**　每个版本随附 `SHA256SUMS`、对应源码、签名更新清单（`update-*.json`）与差分包。将校验文件与安装包放到同一目录核对后再安装：Linux 运行 `sha256sum --ignore-missing --check SHA256SUMS`；macOS 使用 `shasum -a 256 <文件>`；Windows 使用 `Get-FileHash <文件> -Algorithm SHA256`。可写目录安装（macOS `.app`、Windows 每用户安装、Linux `install.sh` 用户目录安装）支持通过应用菜单「检查更新…」或「设置 → 关于 → 软件更新」进行签名应用内自动更新；`.deb` / `.rpm` 继续通过系统包管理器更新。

## 开始收听

1. 等待首次目录加载，或点击侧栏的「更新目录」。
2. 搜索、筛选并点击电台播放，点击爱心收藏。
3. 「播放链接」可以临时试听 MP3/AAC/HLS 直链，「添加电台」可长期保存，在侧栏「电台 → 电台订阅」可订阅远程扩展 M3U 电台列表；切换到侧栏「播客」分区即可发现、订阅、排队、离线下载并查看实时字幕。
4. 在「设置」中调整语言、主题、启动/关闭行为、字幕、存储上限与网络代理。默认关闭窗口后隐藏到托盘继续播放；通过托盘或应用菜单中的「退出」结束程序。

## 文档导航

- [用户指南](docs/user-guide.zh-CN.md)（[English](docs/user-guide.md)）— 电台、播客、首次本地转写、[HE-AAC/Opus/HLS 转写 FFmpeg 配置](docs/user-guide.zh-CN.md#为播客转写配置-ffmpeg)、沉浸模式与桌面字幕、分享链接、快捷键、离线存储与备份、网络代理及常见问题。
- [Agent Skills 使用指南](docs/agent-skills.zh-CN.md)（[English](docs/agent-skills.md)）— 通过 `radio-desktop mcp`、`radio-desktop ctl` 与内置 [Agent Skills](skills/README.md) 接入 AI Agent（Linux / macOS）。
- [开发与架构指南](docs/development.md)（英文）— 详细[专题架构图](docs/development.md#architecture)、[模块地图](docs/development.md#source-map)、检查命令与打包说明。
- [更新日志](CHANGELOG.md) · [贡献指南](CONTRIBUTING.md)（英文）

## 架构

```mermaid
flowchart LR
  MainUI["主窗口\nReact / Zustand + WebView Audio / hls.js"]
  Overlay["桌面悬浮字幕\n（独立窗口）"]
  Service["Go 应用服务\n目录 · 播客 · 网络 · ICY · 本地控制"]
  Storage[("本地数据\nSQLite · 离线音频 · 字幕缓存 · 模型")]
  Worker["独立原生 Worker\nsherpa-onnx（转写）· fxtranslate（翻译）"]
  Net["外部网络服务\nRadio Browser · 音频流 · RSS / Apple · 更新"]
  Desktop["桌面与系统集成\n托盘 · 媒体键 · Now Playing · radiodesktop://"]
  Control["后台控制（Linux / macOS）\nctl / radioctl · mcp · Agent Skills"]

  MainUI <-->|MyGo IPC / 播放控制桥接 / Fetch 与本地文件服务| Service
  MainUI -->|WebView 直连音频流| Net
  Service -->|转发字幕内容| Overlay
  Service <--> Storage
  Service <--> Worker
  Service <--> Net
  Service <--> Desktop
  Control -->|本地 Unix Socket IPC| Service
```

电台目录、收藏、历史、播客元数据与偏好保存在本地 SQLite（`radio.db`），离线播客音频、字幕缓存与可选语音模型则分目录存放于磁盘。缓存浏览与**已下载播客单集**支持离线使用；收听直播电台、未下载播客、同步目录及上报点击（目录电台开始播放时向 Radio Browser 上报一次）需要网络连接。隐私与备份见[网络与本地数据](docs/user-guide.zh-CN.md#网络与本地数据)，播放网络路径、转写字幕流程及后台控制与链接打开的专题图见[开发指南架构章节](docs/development.md#architecture)。

## 从源码构建（可选）

仅在参与开发、从源码运行或为其他架构自行打包时需要以下工具。

- **构建工具**：**Go 1.27.3 或更新版本**、**Bun 1.5.0**（与 CI 一致）以及 **Rust / Cargo**（用于构建随包内置的离线翻译 Worker；仅开发 Go/前端界面时可设置 `RADIO_SKIP_TRANSLATE_WORKER=1` 跳过）。
- **平台环境**：macOS 需要 Xcode Command Line Tools（`xcode-select --install`）；Linux 需先安装上方列出的 WebKitGTK / GTK 3 / libpulse 运行库；Windows 需要 WebView2 Runtime（打包时若未安装 NSIS，MyGo 会自动下载）。

在项目检出目录执行：

```sh
bun install --frozen-lockfile
bun run dev
```

生成桌面安装包：

```sh
bun run build
```

产物位于 `build/<平台>-<架构>/`。macOS 生成 `.app` 和 `.dmg`，Linux 生成可执行文件、`.deb`、`.rpm`、tarball、`PKGBUILD` 和单独的 `install.sh`，Windows 生成可执行文件和 NSIS `.exe` 安装包（配置 `MYGO_UPDATER_PRIVATE_KEY` 时还会生成签名更新清单、差分包与 `install.ps1`）。建议在目标系统构建，详见[开发指南](docs/development.md)（英文）。

## 参与贡献

欢迎问题反馈、翻译和聚焦的 Pull Request。请先阅读[贡献指南](CONTRIBUTING.md)（英文）；历史变更见[更新日志](CHANGELOG.md)。

## 许可证与致谢

项目原创代码与文档采用 **GPL-3.0-only**，完整条款见 [LICENSE](LICENSE)。Copyright © 2026 hmgle and Radio Desktop contributors。

第三方组件与素材保留各自许可证，见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。电台台标、曲目封面和广播内容属于各自权利人，不受应用许可证授权。

感谢 [Radio Browser](https://www.radio-browser.info/)、[MyGo](https://github.com/egoist/mygo)、[radio-cli](https://github.com/hmgle/radio-cli) 和 [mygo-cloudmusic](https://github.com/egoist/mygo-cloudmusic) 提供目录服务、框架与设计参考。

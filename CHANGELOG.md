# Changelog

## 0.13.1 — 2027-01-01

### 设置页分类分页导航与搜索重构、短音频进度条平滑动画与交互修复

- **设置页重构为侧栏分类分页与跨类搜索**：
  - 打开设置时，左侧栏切换为「返回」与 8 个扁平分类导航（**通用 / 播放 / 播客 / 字幕 / 翻译 / 存储 / 网络 / 关于**），右侧每次按需挂载当前分类页，打开设置不再一次性触发全部语音/翻译环境检测与全盘存储扫描，顶部保存状态与错误提示始终保持可见。
  - 将「离线双语字幕翻译」拆分为独立分类与组件（`TranslationSettings`），将「字幕」拆分为识别环境与模型、字幕样式、识别参数、桌面字幕、电台直播字幕 5 个清晰卡片（线程数与单段最长时长收纳至「高级」折叠区，语言、VAD 灵敏度与直播字幕配置保持直接可见）；未开启电台时移时隐藏缓冲时长选项；保留并统一所有外部与存储页跨区跳转锚点（`subtitle-settings`、`translation-settings`、`storage-settings`）。
  - 在设置页顶部新增轻量级跨分类搜索框，支持在设置页内按 `Cmd/Ctrl+F` 直接聚焦搜索而非关闭设置页，搜索状态下按 `Esc` 先清空关键词、再按 `Esc` 关闭设置，点击结果直达目标分类与分组。
- **播客/录音短音频进度条平滑动画与多端交互完善**：
  - 优化播客与录音进度条在短音频上的平滑移动（`requestAnimationFrame` 插值推进）与拖至精确结尾（EOF）的体验，并在被全屏浮层遮挡时自动暂停 `rAF` 降低空闲开销。
  - 移除对 WebKitGTK 不友好的指针捕获（pointer capture），修复失焦取消、`rAF` 恢复、多指触控取消、键盘步进基准与修饰键守卫、跨输入导航键与重叠 `keyup` 处理，以及 `Esc` 取消拖拽预览的优先级。

**Summary** — Reorganizes **Settings** into 8 flat paginated categories (**General / Playback / Podcasts / Subtitles / Translation / Storage / Network / About**) hosted in the left sidebar while settings are open, mounting each category on demand so opening Settings no longer triggers all speech/translation probes and disk scans upfront, splitting offline bilingual **Translation** into its own category, grouping **Subtitles** into 5 clear cards (moving threads and max segment duration under Advanced while keeping language, VAD sensitivity, and live subtitle controls visible), unifying cross-section jumps from Storage and player controls, and adding a lightweight cross-category settings search focused by `Cmd/Ctrl+F` (with `Esc` clearing search before closing Settings). Also improves podcast/recording scrubber smoothness on short audio and exact-EOF dragging, pauses scrubber `rAF` when occluded by full-screen overlays, and hardens pointer, touch, blur, and keyboard stepping behavior across WebKitGTK and desktop platforms.

### 升级前请注意

- **数据库结构不变（schema v10）**：从 `0.13.0` 升级无需数据库迁移；从 `0.12.2`（schema v8）或更早版本升级时仍会单向迁移至 **schema v10**（旧版将拒绝打开已升级的数据库），如需保留回退能力，请在升级前完全退出应用并按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.13.1/docs/user-guide.zh-CN.md)备份整个数据目录。

**Before upgrading** — The local database remains **schema v10** when upgrading from `0.13.0` (upgrading from `0.12.2` / schema v8 or earlier still performs the one-way migration to schema v10; quit the app and [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.13.1/docs/user-guide.md) beforehand to preserve downgrade capability).

### 验证范围

- 本地完成 Go 格式化、`CGO_ENABLED=0 go vet ./...`、`go tool mygo vet .`、Linux 侧 `darwin/arm64`、`darwin/amd64`、`windows/amd64` 跨平台编译及 `GOOS=windows`/`darwin` `go test -exec=true ./...` 校验、全量 Go 单元测试（含 `RADIO_AUDIO_TEST=1` 与一致性校验）、Rust 翻译 Worker 测试（`--locked` portable 与 SIMD）、生成代码（`country_names_gen.go`、`src/mygo.ts`、`src/locales.ts`、`locales/catalog_gen.go`）与第三方许可声明校验、发布元数据与说明提取校验（`tools/release`），以及前端 `bun run lint`（0 warning）、`bun run typecheck`、`bun run test`（48 个测试文件、493 项测试）与 `bun run build:web`；四平台（Linux x86_64、macOS arm64/amd64、Windows x64）打包与发布产物由 GitHub Actions `Release draft` 执行，Linux 桌面冒烟测试由 `Desktop smoke test` 执行。Windows 本地控制传输暂未实现，Windows 安装程序未签名，macOS 未配置 Developer ID 签名与公证，实机桌面环境下的设置页视觉适配与短音频进度条拖拽体感仍建议升级后实机确认。

## 0.13.0 — 2026-12-31

### 电台时移回听、电台录音与片段保存、专属录音库与 SQLite schema v10

- **直播电台时移回听（回听前几句）**：
  - 在「设置 → 播放与窗口」新增可选 **电台时移回听** 开关（默认关闭；关闭时日常听台继续使用系统 WebView 零额外常驻缓冲）及环形缓冲时长选项（`30 / 60 / 90 / 120 秒`，默认 `60 秒`，升级时自动兼容继承原直播暂停缓冲配置）。
  - 开启后仅在收听电台期间按需建立 Go 音频引擎与环形内存缓冲（默认 `2 秒` 延迟），退出电台或切往播客时立即释放；底栏提供 `-15s`、`+15s`、`回到直播` 与落后时长徽标，支持暂停后回听、拖动定位、同步 ICY 曲目元数据，以及在不中断重连的前提下热开启/热关闭直播实时字幕。
  - 纯 MP3 流内置原生纯 Go 解码无需 FFmpeg；AAC/HLS/Opus 等需 FFmpeg 的流在缺少 FFmpeg 时自动友好回退至系统 WebView 实时播放并给出提示。
- **电台节目录音、预录回溯与 30 秒片段保存**：
  - 播放栏新增录音按钮与下拉菜单：支持一键**从现在开始录音**；启用时移时额外支持**从 15/30/60 秒前开始录音**、**从当前收听位置开始录音**，以及按实际已收听缓冲动态显示的**保存刚听到的最多 30 秒片段**。
  - 即使未开启全局电台时移，点击录音也会通过两阶段无声预热在本次会话内临时接管至 Go 音频引擎并自动保持暂停/播放意图，绝不修改全局时移设置，也不会产生双轨播放；预热失败或取消时无痕回退，不影响原 WebView 播放与系统媒体状态。
  - 检测到可用 FFmpeg AAC 编码器时默认录制为分段式 `.m4a`（AAC-LC 128 kbps，2 秒分段刷新，结束时快速封装为 `faststart` 并校验可解码音频），无 FFmpeg 时自动无缝降级为纯 Go `.wav`；支持录制期间防系统休眠、单次最长 4 小时上限、512 MiB 剩余空间保护、30 秒内短暂断流自动重连续录并标记缺口、以及应用退出时的有界封包。
  - 所有录音写入隔离的 `.radio-desktop-staging/` 暂存目录，采用先写 WAL 提交清单（含目标路径、文件大小与 SHA-256 指纹）再通过内核原子无覆盖 `os.Link` 提交的崩溃安全机制；启动时自动恢复异常中断的录音与未完成入库的已提交文件，严格保护第三方文件并拒绝符号链接与替换文件。
- **专属「电台录音」视图与数据库 schema v10**：
  - 侧栏「电台」下新增 **电台录音** 入口，底层复用 `local_audio_items` 并升级 SQLite 至 **schema v10**（新增 `origin` 区分电台录音与手动导入的本地音频，新增 `managed` 标记应用托管所有权），不污染「本地音频」列表，也不参与播客离线下载的自动清理。
  - 电台录音完整复用续播进度、倍速、书签、离线语音转写与离线双语字幕；移除录音支持「仅从列表移除」与「删除文件（二次确认）」，物理删除前严格核对 `managed` 归属、常规文件身份、大小与修改时间，被重新定位或外部替换的文件绝不误删。
  - 「设置 → 存储」新增自定义 **电台录音保存目录** 配置（默认 `Music/Radio Desktop/Recordings`），同步更新中英文界面文案与用户/开发文档。

**Summary** — Adds opt-in **live radio timeshift/rewind** (disabled by default, configurable `30/60/90/120 s` memory ring allocated only during radio playback, `2 s` target delay, `-15s`/`+15s`/Back-to-live controls, hot-toggling live ASR without reconnecting, and automatic WebView fallback when FFmpeg is absent for non-MP3 streams), **live radio recording & quick clips** (record from now, pre-roll `15/30/60 s` or current listen position, save up to the last `30 s` heard, two-phase temporary Go takeover when timeshift is off without changing global settings, crash-safe fragmented `.m4a` AAC-LC 128 kbps via FFmpeg with pure-Go `.wav` fallback, WAL-first SHA-256 verified atomic `os.Link` commit, bounded shutdown finalization, and isolated `.radio-desktop-staging/` startup recovery), and a dedicated **Recordings** sidebar view backed by SQLite **schema v10** (`origin` + `managed` file-ownership guard, isolated from imported Local Audio and podcast storage cleanup, reusing playback progress, bookmarks, on-device transcription, and offline bilingual translation).

### 升级前请注意

- **数据库单向升级（schema v10）**：首次启动 `0.13.0` 会自动将 `radio.db` 升级至 **schema v10**（为 `local_audio_items` 新增 `origin` 来源字段与 `managed` 托管归属字段）。**旧版 Radio Desktop（`0.12.2` / schema v8 及更早版本）将拒绝打开已升级的 v10 数据库**。如需保留回退能力，请在升级前完全退出应用，并按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.13.0/docs/user-guide.zh-CN.md)备份整个数据目录。
- **录音目录文件系统要求**：为确保内核级原子无覆盖提交，录音保存目录需位于支持硬链接的本地文件系统（常见 Linux ext4/btrfs/xfs、macOS APFS、Windows NTFS 均支持）；不支持硬链接的卷（如部分 FAT32/exFAT 外接盘）在提交时会安全报错并保留原始暂存文件，建议将录音目录设为本机硬盘目录。

**Before upgrading** — First launch of `0.13.0` automatically migrates `radio.db` to **schema v10** (adding `origin` and `managed` columns to `local_audio_items`). This is a **one-way upgrade**: earlier versions (`0.12.2` / schema v8 and older) refuse to open an upgraded schema v10 database. Quit the app and [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.13.0/docs/user-guide.md) beforehand to preserve downgrade capability. For kernel-enforced atomic no-overwrite commits, keep the recordings folder on a local filesystem that supports hard links (APFS, NTFS, ext4/btrfs/xfs).

### 验证范围

- 本地完成 Go 格式化、`CGO_ENABLED=0 go vet ./...`、`go tool mygo vet .`、Linux 侧 `darwin/arm64`、`darwin/amd64`、`windows/amd64` 跨平台编译及 `GOOS=windows`/`darwin` `go test -exec=true ./...` 校验、全量 Go 单元测试（含 `RADIO_AUDIO_TEST=1`、一致性校验以及 `CGO_ENABLED=1 go test -race ./internal/liveaudio ./internal/app` 竞态与故障注入回归）、Rust 翻译 Worker 测试（`--locked` portable 与 SIMD）、生成代码（`country_names_gen.go`、`src/mygo.ts`、`src/locales.ts`、`locales/catalog_gen.go`）与第三方许可声明校验、发布元数据与说明提取校验（`tools/release`），以及前端 `bun run lint`（0 warning）、`bun run typecheck`、`bun run test`（47 个测试文件、483 项测试）与 `bun run build:web`；四平台（Linux x86_64、macOS arm64/amd64、Windows x64）打包与发布产物由 GitHub Actions `Release draft` 执行，Linux 桌面冒烟测试由 `Desktop smoke test` 执行。Windows 本地控制传输暂未实现，Windows 安装程序未签名，macOS 未配置 Developer ID 签名与公证，实机桌面环境下的长时录音、电台时移试听体感与跨版本应用内更新仍建议升级后实机确认。

## 0.12.2 — 2026-12-30

### 修复单集详情与沉浸模式字幕「恢复跟随」失效与按钮跳动

- **修复点击「手动阅读 · 恢复跟随」偶发失效或需多次点击的问题**：
  - 在共享虚拟化字幕滚动 Hook（`useVirtualizedTranscript`）中区分正常播放切换字幕与主动恢复跟随：仅在连续自动跟随期间的字幕切换启用平滑滚动，点击「恢复跟随」或沉浸模式「回到当前」改为直接瞬跳定位，同时使 `resumeFollow()` 在已处于自动跟随时保持幂等，避免沉浸模式平滑滚动中点击当前字幕误切回手动阅读。
  - 统一对所有自动跟随目标位置取整（`Math.round`），保留手动阅读锚点与高度索引的浮点精度，修复 WebKit 引擎（WebKitGTK / WKWebView）在小数滚动目标末尾交替上报相邻两个整数帧导致 `onScroll` 误判为用户手动滚动的问题。
  - 持续跟踪自动跟随稳定目标（`followTarget`）并设置 `±1px` 渲染误差容差，同时移除自动跟随末尾的相邻帧 `< 0.5px` 忽略分支，确保累计超过 `1px` 的连续亚像素手动滚动仍能及时退出自动跟随；将平滑动画被打断后的残留帧保护改为连续两帧 `requestAnimationFrame` 稳定后自动过期（并在每次纠正残留偏移后重新计时，明确用户输入或大幅滚动条拖动立即撤销保护）。
- **稳定单集详情字幕跟随按钮布局**：
  - 将「单集详情 → 字幕」工具栏中的「自动跟随 / 手动阅读 · 恢复跟随」按钮改为 `inline-grid` 同格双文案占位（非激活文案隐藏且标记 `aria-hidden`），切换状态时不再因按钮宽度变化引起工具栏折行跳动。
  - 补充覆盖近距离恢复瞬跳、精确 `.5px` 目标取整、`±1px` 末帧抖动与连续亚像素滚动、跨帧动画打断保护、短列表 `domOffset` 与沉浸模式动画中点击当前句的回归测试。

**Summary** — Fixes intermittent failures (or needing multiple clicks) when clicking **Manual reading · Resume follow** in **Episode Details → Subtitles** (and related Zen Mode click-during-smooth-scroll edge cases). `useVirtualizedTranscript` now restricts native smooth scrolling to continuous auto-follow cue transitions while jumping instantaneously on manual-to-follow resume, makes `resumeFollow()` idempotent when already following, uniformly rounds auto-follow scroll targets to integers to prevent WebKit fractional-target integer-neighbour oscillation, tracks a stable `followTarget` with `±1px` settle tolerance without swallowing cumulative subpixel manual scrolls, and guards interrupted smooth animations across two consecutive stable `requestAnimationFrame` ticks; the Episode Details follow toggle button also uses an `inline-grid` overlay so switching labels never reflows the toolbar.

### 升级前请注意

- **数据库结构不变（schema v8）**：从 `0.12.0` / `0.12.1` 升级无需数据库迁移；从 `0.11.3`（schema v7）或更早版本升级时仍会单向迁移至 **schema v8**（旧版将拒绝打开升级后的数据库），如需保留回退能力，请在升级前完全退出应用并按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.12.2/docs/user-guide.zh-CN.md)备份整个数据目录。

**Before upgrading** — The local database remains **schema v8** when upgrading from `0.12.0` / `0.12.1` (upgrading from `0.11.3` / schema v7 or earlier still performs the one-way migration to schema v8; quit the app and [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.12.2/docs/user-guide.md) beforehand to preserve downgrade capability).

### 验证范围

- 本地完成 Go 格式化、`CGO_ENABLED=0 go vet ./...`、`go tool mygo vet .`、Linux 侧 `darwin/arm64`、`darwin/amd64`、`windows/amd64` 跨平台编译及 `GOOS=windows`/`darwin` `go test -exec=true ./...` 校验、全量 Go 单元测试（含 `RADIO_AUDIO_TEST=1` 与一致性校验）、Rust 翻译 Worker 测试（`--locked` portable 与 SIMD）、生成代码（`country_names_gen.go`、`src/mygo.ts`、`src/locales.ts`、`locales/catalog_gen.go`）与第三方许可声明校验、发布元数据与说明提取校验（`tools/release`），以及前端 `bun run lint`（0 warning）、`bun run typecheck`、`bun run test`（46 个测试文件、477 项测试）与 `bun run build:web`；此外在离屏 WebKitGTK 2.54 环境下验证了平滑跟随时暂停再恢复、沉浸模式动画中点击当前字幕及中英文按钮布局稳定性。四平台（Linux x86_64、macOS arm64/amd64、Windows x64）打包与发布产物由 GitHub Actions `Release draft` 执行，Linux 桌面冒烟测试由 `Desktop smoke test` 执行。Windows 本地控制传输暂未实现，Windows 安装程序未签名，macOS 未配置 Developer ID 签名与公证，完整桌面应用及 macOS WKWebView 下的字幕跟随体感仍建议升级后实机确认。

## 0.12.1 — 2026-12-30

### 补齐单集详情完整字幕 SenseVoice 逐字/逐词跟读高亮与可读性优化

- **单集详情完整字幕接入逐字 / 逐词跟读高亮**：
  - 在「单集详情 → 字幕」（完整字幕列表，覆盖已订阅播客与本地音频）接入 SenseVoice 逐字/逐词跟读高亮，复用共享 `TimedCaptionText`、实时 VOD 时钟修订与句界调度器，与悬浮实时字幕条、沉浸模式和独立桌面字幕保持一致体验。
  - 新增适配浅/深色主题与高亮行底色的列表配色变体（`variant="list"`），已读/当前/未读字词、活动行译文与时间戳均满足高对比度可读性要求，并为当前朗读字词提供无布局偏移的下划线视觉标记；句末进入静默间隔锚点时无缝回退整句显示且无颜色跳变。
  - 严格沿用既有回退与无障碍规则：对 Qwen3、RSS/导入字幕、仅译文模式、多句重叠、静默停顿或开启「减少动态效果」自动回退整句高亮，双语模式下原文逐字高亮、译文保持清晰静态展示，重叠字幕仅对主活动行声明唯一 `aria-current="true"`。
- **渲染开销与实时时钟边界完善**：
  - 关闭逐字高亮时跳过播放状态订阅与时钟/句界调度以保持零额外重绘；开启并在 live VOD 时钟播放中时去重 `4Hz` `timeupdate` 追赶渲染与重复行高测量，并缓存 `hasTranslations` 判断。
  - 完善 `useVodClockRevision`：在持续 `seeking`/`buffering` 期间响应小幅跨句位置变化，并在 live VOD 时钟中途恢复可用时及时刷新修订以重启逐词定时器。
  - 同步更新中英文用户指南与 README 中的逐字高亮覆盖范围说明。

**Summary** — Completes **SenseVoice word-level highlighting** coverage by bringing progressive word/character highlighting to the **Episode Details → Subtitles** full transcript list (for both subscribed podcasts and local audio) via shared `TimedCaptionText`, live VOD clock revisions, and exact cue-boundary scheduling. Adds a dedicated high-contrast light/dark `list` palette with a zero-layout-shift accent underline on the active word and accessible active-row translation/timestamp contrast; preserves automatic full-line fallback for silence anchors, overlapping cues (with a single `aria-current="true"` on the primary active row), Qwen3, RSS/imported captions, translated-only mode, and Reduced Motion; eliminates duplicate renders/measurements on `timeupdate` catch-up and disabled `playState` toggles; and fixes `useVodClockRevision` edge cases for small cross-cue updates during sustained seeking/buffering and mid-cue live clock recovery.

### 升级前请注意

- **数据库结构不变（schema v8）**：从 `0.12.0` 升级无需数据库迁移；从 `0.11.3`（schema v7）或更早版本升级时仍会单向迁移至 **schema v8**（旧版将拒绝打开升级后的数据库），如需保留回退能力，请在升级前完全退出应用并按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.12.1/docs/user-guide.zh-CN.md)备份整个数据目录。

**Before upgrading** — The local database remains **schema v8** when upgrading from `0.12.0` (upgrading from `0.11.3` / schema v7 or earlier still performs the one-way migration to schema v8; quit the app and [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.12.1/docs/user-guide.md) beforehand to preserve downgrade capability).

### 验证范围

- 本地完成 Go 格式化、`CGO_ENABLED=0 go vet ./...`、`go tool mygo vet .`、Linux 侧 `darwin/arm64`、`darwin/amd64`、`windows/amd64` 跨平台编译及 `GOOS=windows`/`darwin` `go test -exec=true ./...` 校验、全量 Go 单元测试（含 `RADIO_AUDIO_TEST=1` 与一致性校验）、Rust 翻译 Worker 测试（`--locked` portable 与 SIMD）、生成代码（`country_names_gen.go`、`src/mygo.ts`、`src/locales.ts`、`locales/catalog_gen.go`）与第三方许可声明校验、发布元数据与说明提取校验（`tools/release`），以及前端 `bun run lint`（0 warning）、`bun run typecheck`、`bun run test`（46 个测试文件、473 项测试）与 `bun run build:web`；四平台（Linux x86_64、macOS arm64/amd64、Windows x64）打包与发布产物由 GitHub Actions `Release draft` 执行，Linux 桌面冒烟测试由 `Desktop smoke test` 执行。Windows 本地控制传输暂未实现，Windows 安装程序未签名，macOS 未配置 Developer ID 签名与公证，实机浅/深色主题下完整字幕逐词高亮体感及跨版本应用内更新仍建议升级后实机确认。

## 0.12.0 — 2026-12-30

### SenseVoice 逐词高亮、全链路性能优化与 SQLite schema v8

- **SenseVoice 逐词高亮与模型列表收口**：
  - 为默认 `sensevoice-small-int8` 提取并持久化紧凑字词时间戳（与显示开关解耦，不改变既有字幕缓存键、断点与导入导出格式，并具备 32 KiB JSON 解码上限与 fail-open 容错），在「设置 → 字幕与语音识别」新增 **逐词高亮（SenseVoice）** 开关（默认关闭），覆盖悬浮实时字幕条、沉浸模式（Zen Mode）、独立桌面字幕浮窗以及直播电台延迟同步字幕。
  - 统一主窗口与桌面字幕浮窗的时钟推进模型（区分播放意图与时间推进、消除缓冲/拖拽期间的错误外推并加入静音退避与有界追赶）；对 Qwen3、RSS/导入字幕、仅译文模式、截断行与「减少动态效果」自动回退整句显示。
  - 移除 `sensevoice-small-yue-int8` 独立模型；老版本已保存的 `sensevoice-small-yue-int8` 设置在启动时自动迁移至官方多语种 `sensevoice-small-int8`（主模型自动切为粤语 `yue`，直播专用模型显式迁移至 `sensevoice-small-int8`）。
- **数据库 schema v8 与检索/同步加速**：
  - 升级本地 SQLite 数据库至 **schema v8**，新增部分覆盖目录索引（`idx_stations_country_catalog`、`idx_stations_custom_bitrate_catalog`）与播客单集 FTS5 全文索引（`podcast_episodes_fts` 及条件增量触发器），显著提升电台筛选、播客单集检索与批量 M3U 订阅同步性能。
- **音频解码、语音转写、离线翻译与播客引擎优化**：
  - 为纯 Go MP3 窗口解码加入采样级精确 HTTP Range 定位与 SIMD 重采样，语音 Worker 通过能力协商启用内联二进制 PCM IPC（并保留临时 `.pcm` 文件回退），复用到期探测/翻译缓存并保持增量快照与差异更新一致。
  - 消除播客与控制服务层空闲轮询及状态广播风暴，引入受内存预算约束的共享字幕 LRU 缓存（计入字词时间戳内存占用），改用流式 HTML/XML 解析与复用 HTTP 连接池，并收口下载自动清理时的缺失文件对账逻辑。
- **控制 IPC、前端渲染优化与代码精简**：
  - 优化本地控制 IPC 缓冲池与无锁设置读取，防止非幂等 IPC 重放，修复暂停态 seek 广播与音量事件合并；统一前端虚拟滚动/Fenwick 高度索引、字幕合成与播客状态管理，精简桌面字幕浮窗与 HLS 包体积（保留完整 `hls.js` 音轨能力），补齐静音/音量/倍速状态同步与设置页懒加载滚动，同时系统性重构精简前后端冗余代码。

**Summary** — Adds opt-in **SenseVoice word-level highlighting** (`sensevoice-small-int8`, disabled by default) across the live subtitle bar, Zen mode, desktop caption overlay, and delayed live radio subtitles with unified advancing-clock synchronization and fail-open compact word timing persistence, while retiring `sensevoice-small-yue-int8` with automatic migration to `sensevoice-small-int8` (`yue`). Delivers broad performance and maintainability improvements across storage, media, podcasts, local control, and the frontend: upgrades SQLite to **schema v8** (partial covering catalog indexes and `podcast_episodes_fts` FTS5 search), adds sample-exact MP3 Range seeking, SIMD resampling, negotiated binary PCM IPC for the speech worker, consistent incremental translation caching, a memory-budgeted shared transcript LRU, streaming HTML/XML parsing, lock-free settings, pooled IPC without non-idempotent replay, coalesced playback/volume broadcasts, faster virtualized transcript scrolling, and smaller frontend/overlay bundles.

### 升级前请注意

- **数据库单向升级（schema v8）**：首次启动 `0.12.0` 会自动将 `radio.db` 升级至 **schema v8**（新增部分覆盖目录索引与播客单集 FTS5 全文检索表 `podcast_episodes_fts`）。**旧版 Radio Desktop（`0.11.3` / schema v7 及更早版本）将拒绝打开已升级的 v8 数据库**。如需保留回退能力，请在升级前完全退出应用，并按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.12.0/docs/user-guide.zh-CN.md)备份整个数据目录。
- **旧粤语模型设置自动迁移**：此前选用 `sensevoice-small-yue-int8` 的配置将在升级后自动迁移为 `sensevoice-small-int8`（主模型切换为 `yue` 语种）；已下载的旧模型文件如需释放空间可手动在数据目录 `speech/` 中清理。

**Before upgrading** — First launch of `0.12.0` automatically migrates `radio.db` to **schema v8** (adding partial covering catalog indexes and `podcast_episodes_fts` FTS5 search). This is a **one-way upgrade**: earlier versions (`0.11.3` / schema v7 and older) refuse to open an upgraded schema v8 database. Quit the app and [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.12.0/docs/user-guide.md) beforehand to preserve downgrade capability. Legacy `sensevoice-small-yue-int8` settings are automatically migrated to `sensevoice-small-int8` (`yue`).

### 验证范围

- 本地完成 Go 格式化、`CGO_ENABLED=0 go vet ./...`、`go tool mygo vet .`、Linux 侧 `darwin/arm64`、`darwin/amd64`、`windows/amd64` 跨平台编译校验、全量 Go 单元测试（含 `RADIO_AUDIO_TEST=1`、一致性校验与核心受影响包 `-race` 竞态回归）、Rust 翻译 Worker 测试（`--locked` portable 与 SIMD）、生成代码（`country_names_gen.go`、`src/mygo.ts`、`src/locales.ts`、`locales/catalog_gen.go`）与第三方许可声明校验、发布元数据与说明提取校验（`tools/release`），以及前端 `bun run lint`（0 warning）、`bun run typecheck`、`bun run test`（46 个测试文件、469 项测试）与 `bun run build:web`；四平台（Linux x86_64、macOS arm64/amd64、Windows x64）打包与发布产物由 GitHub Actions `Release draft` 执行，Linux 桌面冒烟测试由 `Desktop smoke test` 执行。Windows 本地控制传输暂未实现，Windows 安装程序未签名，macOS 未配置 Developer ID 签名与公证，macOS/Windows 实机安装包、逐词高亮与播客/直播长时播放体感及跨版本应用内更新仍建议升级后实机确认。

## 0.11.3 — 2026-12-28

### 提升默认本地语音识别召回率与 Silero VAD 边界完整性

- **默认 SenseVoice 模型增加有界 VAD 上下文留白（Context Padding）**：
  - 在原生 `sherpa-onnx` + Silero VAD 分段识别路径（`--chunks`）中，针对官方默认 `sensevoice-small-int8` 为每个检测到的语音核心段左右各补齐最多 **250 ms**（`4000` 采样点）的声学上下文，显著减少弱起音、句首爆破音与句尾收音被 VAD 裁切导致的漏词和吞字。
  - 先收集并裁剪全部有效 VAD 核心段至真实 PCM 边界（去除 Silero VAD 512 采样帧末尾补零越界）及有效窗口 `[clipLo, clipHi)`（裁剪后若全零则跳过），再按相邻语音段中点钳制左右留白边界，从根源避免相邻段重叠和跨段重复字词，同时省去留白路径上的冗余 VAD 缓冲区拷贝。
  - 严格限定在官方 `sensevoice-small-int8` 启用，并将对应分段转写断点标识（`SourceKey`）升至 `:clip3`，自动隔离旧 `:clip2` 未完成断点并保留已完成字幕缓存，不改变粤语专用 `sensevoice-small-yue-int8` 与 `qwen3-asr-0.6b-int8` 既有行为。
- **默认语音检测灵敏度切换为高召回并完善设置与文档联动**：
  - 将官方 `sensevoice-small-int8` 的默认 Silero VAD 灵敏度从标准保守（`0.50 / 0.25 s`）切换为 **高召回（`0.30 / 0.12 s`）**，改善弱音英语、中英混说与快速切换语句的检出率；保留「标准（保守）」选项，并完整保留升级前已显式保存为 `standard` 的用户偏好。
  - 在「设置 → 字幕与语音识别」中，当全局模型或「直播专用模型」任一选用官方 `sensevoice-small-int8` 时均保持「语音检测灵敏度」可调，并同步更新中英文界面提示、用户指南与 README 中的默认灵敏度及直播同步延迟（4–20 秒）说明。

**Summary** — Improves local speech recognition recall and utterance boundary preservation for the default `sensevoice-small-int8` model by adding bounded 250 ms left/right acoustic context padding around Silero VAD segments in `--chunks` mode—clamped at adjacent-segment midpoints to prevent cross-segment overlaps and duplicates, stripped of 512-frame EOF zero-padding overrun, re-checked for post-clip silence, isolated from older `:clip2` partial checkpoints via `:clip3` (leaving completed transcript caches untouched), and avoiding redundant VAD buffer copies. Switches the default official SenseVoice VAD profile from conservative `standard` (`0.50 / 0.25 s`) to `high-recall` (`0.30 / 0.12 s`) while preserving explicitly saved `standard` preferences and keeping `sensevoice-small-yue-int8` and `qwen3-asr-0.6b-int8` unchanged, keeps the VAD sensitivity control enabled whenever either the global or dedicated live model is official SenseVoice, and aligns bilingual UI copy, user guides, and READMEs (including the 4–20 s live delay range).

### 升级前请注意

- **数据库结构不变（schema v7）**：从 `0.11.0` / `0.11.1` / `0.11.2` 升级无需数据库迁移；从 `0.10.1`（schema v6）或更早版本升级时仍会单向迁移至 **schema v7**（旧版将拒绝打开升级后的数据库），如需保留回退能力，请在升级前完全退出应用并按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.11.3/docs/user-guide.zh-CN.md)备份整个数据目录。

**Before upgrading** — The local database remains **schema v7** when upgrading from `0.11.0`, `0.11.1`, or `0.11.2` (upgrading from `0.10.1` / schema v6 or earlier still performs the one-way migration to schema v7; quit the app and [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.11.3/docs/user-guide.md) beforehand to preserve downgrade capability).

### 验证范围

- 本地完成 Go 格式化、`CGO_ENABLED=0 go vet ./...`、`go tool mygo vet .`、Linux 侧 `darwin/arm64`、`darwin/amd64`、`windows/amd64` 跨平台编译校验、全量 Go 单元测试（含 `RADIO_AUDIO_TEST=1`、一致性校验与受影响包 `-race` 竞态回归）、真实 `cmd/radio-speech-worker` 多语种音频边界与无重叠端到端实测、Rust 翻译 Worker 测试（`--locked` portable 与 SIMD）、生成代码与第三方许可声明校验、发布元数据与说明提取校验（`tools/release`），以及前端 `bun run lint`（0 warning）、`bun run typecheck`、`bun run test`（43 个测试文件、446 项测试）与 `bun run build:web`；四平台（Linux x86_64、macOS arm64/amd64、Windows x64）打包与发布产物由 GitHub Actions `Release draft` 执行，Linux 桌面冒烟测试由 `Desktop smoke test` 执行。Windows 本地控制传输暂未实现，Windows 安装程序未签名，macOS 未配置 Developer ID 签名与公证，macOS/Windows 实机安装包、长播客/直播实机转写体感及跨版本应用内更新仍建议升级后实机确认。

## 0.11.2 — 2026-12-28

### 修复播客播完后回退再播放起点重置与进度条小数秒末尾映射

- **播客播完后回退或拖动再播放保持选定位置**：
  - 修复播客单集自然播完进入空闲态后，点击「-15s」、使用方向键回退或拖动进度条再点击播放时，新建会话忽略回退位置并跳回开头的问题：将手动定位后的位置通过 `PodcastPlayEpisodeAt` / `PodcastPlayTransient` 同步传给新会话（同时保持系统媒体控件 Now Playing 起点与前端进度一致），而播完后直接点击播放仍按原有逻辑从头重播。
  - 统一 `idle`、`ready` 与 `failed` 状态下的待播放定位生命周期：起播 RPC 期间追加的新 seek 以最后一次操作为准且在提交时清理，不再向下一轮播完重播泄漏；起播失败时保留待播放定位以支持错误提示重试与再次点击播放（且不误触发深链提示，也不覆盖用户随后产生的新 seek）；手动标记「已播/未播」、执行「停止」或自然播完均自动清理对应待播放定位，同时保持「手动停止」后不破坏原有已保存进度。
- **统一三处播客进度条的小数秒末尾映射**：
  - 在底栏迷你进度条、正在播放详情页与沉浸模式（Zen Mode）中统一通过 `resolveScrubberSeekSec` 将 `step=1` 滑块最右端可达整数步长映射回精确音频时长，修复带小数秒时长（如 `600.4s`）的剧集播完后回拖再拖回最右端无法清除回退定位的问题，同时不影响字幕、书签与章节的精确跳转。

**Summary** — Fixes podcast replay after natural completion resetting to the start when seeking back (e.g. `-15s`, arrow keys, or scrubber drag) before pressing Play, passing the chosen position to the new session (`PodcastPlayEpisodeAt` / `PodcastPlayTransient`) so backend progress and OS Now Playing stay in sync while keeping direct replay unchanged. Unifies pending-seek handling across `idle`, `ready`, and `failed` states—clearing on session commit, EOF, stop, and explicit played/unplayed marks, honoring in-flight seeks without leaking to subsequent replays, restoring pending seeks across start failures without triggering false deep-link notices, and mapping the rightmost `step=1` scrubber tick in PlayerBar, Now Playing, and Zen Mode back to exact fractional durations.

### 升级前请注意

- **数据库结构不变（schema v7）**：从 `0.11.0` / `0.11.1` 升级无需数据库迁移；从 `0.10.1`（schema v6）或更早版本升级时仍会单向迁移至 **schema v7**（旧版将拒绝打开升级后的数据库），如需保留回退能力，请在升级前完全退出应用并按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.11.2/docs/user-guide.zh-CN.md)备份整个数据目录。

**Before upgrading** — The local database remains **schema v7** when upgrading from `0.11.0` or `0.11.1` (upgrading from `0.10.1` / schema v6 or earlier still performs the one-way migration to schema v7; quit the app and [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.11.2/docs/user-guide.md) beforehand to preserve downgrade capability).

### 验证范围

- 本地完成 Go 格式化、`CGO_ENABLED=0 go vet ./...`、`go tool mygo vet .`、Linux 侧 `darwin/arm64`、`darwin/amd64`、`windows/amd64` 跨平台编译校验、全量 Go 单元测试（含 `RADIO_AUDIO_TEST=1` 与一致性校验）、Rust 翻译 Worker 测试（`--locked` portable 与 SIMD）、生成代码与第三方许可声明校验、发布元数据与说明提取校验（`tools/release`），以及前端 `bun run lint`（0 warning）、`bun run typecheck`、`bun run test`（43 个测试文件、445 项测试）与 `bun run build:web`；四平台（Linux x86_64、macOS arm64/amd64、Windows x64）打包与发布产物由 GitHub Actions `Release draft` 执行，Linux 桌面冒烟测试由 `Desktop smoke test` 执行。Windows 本地控制传输暂未实现，Windows 安装程序未签名，macOS 未配置 Developer ID 签名与公证，桌面客户端实机播完回退试听及跨版本应用内更新仍建议升级后实机确认。

## 0.11.1 — 2026-12-27

### 修复 macOS 程序坞窗口恢复、完善原生窗口菜单与桌面字幕关闭同步

- **macOS 程序坞（Dock）点击与原生最小化主窗口恢复**：
  - 修复关闭主窗口隐藏到托盘后，点击 macOS 程序坞图标无法重新显示主窗口的问题：注册 macOS `App.OnActivate` 回调并显式通过主窗口句柄恢复，不依赖 `hasVisibleWindows`（避免桌面字幕浮窗可见或主窗口原生最小化时被误判），并在应用退出过程中安全跳过恢复。
  - 在主窗口统一恢复路径中补充 `IsMinimized()` → `Restore()`，使点击程序坞图标、托盘菜单、`Cmd+0` 与深链接均可正确还原通过黄色按钮或 `Cmd+M` 最小化的主窗口。
- **补全 macOS 原生菜单、快捷恢复入口与程序坞右键菜单**：
  - 保持 macOS 原生应用切换语义：`Cmd+Tab` 切回 Radio Desktop 时保持已关闭的主窗口隐藏，避免打断后台收听；在窗口菜单新增 **显示主窗口（`Cmd+0`）**，在应用菜单补齐标准 **`Cmd+H`**（隐藏整个应用，含桌面字幕浮窗）、隐藏其他与显示全部，在文件菜单补齐 **`Cmd/Ctrl+W`**（关闭当前窗口）。
  - 将托盘菜单的「显示主窗口」调整至第一项，并在 macOS 上同步维护程序坞图标右键菜单（提供显示主窗口、播放控制与桌面字幕开关）。
- **桌面字幕浮窗原生关闭同步与生命周期加固**：
  - 为桌面字幕浮窗接入 `OnClose` / `OnClosed` 处理：当焦点位于字幕浮窗并按下 `Cmd/Ctrl+W` 时拦截原生销毁并同步更新持久化设置，持久化失败时保持窗口与设置一致，退出销毁时保留原有开启偏好，并避免旧关闭回调覆盖并发到达的新开启请求或被旧窗口关闭通知误影响。
  - 为桌面字幕 `OnReadyToShow` 增加控制器开启状态与当前窗口身份校验，防止窗口尚未加载完成就被关闭后又被延迟的 ready 回调重新弹出。

**Summary** — Fixes macOS Dock icon click failing to reopen a hidden or natively minimized main window (handling `App.OnActivate` via the explicit main window handle regardless of visible caption overlay state, plus `Restore()` for minimized windows), completes standard macOS menu roles (`Cmd+H`, `Cmd/Ctrl+W`, and Window → Show main window `Cmd+0`), puts Show main window first in the tray menu with a synced macOS Dock context menu, and hardens desktop caption overlay close/ready synchronization against persistence failures, stale window callbacks, and concurrent reopens.

### 升级前请注意

- **数据库结构不变（schema v7）**：从 `0.11.0` 升级无需数据库迁移；从 `0.10.1`（schema v6）或更早版本升级时仍会单向迁移至 **schema v7**（旧版将拒绝打开升级后的数据库），如需保留回退能力，请在升级前完全退出应用并按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.11.1/docs/user-guide.zh-CN.md)备份整个数据目录。

**Before upgrading** — The local database remains **schema v7** when upgrading from `0.11.0` (upgrading from `0.10.1` / schema v6 or earlier still performs the one-way migration to schema v7; quit the app and [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.11.1/docs/user-guide.md) beforehand to preserve downgrade capability).

### 验证范围

- 本地完成 Go 格式化、`CGO_ENABLED=0 go vet ./...`、`go tool mygo vet .`、Linux 侧 `darwin/arm64`、`darwin/amd64`、`windows/amd64` 跨平台编译校验、全量 Go 单元测试（含 `RADIO_AUDIO_TEST=1`、一致性校验与受影响包 `-race` 竞态回归）、Rust 翻译 Worker 测试（`--locked` portable 与 SIMD）、生成代码与第三方许可声明校验、发布元数据与说明提取校验（`tools/release`），以及前端 `bun run lint`（0 warning）、`bun run typecheck`、`bun run test` 与 `bun run build:web`；四平台（Linux x86_64、macOS arm64/amd64、Windows x64）打包与发布产物由 GitHub Actions `Release draft` 执行，Linux 桌面冒烟测试由 `Desktop smoke test` 执行。Windows 本地控制传输暂未实现，Windows 安装程序未签名，macOS 未配置 Developer ID 签名与公证，macOS 实机 Dock 恢复/`Cmd+0`/`Cmd+H`/`Cmd+W`/桌面字幕交互、Windows 实机安装包及跨版本应用内更新仍建议升级后实机确认。

## 0.11.0 — 2026-12-26

### 远程 M3U 电台列表订阅与播客发现 Top 200 渐进榜单

- **远程扩展 M3U 电台列表订阅与每日自动更新（SQLite schema v7）**：
  - 侧栏「电台」新增 **电台订阅** 视图，支持订阅远程 HTTP(S) 扩展 M3U 电台列表（按内容识别，兼容 `.txt` 或无后缀地址），自动识别并拒绝单台 HLS 清单并引导改用「添加电台」或「播放链接」。
  - 订阅前预览支持编辑源名称、查看解析到的有效电台数与开关 **每 24 小时自动更新**（默认开启，支持按源独立关闭与手动刷新），重复订阅同一 URL 自动定位到已有源；遵循应用网络代理策略、阻止公网地址重定向至本机/内网，且不预抓条目音频流或 EPG。
  - 新增 `station_sources` 表及订阅归属字段（`schema v7`），保留原始列表顺序、台标、`tvg-id` 与分组信息，按源 1:1 匹配更新并去重相同条目，与 Radio Browser 发现目录及目录同步严格隔离；列表下架或退订后自动保留已收藏与收听过的电台作为可搜索归档记录。
- **播客发现页 Top 200 热门榜单渐进加载与浏览增强**：
  - 将 Apple Podcasts 地区与 19 个分类榜单后端快照上限从 100 扩展至 **Top 200**（复用现有内存缓存并保留原始排名与跳号语义；CLI / MCP `podcasts.charts` 保持既有 `1..100` 参数契约不变）。
  - 热门榜单采用每批 24 条的 `IntersectionObserver` 自动渐进滚动加载 +「加载更多」按钮兜底，支持短榜（如不足 200 条）与空榜清晰状态提示及封面图片懒加载；「随便看看」改为基于 Top 200 候选池单轮一次洗牌、每次追加 12 个不重复节目并支持「重新洗牌」。
  - 新增 **排名区间快速跳转**（如 `1–50`、`51–100`、`101–150`、`151–200`，短榜按实际最高排名截断）、**「隐藏已订阅」开关**（全部隐藏时提供恢复入口）与滚动后的悬浮 **「回到顶部」** 按钮；进入未订阅内联详情、已订阅节目页或切换侧栏再返回发现页时，自动恢复已展开数量、滚动位置（跨响应式列数断点时按锚点对齐）与键盘焦点，并消除外部订阅同步竞态。

**Summary** — Adds remote extended M3U radio playlist subscriptions with daily auto-refresh (SQLite `schema v7`, strict isolation from Radio Browser sync, and archive preservation for favorited/played stations) and upgrades Podcast Discover regional/category charts to Apple's Top 200 with progressive 24-item scroll loading, single-shuffle 12-item Surprise Me batches, rank range quick jumps, a Hide subscribed toggle, scroll/focus restoration on return from show details, and race-free external subscription synchronization (keeping CLI/MCP `1..100` contracts unchanged).

### 升级前请注意

- **数据库单向升级（schema v7）**：首次启动 `0.11.0` 会自动将 `radio.db` 升级至 **schema v7**（新增 `station_sources` 表及电台订阅字段）。**旧版 Radio Desktop（`0.10.1` / schema v6 及更早版本）将拒绝打开已升级的 v7 数据库**。如需保留回退能力，请在升级前完全退出应用，按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.11.0/docs/user-guide.zh-CN.md)备份整个数据目录。

**Before upgrading** — First launch of `0.11.0` automatically migrates `radio.db` to **schema v7** (adding `station_sources` and subscription columns). This is a **one-way upgrade**: earlier versions (`0.10.1` / schema v6 and older) refuse to open an upgraded schema v7 database. Quit the app and [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.11.0/docs/user-guide.md) beforehand to preserve downgrade capability.

### 验证范围

- 本地完成 Go 格式化、`CGO_ENABLED=0 go vet ./...`、`go tool mygo vet .`、Linux 侧 `darwin/arm64`、`darwin/amd64`、`windows/amd64` 跨平台编译校验、全量 Go 单元测试（含一致性校验与受影响包 `-race` 竞态回归）、Rust 翻译 Worker 测试（`--locked`）、发布元数据与说明提取校验（`tools/release`），以及前端 `bun run lint`（0 warning）、`bun run typecheck`、`bun run test`（43 个测试文件）与 `bun run build:web`；四平台（Linux x86_64、macOS arm64/amd64、Windows x64）打包与发布产物由 GitHub Actions `Release draft` 执行，Linux 桌面冒烟测试由 `Desktop smoke test` 执行。Windows 本地控制传输暂未实现，Windows 安装程序未签名，macOS 未配置 Developer ID 签名与公证，macOS/Windows 实机安装包、桌面多宽度缩放回位及跨版本应用内更新仍建议升级后实机确认。

## 0.10.1 — 2026-12-25

### 修复桌面 GUI 启动环境下直播电台字幕 FFmpeg 路径解析

- **统一桌面启动环境下的 FFmpeg 路径解析**：
  - 修复 macOS 等桌面 GUI 启动方式因继承精简 `PATH`（缺少 `/opt/homebrew/bin`、`/usr/local/bin`、`~/.local/bin` 等常见安装目录）导致开启 AAC / HLS / Opus 等直播电台实时字幕时无法启动默认 `ffmpeg` 的问题。
  - 将 FFmpeg 可执行路径归一化与查找逻辑集中收口至 `speech.Config.ResolvedFFmpegPath()`（空白配置默认回退 `ffmpeg`、支持 `~/` 主目录展开及常见平台工具目录查找），在直播字幕回退拉流、播客分段解码/探测与环境自检中保持一致行为。
  - 补充受限 `PATH`（并隔离 `XDG_BIN_HOME`）下的直播 FFmpeg 查找回归测试，覆盖空白配置、默认 `ffmpeg` 与 `~/` 显式路径场景。

**Summary** — Fixes live radio subtitle FFmpeg fallback failures on GUI launches (such as macOS Finder/LaunchServices) that inherit a minimal `PATH` without Homebrew or common user bin directories. Centralizes FFmpeg path normalization and lookup in `speech.Config.ResolvedFFmpegPath()` across live radio ingest, podcast decoding/probing, and speech diagnostics, and adds restricted-`PATH` regression tests (isolated from `XDG_BIN_HOME`).

### 升级前请注意

- **数据库结构不变（schema v6）**：从 `0.9.0` / `0.9.1` / `0.10.0` 升级无需数据库迁移；从 `0.8.1` 或更早版本升级时仍会单向迁移至 **schema v6**，建议升级前先按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.10.1/docs/user-guide.zh-CN.md)备份整个数据目录。

**Before upgrading** — The local database remains **schema v6** when upgrading from `0.9.0`, `0.9.1`, or `0.10.0` (upgrading from `0.8.1` or earlier still performs the one-way migration to schema v6; [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.10.1/docs/user-guide.md) beforehand to preserve downgrade capability).

### 验证范围

- 本地完成 Rust 翻译 Worker（portable 与 SIMD 特性 `--locked`）、Go 格式化、`go vet`、`mygo vet`、Linux 侧 `darwin/arm64`、`darwin/amd64`、`windows/amd64` 跨平台编译校验、全量 Go 单元测试（含 `RADIO_AUDIO_TEST=1` 与受影响包 `-race` 竞态回归）、生成代码与第三方许可声明校验、发布元数据校验，以及前端 `bun run lint`、`bun run typecheck`、`bun run test` 与 `bun run build:web`；四平台（Linux x86_64、macOS arm64/amd64、Windows x64）打包、Linux 桌面冒烟测试与发布产物由 GitHub Actions 执行。Windows 本地控制传输暂未实现，Windows 安装程序未签名，macOS 未配置 Developer ID 签名与公证，macOS/Windows 实机安装包、桌面 GUI 启动下的 macOS Homebrew FFmpeg 实机联动、以及跨版本应用内更新仍建议升级后实机确认。

## 0.10.0 — 2026-12-25

### 直播电台延迟同步字幕与离线流式双语翻译

- **直播电台本地实时字幕（可调 6–12 秒同步延迟）**：
  - 播放直播电台时，点击播放栏 **CC** 按钮、按 `C` 键或在「设置 → 字幕与语音识别 → 直播电台实时字幕」开启后，应用自动切换至延迟同步播放通道，使字幕在本地完成语音识别与翻译后与播音精准对齐（默认 8 秒延迟，支持 6–12 秒及单独指定直播语音模型）。
  - 全链路内置原生 MP3 流解码与内联 ICY 曲名/封面解复用，针对 AAC、HLS、Opus 等流自动回退可选 FFmpeg 并将流经签名回环中继（保留受控媒体分片扩展名以兼容 HLS），遵循应用网络代理策略；引入无锁/有界共享环形缓冲、抗混叠 FIR 降采样与独立 ASR 追赶消费者，ASR 冷启动或过载绝不阻塞播音，支持暂停跨重连保活、音画对齐「跳回直播」与异常退避后完整资源回收。
  - 在原生 `sherpa-onnx` + Silero VAD Worker 中新增流式 `--live` 帧协议模式：支持句首 pre-roll 保护、连续无停顿讲话时的有界强切与右边界 holdback、基于共享音频时间窗的跨段中英文重叠对齐（避免漏词与跨段重复，同时保护真实叠词与暂存尾词）以及静音零额外解码和正常 EOF 尾段平滑冲刷。
- **统一字幕交互、沉浸模式、桌面悬浮字幕与离线双语翻译**：
  - 直播电台无缝复用悬浮实时字幕条（`C`，含延迟状态、缓冲溢出提示与「跳回直播」）、窗口内大字号沉浸模式（`Z`）与独立置顶桌面悬浮字幕窗口，并接入随包内置的离线 Rust 翻译 Worker 实现直播流式英↔简中双语字幕（译文缓存随 10 分钟/800 条滑动窗口自动裁剪）。
  - 统一 WebView 与延迟直播引擎的播放所有权、系统媒体控制（Now Playing）、电源保活及会话隔离（`Stop`、`Pause`、`JumpToLive` 显式携带会话 ID），确保切台、播客切换失败回保、以及退出直播字幕交接期间的暂停/恢复/停止操作行为一致。
- **CI 构建精简**：
  - 合并 GitHub Actions 的 macOS 打包为单台 `macos-15` 同时产出 `arm64` 与 `amd64` 镜像并启用 Cargo 缓存；在 Linux 侧补充跨平台 Go 编译检查并跳过 macOS 打包任务中的重复单元测试；`Release draft` 并行执行 `checks` 与 `build` 且消除 `v*` 标签重复触发 `Checks`。

### 升级前请注意

- **数据库结构不变（schema v6）**：从 `0.9.0` / `0.9.1` 升级无需数据库迁移；从 `0.8.1` 或更早版本升级时仍会单向迁移至 **schema v6**，建议升级前先按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.10.0/docs/user-guide.zh-CN.md)备份整个数据目录。
- **直播电台字幕依赖本地语音模型**：日常直接收听电台仍走系统 WebView 无需额外下载；开启直播字幕前需在「设置 → 字幕与语音识别」准备 `sherpa-onnx` 运行时与语音模型（推荐 `sensevoice-small-int8` 或 `sensevoice-small-yue-int8`），收听 AAC/HLS/Opus 直播字幕时需系统已配置可选 FFmpeg。

**Before upgrading** — The local database remains **schema v6** when upgrading from `0.9.0` or `0.9.1` (upgrading from `0.8.1` or earlier still performs the one-way migration to schema v6; [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.10.0/docs/user-guide.md) beforehand to preserve downgrade capability). Everyday radio listening continues to use the system WebView without extra downloads; enabling live radio subtitles requires installing the on-device `sherpa-onnx` runtime and a speech model in **Settings → Subtitles & Speech Recognition** (plus optional FFmpeg for AAC/HLS/Opus live streams).

### 验证范围

- 本地完成 Rust 翻译 Worker（portable 与 SIMD 特性 `--locked`）、Go 格式化、`go vet`、`mygo vet`、Linux 侧 `darwin/arm64`、`darwin/amd64`、`windows/amd64` 跨平台编译校验、全量 Go 单元测试（含 `RADIO_AUDIO_TEST=1`、`-race` 竞态回归及真实 HLS 经中继→FFmpeg 集成测试）、真实 `SenseVoice small int8` 英文连续语音与粤语实录多场景流式 `--live` 切段回归、生成代码与第三方许可声明校验、发布元数据校验，以及前端 `bun run lint`、`bun run typecheck`、`bun run test`（429 项）与 `bun run build:web`；四平台（Linux x86_64、macOS arm64/amd64、Windows x64）打包、Linux 桌面冒烟测试与发布产物由 GitHub Actions 执行。Windows 本地控制传输暂未实现，Windows 安装程序未签名，macOS 未配置 Developer ID 签名与公证，macOS/Windows 实机安装包、桌面多窗口高频交错操作及各类真实电台长播体感仍建议升级后实机确认。

## 0.9.1 — 2026-12-24

### 本地语音转写分段与语音检测优化

- **基于 token 时间戳的 SenseVoice 字幕时长上限与全局断句**：
  - 将两个 SenseVoice 模型（`sensevoice-small-int8`、`sensevoice-small-yue-int8`）的 Silero VAD 语音段目标固定为已验证的 8 秒，使「单条字幕最大时长（2–8 秒）」仅在识别后按模型 token 时间戳切分，消除 2–7 秒设置下 VAD 提前硬切音频导致的识别错误率上升，同时保持同一输入下不同字幕时长档位的识别正文与推理次数一致（`qwen3-asr-0.6b-int8` 保持原有行为）。
  - 按 `sherpa-onnx 2.0.1` C ABI 读取 `tokens_arr` 与 `timestamps`，在词安全边界上采用全局动态规划（DP）平衡切分：优先在句末标点、句内标点与自适应停顿处断句，抑制过短闪烁段与尾段单字残留，不拆断英文子词、小数、千分位数字或缩写；首尾与内部标点拖尾锚定有效字词时间戳，避免无效标点拖尾造成假超限，并在无可靠时间戳或单个不可拆分的长词/数字场景下优先保全正文。
- **官方 SenseVoice 可选高召回语音检测灵敏度**：
  - 在「设置 → 字幕」及控制面 `settings.update` 新增「语音检测灵敏度（`subtitleVADProfile`）」，默认保持保守的 `standard`（阈值 `0.50`、最短语音 `250ms`、最短静音 `500ms`），为官方 `sensevoice-small-int8` 提供可选 `high-recall`（阈值 `0.30`、最短语音 `120ms`、最短静音 `500ms`）以减少轻声与连续讲话漏字；粤语微调版与 Qwen3 自动保持保守配置不受影响。
  - 将 `VADProfile` 与 SenseVoice 新分段版本（`:clip2`）纳入断点缓存键 `SourceKey`，确保不同检测灵敏度与旧未切分断点互不混用。
- **纯标点与全零静音过滤**：
  - 在原生语音 Worker 与宿主侧统一过滤仅含空白、符号或标点的无效输出，同时保留「嗯」「对」「OK」等有效短回复；推理前跳过全零静音切片，避免全零输入触发模型幻觉。

### 升级前请注意

- **数据库结构不变（schema v6）**：从 `0.9.0` 升级无需数据库迁移；从 `0.8.1` 或更早版本升级时仍会单向迁移至 **schema v6**，建议升级前先按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.9.1/docs/user-guide.zh-CN.md)备份整个数据目录。
- **SenseVoice 未完成转写断点**：由于 SenseVoice 升级了分段语义，此前尚未转写完成的 SenseVoice 部分转写检查点（`.partial.json`）在继续转写时会按新算法重新开始，避免同一集字幕混用新旧分段；已完成缓存（`local-asr`）以及 Qwen3 断点均保持不变。

**Before upgrading** — The local database remains **schema v6** when upgrading from `0.9.0` (upgrading from `0.8.1` or earlier still performs the one-way migration to schema v6; [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.9.1/docs/user-guide.md) beforehand to preserve downgrade capability). In-progress SenseVoice partial transcription checkpoints (`.partial.json`) created by earlier versions will restart cleanly under the updated segmentation so a single transcript does not mix old and new splitting; completed `local-asr` caches and Qwen3 checkpoints are preserved untouched.

### 验证范围

- 本地完成 Rust 翻译 Worker（portable 与 SIMD 特性 `--locked`）、Go 格式化、`go vet`、`mygo vet`、全量 Go 单元测试（含 `RADIO_AUDIO_TEST=1` 与 `-race` 竞态回归）、三模型（官方 SenseVoice、SenseVoice 粤语微调版、Qwen3）原生 `sherpa-onnx 2.0.1` Worker 实测不变式验证、生成代码与第三方许可声明校验、发布元数据校验，以及前端 `bun run lint`、`bun run typecheck`、`bun run test` 与 `bun run build:web`；四平台（Linux x86_64、macOS arm64/amd64、Windows x64）打包与发布产物由 GitHub Actions 执行。Windows 本地控制传输暂未实现，Windows 安装程序未签名，macOS 未配置 Developer ID 签名与公证，macOS/Windows 实机安装包及真实播客高召回体感仍建议升级后实机确认。

## 0.9.0 — 2026-12-23

### 离线双语实时字幕翻译与本地音频播放

- **完全离线的双语实时字幕翻译（Mozilla Firefox Translations + 原生 Rust Worker）**：
  - 随包内置独立原生 Rust 翻译子进程（`rust/radio-translate-worker`，基于 `fxtranslate 0.5.0`，无需 Python、WASM 或云端 API），按 CPU 能力在运行时安全选择 SIMD 或便携（portable）构建，并在常规无 Worker 开发环境下保持应用其余功能可用。
  - 支持在「设置 → 字幕」按需下载、校验与删除 Mozilla Firefox Translations `base-memory` 模型（英→简中 3.0、简中→英 3.1，MPL-2.0，默认完整词表，固定上游版本并执行压缩包与解压后文件双重 SHA-256 校验，支持断点续传、空间检查与自定义镜像地址），模型安装完成后正在开启的字幕可自动开始翻译。
  - 支持播客与本地音频的已有字幕（RSS / 导入 / 已完成转写）及实时增量 ASR 字幕翻译（明确不含直播电台与临时试听）；支持中/英方向自动判别与手动覆盖，优先翻译当前播放与 seek 附近片段、超长句安全分段、原文即显与失败/缺包自动回退，并提供原文 / 双语 / 仅译文三模式导出（`.vtt` / `.srt`，绝不静默漏句）。
  - 同步适配底部悬浮字幕条、全文转写抽屉、Zen 沉浸模式与独立桌面悬浮字幕窗口（紧凑窗口与大字号下优先保障当前原文+译文不越界裁切）；引入单调代次与阶段统一的并发调度、O(N) 增量追加与乱序回填合并、普通取消保留有效缓存及仅摘要化存储远程媒体指纹，确保长稿流畅且切集/切方向/重导不串台。
- **本地音频播放与全链路复用（SQLite schema v6）**：
  - 侧栏新增「本地音频」视图，支持多选文件对话框与原生拖放（MyGo `onFileDrop`）导入 MP3、M4A、MP4、AAC、WAV、OGG、Opus、FLAC、WebM 等常见本地音频，提供防抖搜索、状态筛选、排序与启动记忆恢复（`podcast-local`）。
  - 新增独立表 `local_audio_items`（`schema v6`），原件全程只读、不纳入播客下载清理，删除条目绝不触碰磁盘原文件；播放经授权回环令牌提供 Range 访问，完整复用续播进度、书签、倍速、睡眠定时、本地录音转文字与离线双语字幕。
  - 完整处理原文件移动重定位、同路径替换（含替换为更短音频自动校正续播起点）、原地损坏与临时权限/IO 不可访问区分（临时不可访问保留导入字幕待恢复，确认替换/损坏及时停播、撤令牌并清理过期缓存），并在 `remove` / `relocate` / 重导入期间按条目串行协调，防止并发重播或异步任务回写脏状态。
  - 严格守住 CLI / MCP 隐私边界：只读状态不泄露本地音频磁盘路径，既有播客字幕检索、转写控制与书签接口拒绝访问或透出本地音频数据；`settings.update` 支持读写翻译模式与方向并拒绝非法值。

### 升级前请注意

- **数据库单向升级（schema v6）**：首次启动 `0.9.0` 会自动将 `radio.db` 升级至 **schema v6**（新增 `local_audio_items` 表）。**旧版 Radio Desktop（`0.8.1` / schema v5 及更早版本）将拒绝打开已升级的 v6 数据库**。如需保留回退能力，请在升级前完全退出应用，按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.9.0/docs/user-guide.zh-CN.md)备份整个数据目录。

**Before upgrading** — First launch of `0.9.0` automatically migrates `radio.db` to **schema v6** (adding `local_audio_items`). This is a **one-way upgrade**: earlier versions (`0.8.1` / schema v5 and older) refuse to open an upgraded schema v6 database. Quit the app and [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.9.0/docs/user-guide.md) beforehand to preserve downgrade capability.

### 验证范围

- 本地完成 Rust 翻译 Worker（portable 与 SIMD 特性 `--locked`）、Go 格式化、`go vet`、`mygo vet`、全量 Go 单元测试（含 `RADIO_AUDIO_TEST=1`、`-race` 竞态回归、增量性能基准及本地音频→ASR→离线翻译→导出真实 E2E）、生成代码与第三方许可声明校验、发布元数据校验，以及前端 `bun run lint`、`bun run typecheck`、`bun run test` 与 `bun run build:web`，并在 Linux 桌面实机复测双语悬浮字幕布局与本地音频恢复；四平台（Linux x86_64、macOS arm64/amd64、Windows x64）打包与发布产物由 GitHub Actions 执行。Windows 本地控制传输暂未实现，Windows 安装程序未签名，macOS 未配置 Developer ID 签名与公证，macOS 与 Windows 实机安装包、原生 WebView 音频及跨版本应用内更新仍建议升级后实机确认。

## 0.8.1 — 2026-12-21

### 自动代理模式播放失败回退应用中继与错误诊断修复

- **按需启用流式回环中继，解决 CloudFront 403 等 UA/WebView 差异导致的播放失败**：
  - 保持自动模式（`auto`）默认直连路由不变（不改变 `MediaURL` / `StreamURL` / `ResourceURL` 语义）；当原生播放失败（`code 4`、无 `audio.error` 的 `NotSupportedError` 拒绝，或首次连接 `code 2`）时，通过会话级 Go RPC `ResolvePlaybackFallback(sessionID, candidate)` 使用应用请求层（`radio-desktop/<version>`）探测原始上游地址。
  - 确认响应为有效音频后，按需懒启动独立 `fallbackRelay`（沿用当前 `Transport` 代理策略与互斥关闭边界，复用 `typeObservation` 分类缓存避免重复探测 GET），以流式方式和完整 Range/`206`/`416` 支持继续播放，不把整集音频读入内存，也不二次包装离线本地文件或已签名中继地址；重定向显式限制为 `http`/`https` 并禁止重入自身监听。
  - 统一 `live` 与 `vod` 的每候选回退状态机，切换中继不消耗重试预算，保留播放进度、待执行的 `pendingSeekSec` 与倍速，覆盖暂停/停止/切台/超时等异步竞态，并对播放错误日志中的 URL 做 origin 脱敏。
- **区分 HTTP 拒绝、非音频响应、网络错误与真实格式不支持**：
  - 新增中英文 `errorHttp` 与 `errorNonMedia` 错误提示并通用化 `errorNetwork` / `errorUnsupported` 文案；通过本地路径前缀关联单次播放加载（`(session, load, target)`）与中继诊断，使探测成功但实际 Range 返回 `403`、以及 `HEAD` 返回 `403`/`404`（无后续可用 `GET`）也能准确显示状态码；`401`/`403`/`404`/`410` 立即切换下一候选，重试不再将 HTTP/非音频错误覆盖回格式不支持。
  - 每次中继重试前重置旧诊断避免前一次 `503` 污染后一次真实解码失败；对 `application/octet-stream` 返回的普通文本按播放尝试重新校验，避免缓存跳过探测导致后续重试丢失 `non-media` 诊断。
- **播放内容与 HLS 兼容性加固**：
  - 抽取共享 `internal/media`（`ParseContentRange`、`LooksLikeErrorMarkup`、`LooksLikeAudioHeader`）：仅接受覆盖完整对象且长度一致的无 Range `206` 响应并规范化为 `200`；收紧 HTML/XML/JSON 错误页识别以避免误杀裸二进制音频帧；在通用二进制 MIME 且首包恰好 7 字节疑似 M4A `ftyp` 头时补读第 8 字节。
  - 原生 HLS 可用而 MSE（`hls.js`）不可用时，遇网络错误保持原生 HLS 重试路径；中继无法重写但已通过文本校验的合法 HLS 播放列表（如变量引用）返回 `502` 并上报 `hls` 诊断，允许前端通过 `RadioHlsLoader` 加载原始地址；为 `src/hls-loader.ts` 的播放列表读取增加 2 MiB 上限，防止误标 HLS 的音频流耗尽内存。

### 升级前请注意

- 本次为兼容与稳定性修复版本，数据库结构保持 v5 不变。从 `0.6.4` 及更早版本升级时仍会迁移至 v5；如需保留回退能力，请在升级前完全退出应用，按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.8.1/docs/user-guide.zh-CN.md)备份整个数据目录。

**Before upgrading** — This is a compatibility and reliability patch release; the local database remains schema v5. Upgrading from `0.6.4` or earlier still migrates to schema v5; quit the app and [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.8.1/docs/user-guide.md) beforehand to preserve downgrade capability.

### 验证范围

- 本地完成 Go 格式化、`go vet`、`mygo vet`、全量单元测试（含 `-race` 竞态检查及端到端两跳重定向 UA 差异/Range/seek/取消模拟测试）、生成代码与第三方许可声明校验、发布元数据校验，以及前端 `bun run lint`、`bun run typecheck`、`bun run test` 与 `bun run build:web`；四平台（Linux x86_64、macOS arm64/amd64、Windows x64）构建与发布产物由 GitHub Actions 执行。Windows 本地控制传输暂未实现，Windows 安装程序未签名，macOS 未配置 Developer ID 签名与公证，原 macOS 机器上的 CloudFront 播客地址及原生 WebView 实机播放仍建议升级后确认。

## 0.8.0 — 2026-12-21

### 完整开放 CLI / MCP 控制面、书签与全链路稳定性与性能重构

- **默认开放完整 MCP 工具目录并统一 RPC 元数据**：
  - `radio-desktop mcp` 默认启用全部已实现工具（由旧版逐档授权改为默认开放，历史 `--allow-*` 参数保留为兼容空操作）；集中维护 `internal/control/methods.go` 元数据与 `capabilities` 报告，强化参数校验（拒绝未知字段、重复参数、多余参数与 `null` 值）以及响应隐私脱敏（仅返回允许列表 DTO，不在只读控制响应中泄露本地路径）。
- **播客单集书签与本地笔记**：
  - 新增已订阅单集书签的增删改查 CLI / MCP 接口（基于事务校验订阅归属与时间戳边界），查询可返回所有本地单集的完整用户书签笔记，并在提交后自动刷新前端书签视图。
- **播放、队列、睡眠定时与音量控制（P0）**：
  - 新增单集收藏/取消收藏、已听标记（独立 `podcastEpisodesMarked` 同步事件并抑制停止时误回写）、收件箱忽略与待播队列清空控制；新增睡眠定时查询、倒计时、播完当前集与取消接口；新增音量与静音控制及状态快照同步。
- **订阅维护、下载治理、应用设置、本地语音管理、电台维护与临时试听（P1）**：
  - 播客侧新增订阅刷新、退订、单节目偏好读写（原子合并桌面端与控制端修改），以及离线下载统计与已完成文件清理。
  - 应用设置新增 `get_settings` / `update_settings`（报告 `changedFields`、`restartRequired` 与 `restartRequiredFields`）。
  - 本地语音新增运行环境安装与模型准备/安装/校验/删除及任务状态查询与取消（`get_speech_task` / `cancel_speech_task`），并在维护任务期间保护 ASR 与 worker 清理不冲突、不阻塞播放控制。
  - 电台与发现侧新增目录状态与同步、电台详情与国家/语言/标签分面、自定义电台增删、收听历史编辑、播客分类/榜单/频道节目/公开源发现，以及带防护的临时流与播客样本试听（`play_url` / `play_transient_episode`）。
- **不变量修复、并发安全与性能优化（`refactor/simplify-invariants-perf`）**：
  - 存储与后端：新增由 SQLite 触发器校验的电台目录缓存并从一致快照延迟加载索引；串行化播客起播与进度更新、在锁外按序派发设置通知；修复网络回环初始化、HLS/ICY/NDJSON、语音 HTTP 读取超时/环形缓冲/MP3 扫描以及 MCP EOF 排空与 I/O 取消等竞态与不变量问题，并去重重复实现。
  - 前端与桌面字幕：重做 Zen 模式可变高度字幕虚拟化滚动（保持阅读锚点、单句身份与短文本置底），修复跨单集字幕帧排序、播客订阅 `O(M+N)` 变更重放及多余 React 重渲染，收敛播放/转录/字幕状态不变量。
  - 工程与构建：将包版本配置收口至 `internal/buildinfo/mygo.base.json`，Go、WebView 请求头、MCP 元数据与发布校验共用单一版本源；CI 与本地开发升级至 Bun `1.5.0` 并启用 `bun run lint` 与快速检查脚本，补充构建边界、API 面、MCP Schema 及只读响应无路径泄露守卫测试。

### 升级前请注意

- **MCP 权限默认行为变化**：自 `0.8.0` 起，`radio-desktop mcp` 默认开放全部工具，历史 `--allow-*` 标志仅作为兼容空操作接受，访问边界改为由操作系统用户与本机权限控制。
- 从 `0.6.5`–`0.7.5` 升级时数据库结构保持 v5 不变；从 `0.6.4` 及更早版本升级时，首次启动仍会自动将本地数据库升级至 v5，**旧版无法打开升级后的数据库**。如需保留回退能力，请在升级前完全退出应用，按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.8.0/docs/user-guide.zh-CN.md)备份整个数据目录。

**Before upgrading** — Starting with `0.8.0`, `radio-desktop mcp` enables all tools by default; legacy `--allow-*` flags are accepted as no-ops, and the OS user and host control access. Upgrading from `0.6.5`–`0.7.5` keeps the existing schema v5 database unchanged. Upgrading from `0.6.4` or earlier migrates the local database to schema v5 on first launch, which older versions cannot open; quit the app and [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.8.0/docs/user-guide.md) beforehand to preserve downgrade capability.

### 验证范围

- 后端完成 Go 格式化、`go vet`、`mygo vet`、全量单元测试（含音频隔离与一致性/边界守卫测试）、生成代码与第三方许可声明校验、发布元数据校验，以及前端 `bun run lint`、`bun run typecheck`、`bun run test` 与 `bun run build:web`；Linux 桌面冒烟测试与四平台（Linux x86_64、macOS arm64/amd64、Windows x64）构建由 GitHub Actions 执行。Windows 本地控制传输暂未实现，Windows 安装程序未签名，macOS 未配置 Developer ID 签名与公证，macOS/Windows 实机安装、原生 WebView 实机音频播放与跨版本应用内更新仍需实机验证。

## 0.7.5 — 2026-12-20

### CLI / MCP 本地语音转写控制、分享链接本地解析与独立转写权限

- **本地语音环境诊断、模型状态与异步播客转写控制（`--allow-transcription`）**：
  - 新增默认只读接口 `speech_doctor`（CLI：`radio-desktop ctl speech doctor`）、`list_speech_models`（CLI：`speech models`）和 `get_transcription_status`（CLI：`transcription status <episode_id>`），并在 `episodes.get` 与任务状态中返回脱敏字幕可用性摘要（`transcriptCoverage`、`transcriptSource`、`hasFeedTranscript`），不泄露本地文件路径、媒体直链或原始诊断错误。
  - 新增独立 MCP 权限档 `--allow-transcription`，开放 `fetch_feed_transcript`（CLI：`transcription fetch <episode_id>`，显式拉取并缓存订阅源官方 VTT/SRT 字幕，失败后不会自动启动高 CPU 本地 ASR）、`start_transcription`（CLI：`transcription start <episode_id>`，从 0 毫秒起异步启动并复用已有本地模型、运行环境与断点，不修改播放状态、播放进度或窗口焦点）及 `cancel_transcription`（CLI：`transcription cancel <episode_id>`）；模型安装与删除继续保持仅 GUI 可操作。
  - 保持 `get_transcript` 与 `search_transcripts` 严格离线只读，并补齐已订阅单集校验、字幕文本脱敏与部分缓存来源归一化；启动与拉取前实施双检缓存保护与并发协调（与导入、下载互斥，已有完整缓存幂等返回 `already_complete`，同集在途返回 `already_transcribing`，损坏缓存拒绝覆盖并返回 `transcript_unreadable`，他集/下载冲突分别返回 `busy_transcribing` / `busy_downloading`），并将预检、诊断与 RSS 字幕获取配置为 90 秒超时与 MCP 慢查询车道，确保后台任务不受短连接断开影响且不阻塞播放控制。
- **纯本地分享链接解析（`resolve_link` / `ctl resolve`）**：
  - 新增默认只读 `resolve_link`（CLI：`radio-desktop ctl resolve <radiodesktop://...>`），复用既有 URI 解析器与本地 SQLite 匹配已订阅播客单集、节目、电台、自定义电台及可选 `?t=` 时间戳，全程零网络请求、不回显敏感流或音频地址，避免 AI Agent 为定位已订阅节目额外请求远程 RSS。
- **Agent Skills 与双语文档更新**：
  - 同步更新 `capabilities`、`skills/radio-desktop-transcript`、`skills/radio-desktop-library`、`skills/radio-desktop-control` 及其参考文档、中英文 Agent Skills 与用户指南，明确播客链接解析 → 查缓存 → 优先拉取官方字幕 → 授权后复用应用原生 ASR 的完整工作流，并明确禁止未经用户单独授权自行下载外部模型、音频或搭建独立转写环境。

### 升级前请注意

- 从 `0.6.5`–`0.7.4` 升级时数据库结构保持 v5 不变；从 `0.6.4` 及更早版本升级时，首次启动仍会自动将本地数据库升级至 v5，**旧版无法打开升级后的数据库**。如需保留回退能力，请在升级前完全退出应用，按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.7.5/docs/user-guide.zh-CN.md)备份整个数据目录。

**Before upgrading** — Upgrading from `0.6.5`–`0.7.4` keeps the existing schema v5 database unchanged. Upgrading from `0.6.4` or earlier migrates the local database to schema v5 on first launch, which older versions cannot open; quit the app and [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.7.5/docs/user-guide.md) beforehand to preserve downgrade capability.

### 验证范围

- 后端完成 Go 全量单元测试（含音频隔离、并发竞态 `-race`、Unix socket 跨客户端完整链路集成测试、权限与脱敏校验、Skills/公开文档一致性校验与 Windows 交叉编译校验）、生成文件与第三方许可声明校验、发布脚本校验及前端类型检查/单元测试/生产构建；Windows 本地控制传输暂未实现，Windows 安装程序未签名，macOS 未配置 Developer ID 签名与公证，macOS Intel 真机使用已安装 SenseVoice 模型端到端转写长音频、Windows 实机安装、原生 WebView 实机音频播放与跨版本应用内更新仍需实机验证。

## 0.7.4 — 2026-12-20

### CLI 路径解析与配置辅助、Linux 命令软链接与 Fake-IP 播客目录兼容

- **Fake-IP DNS 下的 Apple 播客目录搜索与公共源边界隔离**：
  - 将固定信任的 Apple Podcasts 目录接口（`Search`、`SearchGrouped`、`Lookup`、`Discover` Apple 路径、`FetchAppleShow` 与 `Charts`）隔离至专用目录客户端（继承应用代理、TLS 校验、目录缓存与限流，并禁止 3xx 重定向），解决 Mihomo / Clash 等 Fake-IP DNS（如 `198.18.0.0/15`、`fc00::/18`）环境下 CLI/MCP `podcasts search` 被误判为 `invalid_feed` 的问题，并统一 GUI、CLI 与 MCP 的目录搜索行为。
  - 保留外部 RSS 源、HTML 源发现、重定向与迁移的逐跳公网目标校验与 IP 固定（新增 IP 字面量直检、IPv6 zone 前置检查），避免盲目放宽保留网段引入 SSRF 风险；具备 Apple 身份的播客在 Fake-IP 环境下可通过 Apple Lookup 自动降级预览、订阅与有限后台同步（最多 200 集）。
  - 区分目录故障（`ErrDirectoryRedirect` / `ErrDirectoryRequest` / `ErrDirectoryResponse`，映射为 `internal_error`）与公共 Feed 策略拒绝（`invalid_feed`），对 `PublicOnly` 后台刷新错误写入数据库前做安全摘要处理（隐藏私密 URL、解析地址与代理信息），同步更新技能参考文档与双语用户指南。
- **Agent Skills 首次定位规范、应用内配置复制与 Linux 命令软链接**：
  - 在 `skills/radio-desktop-control`、`skills/radio-desktop-library` 与 `skills/radio-desktop-transcript` 内联统一的 CLI 二进制解析顺序与单次调用规范（先解析后执行一次，覆盖 `PATH`、macOS `.app` 及 Linux 默认安装路径，明确禁止 `||` 串联、扫盘、查进程与静默启 GUI，统一 MCP fallback 边界），并补充 `TestStandaloneSkillsResolveCLI` 一致性测试。
  - Linux 打包配置启用 `linux.command: "radio-desktop"`：`.deb` / `.rpm` 自动创建 `/usr/bin/radio-desktop` 软链接，`install.sh` 自动维护 `~/.local/bin/radio-desktop`（保留已有同名文件）。
  - 在 Linux 与 macOS 的「设置 → 本地控制与 AI 接入」新增一键复制当前安装路径对应的 CLI 播放状态查询命令（POSIX 安全转义）与只读 MCP 配置（`command` 在前、关闭 HTML 转义，剪贴板不可用时提供只读手动复制回退），Windows 自动隐藏该分组；同步更新 `skills/README.md` 与中英文 Skills/用户指南。

### 升级前请注意

- 从 `0.6.5`–`0.7.3` 升级时数据库结构保持 v5 不变；从 `0.6.4` 及更早版本升级时，首次启动仍会自动将本地数据库升级至 v5，**旧版无法打开升级后的数据库**。如需保留回退能力，请在升级前完全退出应用，按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.7.4/docs/user-guide.zh-CN.md)备份整个数据目录。

**Before upgrading** — Upgrading from `0.6.5`–`0.7.3` keeps the existing schema v5 database unchanged. Upgrading from `0.6.4` or earlier migrates the local database to schema v5 on first launch, which older versions cannot open; quit the app and [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.7.4/docs/user-guide.md) beforehand to preserve downgrade capability.

### 验证范围

- 后端完成 Go 全量单元测试（含音频隔离、并发竞态 `-race`、Fake-IP 目录分流与重定向拦截、公共源 IP 字面量与代理目标校验、Skills/文档一致性校验与 Windows 交叉编译校验）、生成文件与第三方许可声明校验、Linux `.deb`/`.rpm`/`PKGBUILD`/`install.sh` 命令软链接核验、发布脚本校验及前端类型检查/单元测试/生产构建；Windows 本地控制传输暂未实现，Windows 安装程序未签名，macOS 未配置 Developer ID 签名与公证，macOS + Mihomo Fake-IP 实机验收、Windows 实机安装、原生 WebView 实机视觉/音频播放与跨版本应用内更新仍需实机验证。

## 0.7.3 — 2026-12-20

### 播客发现、证据核验、两段式订阅与高频 CLI / MCP 工作流增强

- **协议能力协商、慢查询隔离与响应脱敏**：
  - 新增只读 `get_capabilities`（CLI：`radio-desktop ctl capabilities --json`），统一报告运行中桌面端能力（`capabilities`）、协议版本与当前 MCP 启用的权限档位，避免新旧版本参数静默降级；带筛选参数的单集查询走独立 `episodes.query` 方法，旧版本明确返回 `unsupported`。
  - 引入分方法 RPC 超时（默认 5 秒、字幕检索 20 秒、目录搜索 30 秒、预览/订阅 65 秒，客户端额外预留 2 秒接收结构化错误帧）、MCP 有界并发慢查询车道（避免联网发现与字幕检索阻塞播放控制）、单帧编码体积预算（`response_too_large`）以及全链路错误与自由文本脱敏（隐藏私网/本机路径与 URL 凭据，保留普通斜杠分隔符）。
- **本地播客订阅检索、单集详情与缓存字幕关键词搜索（默认只读）**：
  - 新增 `list_feeds` / `get_feed`（CLI：`feeds list` / `feeds get`），支持按节目名或作者分页查找已订阅节目并查看首次同步状态（`initialSyncPending`）、错误类别与本地集数；增强 `search_episodes` 支持 `feedId`、`view`（`all | inbox | continue | history | saved`）、`status` 与 `downloadedOnly` 筛选，严格限定在已订阅范围内并在 `EpisodeSummary` 中提供按节目独立偏好计算的 `effectiveRate`、`effectiveStartMs` 与 `skipIntroSec`。
  - 新增 `get_episode`（CLI：`episodes get`），返回长度受控且脱敏的节目简介及仅限内嵌/本地的章节列表（默认只读绝不发起远程章节 HTTP 请求，以 `hasRemoteChapters` 标示远端引用）。
  - 新增 `search_transcripts`（CLI：`transcripts search`），在已缓存本地字幕中执行严格只读、先脱敏再匹配的字面量关键词检索，返回带时间戳的命中上下文与完整扫描覆盖统计（`scannedEpisodes` / `matchedEpisodes` / `uncachedEpisodes` / `partialEpisodes` / `unreadableEpisodes` / `truncated`）。
- **受控播客发现、核验预览与两段式订阅（`--allow-discovery` / `--allow-subscriptions`）**：
  - 保持默认只读为纯离线本地查询；新增独立 `--allow-discovery` 权限档开放 `search_podcasts`（覆盖节目与单集，显式报告 `country`、`partialFailure` 与 `warnings`）和 `preview_podcast`，新增独立 `--allow-subscriptions` 权限档开放 `subscribe_podcast`。
  - 通过后端托管的短期不透明令牌（`candidateId → previewId`）衔接发现、预览与订阅，全程不向 Agent 暴露原始 RSS/音频直链；公共源抓取对直连多 IP 回退、重定向、HTML 源发现、源迁移及新订阅后续刷新统一施加公网目标约束并兼容代理配置。
  - `preview_podcast` 明确区分 `source`（`rss` / `apple_lookup` / `directory_only`）、`rssStatus`、`subscribable`、`episodesTruncated`、`alreadySubscribed` 与脱敏跨源疑似重复提示；`subscribe_podcast` 保持幂等（返回 `subscribed` / `resubscribed` / `already_subscribed`，不无条件抬高已订阅源 `revision`，跨地区 Apple 商店退订重订在事务内复用原 `feedId` 保留节目偏好）。
- **受保护单集起播、Agent Skills 与双语文档同步**：
  - `--allow-playback` 新增 `play_episode`（CLI：`episodes play`），复用前端会话/空闲护栏（`expectedSessionId`、`ifIdle`）与正常播放流程，支持可选 `startAtMs` / `fromStart` 并返回安全静态护栏提示。
  - 同步更新 `skills/radio-desktop-library`、`skills/radio-desktop-control`、`skills/radio-desktop-transcript` 及其参考文档、一致性测试与中英文用户/Skills 指南，补充外部发现与证据核验规范及新权限档说明。

### 升级前请注意

- 从 `0.6.5`–`0.7.2` 升级时数据库结构保持 v5 不变；从 `0.6.4` 及更早版本升级时，首次启动仍会自动将本地数据库升级至 v5，**旧版无法打开升级后的数据库**。如需保留回退能力，请在升级前完全退出应用，按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.7.3/docs/user-guide.zh-CN.md)备份整个数据目录。

**Before upgrading** — Upgrading from `0.6.5`–`0.7.2` keeps the existing schema v5 database unchanged. Upgrading from `0.6.4` or earlier migrates the local database to schema v5 on first launch, which older versions cannot open; quit the app and [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.7.3/docs/user-guide.md) beforehand to preserve downgrade capability.

### 验证范围

- 后端完成 Go 全量单元测试（含并发竞态 `-race`、IPC/MCP 权限隔离、双栈与公网目标约束、跨地区订阅幂等、字幕检索覆盖率、URL/路径脱敏、音频隔离及 Windows 交叉编译校验）、Skills 与公开文档一致性校验、发布脚本校验及前端类型检查/单元测试/生产构建；外部 Apple 目录、RSS 重定向与代理路由通过本地受控测试验证，未执行真实外部网络实测；Windows 本地控制传输暂未实现，Windows 安装程序未签名，macOS 未配置 Developer ID 签名与公证，macOS 与 Windows 实机安装、原生 WebView 实机音频播放与跨版本应用内更新仍需实机验证。

## 0.7.2 — 2026-12-20

### 播客离线下载 CLI / MCP 控制入口与独立权限隔离

- **CLI 离线下载命令（`radio-desktop ctl downloads`）**：新增 `downloads list [--state STATE] [--limit N] [--offset N]`、`downloads status <episode_id>`、`downloads add|pause|cancel <episode_id>`，并在 `episodes search` / `queue list` 的 `EpisodeSummary` 中补充 `downloadState` 与 `offlineAvailable` 字段；所有只读与控制请求直接在 Go 层执行并通过既有事件同步 UI，不唤醒或抢占窗口焦点。首版刻意不开放删除已完成离线音频文件命令。
- **MCP 独立下载权限档（`--allow-downloads`）**：默认只读档新增 `list_downloads` 与 `get_download`；下载写操作（`download_enqueue`、`download_pause`、`download_cancel`）归入独立 `--allow-downloads` 权限档，与 `--allow-library-writes`（收藏/待播队列）严格隔离，避免升级后隐式授予联网下载、本地磁盘写入与配额淘汰权限；未授权工具在 `tools/list` 隐藏且直接调用返回 `permission_denied`。
- **幂等并发保护、安全脱敏与 SQLite 分页优化**：
  - 对排队中（`queued`）、下载中（`downloading`）与磁盘文件有效的已完成（`complete`）单集重复入队返回清晰无副作用状态（`already_queued` / `already_downloading` / `already_complete`），避免竞态或重启在途任务；检测文件缺失/失效（`stale`）并允许重新入队；与本地转写冲突时返回明确错误码 `busy_transcribing`；`cancel` 停止在途下载、保护已完成成品、清空续传校验器并严格清理 staging（含悬空符号链接），清理失败时如实报错且恢复后可重试。
  - 统一剥离下载响应、错误文本及无标题单集 URL 回退标题（`ep.Title == ep.URL`）中的音频直链、签名参数与本地文件路径；`downloads.list` 改用上下文感知的 SQLite 分页查询（`QueryPodcastDownloads`），普通筛选与无筛选仅解码当前页、`complete`/`stale` 精确核验磁盘文件并复用 `timeout` 取消语义。
- **Agent Skills 与双语文档同步**：更新 `skills/radio-desktop-library`、`skills/radio-desktop-control`、协议错误参考及中英文指南，覆盖下载工作流、`--allow-downloads` 权限边界，以及区分「旧版缺少能力需升级/重启」与「权限未开需加开关」的诊断规范。

### 升级前请注意

- 从 `0.6.5`–`0.7.1` 升级时数据库结构保持 v5 不变；从 `0.6.4` 及更早版本升级时，首次启动仍会自动将本地数据库升级至 v5，**旧版无法打开升级后的数据库**。如需保留回退能力，请在升级前完全退出应用，按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.7.2/docs/user-guide.zh-CN.md)备份整个数据目录。

**Before upgrading** — Upgrading from `0.6.5`–`0.7.1` keeps the existing schema v5 database unchanged. Upgrading from `0.6.4` or earlier migrates the local database to schema v5 on first launch, which older versions cannot open; quit the app and [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.7.2/docs/user-guide.md) beforehand to preserve downgrade capability.

### 验证范围

- 后端完成 Go 单元测试（含并发竞态 `-race`、IPC/MCP 权限隔离、URL/路径脱敏、分页性能、悬空符号链接清理及 Windows 交叉编译校验）、Skills 与公开文档一致性校验及前端类型检查/单元测试/生产构建；Windows 本地控制传输暂未实现，Windows 安装程序未签名，macOS 未配置 Developer ID 签名与公证，macOS 与 Windows 实机安装、原生 WebView 实机音频播放与跨版本应用内更新仍需实机验证。

## 0.7.1 — 2026-12-20

### Agent Skills 套件、双语文档重构与一致性测试

- **官方 Agent Skills（`skills/`）**：新增 `radio-desktop-control`、`radio-desktop-transcript` 与 `radio-desktop-library` 三个内置 Skill 及其协议/契约参考文档，支持通过 `npx skills add hmgle/radio-desktop` 安装；在 `radio-desktop ctl` 与 `radio-desktop mcp` 之上明确权限隔离、会话防竞态（含 `paused` 与 `sessionId: null` 保护）、未订阅临时试听（`ephemeral:`）与自定义电台（`custom-`）边界、按节目名分页检索以及字幕 `coverage × status` 诚实报告规范。
- **双语指南、架构文档与界面截图刷新**：新增中英文 Agent Skills 使用指南（`docs/agent-skills.md` / `docs/agent-skills.zh-CN.md`），重构中英文 README 与用户指南（将预编译包安装与可选源码构建清晰分离），在 `docs/development.md` 补充专题架构图与完整模块地图，并刷新 6 张中英文桌面界面截图（含播客收听库与实时字幕条）。
- **自动化文档校验与发布说明链接修复**：扩展 `consistency_test.go` 自动校验 Skill 结构、19 个 MCP 工具与 12 个协议错误码覆盖、公共文档本地链接/标题锚点（跳过代码块）及 SQLite schema 版本对齐；同步修正 `.github/workflows/release.yml` 中 macOS 首次启动提示指向 README 的章节锚点。

### 升级前请注意

- 从 `0.6.5`–`0.7.0` 升级时数据库结构保持 v5 不变；从 `0.6.4` 及更早版本升级时，首次启动仍会自动将本地数据库升级至 v5，**旧版无法打开升级后的数据库**。如需保留回退能力，请在升级前完全退出应用，按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.7.1/docs/user-guide.zh-CN.md)备份整个数据目录。

**Before upgrading** — Upgrading from `0.6.5`–`0.7.0` keeps the existing schema v5 database unchanged. Upgrading from `0.6.4` or earlier migrates the local database to schema v5 on first launch, which older versions cannot open; quit the app and [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.7.1/docs/user-guide.md) beforehand to preserve downgrade capability.

### 验证范围

- 本版本仅更新版本号/User-Agent、Agent Skills 套件、双语文档、截图、一致性测试与发布工作流锚点，未修改核心运行时行为；Windows 安装程序未签名，macOS 未配置 Developer ID 签名与公证，macOS 与 Windows 实机安装、桌面悬浮字幕在多窗口管理器/Wayland 下的实机表现、原生 WebView 实机音频播放与跨版本应用内更新仍需实机验证。

## 0.7.0 — 2026-12-19

### 后台控制：本地 IPC、CLI（`ctl` / `radioctl`）与 stdio MCP（#8）

- **用户私有本地 IPC 与无焦点后台控制**：新增 `radio-desktop ctl`（支持通过 `radioctl` 软链接调用），在主程序入口最前端直接分发，不触碰 GUI 或单实例锁，也不改变窗口可见性与键盘焦点。底层在 Linux 与 macOS 使用权限受限的 Unix Domain Socket（`0700` 目录、`0600` 套接字，Windows 本地控制传输留待后续版本实现）。
- **播放控制、状态流与本地库操作**：支持 `status` / `status --follow --json`（NDJSON 状态流，状态去重推送，适配 awesome WM / Wayland 状态栏）、`play` / `pause` / `toggle` / `stop`、`seek ±N` / `seek-to`、`rate`（`0.5–3.0`，与界面 `[` / `]` 快捷键一致持久化 `podcastSpeed`，直播电台直接拒绝且不改动设置）、`stations search|play`、`favorites list|add|remove`、`episodes search`、`queue list|add|play-next|move|remove` 与 `transcript`（严格只读已有缓存字幕，不触发 ASR）。播放切换与控制命令支持 `expectedSessionId` 与 `--if-idle` 防竞态保护。
- **MCP over stdio（`radio-desktop mcp`）**：默认只读，暴露 `get_playback`、`search_stations`、`list_favorites`、`search_episodes`、`list_queue` 与 `get_transcript`，输出中省略私有流地址与本地文件路径；可通过 `--allow-playback`（仅暴露幂等播放控制，刻意不提供 `toggle`）与 `--allow-library-writes` 按需授权。

### 深链与分享链接（`radiodesktop://`）（#6）

- **全平台自定义协议注册与解析**：在打包配置中声明 `radiodesktop://` 协议，支持打开目录电台（`station/<uuid>`）、自定义电台（`station/custom`）、播客节目（`podcast/show`）与带可选时间戳的播客单集（`podcast/episode`，支持 `t=754`、`12m34s`、`00:12:34`），冷启动深链优先于启动恢复播放逻辑（先消费深链，无冷启动深链时再按设置恢复上次播放）。
- **应用内分享与安全防护**：在「正在播放」与播客节目页新增「复制链接」「复制当前时间链接」「复制分享文本」操作；严格拦截本机/私网地址以防 SSRF，未订阅外部播客源与自定义流链接在发起网络请求或播放前展示目标主机供用户显式确认，并针对连续打开与确认竞态确保过期结果失效。

### 桌面悬浮字幕与沉浸模式（Zen Mode）（#7）

- **窗口内沉浸模式（Zen Mode）**：播放播客时可通过快捷键 `Z`、**视图 → 沉浸模式** 或字幕条进入大字号自动跟随全窗口字幕视图，支持点击句段跳转、双击/`F` 全屏、`Esc` 逐层退出以及可选「保持屏幕常亮」，切回直播电台时自动清理按键监听与由沉浸模式进入的全屏状态。
- **独立置顶桌面悬浮字幕**：支持从字幕条、托盘菜单、**视图 → 桌面字幕**、**设置 → 字幕**或可选全局快捷键手动开关并记忆状态（可见性、锁定态、位置与样式）；复用本地字幕管线与高频发布优化（缓存 `SubtitleIndex`、处理暂停态小幅跳转），悬停可拖拽缩放与控制播放，锁定后通过精确点击区域实现鼠标穿透并保留可点击的解锁把手（同时支持托盘、菜单与快捷键解锁）。

### 升级前请注意

- 从 `0.6.5` 或 `0.6.6` 升级时数据库结构保持 v5 不变；从 `0.6.4` 及更早版本升级时，首次启动仍会自动将本地数据库升级至 v5，**旧版无法打开升级后的数据库**。如需保留回退能力，请在升级前完全退出应用，按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.7.0/docs/user-guide.zh-CN.md)备份整个数据目录。

**Before upgrading** — Upgrading from `0.6.5` or `0.6.6` keeps the existing schema v5 database unchanged. Upgrading from `0.6.4` or earlier migrates the local database to schema v5 on first launch, which older versions cannot open; quit the app and [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.7.0/docs/user-guide.md) beforehand to preserve downgrade capability.

### 验证范围

- Windows 安装程序未签名，macOS 未配置 Developer ID 签名与公证；macOS 与 Windows 实机安装、桌面悬浮字幕在多窗口管理器/Wayland（`wlr-layer-shell`/混成器与鼠标穿透点击区域）及全局快捷键下的实机表现、操作系统级 `radiodesktop://` URL 分发、原生 WebView 实机音频播放与跨版本应用内更新尚未实机验证。

## 0.6.6 — 2026-12-16

### 响应式播客字幕面板与滚动跟随优化

- **自适应字幕阅读区域**：取消「正在播放」完整字幕列表的固定高度上限，随窗口尺寸填充工具栏与搜索框下方的可用空间；在较矮窗口下按视口高度自适应缩放播客封面以保留播控区域。窄屏单列布局仅在显示有效字幕列表时保留最小可视高度，避免空列表下产生多余间距；切换节目详情标签页时保持左侧封面、播控栏及顶部标签位置稳定。
- **窗口缩放与重排下的稳定跟随**：窗口宽度/高度变化、文本折行重排或跨轮行高测量更新时，自动跟随模式保持当前高亮台词在字幕列表内居中且不连带滚动外层页面；平滑跟随与窗口快速缩小并发时不再误切入手动阅读，点击或拖动滚动条可立即切回手动阅读并保留锚点位置。

### 升级前请注意

- 从 `0.6.5` 升级时数据库结构保持 v5 不变；从 `0.6.4` 及更早版本升级时，首次启动仍会自动将本地数据库升级至 v5，**旧版无法打开升级后的数据库**。如需保留回退能力，请在升级前完全退出应用，按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.6.6/docs/user-guide.zh-CN.md)备份整个数据目录。

**Before upgrading** — Upgrading from `0.6.5` keeps the existing schema v5 database unchanged. Upgrading from `0.6.4` or earlier migrates the local database to schema v5 on first launch, which older versions cannot open; quit the app and [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.6.6/docs/user-guide.md) beforehand to preserve downgrade capability.

### 验证范围

- Windows 安装程序未签名，macOS 未配置 Developer ID 签名与公证；macOS 和 Windows 实机安装、原生桌面 WebView 实机音频联动播放及跨版本应用内更新尚未验证。

## 0.6.5 — 2026-12-15

### 长字幕阅读与离线播客分页

- 「正在播放」的字幕面板只渲染视口附近的字幕。滚动长列表时减少布局测量，切换字号、调整窗口宽度或补入较早的字幕时保持阅读位置。支持用 Home、End 和翻页键浏览，恢复跟随后会回到当前播放行。
- 「仅显示已下载」筛选只加载当前页的完整单集详情，同一次查询中相同路径只检查一次。删除或清空音频文件后，下一次查询会更新列表和总数。

### 升级前请注意

首次启动会自动将本地数据库升级至 v5。**0.6.4 及更早版本无法打开升级后的数据库。** 如需保留回退能力，请在升级前完全退出应用，按[备份说明](https://github.com/hmgle/radio-desktop/blob/v0.6.5/docs/user-guide.zh-CN.md)备份整个数据目录。回退时需恢复旧备份，升级后的新增记录不会随之保留。

**Before upgrading** — Version 0.6.5 improves scrolling through long transcripts and paging through downloaded episodes. First launch upgrades the local database to schema v5. Versions 0.6.4 and earlier cannot open it. To keep the option to downgrade, quit the app and [back up the entire data directory](https://github.com/hmgle/radio-desktop/blob/v0.6.5/docs/user-guide.md) before upgrading.

### 验证范围

- Windows 安装程序未签名。macOS 和 Windows 实机安装、完整播放流程及跨版本应用内更新尚未验证。

## 0.6.4 — 2026-12-15

### 离线下载与缓存的空间治理面板

- **直观的本地存储空间概览**：
  - 在「设置 → 存储空间与缓存」新增分项磁盘占用面板与堆叠进度条，实时展示**离线播客音频**（已完成集数、未完成缓存、已播完可释放量）、**语音模型与原生引擎**（已安装模型数与运行时占用，可一键跳转至模型管理）、**字幕缓存**（有效缓存数与可清理量）及磁盘剩余空间。
  - 「播客 → 下载」顶栏同步采用实际磁盘占用数据，展示配额使用进度、快捷「清理已播完单集」按钮及「存储治理」设置入口，避免统计口径冲突。
- **离线音频缓存总上限与并发预算控制**：
  - 新增 `podcastMaxStorageMB` 配置（默认不限，提供 512 MB–20 GB 预设与自定义 MB 输入）；超出上限时按时间优先自动清理最旧的**已播完且不在播放队列**单集，**永不静默删除未播完单集**，若清空可驱逐候选仍无法容纳新下载则直接拒绝并完整保留既有已播文件。
  - 后端通过并发一致的预算预留与租约机制约束多任务并发下载与未知长度（chunked）写入，避免 200 全量重下 / 416 回退重复计入旧 `.part` 与不可信 RSS 长度触发的预驱逐；支持运行中动态启用/调低上限即时重验预算，并在驱逐前原子复核 worker 存活状态与目录/文件真实身份（兼容符号链接等目录别名，清理目录切换遗留 `.part`）。
- **按规则一键清理与安全保护**：
  - 支持「清理已播完单集」「清理未完成缓存」「清理字幕缓存」「清空全部离线音频」四类规则；删除前实时复核状态、`Generation` 与活动保护（正在播放的单集、正在转写的任务及排队/下载中的任务始终受到保护），`os.Remove` 失败时保留可重试状态并如实返回错误；批量清理合并通知并统一前端存储概览串行刷新，防止并发重复扫描与旧值覆盖。
  - 字幕缓存统计与清理严格限定为受管 SHA-256 缓存文件（忽略无关 `.json`），同时保护正在播放与正在转写的单集，并在执行前弹出明确说明影响范围（RSS 字幕缓存、本地 ASR 字幕/进度与导入字幕）的二次确认对话框。

### 字幕字号与跨平台字体预设

- **字幕排版自定义**：
  - 在「设置 → 字幕与语音识别」新增**字幕字号**（12–24 px 滑块与 `A-`/`A+` 步进调节）与**跨平台字体预设**（系统默认无衬线 / 衬线体 / 等宽体，含完整中英文字体回退栈）及实时效果预览。
  - 底部悬浮实时字幕条与「正在播放」完整字幕列表同步应用配置（字号在 12–24 px 严格单调缩放），完整字幕工具栏提供快捷 `A-`/`A+` 按钮，且在字号或字体切换引发折行重排时自动维护跟随居中或手动阅读锚点位置。

### 验证与限制

- 后端全包通过 `gofmt`、`CGO_ENABLED=0 go vet ./...`、`go tool mygo vet .`、`RADIO_AUDIO_TEST=1 CGO_ENABLED=0 go test -count=1 ./...` 及 `go test -race` 校验，新增覆盖并发配额预算、未知长度写入约束、取消任务保护、动态调低/启用上限、目录切换/别名身份、缺失文件与零字节 `.part` 核算、批量通知合并以及字幕缓存保护的回归测试。
- 前端通过 TypeScript 类型检查、29 组 Vitest 单元测试（310 项用例）与生产构建验证。
- 发布包覆盖 Linux x86_64（`.deb`、`.rpm`、tarball + `install.sh`）、macOS Apple Silicon（arm64）与 Intel（x86_64）及 Windows x64，随附同提交源码包、签名更新清单（`update-*.json`）/差分包与 `SHA256SUMS`。
- 应用内更新使用 Ed25519 签名验证；当前发布未配置 macOS Developer ID 与 Windows 代码签名证书，Windows/macOS 实机安装与完整媒体播放流程仍需实机验证。

## 0.6.3 — 2026-12-14

### 播客本地优先订阅、后台同步与刷新调度统一

- **本地优先订阅与后台完整同步**：
  - 播客订阅改为本地优先写入并触发后台完整同步，避免慢速 RSS 源阻塞交互；在「正在播放」浮层直接订阅时优先复用当前播放节目的元数据，即使源站响应缓慢或暂时离线也能即时完成订阅并待后台补全。
  - 首次完整同步完成前跳过 HTTP 条件请求校验器（`ETag` / `Last-Modified`），防止与轻量预览共用 `ETag` 时因返回 `304` 导致订阅库只保留少量预览单集。
  - 重新订阅曾退订的节目时保留本地既有单集说明与章节；退订期间累积的历史单集静默补齐入库，不刷屏收件箱也不误触发自动下载。
  - 订阅冲突检测同时检查 `podcast_feeds` 主表与 `podcast_aliases` 别名表；统一 `Manager` 刷新调度、基于版本修订（revision）的并发去重、未完成初始同步自动恢复，并对周期性刷新通知做合批发送。

### 存储、音频重采样与字幕热路径性能优化

- **SQLite v4 升级与检索加速**：
  - 数据库升级至 `schema v4`（支持从现有 `v3` 数据无缝迁移）：为电台搜索新增 `stations_fts`（FTS5 trigram 索引，采用稀疏命中直查 + 宽查询索引回退 + 小变更增量同步），补齐活跃国家、播客发布顺序与 `podcast_episodes.enclosure_url` 索引，并优化大批量目录发布的索引与分面写入。
- **音频重采样、字幕合并与界面热路径**：
  - 优化内置纯 Go 音频重采样器、播客渐进字幕合并（统一 Go 端去重逻辑并保持 tie-break 稳定性，前端字幕去重优化为 `O(n)`）、未订阅节目详情页及虚拟列表热路径；清理 `speech`、`store` 与播客 UI 层的重复实现与死代码。

### 跨模块状态不变量与并发稳定性修复

- **播客离线下载可靠性**：
  - 串行化下载最终落盘与并发 claim 注册，通过 CAS 状态守卫 `.part` 文件打开与响应校验器持久化，并修复断点续传在文件尾遇 HTTP `416` 时的自动恢复路径。
- **字幕、试听与播放状态保护**：
  - 后端在释放转写并发槽位后再发布字幕完成事件并保持最终 `Reset` 顺序；前端加载字幕失败时保留既有字幕并在启动本地 ASR 时中止陈旧加载；修复播客临时试听时中继封面 URL 解包问题。
  - 加固纯 Go 远端 HTTP Range / MP3 解码边界、网络中继边界与睡眠定时器状态不变量；更新 README 与中英文用户指南，说明播客播放与本地语音转写使用独立解码器及 FFmpeg 配置与验证方式。

### 验证与限制

- 后端全包通过 `gofmt`、`CGO_ENABLED=0 go vet ./...`、`go tool mygo vet .` 与 `RADIO_AUDIO_TEST=1 CGO_ENABLED=0 go test -count=1 ./...` 校验，新增覆盖存储 `v3→v4` 迁移与 FTS5、播客下载 CAS/416 恢复、字幕并发与去重、音频重采样、网络与睡眠定时器的不变量回归测试与性能基准。
- 前端通过 TypeScript 类型检查、28 组 Vitest 单元测试（301 项用例）与生产构建验证。
- 发布包覆盖 Linux x86_64（`.deb`、`.rpm`、tarball + `install.sh`）、macOS Apple Silicon（arm64）与 Intel（x86_64）及 Windows x64，随附同提交源码包、签名更新清单（`update-*.json`）/差分包与 `SHA256SUMS`。
- 应用内更新使用 Ed25519 签名验证；当前发布未配置 macOS Developer ID 与 Windows 代码签名证书，Windows/macOS 实机安装与完整媒体播放流程仍需实机验证。

## 0.6.2 — 2026-12-14

### 缺失系统 WebView 运行时时的启动提示与安全退出

- **启动前置检测与原生本地化弹窗**：
  - 修复在未安装系统 WebView 运行时的环境（如未预装 Microsoft Edge WebView2 Runtime 的 Windows 系统或缺少 WebKitGTK 的 Linux 桌面）中，从桌面快捷方式启动时无任何提示即静默崩溃退出的问题。
  - 在应用就绪并应用语言与主题设置后、创建菜单栏、托盘与主窗口前先检测 `mygo.WebViewAvailable()`；若不可用，则弹出按当前语言本地化的原生错误提示框，随后干净退出（退出码 `0`，不产生崩溃日志，也不启动后台同步或播客任务），并保持与 `MYGO_GENERATE` 绑定生成流程兼容。
  - **Windows 引导与取消安全语义**：弹窗明确提示需要 **Microsoft Edge WebView2 Runtime（Evergreen Runtime）** 与微软官方页面（`https://developer.microsoft.com/microsoft-edge/webview2/`），提供「打开下载页面」与「退出 Radio Desktop」按钮；显式将取消、`Esc`、关闭对话框及弹窗异常绑定到退出分支，确保仅在用户主动点击下载按钮时才打开浏览器。
  - **Linux 与其他平台提示**：Linux 明确提示通过系统软件包管理器安装 WebKitGTK（如 Debian / Ubuntu 的 `libwebkit2gtk-4.1-0`），其他平台提示检查系统更新后重启。

### 验证与限制

- 后端全包通过 `gofmt`、`CGO_ENABLED=0 go vet ./...`、`go tool mygo vet .` 与 `CGO_ENABLED=0 go test -count=1 ./...` 校验，新增 `TestShowWebViewError` 覆盖 Windows 下载/取消/关窗/弹窗错误及 Linux/macOS 分支与中英文文案。
- 前端通过 TypeScript 类型检查、28 组 Vitest 单元测试（293 项用例）与生产构建验证。
- Windows 环境已实测缺失 WebView2 Runtime 时的中文原生提示弹窗及 `Esc` 正常退出（退出码 `0`、无新增崩溃日志）；安装 WebView2 Runtime 后的完整 Windows 图形界面与编解码兼容性仍需实机验证。
- 发布包覆盖 Linux x86_64（`.deb`、`.rpm`、tarball + `install.sh`）、macOS Apple Silicon（arm64）与 Intel（x86_64）及 Windows x64，随附同提交源码包、签名更新清单（`update-*.json`）/差分包与 `SHA256SUMS`。
- 应用内更新使用 Ed25519 签名验证；当前发布未配置 macOS Developer ID 与 Windows 代码签名证书。

## 0.6.1 — 2026-12-14

### 播客未订阅试听、快捷订阅与受限 RSS 回退

- **无需订阅直接试听播客单集**：
  - 在「发现」搜索单集、未订阅节目页内联详情（`PodcastBrowseShowDetail`）与「添加播客」预览弹窗中均可直接点击播放任意单集，无需先订阅；试听支持进度拖动、快进/快退、倍速、睡眠定时器（「本集结束」）、节目说明与章节，且不写入本地播放历史、续播进度或订阅库。
  - 已订阅节目的搜索单集在存在可靠单集身份（GUID、音频地址或匹配发布时间）且当前仍处于订阅状态时自动关联本地单集播放并记录进度；未同步的新集与已退订节目安全回退为临时试听，避免同名旧集错配。
  - 「正在播放」详情浮层在试听模式下显示试听标识与一键「订阅该节目」按钮，订阅与退订状态直接从全局 store 与别名索引派生，跨节目切换与重新打开面板均保持准确同步。
- **「发现」节目卡片快捷订阅（`+`）与并发状态保护**：
  - 榜单、随机推荐、搜索结果与频道下钻中的未订阅节目卡片新增快捷订阅按钮（`+`），无需进入详情页即可一键订阅并实时同步全部视图中的已订阅状态；订阅与「加载全部单集」/「查看节目」并发时通过引用计数锁与变更回放防止卡在「正在订阅」、重复订阅或旧响应回写已退订节目。
  - 订阅直连 RSS 成功时零额外网络请求即持久化关联的 Apple Podcasts 链接与规范化 Apple ID 别名，确保重启或刷新榜单后已订阅状态持久匹配。
- **受限 RSS 源自动回退 Apple Podcasts 公开目录与详情页修复**：
  - 当播客直连 RSS 因访问控制（如跳转 HTML 403 页面）或无公开 `feedUrl` 而不可解析时，浏览、预览、订阅、刷新与 OPML 导入自动回退至 Apple Podcasts Lookup 目录。
  - RSS 临时恢复期间刷新保留 Apple 锚点与回退能力，历史补齐单集静默入库（不刷屏收件箱、不误触发自动下载），真正新集正常拉新；导出的 Apple 回退 OPML 可原样重新导入。
  - 修复内联节目详情页多候选源（空 `episodes`）渲染崩溃与误显示订阅按钮问题，补全默认「最新」排序分支（修复升序 RSS 源排序倒置），并在触及 Apple 200 集目录上限时明确标注上限提示、避免无限加载。

### 本地语音字幕 FFmpeg 短窗误判 EOF 修复与缓存自愈

- **准确区分 FFmpeg 短帧输出与真实媒体结尾（EOF）**：
  - 修复 macOS FFmpeg 9.0.2 等版本解码 HE-AAC（SBR）等格式时，17 秒滑动窗口输出短于请求时长（如短 26ms～1s）被误判为 EOF，导致长播客仅识别前几个窗口（如 45 秒）即提前截断落盘的问题。
  - 将 FFmpeg 无需探测的短窗阈值与 1 秒右上下文对齐（`<= 1s` 短帧零额外开销且完整覆盖核心有效区间，`> 1s` 短窗通过前向短探针区分真实尾窗与中间短帧）；内置纯 Go 解码器继续保持精确 `io.EOF` 语义。
  - 统一窗口解码与测试钩子语义为仅认 `ReachedEOF`；拒绝未覆盖核心区间或空数据的非 EOF 窗口且不写入损坏窗，保留可重试的 `.partial.json` 断点；仅在确认观测到真 EOF 且 `[0, totalWindows)` 全窗口覆盖后才晋升为完整字幕缓存。
- **字幕缓存版本校验与旧截断缓存自愈**：
  - 新版完整 `local-asr` 缓存升级为 `version: 2` 并记录 `endMs` 与 `coveredWindows`（读写边界均校验二者一致），不再按最后一句时间猜测新版完整性，确保长静音/片尾曲单集正常标记完整；既有 `import` 与 `feed` 缓存（`version: 1`）保持兼容。
  - 对疑似早期截断的旧版 `version: 1` `local-asr` 缓存无损降级为可续传的 `partial` 状态（避免截断结果永久粘住且不阻塞重新加载 RSS 字幕），正常旧缓存继续保留完整；断点日志升级为 `version: 3`，读取旧版 `v1/v2` `.partial.json` 时保留已解码窗口和字幕并清空不可信旧 `endMs`，重试即可自动补全并自愈为 `v2`。

### 验证与限制

- 后端全包通过 `gofmt`、`CGO_ENABLED=0 go vet ./...`、`go tool mygo vet .` 与 `CGO_ENABLED=0 go test -count=1 ./...` 校验，覆盖未订阅试听、单集身份与退订守卫、Apple 目录回退/恢复历史补齐/OPML 往返/无 `feedUrl` 刷新、规范化 Apple ID 持久化匹配、FFmpeg 短窗与真 EOF 探针、核心区间校验及 `v1/v2/v3` 字幕缓存兼容与自愈回归。
- macOS 实机已使用 HE-AAC 真实 55 分钟样本验证 220 窗口完整原生转写及旧截断缓存可重试自愈；Linux 已使用同一样本完成对照验证。
- 前端通过 TypeScript 类型检查、28 组 Vitest 单元测试（293 项用例）与生产构建验证。
- 发布包覆盖 Linux x86_64（`.deb`、`.rpm`、tarball + `install.sh`）、macOS Apple Silicon（arm64）与 Intel（x86_64）及 Windows x64，随附同提交源码包、签名更新清单（`update-*.json`）/差分包与 `SHA256SUMS`。
- 应用内更新使用 Ed25519 签名验证；当前发布未配置 macOS Developer ID 与 Windows 代码签名证书，Windows 实机安装与原生编解码兼容性仍需实机验证。

## 0.6.0 — 2026-12-13

### 原生语音字幕引擎与内置播客音频解码（免外部 `uv` / Python，FFmpeg 改为可选）

- **原生 `sherpa-onnx` v2.0.1 隔离工作进程（移除 `uv` / Python 安装依赖）**：
  - 应用内按需直接下载固定版本（`v2.0.1`）的 `sherpa-onnx` 原生动态库压缩包，并对归档与全部解压库文件执行固定大小与 SHA-256 校验（支持断点续传、代理与自定义镜像回退）；完全移除 `uv`、Python 虚拟环境及 `worker.py` / `requirements.lock` 依赖。
  - 通过 `purego` 在独立隔离子进程中加载并调用 `sherpa-onnx` C API 与 Silero VAD（Linux / Windows 与开发模式自执行 `--speech-worker`，macOS 打包构建随附独立签名的 `Contents/Resources/bin/radio-speech-worker` helper 并将 `com.apple.security.cs.disable-library-validation` 仅限于 helper，主 GUI 进程保持严格 Hardened Runtime 校验），原生库故障不会带崩界面；工作进程剥离父进程自动化环境变量且版本探测严格分离 `stdout` / `stderr`，解码底层空流或空结果返回错误以便窗口重试。
  - 完整保留既有用户数据、已下载模型（`sensevoice-small-int8`、`sensevoice-small-yue-int8`、`qwen3-asr-0.6b-int8`、`silero-vad`）与字幕缓存，且不清理旧版虚拟环境目录。
- **内置纯 Go 渐进音频窗口解码（常见播客免外部 FFmpeg）**：
  - 新增纯 Go 窗口解码与抗混叠 16 kHz 单声道 Hann-sinc 重采样，开箱支持本地及远端 HTTP(S) 的 **MP3（CBR / VBR / 无 Xing TOC）、M4A/MP4（AAC-LC / ALAC）、WAV、Ogg Vorbis 与 FLAC**；HE-AAC/SBR、Opus、HLS 等格式在检测到系统 FFmpeg 时自动透明回退。
  - 渐进会话复用单一解码器与 6 秒重叠环形缓存，相邻 2 秒重叠窗口直接延续当前流零重复拉流；远端 MP3 采用按需精确 MPEG Layer III 帧索引（跳过 Xing/Info/VBRI 元数据帧，支持精确前后跳转、2 帧比特池预热与回填，无 Range 服务器使用有界临时 spool 避免 O(n²) 重解）。
  - 严格校验 HTTP 206 `Content-Range` 与 `Content-Length`：合法分段限长响应自动续读，断流/截断、元数据不一致或读 body 停滞超时均返回脱敏网络错误，绝不误判为真 EOF 写入不完整字幕缓存，也不会误导为不支持格式或要求安装 FFmpeg。
- **「设置 → 播客字幕」一键准备与诊断优化**：
  - 新增「一键准备运行时与模型」操作并准确展示当前所选模型与预估下载量（含进度条、取消与失败重试），避免模型列表未返回或 VAD 体积重复计算；已就绪运行时按钮禁用展示状态，仅当所选模型校验通过时才展示「仅需安装运行时」提示；优化窄窗（840px / 1000px）中英文徽标与顶部排版，将可选 FFmpeg 检测失败统一标示为「可选 · 不可用」。

### 验证与限制

- 后端全包通过 `gofmt`、`go vet`、`mygo vet`、`RADIO_AUDIO_TEST=1 go test ./...` 及 Linux/macOS（arm64/amd64 含 helper）/Windows（amd64）`CGO_ENABLED=0` 交叉编译检查，覆盖原生库/模型校验、崩溃隔离、多频段 VBR/无 TOC/CBR 渐进窗口与跳播回填、206 限长/断流/停滞超时/URL 脱敏及 macOS helper 构建安全回归。
- 本机实测 Linux WebView 自动化与真实模型（SenseVoice、SenseVoice-Yue、Qwen3-ASR、Silero VAD）离线推理与渐进解码通过。
- 前端通过 TypeScript 类型检查、28 组 Vitest 单元测试（279 项用例）与生产构建验证。
- 发布包覆盖 Linux x86_64（`.deb`、`.rpm`、tarball + `install.sh`）、macOS Apple Silicon（arm64）与 Intel（x86_64）及 Windows x64，随附同提交源码包、签名更新清单（`update-*.json`）/差分包与 `SHA256SUMS`。
- 应用内更新使用 Ed25519 签名验证；当前发布未配置 macOS Developer ID 与 Windows 代码签名证书，macOS/Windows 实机安装、原生语音引擎加载及离线转写仍需实机验证。

## 0.5.1 — 2026-12-13

### 播客实时字幕工具探测与诊断修复

- 修复 macOS 等图形界面启动进程 `PATH` 受限时无法检测到已安装 `uv` 与 FFmpeg 导致运行时无法初始化的问题（[#5](https://github.com/hmgle/radio-desktop/issues/5)）：
  - **常见目录自动探测与路径展开**：当可执行文件设置为默认裸名（`uv` / `ffmpeg`）时，优先查询 `$PATH`，未命中则通过 `exec.LookPath` 依次探测平台常见安装目录（macOS 覆盖 `$XDG_BIN_HOME`、`$HOME/.local/bin`、`$CARGO_HOME/bin`、`$HOME/.cargo/bin`、`$HOME/bin`、`/opt/homebrew/bin`、`/usr/local/bin`、`/opt/local/bin` 与 Nix 等；Linux/Windows 覆盖各自常见目录），并统一应用于 `Doctor`、`SetupRuntime`、`CheckAvailable` 与 `DecodeChunk`；显式路径支持绝对 `HOME` 下的 `~/` 展开且不回退搜索其他目录。
  - **准确的失败诊断与路径引导**：当已解析的 `uv` / FFmpeg 执行失败（如非零退出码）时在诊断详情中保留实际路径，避免误报“未找到”；设置页内联展示失败原因、将失败徽标统一为「检测失败」与「未就绪」，并在「高级路径与下载镜像」对应输入框下方展示实际检测到的工具版本与路径（不改写用户保存的配置）；点击「配置可执行路径」可一键展开并聚焦对应输入框（运行时已就绪且双工具失败时优先聚焦真正阻塞的 FFmpeg），运行时已就绪且仅 `uv` 失败时明确提示非阻塞。
  - **清晰的运行时独立安装提示与锁忙保护**：当模型已下载而独立 Python 3.12 · `sherpa-onnx` 运行时未就绪时，明确提示模型与运行时需分别安装；当环境检查因资源锁被占用或上下文取消未完成时，标记为「忙碌中 / 未检测」、禁用安装按钮直到重新检测，并抑制冲突的安装引导。

### 验证与限制

- 后端全包通过 `gofmt`、`go vet`、`mygo vet`、`go test` / `go test -race` 及 macOS（amd64/arm64）与 Windows（amd64）交叉编译测试，包含受限 `PATH`、破坏二进制非零退出、资源锁占用与 Windows `PATHEXT` 回归用例。
- 前端通过 TypeScript 类型检查、28 组 Vitest 单元测试（280 项用例）与生产构建验证。
- 发布包覆盖 Linux x86_64（`.deb`、`.rpm`、tarball + `install.sh`）、macOS Apple Silicon（arm64）与 Intel（x86_64）及 Windows x64，随附同提交源码包、签名更新清单（`update-*.json`）/差分包与 `SHA256SUMS`。
- 应用内更新使用 Ed25519 签名验证；当前发布未配置 macOS Developer ID 与 Windows 代码签名证书，macOS/Windows 实机安装、本地语音字幕运行与原生编解码兼容性仍需实机验证。

## 0.5.0 — 2026-12-13

### 播客本地实时语音字幕

- 新增按需启用的本地渐进式语音识别与实时字幕系统（日常收听与普通播放仍无需安装外部工具；仅在生成本地语音字幕时需要本机可用的 `uv` 与 `ffmpeg`）：
  - **独立语音运行时与模型管理**：新增 `internal/speech` 与「设置 → 播客字幕」，支持环境自检（平台、FFmpeg、uv、独立 Python 3.12 + `sherpa-onnx` 运行时与模型状态）、一键初始化隔离运行时、按需下载与 SHA-256 校验模型（`sensevoice-small-int8` 多语种、`sensevoice-small-yue-int8` 粤语专用、`qwen3-asr-0.6b-int8` 多语种及自动随附的 `silero-vad`），支持断点续传、自定义镜像源及校验失败自动回退官方源，并提供语言（含模型语言约束）、线程数、VAD 最大分段时长（2–8 秒）与可执行文件路径配置。
  - **跟随播放位置的渐进式转写**：采用 15 秒滑动窗口（含 1 秒上下文重叠与中心有效区间 PCM 裁剪），优先识别当前播放位置及跳转目标并后台补全其余区间，避免相邻窗口边界重复识别；按窗口持久化 `.partial.json` 断点日志支持中断后继续识别，完成后自动晋升为完整本地字幕缓存；同时保留已有完整导入/RSS 缓存并在取消或全静音结果时与落盘状态保持一致。
  - **实时字幕条与可搜索字幕面板**：播客播放栏新增 `CC` 开关与顶部悬浮实时字幕条，支持跟随当前播放进度展示字幕、快速生成/取消与一键跳转设置并在就绪后直接重试；单集详情「字幕」页支持全文搜索过滤、点击任意字幕跳转播放、前插补全时维持手动阅读滚动锚点、同句内播放 tick 零全表重绘、显式重新加载 RSS 源字幕，以及标准 `.vtt` / `.srt` 字幕导入与正确转义的原子导出。
  - **并发互斥与后台保活**：单集维度协调下载、字幕导入与本地转写互斥，转写期间自动持有 `Power.KeepRunning` 防休眠租约；启动期代理策略与 `StartNetwork` 保持一致，FFmpeg 访问本机回环地址及直连模式自动剥离环境代理变量，退出应用时可靠取消并等待收尾。

### 超大播客 RSS 流式解析

- 播客订阅与预览改为流式 XML 解析并在预览时提前终止扫描，降低超大 RSS 源的内存占用与首屏等待时间；避免无效源重复请求、复用 HTML 自动发现响应并保留缓冲前的读取错误；修正英文单/复数单集数量文案。

### 验证与限制

- 后端全包通过 `go test` / `go test -race` / `go vet` / `mygo vet` 及 Windows x64 / macOS arm64 交叉编译测试；在 Linux 本机使用真实语音样本、FFmpeg 与 `sherpa-onnx` 完成端到端渐进式转写与 VTT 导出校验。
- 前端通过 TypeScript 类型检查、28 组 Vitest 单元测试（273 项用例）与生产构建验证。
- 发布包覆盖 Linux x86_64（`.deb`、`.rpm`、tarball + `install.sh`）、macOS Apple Silicon（arm64）与 Intel（x86_64）及 Windows x64，随附同提交源码包、签名更新清单（`update-*.json`）/差分包与 `SHA256SUMS`。
- 应用内更新使用 Ed25519 签名验证；当前发布未配置 macOS Developer ID 与 Windows 代码签名证书，macOS/Windows 实机安装、本地语音字幕运行与原生编解码兼容性仍需实机验证。

## 0.4.1 — 2026-12-13

### 播客发现搜索优化

- 参考 Apple Podcasts 优化「发现」搜索结果布局，依次按 **最佳结果（Top Results）**、**节目（Shows）**、**频道（Channels）** 与 **单集（Episodes）** 四个分区展示：
  - 前三个分区采用横向滚动书架布局，支持鼠标滚轮横向滚动（到达边界自动放行纵向滚动）、点击两侧指示箭头平滑翻页，以及「查看全部 / 收起」展开为网格视图。
  - 后端新增 `PodcastSearchGrouped` 与 `PodcastChannelShows` 接口，采用令牌桶并发拉取节目与单集结果，从公开出品方信息聚合频道与封面拼图，支持点击频道下钻查看该出品方的全部公开节目（按稳定标识合并去重，并在拉取失败时保留已匹配节目且展示局部错误与页内重试）。
  - 仅在任一侧存在可展示结果时优雅降级，避免单侧限流/报错且另一侧空结果时误报无匹配；并发 HTTP 429 限流冷却保留较晚的 `Retry-After` 截止时间。
  - 修复搜索、榜单与频道加载期间的订阅/退订及 OPML 导入状态同步、切换地区/视图失败时的旧结果残留与滚动位置重置、保留「跟随语言」自动地区选项、避免自动补载打断进行中的「随便看看」请求，以及过期重试提示失效校验。

### 发布与 macOS 签名支持

- 支持在配置 Apple Developer ID 与公证凭据时由 MyGo 自动对 macOS `.app` 与 `.dmg` 签名、公证、装订票据并执行 Gatekeeper 校验；未配置凭据时保持 ad hoc 签名构建并附带首次启动说明，半配置状态直接失败拦截。

### 验证与限制

- 后端全包通过 `go test` / `go vet` / `mygo vet` 校验，前端通过 TypeScript 类型检查、24 组 Vitest 单元测试（247 项用例）与生产构建验证。
- 发布包覆盖 Linux x86_64（`.deb`、`.rpm`、tarball + `install.sh`）、macOS Apple Silicon（arm64）与 Intel（x86_64）及 Windows x64，随附同提交源码包、签名更新清单（`update-*.json`）/差分包与 `SHA256SUMS`。
- 应用内更新使用 Ed25519 签名验证；当前发布未配置 macOS Developer ID 与 Windows 代码签名证书，macOS/Windows 实机安装与原生编解码兼容性仍需实机验证。

## 0.4.0 — 2026-12-13

### 播客

- 新增纯桌面播客支持（不依赖外部播放器、Python 或 FFmpeg）：
  - **发现与订阅**：内置 Apple Podcasts 公开搜索、19 个分类榜单、地区切换与「随便听听」；支持输入 RSS 2.0 / Atom 链接、Apple Podcasts 链接或播客官网自动发现并预览单集后订阅；支持按配置周期后台自动刷新（带失败指数退避），退订保留本地进度、书签与已下载音频。
  - **资料库与视图**：侧栏新增「播客」分区，提供订阅、发现、资料库（收件箱含忽略、继续收听、稍后收听、历史、全部单集）、播放队列与离线下载视图；支持单集搜索、状态/仅已下载筛选、批量标记已播/未播，以及按节目独立配置倍速、排序、跳过片头/片尾、快退/快进秒数、自动完播阈值、自动下载与完播清理。
  - **点播播放与控制**：播放器栏在电台与播客模式间自适应，支持进度拖动、快退/快进（`Alt+←/→`）、0.5x–3.0x 倍速调节（`[` / `]`，保音调）、原位暂停续播、静音与恢复音量、系统 Now Playing 进度跳转/倍速/快进快退控制，以及「本集结束」睡眠定时模式。
  - **队列与离线下载**：支持加入队列、下一首播放、排序、清空及播完自动续播；内置并发离线下载管理（支持 HTTP Range 断点续传与严格 `Content-Range` 校验、200 MiB 磁盘安全余量、纯 Go 音频校验、失败退避重试与自动清理），播放离线单集优先走本地签名回环 Range 服务。
  - **章节、书签、字幕与 OPML**：正在播放详情浮层提供节目说明、章节（Podcasting 2.0 JSON / Podlove）、时间戳书签增删跳、以及 RSS `<podcast:transcript>` 与本地 VTT/SRT 字幕导入及自动跟随滚动；设置页与订阅页支持 OPML 2.0 并发导入与原子导出。

### 应用更新与桌面集成

- 升级 MyGo 至 v0.11.1；为可写安装目录（macOS `.app`、Windows 每用户安装、Linux `install.sh` 用户安装）新增基于 Ed25519 签名的应用内自动更新与差分更新支持，新增 Linux `.rpm` 安装包与 `install.ps1`。
- 活动播放、目录同步或播客离线下载期间自动持有 `Power.KeepRunning` 后台防休眠/防节流租约，任务结束后自动释放。
- 托盘收藏状态同步支持当前播放的播客单集；系统媒体控制新增停止命令并可中断正在连接或重连的电台。
- 侧栏图标统一替换为矢量 SVG，电台与播客长列表引入轻量视口虚拟化，减少大数据量滚动重绘。

### 电台、播放与稳定性改进

- 自动同步失败会等当前操作的消息关闭后再提示，保留当前操作的重试入口；同步期间的重复点击不会把已有自动任务的错误改为操作消息。
- 消息条关闭、重试或被替换后恢复键盘焦点，读屏会播报完整错误原因；全局错误提示统一支持 `role="alert"` 与重试。
- 随机排序改为单次最多 50 台的固定样本，使用「换一批」重新抽样，避免无限翻页重复；下架台在收藏和历史按语言或标签筛选时继续保留，下拉计数按当前列表统计。
- ICY 跟随实际候选流，使用会话与加载代次拒绝旧信息；修复含撇号标题截断、健康流后重连退避重置与无额外缓冲丢弃；暂停时关闭 ICY，HLS 流不再启动多余 ICY 连接。
- 修复 HLS 播放列表带 UTF-8 BOM 时的探测与重写、切台淡出期间旧错误干扰、候选地址重试次数偏差及暂停态 HLS 停止拉流。
- 根据 4 万台真实目录基准调整热门和名称索引，本机首屏查询约从 58–61ms 降到 3ms；SQLite 升级至 schema v3（兼容旧版自动迁移），事务采用 `IMMEDIATE` 锁并支持取消目录写事务回滚。
- 退出时统一取消并等待后台同步、点击、ICY、封面、播客下载与定时器任务，再关闭网络和数据库；主进程回调在启动后台任务前完成绑定，消除启动期并发竞争。

### 验证与限制

- 后端全包通过 `go test -race ./...` 与 `go vet` / `mygo vet` 校验，前端通过 TypeScript 类型检查、24 组 Vitest 单元测试（237 项用例）与生产构建验证。
- 发布包覆盖 Linux x86_64（`.deb`、`.rpm`、tarball + `install.sh`）、macOS Apple Silicon（arm64）与 Intel（x86_64）及 Windows x64，随附同提交源码包、签名更新清单（`update-*.json`）/差分包与 `SHA256SUMS`。
- 应用内更新使用 Ed25519 签名验证，但 macOS/Windows 安装包本身仍未进行操作系统代码签名与公证；macOS/Windows 实机安装、原生系统代理、托盘与播客音视频编解码兼容性仍需实机验证。

## 0.3.0 — 2026-11-08

### 网络代理

- 新增「设置 → 网络」：自动跟随系统代理、手动指定代理或直连；保存后完全退出并
  重新打开应用生效。旧版本升级默认使用自动模式，保留原有偏好与本地数据。
- 手动代理支持 HTTP、HTTPS、SOCKS5 和 SOCKS5H，统一用于目录、播放、台标、
  曲目封面和 ICY 信息；覆盖系统与环境代理，连接失败不回退直连。
- 自动模式下，Go 后端请求跟随系统代理，并优先读取显式 HTTP_PROXY、HTTPS_PROXY
  和 NO_PROXY 环境变量；回环地址始终直连。WebView 自动代理行为仍取决于平台。

### 播放修复

- 手动与直连模式下，已识别的 HLS 优先通过 hls.js 和 Go 网络策略加载；
  不支持 hls.js 的平台使用原生 HLS 中继，并保留未知格式的有界探测与回退。
- 原生 HLS 中继处理重定向、多级播放列表、音轨、分片、初始化数据和密钥；
  修正改写后的播放列表范围请求，并支持低延迟 HLS 的标准重新加载参数。
- 修复 HEAD、范围请求及并发请求导致媒体类型误判或缓存失效的问题；
  上游错误、无效播放列表和中断请求不会污染类型缓存，后续重试可以恢复。

### 界面修复

- 选择筛选候选或按 Escape 关闭弹层后，在弹层移除后恢复按钮焦点，避免偶发丢失
  键盘焦点；Tab 离开和点击外部仍保留目标焦点。

### 验证与限制

- 扩展代理、HLS 中继、取消及并发分类的后端回归测试，以及前端代理设置和播放测试。
  Linux 真实桌面测试覆盖设置重启恢复、手动代理优先级、原生音频请求及封面加载。
- 更新中英文网络使用说明和安装示例。代理设置不支持手动认证或 PAC 地址；
  部分高级 HLS 播放列表依赖 hls.js 和系统解码器。
- 提供 Linux x86_64、macOS Apple Silicon（arm64）与 Intel（x86_64）及 Windows x64 安装包、
  对应源码与 SHA256 校验文件。macOS/Windows 安装包未签名，原生播放及系统代理
  行为仍需实机验证；Windows 交互安装也仍需实机验证。
- macOS 两种架构均通过原生 runner 运行后端测试，校验 DMG、包内可执行文件架构
  及源码提交；Intel 安装包由 v0.3.0 原标签源码补建，加入现有发布与校验文件。

## 0.2.1 — 2026-11-05

### 播放与筛选

- 系统唤醒或网络恢复时，正在播放/连接的电台通过原有退避和候选地址机制重连；
  合并重复恢复信号，保留重试上限，不自动拉起已暂停或已失败的播放。
- 实际起播后清除连续连接失败计数，避免多次成功的唤醒恢复最终被判定为失败；
  继续保留滑动时间窗口内的重连次数限制。
- 中文地区名改为预生成静态表，减少可执行文件体积；搜索与显示继续共用 CLDR 数据。
- 国家/地区筛选支持「香港」「澳门」等常用简称及其前缀，候选仍显示中文全名和代码。
- 中文界面的国家/地区候选和已选筛选按钮显示中文名称及代码，例如「中国 (CN)」，
  并随界面语言即时切换；中文名称与前缀匹配共用同一份数据，未知代码回退到目录原名。
- 国家/地区筛选支持简体中文名称前缀，包括单个汉字；输入「中」可匹配本地目录中
  已有的中国、中非共和国等候选。匹配在候选数量截断前完成，选择后仍使用原地区代码；
  保留代码、目录原名匹配及候选电台数，并更新中英文输入提示和使用说明。

### 发布与验证

- 标签发布前校验版本和变更记录，通过完整检查及三平台构建后创建 Release 草稿，
  随附安装包、同一提交的源码和 SHA256 校验文件。
- 新增 Linux 真实桌面测试，覆盖中英文原生菜单、主题/语言设置及退出重启后的偏好恢复。
- 发布包覆盖 Linux x86_64、macOS Apple Silicon（arm64）和 Windows x64。
  macOS/Windows 安装包尚未签名；Windows 交互安装与播放仍需实机验证。

## 0.2.0 — 2026-11-05

### 新增与改进

- 中英文界面、菜单与托盘，支持即时切换语言。
- 设置页：主题、启动恢复、目录更新间隔、关闭行为与播放动效。
- 睡眠定时器、清除播放历史，以及更完整的电台详情。
- 改善紧凑窗口布局、键盘导航、焦点管理、搜索和分页失败恢复。
- 完善 HLS、ICY 元数据、封面与系统媒体控制的兼容性和生命周期管理。
- 新增中英文 README、用户指南及对应语言的真实桌面截图。
- 采用 GPL-3.0-only，安装包附带许可证和第三方声明。
- 增加 GitHub 持续集成、macOS/Linux 打包流程与贡献模板。

### 修复记录

- 修复 macOS 上筛选下拉（国家/地区、语言、标签）点击选项无反应：WebKit 点击按钮
  不转移焦点导致焦点移出被误判、弹层在点击派发前关闭；补上平台差异的回归测试。
- 修复在筛选下拉的搜索框里输入后第一次点击候选项无效：每次按键都会清空列表并等待
  防抖与查询，首次点击落在“加载中”占位区域；改为保留上一次结果直到新结果到达。
- 修复筛选项刷新打断正在进行的操作：按下期间暂存新结果、松手后再替换，避免点击目标
  被卸载；结果替换后若聚焦项消失，焦点回落到搜索框，方向键与回车仍可用；仅把
  WebKit 点击不聚焦的失焦豁免限制在弹层内的指针按压期间。
- 修复筛选查询失败时同样打断点击、丢失键盘焦点：成功与失败统一走延迟更新与焦点
  恢复；已有候选项时保留列表并追加错误提示，只有首次加载失败才用整块错误提示。
- 隔离 Linux 应用音量的系统恢复记录，避免淡入淡出、暂停或零音量影响 mpv 等播放器。
- 恢复列表首次加载和刷新后的无限滚动，修正筛选后的键盘选择及行内按钮操作。
- 修复隐藏窗口后的淡出完成、候选地址耗尽后的重试及重复播放上报；
  为无响应流增加检测，并兼容时间轴不推进的直播流。
- ICY 重连退避可立即取消且上限为 30 秒，增加响应头超时和读取活动监测，
  容错解析畸形元数据并限制异常元数据间隔的内存分配。
- 使用播放会话隔离旧元数据和播放状态；清除空曲名和封面，停止播放时
  释放侧车，异步取消过期封面下载并合并重复的系统媒体更新。
- 最近播放只显示已播电台；目录发布期间允许并发读取，保留自定义电台
  筛选索引，避免重复添加造成语言和标签计数膨胀。
- 修复自定义流地址校验和首次同步时间，启用筛选项的后端前缀搜索，
  正确显示启动中的同步状态并拒绝过期搜索和分页结果。
- 禁止收藏临时流的空 ID，完善收藏失败回滚，随机切台排除当前电台；
  保存退出前未同步的音量，防止事件重复注册并减少无关界面重绘。
- 增加 DOM 行为测试、配置文件类型检查及持续集成检查，支持减少动画设置。

## 0.1.0

首个可用版本，参考 [radio-cli](https://github.com/hmgle/radio-cli) 的核心设计、
[mygo-cloudmusic](https://github.com/egoist/mygo-cloudmusic) 的架构与交互。

### 播放与目录

- Radio Browser 目录：bootstrap 秒级可用 + 全量同步（6.3 万台），事务发布、
  缩减保护（数量骤降超 25% 拒绝发布），7 天自动后台刷新
- SQLite（modernc 纯 Go 驱动）：搜索/筛选（国家/地区、语言、标签、码率、排序）、
  收藏、历史（保留 1000 条）、自定义电台、直接播放流链接
- `<audio>` 播流（AAC/MP3/HLS），候选地址回退 + 重连退避（1/3/7s，60s 窗口
  6 次，每条地址 3 次）
- ICY 边车连接解析曲名与曲目封面（StreamArtwork / 图片类 StreamUrl /
  icy-cover 响应头）
- 播放淡入淡出（暂停 180ms 淡出、起播/切台 260ms 淡入）
- 音量与上次电台记忆，启动一键续播

### 系统集成

- Now Playing（控制中心/锁屏）：ICY 曲名、电台、曲目封面或台标；媒体键
  播放/暂停
- 托盘常驻：菜单随播放动态更新（暂停·电台名/随机换个电台/收藏当前），
  macOS 播放时图标旁显示电台名；关闭窗口驻留托盘
- 应用菜单栏（中文）：文件/编辑（WebKit 快捷键必需的 Role）/控制/窗口
- 单实例；深浅色跟随系统

### 界面

- 侧栏来源（全部/收藏/历史/自定义）+ 搜索（200ms 防抖）+ 筛选下拉（带
  计数）+ 无限滚动列表
- 底部播放器栏：封面（曲目封面→台标→图标回退）、ICY 曲名、音量、收藏
- Now Playing 大图浮层（点击播放器栏展开）
- 键盘：空格播放/暂停、↑↓ 选择、Enter 播放、Cmd+F 聚焦搜索、Esc 关闭
- 窗口标题随播放更新

### 修复记录

- macOS ATS 拦截 http:// 流（MEDIA_ERR_SRC_NOT_SUPPORTED）：
  `NSAllowsArbitraryLoads`
- OnClose PreventDefault 拦截 App.Quit 导致无法退出：OnBeforeQuit 放行
- 'playing' 事件漏发状态转移导致界面卡在「连接中」
- 候选地址第 3 次失败即切换（原为第 4 次）

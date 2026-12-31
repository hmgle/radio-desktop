# Development and packaging

[README](../README.md) · [User guide](user-guide.md) · [Agent Skills guide](agent-skills.md) · [Contributing](../CONTRIBUTING.md)

## Prerequisites

- Go 1.27.3 or newer (the minimum is recorded in `go.mod`).
- Bun 1.5.0, matching CI, and Node.js 24 for the Node-based test environment.
- Windows x64: Microsoft Edge [WebView2 Runtime](https://developer.microsoft.com/microsoft-edge/webview2/). Install the Evergreen Runtime if missing; it is not bundled with the app. MyGo downloads NSIS when needed for native Windows builds.
- macOS: Xcode Command Line Tools. Linux: WebKitGTK 4.1, GTK 3, and libpulse runtime libraries; see the README for install commands.

```sh
bun install --frozen-lockfile
bun run dev
```

`bun run dev:web` starts Vite alone. It is useful for frontend work, but the ordinary browser does not supply the native MyGo service bridge; use `bun run dev` for full functionality. Frontend assets are bundled into desktop builds.

## Checks

```sh
CGO_ENABLED=0 go test ./...
CGO_ENABLED=0 go vet ./...
go tool mygo vet .
bun run lint
bun run test
bun run build:web
```

For faster local feedback, use `bun run typecheck:fast` (Bun’s built-in checker) and `bun run test:fast` (Bun’s test runner). CI keeps `tsc` and Vitest as the reference checks. Bun’s test runner ignores `vitest.config.ts`, so run `bun run test` before committing.

Format Go with `gofmt`. `bun run build:web` type-checks TypeScript and builds the frontend; `bun run typecheck` can be run separately. When changing exposed Go APIs, run `bun run generate` and commit `src/mygo.ts` with the API change. Generated locale accessors must also stay consistent with `locales/*.json`.

Optional network tests (excluded from ordinary offline checks):

```sh
RADIO_LIVE=1 go test -run Live ./internal/directory
RADIO_LIVE=1 RADIO_LIVE_URL=https://example.com/stream go test -run Live ./internal/icy
```

Replace the example stream with a real test URL. These tests contact external services.

On Linux with the GIO GNOME proxy resolver and GSettings schemas installed, verify system proxy routing (uses a private GSettings keyfile and local proxy):

```sh
RADIO_SYSTEM_PROXY_TEST=1 CGO_ENABLED=0 go test -run '^TestProxyRouting$' -v ./internal/app
```

macOS/Windows native playback, HLS, and system proxy resolution still require real-machine validation.

### Catalog query benchmark

Provide a public Radio Browser JSON snapshot (30,000–50,000 stations) to benchmark first-page queries, publication, and DB page size in a temp database (skipped when unset):

```sh
RADIO_BENCH_CATALOG=/path/to/catalog.json CGO_ENABLED=0 go test ./internal/store -run '^$' -bench BenchmarkCatalog -benchtime=300ms -count=3 -v
```

### Linux audio isolation and desktop smoke tests

Audio isolation checks (requires graphical session or `xvfb-run`, Go, Bun, FFmpeg, mpv, PipeWire, WirePlumber 0.5+, `pactl`/`parec`, `dbus-daemon`; PulseAudio for `--server pulseaudio`):

```sh
RADIO_AUDIO_TEST=1 CGO_ENABLED=0 go test ./internal/audio
uv run --no-project tools/test-audio-isolation.py
uv run --no-project tools/test-audio-isolation.py --server pulseaudio
```

Desktop smoke test (builds with `-tags radio_e2e`, uses isolated XDG dirs and synthetic local proxy; set `RADIO_DESKTOP_CAPTURE=/path/out.png` to screenshot settings):

```sh
dbus-run-session -- uv run --no-project tools/test-desktop.py
# Headless Linux with Xvfb and D-Bus:
dbus-run-session -- xvfb-run -a uv run --no-project tools/test-desktop.py
```

## Packages

```sh
bun run build
# Optional: target Linux explicitly
go tool mygo build -platform linux/amd64
```

Output is placed under `build/<platform>-<architecture>/`. Cross builds require MyGo's target-specific prerequisites; native builds are the simplest starting point.

| Target | Output |
| --- | --- |
| Windows x64 | Executable and unsigned `radio-desktop-setup-<version>-amd64.exe` NSIS installer |
| macOS | `.app`, `.dmg` |
| Linux | Executable, `.desktop`, `.deb`, `.rpm`, tarball, separate user-level `install.sh`, and `PKGBUILD` |

Set `version` to the version of your local build with `version=$(bun -p 'require("./internal/buildinfo/mygo.base.json").version')`. To install a locally built Debian/Ubuntu package, use `sudo apt install ./build/linux-amd64/radio-desktop_${version}_amd64.deb`. For the tarball, review the separate script and run `sh ./build/linux-amd64/install.sh ./build/linux-amd64/radio-desktop-${version}-linux-amd64.tar.gz`. Release downloads provide `install.sh` as its own asset; it is not inside the tarball. Use the matching architecture. macOS users can copy the app from the disk image to Applications. Local macOS builds use an ad hoc app signature by default. Gatekeeper can block downloaded copies.

Windows installers install for the current user under `%LOCALAPPDATA%\Programs`, create a Start menu shortcut, and provide an uninstaller in Settings > Apps. Run `bun run build` on Windows to build the installer; when cross-compiling from Linux, install NSIS (`makensis`) first. Windows installation, tray behavior, media controls, and MP3/AAC/HLS playback still need a real-machine smoke test.

`internal/buildinfo/mygo.base.json` controls the app version, identifier, packaging, extra resources, and Linux dependencies. `package.json` declares the SPDX license. Packages include `LICENSE` and `THIRD_PARTY_NOTICES.md`; the frontend also embeds the Twemoji attribution in `third-party-notices.txt`.

After updating dependencies, run `bun install --frozen-lockfile`, `go mod download`, and `uv run --no-project tools/update-notices.py` to refresh bundled license texts. Review the result for newly added components.

When distributing binaries, provide the corresponding source for that exact version under GPL-3.0, including the lockfile and build instructions, and preserve third-party license notices. Keep version metadata and release notes aligned. The release workflow prepares a draft for manual review and publication.

## CI

- **Checks** runs formatting, Go vet, MyGo vet, cross-platform Go build checks (`darwin/arm64`, `darwin/amd64`, `windows/amd64`), Rust worker tests (with Cargo cache), backend tests, generated binding checks, frontend tests, and the web build on pushes (ignoring `v*` tags to avoid duplicating release checks) and pull requests. Live network/audio playback tests are opt-in locally.
- **Desktop packages** runs on manual dispatch, with Linux x86_64 (`ubuntu-24.04`), Windows x64 (`windows-2025`), and a single Apple Silicon macOS runner (`macos-15`) that builds and verifies both macOS Apple Silicon (`arm64`) and Intel (`amd64`) packages with Cargo caching—avoiding extra macOS runner queue pressure while skipping redundant macOS unit tests already covered by **Checks**. The Windows runner runs backend tests and requires an NSIS installer before uploading. macOS verifies both disk images, executable architectures, source commit, helper entitlements, and app signatures. When `MYGO_UPDATER_PRIVATE_KEY` is present, builds also sign update archives, generate deltas from prior signed releases, and emit `update-*.json` manifests and `install.ps1`/`install.sh`. It uses read-only repository permissions and does not publish releases. The optional manual `source_ref` input builds an existing tag or commit with the current workflow; artifact names include the checked-out source commit.
- **Release draft** runs on `v*` tags. The tag must equal `v` plus the version in `internal/buildinfo/mygo.base.json`, and `CHANGELOG.md` must have a nonempty section for that version (plain or bracketed headings, with optional dates). After `validate`, it runs **Checks** and all four platform package builds in parallel (requiring `MYGO_UPDATER_PRIVATE_KEY` and all four `update-*.json` manifests) and gates draft creation on both succeeding, producing a draft containing the version's changelog notes, installers (`.dmg`, `.deb`, `.rpm`, `-setup-*.exe`), signed update archives/manifests/deltas, `install.sh`, `install.ps1`, the matching source archive, and `SHA256SUMS`. Tags containing a prerelease suffix create prerelease drafts. Reruns can replace draft assets, but refuse to change a published release. Update manifests use Ed25519 independently of macOS code signing. Windows installers remain unsigned.
- **Desktop smoke test** is a separate manual Linux workflow using Xvfb and a private D-Bus session. It exercises real native menus and WebView persistence without adding a graphical runtime to ordinary Checks.

### macOS signing and notarization

Set all five GitHub Actions secrets for tag releases. Keep the certificate and passwords out of the repository.

| Secret | Value |
| --- | --- |
| `MACOS_CERTIFICATE_P12` | Base64 of a password-protected PKCS#12 export containing one Developer ID Application certificate and its private key |
| `MACOS_CERTIFICATE_PASSWORD` | Password for the export |
| `APPLE_ID` | Apple Account email for notarization |
| `APPLE_TEAM_ID` | Developer team ID for that certificate |
| `APPLE_APP_PASSWORD` | App-specific password for the Apple Account |

With all five secrets, each macOS runner imports the identity into a temporary keychain. MyGo signs the app with the hardened runtime and a timestamp before creating the signed DMG and update archive. The signing settings in `mygo.config.ts` tell MyGo to submit the app and then the DMG to Apple and staple both tickets. The app already carries its ticket when MyGo packs it for installation and updates. The runner validates both tickets and checks the image and the mounted app with Gatekeeper before upload. Signing or notarization failures stop the release.

With none of these secrets, the draft includes a first-launch warning. Partial configuration fails validation. Manual **Desktop packages** builds always use ad hoc signing. To test a downloaded release, use a browser on a different Mac, verify the DMG checksum, drag the app to Applications and open it from Finder.

## Release a version

Set `version` in `internal/buildinfo/mygo.base.json` and add the matching section to `CHANGELOG.md`. The Go binaries, WebView requests and packages use this version at build time. Keep both READMEs and user guides aligned with download formats and behavior. Run the checks above and validate release metadata before committing and tagging:

```sh
tag="v$(bun -p 'require("./internal/buildinfo/mygo.base.json").version')"
go run ./tools/release -tag "$tag" -notes /tmp/radio-release-notes.md
git tag -a "$tag" -m "Radio Desktop $tag"
```

Push the reviewed commit and tag to the GitHub remote. The release workflow builds Linux x86_64, macOS Apple Silicon (arm64) and Intel (amd64), and Windows x64 from the same commit. Wait for it to finish, run the manual Desktop smoke test for that tag, and download the draft's assets. Check the SHA256 entries, package versions and architectures, bundled licenses, source contents, and platform runtime requirements before publishing. The source archive is generated with `git archive` from the tagged commit and includes tracked build inputs and lockfiles. It is covered by the same checksum file as the installers.

Publish the reviewed draft from GitHub or with `gh release edit "$tag" --draft=false --latest`. Record validation limits in the release notes, particularly unsigned macOS/Windows installers (Gatekeeper/SmartScreen) and any platform installation, auto-update, or playback checks that were not run. A newer package preserves the normal user-data directory, and writable installations can update in-app from published signed releases.

### Documentation maintenance

When changing user-facing features, architecture, storage schemas, shortcuts, or CLI/MCP tools, update the matching public docs in the same branch:

- Keep `README.md` / `README.zh-CN.md` (overview diagram, grouped features, install/upgrade notes) and `docs/user-guide.md` / `docs/user-guide.zh-CN.md` aligned across both languages.
- Keep `docs/development.md` (focused architecture diagrams, SQLite schema version, source map) and `docs/agent-skills*.md` / `skills/` synchronized with the implementation.
- Refresh `docs/images/` using an isolated profile without personal data when the main UI changes noticeably, and record the captured version in `docs/images/README.md`.
- Run `CGO_ENABLED=0 go test .` (`consistency_test.go`) to verify version strings, skill metadata, local doc links and heading anchors, and schema-version alignment.

## Architecture

Focused runtime paths across Go, React/Zustand, WebView audio, the isolated speech worker, and local control IPC.

### Playback and network routing

```mermaid
flowchart TB
  UI["Main Window\n(React / Zustand)"] <-->|MyGo IPC| Svc["Go Application Service"]
  UI --> Player["WebView Audio"]

  Player -->|Auto mode| Upstream["Upstream Streams & Feeds"]
  Player -->|"hls.js\n(MyGo Fetch)"| Transport["Go HTTP Transport"]
  Player -->|"Manual / Direct / Auto fallback"| Relay["Signed Loopback\nHTTP / HLS Relay"]
  Player -->|Offline| LocalFS["Loopback\nRange Server"]

  Relay --> Transport
  Svc --> GoJobs["ICY · Directory\nPlaylist · Podcast · Updater"]
  GoJobs --> Transport
  Transport --> Upstream
  LocalFS --> Disk[("Offline Audio")]
```

Proxy settings take effect on next launch so active streams keep a consistent policy. See `internal/network` and `src/hls-loader.ts` for relay/HLS enforcement and tests.

### Podcasts, transcription, and captions

```mermaid
flowchart TB
  Feeds["RSS / Atom & Apple Podcasts"] <--> GoPod["Go Main Process\nPodcast Engine · Window Scheduler\nAudio Decode (pure-Go / optional FFmpeg)\nCache & Subtitle Events"]

  GoPod <--> Storage[("Local Storage\nSQLite (radio.db)\nOffline Audio · Transcript Cache")]

  GoPod -->|"stdin JSONL + binary PCM\n(with .pcm fallback)"| Worker["Isolated Speech Worker\nsherpa-onnx + Silero VAD"]
  Models[("Speech Runtime\n& Models")] --> Worker
  Worker -->|"stdout JSONL\n(ready / segment / done)"| GoPod

  GoPod -->|Subtitle events| MainWin["Main Window\nLive Bar · Now Playing · Zen Mode"]
  MainWin -->|CaptionFrame| OverlayGo["Go Overlay Controller"]
  OverlayGo -->|EventCaptionFrame| OverlayWin["Desktop Caption Overlay"]
```

Structured metadata lives in SQLite (`radio.db`, schema v10); downloaded audio (`podcasts/`), transcript caches (`podcasts/transcripts/`), translation caches (`podcasts/translations/`), speech assets (`speech/`), and offline translation models (`translation/`) live separately on disk. Native `sherpa-onnx` + Silero VAD inference runs in an isolated subprocess (`--speech-worker` or macOS `cmd/radio-speech-worker`), and offline subtitle translation runs in an isolated Rust subprocess (`rust/radio-translate-worker`, bundled under `resources/<goos>-<goarch>/bin/`) so native faults never crash the GUI.

### Background control, MCP, Agent Skills, and deep links

```mermaid
flowchart TB
  Agent["AI Agent + Agent Skills"] --> MCP["radio-desktop mcp (stdio)"]
  Agent -. CLI fallback .-> CLI["radio-desktop ctl / radioctl"]
  WM["Shell / WM / Status Bar"] --> CLI

  CLI & MCP -->|"Unix IPC 0700/0600\n(Linux & macOS)"| CtlSrv["Go Control Server"]

  CtlSrv -->|"Read queries\n(search / list / cached transcript)"| GoDirect["Go Service + SQLite / Cache"]
  CtlSrv -->|"Playback · live status\nFavorites / Queue writes (frontend-first)"| Bridge["Frontend Control Bridge"]
  Bridge <--> MainUI["Main Window\nReact / Zustand + WebView Audio"]
  Bridge -. "CodeNotReady / reload fallback\n(writes & status snapshot only)" .-> GoDirect

  OS["OS URL Handler (radiodesktop://)"] --> DL["Deep Link Queue & SSRF Guard"]
  DL -->|Cold-start before auto-resume| MainUI
```

See `internal/control/methods.go` for the authoritative RPC/capability/MCP/timeout registry and the [Agent Skills guide](agent-skills.md) for runtime tool workflows.

## Source map

| Path | Responsibility |
| --- | --- |
| `main.go` | Early CLI/MCP/worker dispatch, single-instance lock, lifecycle, native menus, tray, global shortcuts, system media integration |
| `cmd/radio-speech-worker/` | Isolated macOS helper binary for Hardened Runtime `sherpa-onnx` library loading |
| `internal/app` | Bound application service, preferences, playback sessions, M3U playlist subscriptions, podcasts, live subtitles, caption overlay, storage governance, control bridge, deep links, updates, power/sleep/recovery |
| `internal/buildinfo` | Shared package version and HTTP User-Agent from the embedded MyGo configuration |
| `internal/control` | User-private local IPC server/client, `ctl`/`radioctl` CLI, stdio MCP bridge, JSON protocol and error codes |
| `internal/media` | Shared audio/HTTP validation, binary PCM I/O, disk-space checks, and subprocess IPC helpers |
| `internal/model` | Shared station, podcast, download, transcript, and storage summary types |
| `internal/directory` | Radio Browser discovery, failover, bootstrap, catalog synchronization |
| `internal/playlist` | Remote extended M3U playlist fetcher, content-based parser, single-station HLS detection, and per-source 1:1 station matcher |
| `internal/podcast` | RSS/Atom parser, Apple Podcasts directory, OPML 2.0, chapters/transcripts, progressive transcription, offline downloads, refresh scheduler |
| `internal/speech` | Isolated `sherpa-onnx` + Silero VAD worker, SHA-256 runtime/model downloads, pure-Go audio window decoding with optional FFmpeg fallback |
| `internal/translate` | Offline Mozilla Firefox Translations model manifest/downloads (`zstd` + dual SHA-256), CPU ISA worker selection, isolated Rust worker management, and per-cue translation cache |
| `rust/radio-translate-worker/` | Isolated native Rust translation subprocess wrapping `fxtranslate 0.5.0` (portable + optional SIMD builds, full vocabulary) |
| `internal/network` | Proxy routing, signed HTTP/HLS relay, authenticated loopback Range file server |
| `internal/store` | SQLite (`schema v10`) catalog (FTS5 trigram search + partial covering indexes), `station_sources` table, podcast tables (`podcast_episodes_fts`), `local_audio_items` table, queries, favorites, history, preferences |
| `internal/icy` | ICY track title/artwork parsing and reconnects |
| `internal/liveaudio` | Delayed live radio single-connection ingest (pure-Go MP3 with inline ICY demux and FFmpeg fallback), 48 kHz PCM ring buffer, timeshift seek, crash-safe M4A/WAV recorder & clip writer with WAL recovery, FIR downsampler, and `mygo/audio` delayed player |
| `internal/audio` | Linux application volume isolation |
| `src/` | Main window React UI, Zustand stores, WebView `<audio>` player, `RadioHlsLoader`, Zen Mode, `CaptionPublisher`, share links |
| `src/overlay/` | Independent frameless always-on-top desktop caption overlay |
| `skills/` | Built-in Agent Skills (`radio-desktop-control`, `radio-desktop-transcript`, `radio-desktop-library`) |
| `locales/` | English and Simplified Chinese message catalogs |
| `resources/` | Application and tray artwork |
| `tools/` | Release validator, notice generator, speech helper builder, Linux audio/desktop test harnesses |

# Development and packaging

[README](../README.md) · [User guide](user-guide.md) · [Agent Skills guide](agent-skills.md) · [Contributing](../CONTRIBUTING.md)

## Prerequisites

- Go 1.27.3 or newer (the minimum is recorded in `go.mod`).
- Bun 1.4.2, matching CI, and Node.js 24 for the Node-based test environment.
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
bun run test
bun run build:web
```

Format Go with `gofmt`. `bun run build:web` type-checks TypeScript and builds the frontend; `bun run typecheck` can be run separately. When changing exposed Go APIs, run `bun run generate` and commit `src/mygo.ts` with the API change. Generated locale accessors must also stay consistent with `locales/*.json`.

Optional network tests (excluded from ordinary offline checks):

```sh
RADIO_LIVE=1 go test -run Live ./internal/directory
RADIO_LIVE=1 RADIO_LIVE_URL=https://example.com/stream go test -run Live ./internal/icy
```

Replace the example stream with a real test URL. These tests contact external services.

The offline backend tests also verify environment proxy routing through a local server, including catalog requests, click reports, ICY metadata, artwork, loopback bypass, and proxy errors. On Linux with the GIO GNOME proxy resolver and GSettings schemas installed, also verify system proxy routing:

```sh
RADIO_SYSTEM_PROXY_TEST=1 CGO_ENABLED=0 go test -run '^TestProxyRouting$' -v ./internal/app
```

This uses a private GSettings keyfile and fresh subprocesses; it does not change desktop settings or contact external servers. The test uses an unresolvable destination served by the local proxy, so successful internet access cannot hide requests bypassing that proxy. macOS/Windows native playback and system proxy resolution still require platform testing.

The network package also tests explicit HTTP proxies, HTTPS CONNECT, SOCKS5 remote DNS, direct mode, continuous stream cancellation, byte ranges, and proxy failure without direct fallback. Native HLS relay tests traverse redirected master playlists, alternate audio, media playlists, segments, initialization maps, and encryption keys. Relay access requires a signed URL and the exact loopback Host; unsupported external references fail instead of escaping the configured policy. Network preferences take effect at the next launch so active streams keep a consistent policy.

### Catalog sync notifications

The backend fixes a sync's origin when accepting the job. Both the bootstrap
snapshot and the final result carry `SyncResult.userRequested`; automatic
startup checks set it to false, and a new manual sync sets it to true.
Coalesced requests keep the running job's origin. The frontend uses this event
field for message priority, including when the event arrives before the IPC
response. A frontend flag recording clicks cannot identify the accepted job.
Bootstrap failure terminates the sync; only a successful bootstrap continues
to the full catalog download.

Store/event regression tests exercise coalesced clicks and delayed IPC replies
with the real notification store. Backend tests stall a local HTTP request,
coalesce a request from the opposite source, and verify the origin on partial
and final events, including bootstrap failures.

### Application shutdown

The service owns an application context. OnBeforeQuit arms the quit escape
hatch so closing the main window does not hide it to the tray; OnQuitCanceled
disarms it if another listener cancels the quit, and OnWillQuit begins shutting
down without blocking the native UI thread. When the OS ends the session
(`QuitEvent.SessionEnding`), background work is canceled immediately and
`app.Close` completes synchronously in OnQuit before the OS terminates the
process. During active playback or catalog sync, `mygo.Power.KeepRunning`
prevents macOS App Nap and Windows background throttling while allowing normal
system idle sleep; the lease is released on pause, stop, sync completion, and
shutdown. After the event loop returns, app.Close waits for startup/catalog sync,
click reports, the ICY sidecar and its watchdog, artwork publication, and
admitted sleep callbacks. It also removes the media-command and updater
subscriptions. Only then are the network session and SQLite store closed. Close
is idempotent and is kept outside the generated frontend service API.

Catalog publication uses a context-aware transaction: cancellation rolls back
an incomplete replacement, preserving the previous catalog. Regression tests
cancel live local HTTP requests and a publication holding SQLite's writer lock,
and race job registration against shutdown. SQLite already provides transaction
recovery on crashes; graceful shutdown prevents avoidable late work at exit.
Force-killing the process still bypasses application cleanup.

### Catalog query benchmark

Provide a public Radio Browser JSON snapshot containing 30,000–50,000 stations:

```sh
RADIO_BENCH_CATALOG=/path/to/catalog.json CGO_ENABLED=0 go test ./internal/store -run '^$' -bench BenchmarkCatalog -benchtime=300ms -count=3 -v
```

The benchmark imports the snapshot into a temporary database; it never opens
an application profile. It measures complete first-page queries (including
total counts and JSON decoding), catalog publication, allocations, and database
page size. Without the environment variable it is skipped.

A deterministic 40,000-station sample from a cached public directory, tested
on Linux amd64 / Intel i5-8365U, gave these ranges over three runs:

| Measurement | Previous indexes | Matching popularity/name indexes |
| --- | --- | --- |
| Popularity, first 50 | 58.2–58.6 ms | 2.81–2.85 ms |
| Name, first 50 | 60.5–61.1 ms | 2.99–3.05 ms |
| Republish 40,000 | 5.35–5.36 s | 5.29–5.35 s |
| Database pages in bytes | 69,783,552 | 69,828,608 |

Popularity exceeded the 20 ms review threshold, so its index now follows the
actual ordering, including votes and the NOCASE name tie-breaker. The name
index uses NOCASE too; both omit the unconstrained custom column. They replace
the old indexes on existing profiles at startup. Query-plan tests reject a
temporary sort for these two unfiltered orders. The measured size increase was
45,056 bytes (0.065%); publication differences are within the observed noise.
The application now publishes with a cancellable context. A separate
`publish-cancellable` sub-benchmark measured 5.90–5.93 s on the same sample
after the shutdown change, about 11% above the ordinary publication benchmark.
This cancellation overhead is separate from the index comparison above.

Votes and bitrate still measured about 55–56 ms; these less frequent sorts
retain their existing behavior. Filtered queries and other machines can differ.

### HLS playback and relay boundaries

For identified HLS streams under Manual or Direct proxy mode, prefer hls.js with `RadioHlsLoader` when `Hls.isSupported()` succeeds. This uses the original upstream URLs and the selected Go network policy for playlists, segments, and keys. Platforms with native HLS and no compatible MSE implementation use the native media relay. Automatic mode retains the platform's native HLS preference. Unknown formats are probed after a native failure, through the existing bounded fallback path.

The native relay supports the following request and playlist behavior:

| Area | Supported behavior |
| --- | --- |
| Playlist references | Rewrite HTTP(S) URI lines and quoted `URI`/`*-URI` attributes against the final redirect URL, including variant playlists, alternate audio, keys, initialization maps, parts, preload hints, and rendition reports; inline `data:` references stay inline |
| Resource types | Signed routes carry the resource type: directory HLS hints and `.m3u`/`.m3u8` identify root playlists; variant, alternate, I-frame, and rendition-report references identify child playlists; segments, keys, maps, parts, preload hints, and artwork are binary regardless of extension or content prefix |
| Unknown resources | A complete GET probes an unknown target from its final URL, MIME type, or initial `#EXTM3U` bytes, including when its first request is HEAD or Range; recognized media/binary MIME classifications and successfully validated playlists are shared by subsequent requests; HTML, JSON, text, other non-media responses, and failed probes do not establish a cached type |
| Type changes | MIME, final redirect URLs, and prefixes propose a playlist type without changing the cache; cache it only after a complete 200 response passes size, text, and reference-rewriting checks; a complete GET is reused, while HEAD or a partial response requires a full playlist fetch; failed reads, invalid bodies, unsupported references, and upstream errors make learned routes eligible for another probe; explicitly signed references keep their original type |
| Concurrent classification | Cache updates are conditional on the observed revision, so an older in-flight response cannot replace a newer accepted result; record outcomes before sending responses so a retry observes the completed update; the probe gate is separate from the cache lock, allowing another request to recover while a candidate playlist body remains incomplete |
| Playlist text | Require an exact `#EXTM3U` first line, valid UTF-8, LF or CRLF line endings, and no prohibited control characters before rewriting; these checks cover relay input and references, rather than full HLS semantic conformance |
| Playlist ranges | Fetch a complete playlist before rewriting; byte, suffix, multiple, and unsatisfiable ranges are evaluated over the rewritten representation; HEAD describes its length and If-Range uses its generated ETag |
| Media ranges | Forward identified binary Range and If-Range requests and preserve upstream status, body, and validators; without an explicit HLS type-change signal, multipart 206 and 416 responses never trigger a speculative full GET or wait for body sniffing |
| Low latency reloads | Merge appended `_HLS_msn`, `_HLS_part`, and `_HLS_skip` into the signed upstream URL, preserving authentication parameter encoding and order; media sequence and part values are unsigned 64-bit integers, part requires a sequence, and skip accepts `YES` or `v2` |
| Query boundary | Appended query fields outside those three directives, duplicate directives, and invalid values return 400; original signed query fields remain intact |
| Limits | Playlists are capped at 2 MiB; unknown-type classification has a 2-second budget including waiting for a concurrent probe, response headers, and the initial prefix (504 on timeout); identified streams continue without that probe deadline; other upstream response headers have a 15-second deadline; disconnects cancel the upstream request |

Variable substitution, content steering, malformed/unquoted URI attributes, and non-HTTP(S) external references are rejected by the native relay. hls.js handles supported extensions directly when available; an unsupported native playlist may trigger that existing fallback. These bounds do not establish full low latency HLS conformance. Native HLS behavior on macOS and Windows still needs real-machine validation.

Classification regression tests cover unknown, learned binary, and learned playlist entries across GET, HEAD, and Range. They exercise upstream errors, partial and truncated bodies, size and text validation, unsupported references, failed refetches, cancellation, and concurrent results arriving out of order, followed by recovery to ordinary audio. UTF-8 and line-ending requirements are described in [RFC 8216 section 4.1](https://www.rfc-editor.org/rfc/rfc8216.html#section-4.1).

Linux audio isolation checks:

```sh
RADIO_AUDIO_TEST=1 CGO_ENABLED=0 go test ./internal/audio
uv run --no-project tools/test-audio-isolation.py
uv run --no-project tools/test-audio-isolation.py --server pulseaudio
```

The real WebView regression requires a graphical session (or `xvfb-run`), Go, Bun, FFmpeg, mpv, PipeWire, WirePlumber 0.5+, `pactl`/`parec`, and `dbus-daemon`. PulseAudio is needed for the second variant. It starts private audio services and uses generated local media and a virtual sink; it does not need public radio streams or a physical sound card. Linux playback assigns an application-specific volume restoration identity to avoid overwriting other players' saved Music-role volumes.

Linux desktop smoke test:

```sh
dbus-run-session -- uv run --no-project tools/test-desktop.py
# On a headless Linux machine with Xvfb and D-Bus installed:
dbus-run-session -- xvfb-run -a uv run --no-project tools/test-desktop.py
```

This builds the app with the `radio_e2e` tag and the inspector enabled, then uses MyGo Automation to change the theme, language, and proxy through settings and verify them after restart. A local proxy serves synthetic audio and artwork for an unresolvable destination, rejects other requests, and verifies a real native media request. The second launch has conflicting proxy environment variables to verify the saved manual policy takes precedence. A stalled stream verifies that the real MPRIS PlayPause command cancels connecting playback. Playback is muted. It needs `gdbus`, a session bus, the ordinary Linux runtime libraries, Go, Bun, uv, a graphical session, and working media components; no public streams are used. Private temporary XDG directories and an automation socket isolate app state. Failures print app logs and page text. Set `RADIO_DESKTOP_CAPTURE` to a PNG path to capture the settings page. The test currently supports Linux; normal builds exclude the automation import.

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

To install a locally built Debian/Ubuntu package, use `sudo apt install ./build/linux-amd64/radio-desktop_0.7.5_amd64.deb`. For the tarball, review the separate script and run `sh ./build/linux-amd64/install.sh ./build/linux-amd64/radio-desktop-0.7.5-linux-amd64.tar.gz`. Release downloads provide `install.sh` as its own asset; it is not inside the tarball. Use the matching architecture. macOS users can copy the app from the disk image to Applications. Local macOS builds use an ad hoc app signature by default. Gatekeeper can block downloaded copies.

Windows installers install for the current user under `%LOCALAPPDATA%\Programs`, create a Start menu shortcut, and provide an uninstaller in Settings > Apps. Run `bun run build` on Windows to build the installer; when cross-compiling from Linux, install NSIS (`makensis`) first. Windows installation, tray behavior, media controls, and MP3/AAC/HLS playback still need a real-machine smoke test.

`mygo.base.json` controls the app version, identifier, packaging, extra resources, and Linux dependencies. `package.json` declares the SPDX license. Packages include `LICENSE` and `THIRD_PARTY_NOTICES.md`; the frontend also embeds the Twemoji attribution in `third-party-notices.txt`.

After updating dependencies, run `bun install --frozen-lockfile`, `go mod download`, and `uv run --no-project tools/update-notices.py` to refresh bundled license texts. Review the result for newly added components.

When distributing binaries, provide the corresponding source for that exact version under GPL-3.0, including the lockfile and build instructions, and preserve third-party license notices. Keep version metadata and release notes aligned. The release workflow prepares a draft for manual review and publication.

## CI

- **Checks** runs formatting, Go vet, MyGo vet, backend tests, generated binding checks, frontend tests, and the web build on pushes and pull requests. Live network/audio playback tests are opt-in locally.
- **Desktop packages** runs on manual dispatch, with Linux x86_64, macOS Apple Silicon and Intel, and Windows x64 builds and downloadable workflow artifacts. Both macOS architectures and Windows run the backend tests on native runners. macOS jobs verify the disk image, executable architecture, source commit and app signature. The Windows job requires an NSIS installer before uploading. When `MYGO_UPDATER_PRIVATE_KEY` is present, builds also sign update archives, generate deltas from prior signed releases, and emit `update-*.json` manifests and `install.ps1`/`install.sh`. It uses read-only repository permissions and does not publish releases. The optional manual `source_ref` input builds an existing tag or commit with the current workflow; artifact names include the checked-out source commit.
- **Release draft** runs on `v*` tags. The tag must equal `v` plus the version in `mygo.base.json`, and `CHANGELOG.md` must have a nonempty section for that version (plain or bracketed headings, with optional dates). It runs Checks and all four package builds (requiring `MYGO_UPDATER_PRIVATE_KEY` and all four `update-*.json` manifests) before creating a draft containing the version's changelog notes, installers (`.dmg`, `.deb`, `.rpm`, `-setup-*.exe`), signed update archives/manifests/deltas, `install.sh`, `install.ps1`, the matching source archive, and `SHA256SUMS`. Tags containing a prerelease suffix create prerelease drafts. Reruns can replace draft assets, but refuse to change a published release. Update manifests use Ed25519 independently of macOS code signing. Windows installers remain unsigned.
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

Update `mygo.base.json`, the application and directory User-Agent strings, and the version section in `CHANGELOG.md`. Keep both READMEs and user guides aligned with download formats and behavior. Run the checks above and validate release metadata before committing and tagging:

```sh
go run ./tools/release -tag v0.7.5 -notes /tmp/radio-release-notes.md
git tag -a v0.7.5 -m "Radio Desktop v0.7.5"
```

Push the reviewed commit and tag to the GitHub remote. The release workflow builds Linux x86_64, macOS Apple Silicon (arm64) and Intel (amd64), and Windows x64 from the same commit. Wait for it to finish, run the manual Desktop smoke test for that tag, and download the draft's assets. Check the SHA256 entries, package versions and architectures, bundled licenses, source contents, and platform runtime requirements before publishing. The source archive is generated with `git archive` from the tagged commit and includes tracked build inputs and lockfiles. It is covered by the same checksum file as the installers.

Publish the reviewed draft from GitHub or with `gh release edit v0.7.5 --draft=false --latest`. Record validation limits in the release notes, particularly unsigned macOS/Windows installers (Gatekeeper/SmartScreen) and any platform installation, auto-update, or playback checks that were not run. A newer package preserves the normal user-data directory, and writable installations can update in-app from published signed releases.

### Documentation maintenance

When changing user-facing features, architecture, storage schemas, shortcuts, or CLI/MCP tools, update the matching public docs in the same branch:

- Keep `README.md` / `README.zh-CN.md` (overview diagram, grouped features, install/upgrade notes) and `docs/user-guide.md` / `docs/user-guide.zh-CN.md` aligned across both languages.
- Keep `docs/development.md` (focused architecture diagrams, SQLite schema version, source map) and `docs/agent-skills*.md` / `skills/` synchronized with the implementation.
- Refresh `docs/images/` using an isolated profile without personal data when the main UI changes noticeably, and record the captured version in `docs/images/README.md`.
- Run `CGO_ENABLED=0 go test .` (`consistency_test.go`) to verify version strings, skill metadata, local doc links and heading anchors, and schema-version alignment.

## Architecture

The README contains a high-level system overview. The focused diagrams below trace the main runtime paths implemented across Go, React/Zustand, the WebView audio engine, the isolated speech worker, and local control IPC.

### Playback and network routing

Live radio and podcast playback share the main window's WebView `<audio>` element (`src/player.ts`), but audio and metadata traverse distinct network paths depending on proxy mode, stream format, and offline availability:

```mermaid
flowchart TB
  UI["Main Window\n(React / Zustand)"] <-->|MyGo IPC| Svc["Go Application Service"]
  UI --> Player["WebView Audio"]

  Player -->|Auto mode| Upstream["Upstream Streams & Feeds"]
  Player -->|"hls.js\n(MyGo Fetch)"| Transport["Go HTTP Transport"]
  Player -->|"Manual / Direct"| Relay["Signed Loopback\nHTTP / HLS Relay"]
  Player -->|Offline| LocalFS["Loopback\nRange Server"]

  Relay --> Transport
  Svc --> GoJobs["ICY · Directory\nPodcast · Updater"]
  GoJobs --> Transport
  Transport --> Upstream
  LocalFS --> Disk[("Offline Audio")]
```

- **Direct vs. proxied media**: In Automatic proxy mode, ordinary HTTP(S) audio and native HLS streams load directly through the system WebView (`src/player.ts`). In Manual or Direct mode, `internal/network` (`relay.go`) signs loopback relay URLs (`MediaURL` / `StreamURL` / `ResourceURL`) so WebView audio, native HLS, and artwork strictly follow the configured Go `network.Transport` without direct fallback.
- **hls.js path**: `RadioHlsLoader` (`src/hls-loader.ts`) routes playlists, byte ranges, and keys through `@mygo-plugins/fetch`, which uses the same Go `network.Transport` and avoids browser CORS limits.
- **Offline playback**: Completed podcast downloads (`internal/app/podcast.go`) are served over an HMAC-authenticated loopback HTTP Range server (`internal/network/localfile.go`) verified inside the resolved download root (`podcasts/` or custom `podcastDownloadDir`), with the remote URL retained as fallback.
- **Live metadata & outbound Go jobs**: `internal/icy` opens a separate Go connection for live radio streams only (skipped for HLS, reset on candidate switch, closed immediately when paused). `internal/directory`, `internal/podcast`, and `mygo.Updater` share `network.Transport`.

### Podcasts, transcription, and captions

Structured metadata lives in SQLite (`radio.db`, application database schema v5), while large media files, cached transcripts, and speech artifacts are stored separately on disk. Window scheduling, audio decoding, caching, and events run in the Go main process, while VAD/ASR inference runs in an isolated worker process:

```mermaid
flowchart TB
  Feeds["RSS / Atom & Apple Podcasts"] <--> GoPod["Go Main Process\nPodcast Engine · Window Scheduler\nAudio Decode (pure-Go / optional FFmpeg)\nCache & Subtitle Events"]

  GoPod <--> Storage[("Local Storage\nSQLite (radio.db)\nOffline Audio · Transcript Cache")]

  GoPod -->|"stdin JSONL\n(temp .pcm + clip)"| Worker["Isolated Speech Worker\nsherpa-onnx + Silero VAD"]
  Models[("Speech Runtime\n& Models")] --> Worker
  Worker -->|"stdout JSONL\n(ready / segment / done)"| GoPod

  GoPod -->|Subtitle events| MainWin["Main Window\nLive Bar · Now Playing · Zen Mode"]
  MainWin -->|CaptionFrame| OverlayGo["Go Overlay Controller"]
  OverlayGo -->|EventCaptionFrame| OverlayWin["Desktop Caption Overlay"]
```

- **Storage separation**: `radio.db` (schema v5) stores the Radio Browser catalog (with FTS5 trigram search), favorites, history, podcast feeds/episodes/aliases/bookmarks/queue, and preferences. Downloaded audio defaults to `podcasts/` (or a custom `podcastDownloadDir` if configured via settings), transcript caches live under `podcasts/transcripts/`, and the native `sherpa-onnx` runtime plus downloaded models live under `speech/`.
- **Process boundary & worker IPC**: The Go main process (`internal/podcast/progressive.go`, `internal/speech/chunks.go`) manages 15-second progressive window scheduling (advancing forward from the playback window before backfilling earlier gaps), decodes each window into a temporary 16 kHz mono float32le `.pcm` file under `speech/tmp/` (built-in pure-Go decoder with optional external FFmpeg subprocess fallback), merges cues, persists `.partial.json`/`.json` caches, and emits subtitle events. The isolated speech worker (`internal/speech/native_worker.go`, launched via `--speech-worker` or the signed macOS `cmd/radio-speech-worker` helper) loads SHA-256-verified `sherpa-onnx` + Silero VAD libraries and talks to Go over **stdin/stdout JSONL**—reading `{path, clip_start_ms, clip_end_ms}` requests, decoding that temporary `.pcm` file for VAD/ASR, and emitting `ready` / `segment` / `done` JSONL events so native library faults never crash the GUI.
- **In-app Zen vs. desktop overlay**: The live subtitle bar (`PodcastSubtitleBar`), full transcript panel, and Zen Mode (`src/components/ZenMode.tsx`) render inside the main window. The desktop caption overlay is an independent frameless transparent always-on-top window (`overlay.html` / `src/overlay/OverlayApp.tsx`); `src/utils/captionPublisher.ts` publishes `CaptionFrame` snapshots only while the overlay is open, and `internal/app/overlay.go` forwards them exclusively to the overlay window (which interpolates cue timing locally and reports its unlock-handle input region when locked for click-through).

### Background control, MCP, Agent Skills, and deep links

Non-GUI entry points are dispatched at process startup before initializing single-instance locks or WebViews, while external URLs enter through the OS scheme handler:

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

- **Early dispatch (`main.go`)**: `dispatchEarly` intercepts `--speech-worker`, `ctl` / `radioctl`, and `mcp` before `RequestSingleInstanceLock()`, audio isolation, SQLite open, or WebView creation.
- **Platform transport**: `ctl` and `mcp` share the same per-user Unix domain socket (`internal/control/socket_unix.go`) on Linux and macOS. On Windows, `internal/control/socket_other.go` currently returns `unsupported` until a native transport is added.
- **Execution paths (`internal/app/control.go`, `src/store.ts`)**:
  - **Read-only queries** (`stations.search`, `favorites.list`, `episodes.search`, `queue.list`, `transcript`): execute directly in Go against SQLite and the transcript cache without waking the WebView.
  - **Bookmarks** use SQLite transactions for all local episodes. A committed change broadcasts `podcastBookmarksChanged` with the episode ID. Notes are returned in full.
  - **Favorites & queue writes** (`favorites.add|remove`, `queue.add|play_next|move|remove`): validated in Go, then bridged **frontend-first** (`EventControlRequest`) so React/Zustand strictly reconciles UI state; **only `CodeNotReady`** (frontend unmounted/reloading) falls back to mutating the Go store directly, while all other errors return as-is.
  - **Playback commands** (`play`, `pause`, `toggle`, `stop`, `seek`, `seek_to`, `rate`, `stations.play`): bridged to the main window's React/Zustand store and WebView `<audio>` via `EventControlRequest` / `RespondControlRequest` (no Go-side fallback).
  - **Status sampling** (`status`): prefers a live frontend sample (exact audio clock and `connecting` state, 1.5 s timeout) and falls back to Go's `backendStatusSnapshot()` when the WebView is reloading.
- **Agent Skills**: `skills/radio-desktop-*` are prompt/workflow guidance files for AI agents layered on top of MCP and CLI — see the [Agent Skills guide](agent-skills.md) for tool discovery, playback guards and workflows.
- **Deep links (`internal/app/deeplink.go`)**: `mygo.App.OnOpenURL` enqueues validated `radiodesktop://` links into a bounded pull queue. On startup, `src/store.ts` drains cold-start deep links **before** auto-resume so a launched link takes precedence over restoring the previous session. Private/loopback hosts are blocked, and unknown external feeds or custom stream URLs require explicit user confirmation showing the target host.

## Source map

The relay bounds its classification state (warning once past 1024 entries and evicting oldest entries past 2048) while preserving concurrent probes and revision checks. The warning contains no stream addresses. Typed HLS resources bypass this cache.

Station rows and podcast episode rows use memoization, uniform fixed heights, and lightweight viewport virtualization (`useVirtualList`). The 500-row Profiler regression verifies that playback changes update only the active row, and a station switch updates only the old and new rows.

| Path | Responsibility |
| --- | --- |
| `main.go` | Early CLI/MCP/worker dispatch, single-instance lock, lifecycle, native menus, tray, global shortcuts, system media integration |
| `cmd/radio-speech-worker/` | Isolated macOS helper binary for Hardened Runtime `sherpa-onnx` library loading |
| `internal/app` | Bound application service, preferences, playback sessions, podcasts (`podcast.go`), live subtitles (`subtitles.go`), desktop caption overlay (`overlay.go`), storage governance (`storage.go`), local control bridge (`control.go`), deep links (`deeplink.go`), signed updates (`updates.go`), power/sleep/recovery |
| `internal/control` | User-private local IPC server/client (`socket_unix.go` on Linux/macOS, `socket_other.go` Windows stub), `ctl`/`radioctl` CLI, stdio MCP bridge, JSON protocol and error codes |
| `internal/model` | Shared radio station, podcast, download, transcript, and storage summary types |
| `internal/directory` | Radio Browser discovery, failover, bootstrap, catalog synchronization |
| `internal/podcast` | RSS/Atom stream parser, Apple Podcasts directory, OPML 2.0, chapters/transcripts, progressive transcription, offline download manager, refresh scheduler |
| `internal/speech` | Isolated native `sherpa-onnx` + Silero VAD worker runtime, SHA-256-verified runtime and model downloads, built-in pure-Go audio window decoding with optional FFmpeg fallback, worker protocol |
| `internal/network` | Proxy routing, signed HTTP/HLS relay, authenticated loopback Range file server |
| `internal/store` | SQLite (`schema v5`) catalog (with FTS5 trigram search), podcast tables and media columns, queries, favorites, history, preferences |
| `internal/icy` | ICY track title/artwork parsing and reconnects |
| `internal/audio` | Linux application volume isolation |
| `src/` | Main window React UI, split Zustand stores (`store.ts`, `stores/podcast.ts`, `stores/playbackTime.ts`, `settings.ts`), live/VOD WebView `<audio>` player (`player.ts`), `RadioHlsLoader` (`hls-loader.ts`), Zen Mode, `CaptionPublisher` (`utils/captionPublisher.ts`), share links |
| `src/overlay/` | Independent frameless always-on-top desktop caption overlay (`overlay.html`, local cue clock interpolation, click-through input region) |
| `skills/` | Built-in Agent Skills (`radio-desktop-control`, `radio-desktop-transcript`, `radio-desktop-library`) |
| `locales/` | English and Simplified Chinese message catalogs |
| `resources/` | Application and tray artwork |
| `tools/` | Release validator, notice generator, speech helper builder, Linux audio/desktop test harnesses |

The catalog is published transactionally; an unexpected shrink greater than 25% keeps the previous catalog. Audio playback uses candidate URL fallback and bounded reconnects. ICY metadata follows the candidate index reported by the frontend. Every load, retry, and backoff receives a new source ID within its playback session; both IDs must match before metadata is applied. Source changes immediately restore the station defaults, and ICY headers are emitted before waiting for the first audio interval. Source and state reports are serialized to preserve their order. Pausing closes ICY immediately; resuming recreates it and clears the previous track before the new header snapshot. Late metadata while paused is ignored. ICY uses a separate connection; HLS networking is routed through the Go fetch plugin to support providers without browser CORS headers.

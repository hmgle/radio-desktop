import type { PlaybackFallback, PlayInfo, PodcastEpisodeDetail, Station } from "./mygo";
import { Service } from "./mygo";
import { isHlsURL, mediaOrigin, relayLoadURL } from "./stream-format";

export type PlayState = "idle" | "ready" | "connecting" | "playing" | "paused" | "failed";
export type PlaybackMode = "live" | "vod";

export interface VodPlayInfo {
  sessionId: number; episode: PodcastEpisodeDetail; candidates: string[]; offline?: boolean;
  startMs: number; rate: number; skipIntroSec: number; skipOutroSec: number; completionSec: number;
}
export interface PlayerSnapshot { state: PlayState; mode?: PlaybackMode; station: Station | null; episode?: PodcastEpisodeDetail | null; error: string; }
export interface PlaybackTimeSnapshot { currentTime: number; duration: number; bufferedEnd: number; playbackRate: number; seeking: boolean; buffering?: boolean; }

const BACKOFF_MS = [1000, 3000, 7000];
const WINDOW_MS = 60_000, MAX_RECONNECTS = 6, ATTEMPTS_PER_CANDIDATE = 3;
const FADE_OUT_MS = 180, FADE_IN_MS = 260, VOD_FADE_OUT_MS = 100, STALL_MS = 20_000, FALLBACK_MS = 5000;
const MEDIA_ERRORS: Record<number, string> = { 1: "radio:errorAborted", 2: "radio:errorNetwork", 3: "radio:errorDecode", 4: "radio:errorUnsupported" };

function setPreservesPitch(audio: HTMLAudioElement) {
  const el = audio as HTMLAudioElement & { preservesPitch?: boolean; webkitPreservesPitch?: boolean; mozPreservesPitch?: boolean };
  for (const k of ["preservesPitch", "webkitPreservesPitch", "mozPreservesPitch"] as const) if (k in el) el[k] = true;
}
const finiteDuration = (a: HTMLAudioElement, fb = 0) => (Number.isFinite(a.duration) && a.duration > 0 ? a.duration : fb > 0 ? fb : 0);
const bufferedEndFor = (a: HTMLAudioElement) => { try { return a.buffered?.length ? a.buffered.end(a.buffered.length - 1) : 0; } catch { return 0; } };
const clampRate = (r: number) => (!Number.isFinite(r) || r <= 0 ? 1.0 : Math.min(3.0, Math.max(0.5, Math.round(r * 100) / 100)));

interface CandidateRoute { original: string; native: string; kind: "remote" | "relay" | "offline"; probed: boolean; played: boolean; hls: boolean; diagnostic: string; }

class RadioPlayer {
  readonly audio: HTMLAudioElement;
  private gen = 0; private attachedGen = 0; private fadingOut = false; private mode: PlaybackMode = "live";
  private info: PlayInfo | null = null; private activeSourceInfo: PlayInfo | null = null; private vodInfo: VodPlayInfo | null = null;
  private vodResumeSec = 0; private vodMeasuredDurationSec = 0; private pendingSeekSec: number | null = null;
  private playbackRate = 1.0; private seeking = false; private seekStartedAt = 0;
  private vodCompletedNearEnd = false; private lastPlaybackTimeSec = 0; private userJustSeeked = false;
  private level = 1; private fadeGen = 0; private userVolume = 80; private muted = false;
  private candIdx = 0; private candidateFails = 0; private reconnects: number[] = []; private reported = false;
  private timer: ReturnType<typeof setTimeout> | null = null;
  private watchdog: ReturnType<typeof setTimeout> | null = null;
  private sourceTimer: ReturnType<typeof setTimeout> | null = null;
  private buffering = false; private hls: { destroy(): void; stopLoad?: () => void } | null = null;
  private routes: CandidateRoute[] = []; private fallbackRequest: AbortController | null = null;
  private loadID = 0; private error = ""; private sourceID = 0;
  private lastEmittedTime: PlaybackTimeSnapshot | null = null; private lastState: PlayState = "idle";

  onSource: ((sessionId: number, sourceId: number, candidate: number, station: Station) => void) | null = null;
  onSnapshot: ((s: PlayerSnapshot) => void) | null = null;
  onTime: ((t: PlaybackTimeSnapshot) => void) | null = null;
  onVodEnded: ((episode: PodcastEpisodeDetail, sessionId: number) => void) | null = null;
  onVodCompletionThreshold: ((episode: PodcastEpisodeDetail, sessionId: number) => void) | null = null;

  constructor() {
    const a = (this.audio = new Audio());
    a.preload = "none";
    const on = (evt: string, fn: () => void) => a.addEventListener(evt, () => { if (this.attachedGen === this.gen) fn(); });
    const onVod = (evt: string, fn: () => void) => on(evt, () => { if (this.mode === "vod") fn(); });
    const syncDur = () => { const d = finiteDuration(a); if (d > 0) this.vodMeasuredDurationSec = d; };

    on("playing", () => {
      if (!this.hasTarget() || (this.lastState !== "connecting" && this.lastState !== "playing")) return;
      const route = this.routes[this.candIdx];
      if (route) { route.played = true; route.diagnostic = ""; }
      const wasBuf = this.buffering;
      this.buffering = false; this.seeking = false; this.seekStartedAt = 0;
      if (this.mode === "vod") { syncDur(); this.applyPlaybackRate(); this.applyPendingSeek(); }
      if (this.lastState === "playing") { if (wasBuf && this.mode === "vod") this.emitTime(true); return; }
      this.candidateFails = 0;
      this.emit("playing");
      if (this.level < 1) this.fade(1, FADE_IN_MS);
      if (this.mode === "vod") return this.emitTime(true);
      if (!this.reported) {
        this.reported = true;
        const uuid = this.info?.station.stationuuid ?? "";
        if (uuid) Service.reportStarted(uuid).catch(() => {});
      }
    });
    onVod("loadedmetadata", () => { syncDur(); this.applyPlaybackRate(); this.applyPendingSeek(); this.emitTime(); });
    onVod("durationchange", () => { syncDur(); this.emitTime(); });
    onVod("progress", () => this.emitTime());
    onVod("seeking", () => { this.seeking = true; this.seekStartedAt = Date.now(); this.emitTime(true); });
    onVod("seeked", () => {
      this.seeking = false; this.seekStartedAt = 0;
      this.vodResumeSec = this.lastPlaybackTimeSec = Math.max(0, a.currentTime || 0);
      this.emitTime(true);
    });
    onVod("timeupdate", () => {
      const now = Math.max(0, a.currentTime || 0);
      if (this.pendingSeekSec === null) this.vodResumeSec = now;
      this.emitTime();
      const vod = this.vodInfo;
      if (!vod || this.lastState !== "playing" || this.seeking || this.pendingSeekSec !== null) return;
      const advanced = !this.userJustSeeked && now > this.lastPlaybackTimeSec;
      this.userJustSeeked = false; this.lastPlaybackTimeSec = now;
      if (!advanced) return;
      const dur = finiteDuration(a);
      if (dur <= 0) return;
      if (vod.skipOutroSec > 0 && dur > vod.skipOutroSec && now >= dur - vod.skipOutroSec) this.finishVod(this.gen);
      else if (vod.completionSec > 0 && !this.vodCompletedNearEnd && dur > vod.completionSec && now >= dur - vod.completionSec) {
        this.vodCompletedNearEnd = true;
        this.onVodCompletionThreshold?.(vod.episode, vod.sessionId);
      }
    });
    on("error", () => { if (a.error) this.mediaFailed(a.error.code); });
    on("ended", () => { if (this.mode === "vod") { if (this.lastState === "playing") this.finishVod(this.gen); } else this.onStreamEnded(this.gen); });
    on("waiting", () => { this.buffering = true; if (this.mode === "vod") this.emitTime(); });
  }

  private resetSessionFields(mode: PlaybackMode) {
    this.fadingOut = false; this.mode = mode; this.lastEmittedTime = null;
    this.vodResumeSec = 0; this.vodMeasuredDurationSec = 0; this.pendingSeekSec = null;
    this.seeking = false; this.seekStartedAt = 0; this.candIdx = 0; this.candidateFails = 0;
    this.reconnects = []; this.reported = false; this.error = ""; this.routes = [];
    this.cancelFallback();
  }

  private initVod(vodInfo: VodPlayInfo | null) {
    if (!vodInfo) { this.playbackRate = 1.0; return; }
    this.vodResumeSec = Math.max(0, vodInfo.startMs / 1000);
    this.pendingSeekSec = this.vodResumeSec > 0 ? this.vodResumeSec : null;
    this.playbackRate = clampRate(vodInfo.rate);
    this.vodCompletedNearEnd = false; this.lastPlaybackTimeSec = this.vodResumeSec; this.userJustSeeked = false;
  }

  private startSession(mode: PlaybackMode, liveInfo: PlayInfo | null, vodInfo: VodPlayInfo | null) {
    const prevState = this.lastState, prevLevel = this.level;
    this.gen++; this.clearTimer();
    if (this.info) this.reportSource(-1);
    this.resetSessionFields(mode);
    this.info = liveInfo; this.vodInfo = vodInfo;
    this.initVod(vodInfo);
    if (vodInfo) this.emitTime(true);
    if ((prevState === "playing" || prevState === "connecting") && prevLevel > 0) {
      this.fadingOut = true;
      this.fade(0, mode === "vod" ? VOD_FADE_OUT_MS : FADE_OUT_MS, () => {
        this.fadingOut = false;
        if (this.mode === mode && (mode === "vod" ? this.vodInfo === vodInfo : this.info === liveInfo)) this.loadCurrent("connecting");
      });
    } else this.loadCurrent("connecting");
  }

  private armSession(mode: PlaybackMode, liveInfo: PlayInfo | null, vodInfo: VodPlayInfo | null) {
    this.gen++; this.clearTimer(); this.releaseSource(); this.resetSessionFields(mode);
    this.info = liveInfo; this.vodInfo = vodInfo;
    if (vodInfo) this.initVod(vodInfo);
    this.fadeGen++; this.level = 1; this.applyVolume();
    if (vodInfo) this.emitTime(true);
    this.emit("ready");
  }

  play(info: PlayInfo) { this.startSession("live", info, null); }
  arm(station: Station, candidates: string[]) { this.armSession("live", { station, candidates, sessionId: 0 }, null); }
  playVod(info: VodPlayInfo) { this.startSession("vod", null, info); }
  armVod(info: VodPlayInfo) { this.armSession("vod", null, info); }

  toggle() {
    if (this.fadingOut) { this.fadingOut = false; return this.stop(); }
    if (this.state === "playing") {
      this.cancelFallback(); this.emit("paused");
      if (this.mode === "vod") this.emitTime(true);
      return this.fade(0, this.mode === "vod" ? VOD_FADE_OUT_MS : FADE_OUT_MS, () => {
        this.audio.pause(); this.clearWatchdog();
        if (this.mode === "vod") {
          if (this.pendingSeekSec === null && this.attachedGen === this.gen && this.audio.readyState >= 1 && Number.isFinite(this.audio.currentTime)) {
            this.vodResumeSec = Math.max(0, this.audio.currentTime);
          }
          this.emitTime(true);
        }
        if (this.mode === "live" && this.hls) this.hls.stopLoad?.();
      });
    }
    if (this.state === "connecting") return this.stop();
    if (!this.hasTarget()) return;
    this.reconnects = []; this.candidateFails = 0;
    if (this.mode === "vod" && this.lastState === "paused" && this.attachedGen === this.gen && this.audio.src) {
      this.applyPlaybackRate(); this.level = 0; this.applyVolume(); this.emit("playing");
      this.fade(1, FADE_IN_MS);
      return this.startAudio(this.gen, this.loadID);
    }
    if (this.lastState === "failed") { this.candIdx = 0; if (this.mode === "live") this.reported = false; }
    if (this.mode === "vod") this.pendingSeekSec = this.vodResumeSec > 0 ? this.vodResumeSec : null;
    this.loadCurrent("connecting");
  }

  seek(seconds: number) {
    if (this.mode !== "vod" || !this.vodInfo) return;
    const dur = this.durationSec();
    let target = Math.max(0, Number.isFinite(seconds) ? seconds : 0);
    if (dur > 0) target = Math.min(dur, target);
    this.vodResumeSec = this.lastPlaybackTimeSec = target; this.userJustSeeked = true;
    if (this.attachedGen === this.gen && this.audio.readyState >= 1) {
      this.pendingSeekSec = null;
      try { this.audio.currentTime = target; } catch { this.pendingSeekSec = target; }
    } else this.pendingSeekSec = target;
    this.emitTime(true);
  }

  skipBy(delta: number) { if (this.mode === "vod" && this.vodInfo) this.seek(this.currentTimeSec() + delta); }
  setPlaybackRate(rate: number) { this.playbackRate = clampRate(rate); if (this.mode === "vod") { this.applyPlaybackRate(); this.emitTime(true); } }

  currentTimeSec(): number {
    if (this.mode !== "vod") return 0;
    if (this.pendingSeekSec !== null) return this.pendingSeekSec;
    return this.attachedGen === this.gen && Number.isFinite(this.audio.currentTime) && this.audio.readyState >= 1 ? Math.max(0, this.audio.currentTime) : this.vodResumeSec;
  }

  liveVodTimeSec(): number | null {
    if (this.mode !== "vod" || !this.vodInfo || this.pendingSeekSec !== null) return null;
    return this.attachedGen === this.gen && Number.isFinite(this.audio.currentTime) && this.audio.readyState >= 1 ? Math.max(0, this.audio.currentTime) : null;
  }

  durationSec(): number {
    if (this.mode !== "vod") return 0;
    const fb = this.vodMeasuredDurationSec || (this.vodInfo?.episode.observedDurationMs || this.vodInfo?.episode.durationMs || 0) / 1000;
    if (this.attachedGen === this.gen) { const d = finiteDuration(this.audio, fb); if (d > 0) this.vodMeasuredDurationSec = d; return d; }
    return fb;
  }

  getPlaybackRate() { return this.playbackRate; }

  stop() {
    this.gen++; this.clearTimer(); this.releaseSource(); this.resetSessionFields("live");
    this.info = null; this.vodInfo = null; this.fadeGen++; this.level = 1; this.applyVolume();
    this.emitTime(true); this.emit("idle");
  }

  recover() { this.onStreamEnded(this.gen); }
  get state(): PlayState { return this.lastState; }
  get currentMode(): PlaybackMode { return this.mode; }
  get station(): Station | null { return this.info?.station ?? null; }
  get episode(): PodcastEpisodeDetail | null { return this.vodInfo?.episode ?? null; }
  isMuted() { return this.muted; }
  setVolume(v100: number) { this.userVolume = Math.min(100, Math.max(0, v100)); this.applyVolume(); }
  setMuted(muted: boolean) { this.muted = muted; this.applyVolume(); }

  private applyVolume() { this.audio.volume = Math.min(1, Math.max(0, this.muted ? 0 : (this.userVolume / 100) * this.level)); }
  private applyPlaybackRate() { setPreservesPitch(this.audio); this.audio.playbackRate = this.mode === "vod" ? this.playbackRate : 1.0; }

  private applyPendingSeek() {
    if (this.pendingSeekSec === null || this.audio.readyState < 1) return;
    const dur = finiteDuration(this.audio);
    const clamped = dur > 0 ? Math.min(dur, Math.max(0, this.pendingSeekSec)) : Math.max(0, this.pendingSeekSec);
    this.pendingSeekSec = null;
    try { this.audio.currentTime = clamped; this.vodResumeSec = this.lastPlaybackTimeSec = clamped; } catch { /* unseekable */ }
  }

  private finishVod(myGen: number) {
    if (myGen !== this.gen || this.mode !== "vod" || !this.vodInfo) return;
    const finished = this.vodInfo;
    const dur = finiteDuration(this.audio, this.vodMeasuredDurationSec || (finished.episode.observedDurationMs || finished.episode.durationMs || 0) / 1000);
    if (dur > 0) this.vodMeasuredDurationSec = this.vodResumeSec = dur;
    this.gen++; this.clearTimer(); this.audio.pause(); this.attachedGen = 0; this.seeking = false; this.seekStartedAt = 0;
    this.emitTime(true); this.emit("idle");
    this.onVodEnded?.(finished.episode, finished.sessionId);
  }

  private hasTarget() { return this.mode === "vod" ? this.vodInfo !== null : this.info !== null; }
  private currentCandidates() { return this.mode === "vod" ? (this.vodInfo?.candidates ?? []) : (this.info?.candidates ?? []); }
  private hasHlsHint(url: string) { return (this.mode === "live" && this.info?.station.hls === 1) || isHlsURL(url); }
  private sessionID() { return this.vodInfo?.sessionId ?? this.info?.sessionId ?? 0; }

  private fade(to: number, ms: number, done?: () => void) {
    const gen = ++this.fadeGen, from = this.level, start = performance.now();
    let finished = false;
    const step = (now: number) => {
      if (gen !== this.fadeGen || finished) return;
      const t = Math.min(1, ms > 0 ? (now - start) / ms : 1);
      this.level = from + (to - from) * (0.5 - 0.5 * Math.cos(Math.PI * t));
      this.applyVolume();
      if (t < 1) requestAnimationFrame(step); else { finished = true; done?.(); }
    };
    requestAnimationFrame(step);
    setTimeout(() => step(performance.now()), ms + 20);
  }

  private loadCurrent(next: PlayState) {
    const myGen = this.gen, candidate = this.currentCandidates()[this.candIdx];
    if (!candidate) { this.error = "radio:errorNoURL"; return this.emit("failed"); }
    this.releaseSource();
    this.attachedGen = myGen;
    const loadID = this.loadID;
    if (this.mode === "live") this.reportSource(this.candIdx);
    this.emit(next);
    this.fadeGen++; this.buffering = true; this.level = 0; this.applyVolume(); this.applyPlaybackRate();
    if (this.mode === "vod" && this.vodResumeSec > 0) this.pendingSeekSec ??= this.vodResumeSec;

    const route = (this.routes[this.candIdx] ??= this.initialRoute(candidate));
    if (route.kind === "relay") { route.diagnostic = ""; this.error = ""; }
    if (!route.native) { this.error = "radio:errorNoURL"; return this.handleFailure(myGen, true); }

    const url = route.original;
    const nativeURL = route.kind === "relay" ? relayLoadURL(route.native, this.sessionID(), loadID) : route.native;
    const preferHlsLoader = this.hasHlsHint(url) && route.kind === "relay";
    if (route.hls || (this.hasHlsHint(url) && (preferHlsLoader || !this.audio.canPlayType("application/vnd.apple.mpegurl")))) {
      this.sourceTimer = setTimeout(() => {
        this.sourceTimer = null;
        if (loadID !== this.loadID || myGen !== this.gen) return;
        this.error = "radio:errorHlsTimeout"; this.onStreamEnded(myGen);
      }, STALL_MS);
      void import("./hls").then(({ attachHls, supportsHls }) => {
        if (loadID !== this.loadID || myGen !== this.gen) return;
        if (preferHlsLoader && !route.hls && !supportsHls() && this.audio.canPlayType("application/vnd.apple.mpegurl")) {
          this.audio.src = nativeURL; this.clearSourceTimer(); return this.startAudio(myGen, loadID);
        }
        const onHlsErr = (reason: string) => { if (loadID === this.loadID && myGen === this.gen) { this.error = reason; this.onStreamEnded(myGen); } };
        const hls = this.mode === "vod" ? attachHls(this.audio, url, onHlsErr, { vod: true }) : attachHls(this.audio, url, onHlsErr);
        if (loadID !== this.loadID || myGen !== this.gen) return hls.destroy();
        this.hls = hls; this.clearSourceTimer(); this.startAudio(myGen, loadID);
      }).catch((e: unknown) => {
        if (loadID === this.loadID && myGen === this.gen) { this.error = String(e); this.onStreamEnded(myGen); }
      });
    } else {
      this.audio.src = nativeURL;
      this.startAudio(myGen, loadID);
    }
  }

  private initialRoute(candidate: string): CandidateRoute {
    const offline = this.vodInfo?.offline && this.candIdx === 0;
    const original = offline ? candidate : this.vodInfo?.episode.url || candidate;
    const native = this.info?.nativeCandidates?.[this.candIdx] ?? candidate;
    return { original, native, kind: offline ? "offline" : native === original ? "remote" : "relay", probed: false, played: false, hls: false, diagnostic: "" };
  }

  private mediaFailed(code: number) {
    const route = this.routes[this.candIdx];
    if (!route || this.fallbackRequest || this.timer !== null || (this.lastState !== "playing" && this.lastState !== "connecting")) return;
    console.warn(`audio error code=${code} on ${mediaOrigin(this.audio.currentSrc)}`);
    if (this.vodInfo && this.pendingSeekSec === null && Number.isFinite(this.audio.currentTime) && this.audio.currentTime > 0) this.vodResumeSec = this.audio.currentTime;
    this.error = route.diagnostic || MEDIA_ERRORS[code] || "radio:errorLoad";
    if (!this.hls && !route.hls && route.kind !== "offline" && (code === 4 || (code === 2 && !route.played)) && (route.kind === "relay" || !route.probed)) {
      return void this.resolveFallback(route, route.kind === "remote" && (this.hasHlsHint(route.original) || isHlsURL(this.audio.currentSrc)));
    }
    this.onStreamEnded(this.gen);
  }

  private cancelFallback() { this.fallbackRequest?.abort(); this.fallbackRequest = null; }

  private async resolveFallback(route: CandidateRoute, knownHls: boolean) {
    const myGen = this.gen, candidate = this.candIdx, failedLoad = this.loadID;
    this.releaseSource();
    const loadID = this.loadID, controller = (this.fallbackRequest = new AbortController());
    const timeout = setTimeout(() => {
      if (this.fallbackRequest !== controller) return;
      this.cancelFallback(); route.probed = true; this.error = route.diagnostic = "radio:errorNetwork"; this.onStreamEnded(myGen);
    }, FALLBACK_MS);

    let result: PlaybackFallback;
    try {
      const options = { signal: controller.signal };
      if (knownHls) result = { kind: "hls" };
      else if (route.kind === "relay") {
        result = await Service.playbackRelayFailure.with(options)(this.sessionID(), candidate, failedLoad);
        if (!result.kind && this.hasHlsHint(route.original)) result = { kind: "hls" };
      } else result = await Service.resolvePlaybackFallback.with(options)(this.sessionID(), candidate);
      if (result.kind === "hls" && this.audio.canPlayType("application/vnd.apple.mpegurl") && !(await import("./hls")).supportsHls()) result = { kind: "" };
    } catch { result = { kind: "network-error" }; } finally { clearTimeout(timeout); }

    if (myGen !== this.gen || loadID !== this.loadID || this.fallbackRequest !== controller || candidate !== this.candIdx || this.routes[candidate] !== route) return;
    this.fallbackRequest = null;
    if (this.lastState !== "connecting" && this.lastState !== "playing") return;
    route.probed = true;
    if (result.kind === "hls") { route.hls = true; return this.loadCurrent("connecting"); }
    if (result.kind === "media" && result.relayUrl && route.kind === "remote") {
      route.kind = "relay"; route.native = result.relayUrl; return this.loadCurrent("connecting");
    }
    if (result.kind === "http-error" && result.status) route.diagnostic = `radio:errorHttp: ${result.status}`;
    else if (result.kind === "non-media") route.diagnostic = "radio:errorNonMedia";
    else if (result.kind === "network-error" && !route.diagnostic) route.diagnostic = "radio:errorNetwork";
    this.error = route.diagnostic || this.error;
    this.handleFailure(myGen, result.kind === "http-error" && [401, 403, 404, 410].includes(result.status ?? 0));
  }

  private startAudio(myGen: number, loadID: number) {
    this.watchProgress(myGen);
    this.audio.play()?.catch((e: unknown) => {
      if (myGen !== this.gen || loadID !== this.loadID) return;
      const name = e instanceof Error ? e.name : "";
      console.warn(`audio play rejected: ${name}`);
      if (name === "NotAllowedError") { this.clearTimer(); this.releaseSource(); this.error = "radio:errorBlocked"; this.emit("failed"); }
      else if (name === "NotSupportedError" && !this.audio.error) this.mediaFailed(4);
      else if (!this.audio.error) { this.error = String(e); this.onStreamEnded(myGen); }
    });
  }

  private reportSource(candidate: number) {
    if (candidate < 0) {
      const prev = this.activeSourceInfo; this.activeSourceInfo = null;
      if (prev?.sessionId) this.onSource?.(prev.sessionId, ++this.sourceID, -1, prev.station);
    } else if (this.info?.sessionId) {
      this.activeSourceInfo = this.info;
      this.onSource?.(this.info.sessionId, ++this.sourceID, candidate, this.info.station);
    }
  }

  private releaseSource() {
    this.attachedGen = 0; this.seeking = false; this.seekStartedAt = 0;
    this.reportSource(-1); this.loadID++;
    this.clearWatchdog(); this.clearSourceTimer(); this.cancelFallback();
    this.hls?.destroy(); this.hls = null;
    this.audio.removeAttribute("src"); this.audio.load();
  }

  private onStreamEnded(myGen: number) {
    if (myGen !== this.gen || this.timer !== null) return;
    if (this.lastState === "paused" || this.lastState === "idle" || this.lastState === "ready" || this.lastState === "failed") return;
    this.handleFailure(myGen);
  }

  private handleFailure(myGen: number, skipCandidate = false) {
    if (myGen !== this.gen) return;
    this.fadeGen++; this.clearWatchdog(); this.releaseSource();
    const now = Date.now();
    this.reconnects = this.reconnects.filter((t) => now - t < WINDOW_MS);
    if (this.reconnects.length >= MAX_RECONNECTS) { this.candidateFails = ATTEMPTS_PER_CANDIDATE; this.reconnects = []; }
    this.error = this.routes[this.candIdx]?.diagnostic || this.error;
    this.candidateFails++;
    if (skipCandidate || this.candidateFails >= ATTEMPTS_PER_CANDIDATE) {
      this.candIdx++; this.candidateFails = 0;
      if (this.candIdx >= this.currentCandidates().length) { if (!this.error) this.error = "radio:errorDisconnected"; return this.emit("failed"); }
      this.error = "";
    }
    this.reconnects.push(now);
    const delay = skipCandidate ? 0 : BACKOFF_MS[Math.min(this.reconnects.length - 1, BACKOFF_MS.length - 1)] ?? 7000;
    this.emit("connecting");
    this.clearTimer();
    this.timer = setTimeout(() => { this.timer = null; if (myGen === this.gen) this.loadCurrent("connecting"); }, delay);
  }

  private clearTimer() { this.clearWatchdog(); this.clearSourceTimer(); if (this.timer) { clearTimeout(this.timer); this.timer = null; } }
  private clearSourceTimer() { if (this.sourceTimer !== null) clearTimeout(this.sourceTimer); this.sourceTimer = null; }
  private clearWatchdog() { if (this.watchdog !== null) clearTimeout(this.watchdog); this.watchdog = null; }

  private watchProgress(myGen: number) {
    this.clearWatchdog();
    let lastTime = this.audio.currentTime;
    const check = () => {
      if (myGen !== this.gen || (this.lastState !== "connecting" && this.lastState !== "playing")) return;
      if (this.seeking) {
        if ((this.seekStartedAt > 0 ? Date.now() - this.seekStartedAt : STALL_MS * 2) < STALL_MS * 2) { this.watchdog = setTimeout(check, STALL_MS); return; }
        this.seeking = false; this.seekStartedAt = 0; return this.handleFailure(myGen);
      }
      const cur = this.audio.currentTime;
      if (cur <= lastTime && (this.lastState === "connecting" || this.buffering || this.audio.readyState < 3)) return this.handleFailure(myGen);
      lastTime = cur;
      this.watchdog = setTimeout(check, STALL_MS);
    };
    this.watchdog = setTimeout(check, STALL_MS);
  }

  private emitTime(force = false) {
    const snap: PlaybackTimeSnapshot = {
      currentTime: this.currentTimeSec(), duration: this.durationSec(),
      bufferedEnd: this.mode === "vod" && this.attachedGen === this.gen ? bufferedEndFor(this.audio) : 0,
      playbackRate: this.playbackRate, seeking: this.seeking, buffering: this.buffering,
    };
    const p = this.lastEmittedTime;
    if (!force && p && p.duration === snap.duration && p.bufferedEnd === snap.bufferedEnd && p.playbackRate === snap.playbackRate && p.seeking === snap.seeking && p.buffering === snap.buffering && Math.abs(p.currentTime - snap.currentTime) < 0.02) return;
    this.lastEmittedTime = snap;
    this.onTime?.(snap);
  }

  private emit(state: PlayState) {
    if (state === "playing") this.error = "";
    this.lastState = state;
    this.onSnapshot?.({ state, mode: this.mode, station: this.info?.station ?? null, episode: this.vodInfo?.episode ?? null, error: state === "failed" ? this.error : "" });
  }
}

export const player = new RadioPlayer();

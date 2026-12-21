import type { PlayInfo, PodcastEpisodeDetail, Station } from "./mygo";
import { Service } from "./mygo";
import { isHlsURL, probeHls } from "./stream-format";

export type PlayState =
  | "idle" // nothing selected
  | "ready" // station or episode selected (e.g. restored last session), not playing
  | "connecting"
  | "playing"
  | "paused"
  | "failed";

export type PlaybackMode = "live" | "vod";

export interface VodPlayInfo {
  sessionId: number;
  episode: PodcastEpisodeDetail;
  candidates: string[];
  startMs: number;
  rate: number;
  skipIntroSec: number;
  skipOutroSec: number;
  completionSec: number;
}

export interface PlayerSnapshot {
  state: PlayState;
  mode?: PlaybackMode;
  station: Station | null;
  episode?: PodcastEpisodeDetail | null;
  error: string;
}

export interface PlaybackTimeSnapshot {
  currentTime: number;
  duration: number;
  bufferedEnd: number;
  playbackRate: number;
  seeking: boolean;
}

// Reconnect policy mirrors radio-cli's PlaybackController: backoff
// [1,3,7]s, at most 6 reconnects per 60s sliding window, then move to the
// next candidate URL, and finally give up.
const BACKOFF_MS = [1000, 3000, 7000];
const WINDOW_MS = 60_000;
const MAX_RECONNECTS = 6;
const ATTEMPTS_PER_CANDIDATE = 3;
// Pause fades audio out, resume and switches fade it in with cosine ease.
const FADE_OUT_MS = 180;
const FADE_IN_MS = 260;
const VOD_FADE_OUT_MS = 100;
const STALL_MS = 20_000;
const HLS_PROBE_MS = 5000;
const MEDIA_ERROR_LABELS: Record<number, string> = {
  1: "radio:errorAborted",
  2: "radio:errorNetwork",
  3: "radio:errorDecode",
  4: "radio:errorUnsupported",
};

function setPreservesPitch(audio: HTMLAudioElement) {
  const el = audio as HTMLAudioElement & {
    preservesPitch?: boolean;
    webkitPreservesPitch?: boolean;
    mozPreservesPitch?: boolean;
  };
  if ("preservesPitch" in el) el.preservesPitch = true;
  if ("webkitPreservesPitch" in el) el.webkitPreservesPitch = true;
  if ("mozPreservesPitch" in el) el.mozPreservesPitch = true;
}

function finiteDuration(audio: HTMLAudioElement, fallbackSec = 0): number {
  const d = audio.duration;
  if (Number.isFinite(d) && d > 0) return d;
  return fallbackSec > 0 ? fallbackSec : 0;
}

function bufferedEndFor(audio: HTMLAudioElement): number {
  try {
    const b = audio.buffered;
    if (!b || b.length === 0) return 0;
    return b.end(b.length - 1);
  } catch {
    return 0;
  }
}

class RadioPlayer {
  readonly audio: HTMLAudioElement;
  private gen = 0;
  // attachedGen tracks which playback generation currently owns audio events so
  // late events from an outgoing stream during fade-out can never hijack a new play.
  private attachedGen = 0;
  private fadingOut = false;
  private mode: PlaybackMode = "live";
  private info: PlayInfo | null = null;
  private activeSourceInfo: PlayInfo | null = null;
  private vodInfo: VodPlayInfo | null = null;

  // VOD timeline state
  private vodResumeSec = 0;
  private vodMeasuredDurationSec = 0;
  private pendingSeekSec: number | null = null;
  private playbackRate = 1.0;
  private seeking = false;
  private seekStartedAt = 0;
  private vodCompletedNearEnd = false;
  private lastPlaybackTimeSec = 0;
  private userJustSeeked = false;

  // Fade level between 0 and 1: the audio element's volume is the
  // listener's volume times this level. fadeGen counts fades so one
  // overtaken by a newer play/pause stops applying.
  private level = 1;
  private fadeGen = 0;
  private userVolume = 80;
  private muted = false;
  private candIdx = 0;
  private candidateFails = 0;
  private reconnects: number[] = [];
  private reported = false;
  private timer: ReturnType<typeof setTimeout> | null = null;
  private watchdog: ReturnType<typeof setTimeout> | null = null;
  private sourceTimer: ReturnType<typeof setTimeout> | null = null;
  private buffering = false;
  private hls: { destroy(): void; stopLoad?: () => void } | null = null;
  private hlsFallback = new Map<string, boolean>();
  private hlsProbe: AbortController | null = null;
  private loadID = 0;
  private error = "";
  private sourceID = 0;

  onSource: ((sessionId: number, sourceId: number, candidate: number, station: Station) => void) | null = null;
  onSnapshot: ((s: PlayerSnapshot) => void) | null = null;
  onTime: ((t: PlaybackTimeSnapshot) => void) | null = null;
  onVodEnded: ((episode: PodcastEpisodeDetail, sessionId: number) => void) | null = null;
  onVodCompletionThreshold: ((episode: PodcastEpisodeDetail, sessionId: number) => void) | null = null;

  constructor() {
    const a = new Audio();
    a.preload = "none";
    this.audio = a;

    a.addEventListener("playing", () => {
      if (this.attachedGen !== this.gen) return;
      if (!this.hasTarget() || (this.lastState !== "connecting" && this.lastState !== "playing")) return;
      this.buffering = false;
      this.seeking = false;
      this.seekStartedAt = 0;
      if (this.mode === "vod") {
        const dur = finiteDuration(a);
        if (dur > 0) this.vodMeasuredDurationSec = dur;
        this.applyPlaybackRate();
        this.applyPendingSeek();
      }
      if (this.lastState === "playing") return;
      this.candidateFails = 0;
      this.emit("playing");
      if (this.level < 1) this.fade(1, FADE_IN_MS);
      if (this.mode === "vod") {
        this.emitTime();
        return;
      }
      if (this.reported) return;
      this.reported = true;
      const uuid = this.info?.station.stationuuid ?? "";
      if (uuid) Service.reportStarted(uuid).catch(() => {});
    });

    a.addEventListener("loadedmetadata", () => {
      if (this.attachedGen !== this.gen || this.mode !== "vod") return;
      const dur = finiteDuration(a);
      if (dur > 0) this.vodMeasuredDurationSec = dur;
      this.applyPlaybackRate();
      this.applyPendingSeek();
      this.emitTime();
    });

    a.addEventListener("durationchange", () => {
      if (this.attachedGen !== this.gen || this.mode !== "vod") return;
      const dur = finiteDuration(a);
      if (dur > 0) this.vodMeasuredDurationSec = dur;
      this.emitTime();
    });

    a.addEventListener("progress", () => {
      if (this.attachedGen !== this.gen || this.mode !== "vod") return;
      this.emitTime();
    });

    a.addEventListener("seeking", () => {
      if (this.attachedGen !== this.gen || this.mode !== "vod") return;
      this.seeking = true;
      this.seekStartedAt = Date.now();
      this.emitTime();
    });

    a.addEventListener("seeked", () => {
      if (this.attachedGen !== this.gen || this.mode !== "vod") return;
      this.seeking = false;
      this.seekStartedAt = 0;
      this.vodResumeSec = Math.max(0, a.currentTime || 0);
      this.lastPlaybackTimeSec = this.vodResumeSec;
      this.emitTime();
    });

    a.addEventListener("timeupdate", () => {
      if (this.attachedGen !== this.gen || this.mode !== "vod") return;
      const now = Math.max(0, a.currentTime || 0);
      if (this.pendingSeekSec === null) {
        this.vodResumeSec = now;
      }
      this.emitTime();

      const vod = this.vodInfo;
      if (!vod || this.lastState !== "playing" || this.seeking || this.pendingSeekSec !== null) return;
      // Require actual forward playback progression before firing tail thresholds
      // so a manual scrub into the end segment never prematurely completes the episode.
      const advanced = !this.userJustSeeked && now > this.lastPlaybackTimeSec;
      this.userJustSeeked = false;
      this.lastPlaybackTimeSec = now;
      if (!advanced) return;

      const dur = finiteDuration(a);
      if (dur <= 0) return;

      if (vod.skipOutroSec > 0 && dur > vod.skipOutroSec && now >= dur - vod.skipOutroSec) {
        this.finishVod(this.gen);
        return;
      }
      if (
        vod.completionSec > 0 &&
        !this.vodCompletedNearEnd &&
        dur > vod.completionSec &&
        now >= dur - vod.completionSec
      ) {
        this.vodCompletedNearEnd = true;
        this.onVodCompletionThreshold?.(vod.episode, vod.sessionId);
      }
    });

    a.addEventListener("error", () => {
      if (this.attachedGen !== this.gen) return;
      const err = a.error;
      console.warn(`audio error code=${err?.code ?? "?"} on ${a.currentSrc}`, err?.message);
      if (!err || this.timer !== null || (this.lastState !== "playing" && this.lastState !== "connecting")) return;
      if (this.mode === "vod" && Number.isFinite(a.currentTime) && a.currentTime > 0) {
        this.vodResumeSec = a.currentTime;
      }
      this.error = MEDIA_ERROR_LABELS[err.code] || "radio:errorLoad";
      const candidates = this.currentCandidates();
      const url = candidates[this.candIdx];
      const relayed = this.mode === "live" && url && this.info?.nativeCandidates?.[this.candIdx] && this.info.nativeCandidates[this.candIdx] !== url;
      if ((err.code === 4 || (err.code === 2 && relayed)) && url && !this.hls && !this.hlsFallback.has(url)) {
        this.hlsFallback.set(url, false);
        if (this.hasHlsHint(url) || isHlsURL(a.currentSrc)) {
          this.hlsFallback.set(url, true);
          this.loadCurrent("connecting");
        } else void this.probeHlsFallback(url);
        return;
      }
      this.onStreamEnded(this.gen);
    });

    a.addEventListener("ended", () => {
      if (this.attachedGen !== this.gen) return;
      if (this.mode === "vod") {
        // Ignore EOF arriving while fading out to paused/idle so a paused VOD
        // never auto-completes or advances the queue.
        if (this.lastState !== "playing") return;
        this.finishVod(this.gen);
        return;
      }
      this.onStreamEnded(this.gen);
    });

    a.addEventListener("waiting", () => {
      if (this.attachedGen !== this.gen) return;
      this.buffering = true;
    });
  }

  private resetSessionFields(mode: PlaybackMode, clearHlsFallback: boolean) {
    this.fadingOut = false;
    this.mode = mode;
    this.vodResumeSec = 0;
    this.vodMeasuredDurationSec = 0;
    this.pendingSeekSec = null;
    this.seeking = false;
    this.seekStartedAt = 0;
    this.candIdx = 0;
    this.candidateFails = 0;
    this.reconnects = [];
    this.reported = false;
    this.error = "";
    if (clearHlsFallback) this.hlsFallback.clear();
  }

  /** Starts playing a live radio station from its candidate list. */
  play(info: PlayInfo) {
    const prevState = this.lastState;
    const prevLevel = this.level;
    this.gen++;
    this.clearTimer();
    if (this.info) this.reportSource(-1);
    this.resetSessionFields("live", true);
    this.info = info;
    this.vodInfo = null;
    this.playbackRate = 1.0;
    if ((prevState === "playing" || prevState === "connecting") && prevLevel > 0) {
      this.fadingOut = true;
      this.fade(0, FADE_OUT_MS, () => {
        this.fadingOut = false;
        if (this.mode === "live" && this.info === info) this.loadCurrent("connecting");
      });
    } else {
      this.loadCurrent("connecting");
    }
  }

  /** Marks a radio station as selected without starting audio (session resume). */
  arm(station: Station, candidates: string[]) {
    this.gen++;
    this.clearTimer();
    this.releaseSource();
    this.resetSessionFields("live", false);
    this.info = { station, candidates, sessionId: 0 };
    this.vodInfo = null;
    this.fadeGen++;
    this.level = 1;
    this.applyVolume();
    this.emit("ready");
  }

  /** Starts playing a seekable podcast episode (VOD). */
  playVod(info: VodPlayInfo) {
    const prevState = this.lastState;
    const prevLevel = this.level;
    this.gen++;
    this.clearTimer();
    if (this.info) this.reportSource(-1);
    this.resetSessionFields("vod", true);
    this.info = null;
    this.vodInfo = info;
    this.vodResumeSec = Math.max(0, info.startMs / 1000);
    this.pendingSeekSec = this.vodResumeSec > 0 ? this.vodResumeSec : null;
    this.playbackRate = clampRate(info.rate);
    this.vodCompletedNearEnd = false;
    this.lastPlaybackTimeSec = this.vodResumeSec;
    this.userJustSeeked = false;
    this.emitTime();
    if ((prevState === "playing" || prevState === "connecting") && prevLevel > 0) {
      this.fadingOut = true;
      this.fade(0, VOD_FADE_OUT_MS, () => {
        this.fadingOut = false;
        if (this.mode === "vod" && this.vodInfo === info) this.loadCurrent("connecting");
      });
    } else {
      this.loadCurrent("connecting");
    }
  }

  /** Arms a podcast episode without starting playback (session resume). */
  armVod(info: VodPlayInfo) {
    this.gen++;
    this.clearTimer();
    this.releaseSource();
    this.resetSessionFields("vod", false);
    this.info = null;
    this.vodInfo = info;
    this.vodResumeSec = Math.max(0, info.startMs / 1000);
    this.pendingSeekSec = this.vodResumeSec > 0 ? this.vodResumeSec : null;
    this.playbackRate = clampRate(info.rate);
    this.vodCompletedNearEnd = false;
    this.fadeGen++;
    this.level = 1;
    this.applyVolume();
    this.emitTime();
    this.emit("ready");
  }

  toggle() {
    if (this.fadingOut) {
      this.fadingOut = false;
      this.stop();
      return;
    }
    switch (this.state) {
      case "playing":
        this.emit("paused");
        this.fade(0, this.mode === "vod" ? VOD_FADE_OUT_MS : FADE_OUT_MS, () => {
          this.audio.pause();
          this.clearWatchdog();
          // Live HLS streams reload from the live edge on resume, so stop
          // downloading segments immediately while paused.
          if (this.mode === "live" && this.hls) {
            this.hls.stopLoad?.();
          }
        });
        break;
      case "connecting":
        this.stop();
        break;
      default:
        if (this.mode === "vod" && this.vodInfo) {
          this.reconnects = [];
          this.candidateFails = 0;
          if (this.lastState === "paused" && this.attachedGen === this.gen && this.audio.src) {
            this.applyPlaybackRate();
            this.level = 0;
            this.applyVolume();
            this.emit("playing");
            this.fade(1, FADE_IN_MS);
            this.startAudio(this.gen, this.loadID);
            return;
          }
          if (this.lastState === "failed") {
            this.candIdx = 0;
          }
          this.pendingSeekSec = this.vodResumeSec > 0 ? this.vodResumeSec : null;
          this.loadCurrent("connecting");
          return;
        }
        if (this.info) {
          this.reconnects = [];
          this.candidateFails = 0;
          if (this.lastState === "failed") {
            this.candIdx = 0;
            this.reported = false;
          }
          this.loadCurrent("connecting");
        }
    }
  }

  seek(seconds: number) {
    if (this.mode !== "vod" || !this.vodInfo) return;
    const dur = this.durationSec();
    let target = Math.max(0, Number.isFinite(seconds) ? seconds : 0);
    if (dur > 0) target = Math.min(dur, target);
    this.vodResumeSec = target;
    this.lastPlaybackTimeSec = target;
    this.userJustSeeked = true;
    if (this.attachedGen === this.gen && this.audio.readyState >= 1) {
      this.pendingSeekSec = null;
      try {
        this.audio.currentTime = target;
      } catch {
        this.pendingSeekSec = target;
      }
    } else {
      this.pendingSeekSec = target;
    }
    this.emitTime();
  }

  skipBy(deltaSeconds: number) {
    if (this.mode !== "vod" || !this.vodInfo) return;
    this.seek(this.currentTimeSec() + deltaSeconds);
  }

  setPlaybackRate(rate: number) {
    this.playbackRate = clampRate(rate);
    if (this.mode === "vod") {
      this.applyPlaybackRate();
      this.emitTime();
    }
  }

  currentTimeSec(): number {
    if (this.mode !== "vod") return 0;
    if (this.pendingSeekSec !== null) return this.pendingSeekSec;
    if (this.attachedGen === this.gen && Number.isFinite(this.audio.currentTime) && this.audio.readyState >= 1) {
      return Math.max(0, this.audio.currentTime);
    }
    return this.vodResumeSec;
  }

  durationSec(): number {
    if (this.mode !== "vod") return 0;
    const fallback =
      this.vodMeasuredDurationSec ||
      (this.vodInfo?.episode.observedDurationMs || this.vodInfo?.episode.durationMs || 0) / 1000;
    if (this.attachedGen === this.gen) {
      const dur = finiteDuration(this.audio, fallback);
      if (dur > 0) this.vodMeasuredDurationSec = dur;
      return dur;
    }
    return fallback;
  }

  getPlaybackRate(): number {
    return this.playbackRate;
  }

  stop() {
    this.gen++;
    this.clearTimer();
    this.releaseSource();
    this.info = null;
    this.vodInfo = null;
    this.mode = "live";
    this.vodResumeSec = 0;
    this.vodMeasuredDurationSec = 0;
    this.pendingSeekSec = null;
    this.seeking = false;
    this.seekStartedAt = 0;
    this.error = "";
    this.fadeGen++;
    this.level = 1;
    this.applyVolume();
    this.emitTime();
    this.emit("idle");
  }

  /** Native wake/connectivity signals share the stream failure budget. */
  recover() {
    this.onStreamEnded(this.gen);
  }

  get state(): PlayState {
    return this.lastState;
  }
  private lastState: PlayState = "idle";

  get currentMode(): PlaybackMode {
    return this.mode;
  }

  get station(): Station | null {
    return this.info?.station ?? null;
  }

  get episode(): PodcastEpisodeDetail | null {
    return this.vodInfo?.episode ?? null;
  }

  setVolume(v100: number) {
    this.userVolume = Math.min(100, Math.max(0, v100));
    this.applyVolume();
  }

  setMuted(muted: boolean) {
    this.muted = muted;
    this.applyVolume();
  }

  isMuted(): boolean {
    return this.muted;
  }

  private applyVolume() {
    const vol = this.muted ? 0 : (this.userVolume / 100) * this.level;
    this.audio.volume = Math.min(1, Math.max(0, vol));
  }

  private applyPlaybackRate() {
    setPreservesPitch(this.audio);
    this.audio.playbackRate = this.mode === "vod" ? this.playbackRate : 1.0;
  }

  private applyPendingSeek() {
    if (this.pendingSeekSec === null || this.audio.readyState < 1) return;
    const target = this.pendingSeekSec;
    const dur = finiteDuration(this.audio);
    const clamped = dur > 0 ? Math.min(dur, Math.max(0, target)) : Math.max(0, target);
    this.pendingSeekSec = null;
    try {
      this.audio.currentTime = clamped;
      this.vodResumeSec = clamped;
      this.lastPlaybackTimeSec = clamped;
    } catch {
      // Unseekable stream: leave at 0.
    }
  }

  private finishVod(myGen: number) {
    if (myGen !== this.gen || this.mode !== "vod" || !this.vodInfo) return;
    const finished = this.vodInfo;
    const dur = finiteDuration(
      this.audio,
      this.vodMeasuredDurationSec || (finished.episode.observedDurationMs || finished.episode.durationMs || 0) / 1000,
    );
    if (dur > 0) {
      this.vodMeasuredDurationSec = dur;
      this.vodResumeSec = dur;
    }
    this.gen++;
    this.clearTimer();
    this.audio.pause();
    this.attachedGen = 0;
    this.seeking = false;
    this.seekStartedAt = 0;
    this.emitTime();
    this.emit("idle");
    this.onVodEnded?.(finished.episode, finished.sessionId);
  }

  private hasTarget(): boolean {
    return this.mode === "vod" ? this.vodInfo !== null : this.info !== null;
  }

  private currentCandidates(): string[] {
    return this.mode === "vod" ? (this.vodInfo?.candidates ?? []) : (this.info?.candidates ?? []);
  }

  private fade(to: number, ms: number, done?: () => void) {
    const gen = ++this.fadeGen;
    const from = this.level;
    const start = performance.now();
    let finished = false;
    const step = (now: number) => {
      if (gen !== this.fadeGen || finished) return;
      const t = Math.min(1, ms > 0 ? (now - start) / ms : 1);
      this.level = from + (to - from) * (0.5 - 0.5 * Math.cos(Math.PI * t));
      this.applyVolume();
      if (t < 1) requestAnimationFrame(step);
      else {
        finished = true;
        done?.();
      }
    };
    requestAnimationFrame(step);
    setTimeout(() => step(performance.now()), ms + 20);
  }

  private loadCurrent(next: PlayState) {
    const myGen = this.gen;
    const candidates = this.currentCandidates();
    const url = candidates[this.candIdx];
    if (!url) {
      this.error = "radio:errorNoURL";
      this.emit("failed");
      return;
    }
    this.releaseSource();
    this.attachedGen = myGen;
    const loadID = this.loadID;
    if (this.mode === "live") {
      this.reportSource(this.candIdx);
    }
    this.emit(next);
    this.fadeGen++;
    this.buffering = true;
    this.level = 0;
    this.applyVolume();
    this.applyPlaybackRate();
    if (this.mode === "vod" && this.vodResumeSec > 0) {
      this.pendingSeekSec = this.vodResumeSec;
    }

    const nativeURL = this.mode === "live" ? (this.info?.nativeCandidates?.[this.candIdx] ?? url) : url;
    const preferHlsLoader = this.hasHlsHint(url) && nativeURL !== url;
    if (this.hlsFallback.get(url) || (this.hasHlsHint(url) && (preferHlsLoader || !this.audio.canPlayType("application/vnd.apple.mpegurl")))) {
      this.sourceTimer = setTimeout(() => {
        this.sourceTimer = null;
        if (loadID !== this.loadID || myGen !== this.gen) return;
        this.error = "radio:errorHlsTimeout";
        this.onStreamEnded(myGen);
      }, STALL_MS);
      void import("./hls").then(({ attachHls, supportsHls }) => {
        if (loadID !== this.loadID || myGen !== this.gen) return;
        if (preferHlsLoader && !this.hlsFallback.get(url) && !supportsHls() && this.audio.canPlayType("application/vnd.apple.mpegurl")) {
          this.audio.src = nativeURL;
          this.clearSourceTimer();
          this.startAudio(myGen, loadID);
          return;
        }
        const onHlsError = (reason: string) => {
          if (loadID !== this.loadID || myGen !== this.gen) return;
          this.error = reason;
          this.onStreamEnded(myGen);
        };
        const hls = this.mode === "vod"
          ? attachHls(this.audio, url, onHlsError, { vod: true })
          : attachHls(this.audio, url, onHlsError);
        if (loadID !== this.loadID || myGen !== this.gen) { hls.destroy(); return; }
        this.hls = hls;
        this.clearSourceTimer();
        this.startAudio(myGen, loadID);
      }).catch((e: unknown) => {
        if (loadID !== this.loadID || myGen !== this.gen) return;
        this.error = String(e);
        this.onStreamEnded(myGen);
      });
    } else {
      this.audio.src = nativeURL;
      this.startAudio(myGen, loadID);
    }
  }

  private hasHlsHint(url: string) {
    return (this.mode === "live" && this.info?.station.hls === 1) || isHlsURL(url);
  }

  private async probeHlsFallback(url: string) {
    const myGen = this.gen;
    const loadID = ++this.loadID;
    this.clearWatchdog();
    const controller = this.hlsProbe = new AbortController();
    const timeout = setTimeout(() => controller.abort(), HLS_PROBE_MS);
    let hls = false;
    try {
      hls = await probeHls(url, controller.signal);
    } catch {
      // Failed probes keep the original media error and normal retry path.
    } finally {
      clearTimeout(timeout);
    }
    if (myGen !== this.gen || loadID !== this.loadID || this.hlsProbe !== controller) return;
    this.hlsProbe = null;
    if (hls) {
      this.hlsFallback.set(url, true);
      this.loadCurrent("connecting");
    } else this.onStreamEnded(myGen);
  }

  private startAudio(myGen: number, loadID: number) {
    this.watchProgress(myGen);
    const p = this.audio.play();
    if (p) {
      p.catch((e: unknown) => {
        if (myGen !== this.gen || loadID !== this.loadID) return;
        const name = e instanceof Error ? e.name : "";
        console.warn(`audio play rejected: ${name}`, e);
        if (name === "NotAllowedError") {
          this.clearTimer();
          this.releaseSource();
          this.error = "radio:errorBlocked";
          this.emit("failed");
        } else if (!this.audio.error) {
          this.error = String(e);
          this.onStreamEnded(myGen);
        }
      });
    }
  }

  private reportSource(candidate: number) {
    if (candidate < 0) {
      const prev = this.activeSourceInfo;
      this.activeSourceInfo = null;
      if (prev?.sessionId) this.onSource?.(prev.sessionId, ++this.sourceID, -1, prev.station);
      return;
    }
    if (this.info?.sessionId) {
      this.activeSourceInfo = this.info;
      this.onSource?.(this.info.sessionId, ++this.sourceID, candidate, this.info.station);
    }
  }

  private releaseSource() {
    this.attachedGen = 0;
    this.seeking = false;
    this.seekStartedAt = 0;
    this.reportSource(-1);
    this.loadID++;
    this.clearWatchdog();
    this.clearSourceTimer();
    this.hlsProbe?.abort();
    this.hlsProbe = null;
    this.hls?.destroy();
    this.hls = null;
    this.audio.removeAttribute("src");
    this.audio.load();
  }

  private onStreamEnded(myGen: number) {
    if (myGen !== this.gen) return;
    if (this.lastState === "paused" || this.lastState === "idle" || this.lastState === "ready" || this.lastState === "failed" || this.timer !== null) {
      return;
    }
    this.handleFailure(myGen);
  }

  private handleFailure(myGen: number) {
    if (myGen !== this.gen) return;
    this.fadeGen++;
    this.clearWatchdog();
    this.releaseSource();
    const now = Date.now();
    this.reconnects = this.reconnects.filter((t) => now - t < WINDOW_MS);
    if (this.reconnects.length >= MAX_RECONNECTS) {
      this.candidateFails = ATTEMPTS_PER_CANDIDATE;
      this.reconnects = [];
    }
    this.candidateFails++;
    if (this.candidateFails >= ATTEMPTS_PER_CANDIDATE) {
      this.candIdx++;
      this.candidateFails = 0;
      const candidates = this.currentCandidates();
      if (this.candIdx >= candidates.length) {
        if (!this.error) this.error = "radio:errorDisconnected";
        this.emit("failed");
        return;
      }
    }
    this.reconnects.push(now);
    const delay = BACKOFF_MS[Math.min(this.reconnects.length - 1, BACKOFF_MS.length - 1)] ?? 7000;
    this.emit("connecting");
    this.clearTimer();
    this.timer = setTimeout(() => {
      this.timer = null;
      if (myGen === this.gen) this.loadCurrent("connecting");
    }, delay);
  }

  private clearTimer() {
    this.clearWatchdog();
    this.clearSourceTimer();
    if (this.timer) {
      clearTimeout(this.timer);
      this.timer = null;
    }
  }

  private clearSourceTimer() {
    if (this.sourceTimer !== null) clearTimeout(this.sourceTimer);
    this.sourceTimer = null;
  }

  private clearWatchdog() {
    if (this.watchdog !== null) clearTimeout(this.watchdog);
    this.watchdog = null;
  }

  private watchProgress(myGen: number) {
    this.clearWatchdog();
    let lastTime = this.audio.currentTime;
    const check = () => {
      if (myGen !== this.gen || (this.lastState !== "connecting" && this.lastState !== "playing")) return;
      if (this.seeking) {
        const elapsed = this.seekStartedAt > 0 ? Date.now() - this.seekStartedAt : STALL_MS * 2;
        if (elapsed < STALL_MS * 2) {
          this.watchdog = setTimeout(check, STALL_MS);
          return;
        }
        this.seeking = false;
        this.seekStartedAt = 0;
        this.handleFailure(myGen);
        return;
      }
      const currentTime = this.audio.currentTime;
      const hasFutureData = this.audio.readyState >= 3;
      if (currentTime <= lastTime && (this.lastState === "connecting" || this.buffering || !hasFutureData)) {
        this.handleFailure(myGen);
        return;
      }
      lastTime = currentTime;
      this.watchdog = setTimeout(check, STALL_MS);
    };
    this.watchdog = setTimeout(check, STALL_MS);
  }

  private emitTime() {
    this.onTime?.({
      currentTime: this.currentTimeSec(),
      duration: this.durationSec(),
      bufferedEnd: this.mode === "vod" && this.attachedGen === this.gen ? bufferedEndFor(this.audio) : 0,
      playbackRate: this.playbackRate,
      seeking: this.seeking,
    });
  }

  private emit(state: PlayState) {
    if (state === "playing") this.error = "";
    this.lastState = state;
    this.onSnapshot?.({
      state,
      mode: this.mode,
      station: this.info?.station ?? null,
      episode: this.vodInfo?.episode ?? null,
      error: state === "failed" ? this.error : "",
    });
  }
}

function clampRate(rate: number): number {
  if (!Number.isFinite(rate) || rate <= 0) return 1.0;
  return Math.min(3.0, Math.max(0.5, Math.round(rate * 100) / 100));
}

export const player = new RadioPlayer();

/**
 * Behavior tests for the player state machine — the layer the UI renders
 * and the only thing allowed to touch the audio element. A missing
 * emit("playing") here once left the UI stuck on 连接中, so every
 * transition is pinned down.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PlaybackFallback } from "./mygo";

const { probe, diagnostic } = vi.hoisted(() => ({
  probe: vi.fn<(session: number, candidate: number, signal: AbortSignal) => Promise<PlaybackFallback>>(),
  diagnostic: vi.fn<(session: number, candidate: number, load: number) => Promise<PlaybackFallback>>(),
}));

vi.mock("./mygo", () => ({
  Service: {
    reportStarted: vi.fn().mockResolvedValue(undefined),
    resolvePlaybackFallback: { with: ({ signal }: { signal: AbortSignal }) =>
      (session: number, candidate: number) => probe(session, candidate, signal) },
    playbackRelayFailure: { with: () => diagnostic },
  },
}));
vi.mock("./hls", () => ({ attachHls: vi.fn(() => ({ destroy: vi.fn() })), supportsHls: vi.fn(() => true) }));

// The fake element: events fire by hand, play() resolves like a
// well-behaved stream, and rAF runs its frame immediately so fades
// settle in one tick.
class FakeAudio {
  volume = 1;
  src = "";
  preload = "";
  currentSrc = "";
  currentTime = 0;
  duration = Number.NaN;
  playbackRate = 1;
  preservesPitch = true;
  readyState = 0;
  error: { code: number; message: string } | null = null;
  playCalls = 0;
  pauseCalls = 0;
  canPlayType = vi.fn(() => "");
  private listeners = new Map<string, Set<() => void>>();

  addEventListener(type: string, fn: () => void) {
    if (!this.listeners.has(type)) this.listeners.set(type, new Set());
    this.listeners.get(type)!.add(fn);
  }
  removeEventListener() {}
  dispatch(type: string) {
    for (const fn of this.listeners.get(type) ?? []) fn();
  }
  play() {
    this.playCalls++;
    return Promise.resolve();
  }
  pause() {
    this.pauseCalls++;
  }
  removeAttribute(name: string) {
    if (name === "src") this.src = "";
  }
  load() {}
}

let audio: FakeAudio;
let snapshots: { state: string; station: string | null; error: string }[];

beforeEach(async () => {
  vi.useFakeTimers();
  (globalThis as Record<string, unknown>).Audio = FakeAudio;
  (globalThis as Record<string, unknown>).requestAnimationFrame = (cb: (t: number) => void) => {
    cb(performance.now() + 1000); // past the end: fades finish at once
    return 0;
  };
  vi.resetModules();
  const { player: fresh } = await import("./player");
  audio = (fresh as unknown as { audio: FakeAudio }).audio;
  const { Service } = await import("./mygo");
  vi.mocked(Service.reportStarted).mockClear();
  const { attachHls, supportsHls } = await import("./hls");
  vi.mocked(attachHls).mockClear();
  vi.mocked(supportsHls).mockReset().mockReturnValue(true);
  probe.mockReset().mockResolvedValue({ kind: "network-error" });
  diagnostic.mockReset().mockResolvedValue({ kind: "" });
  snapshots = [];
  fresh.onSnapshot = (s) => snapshots.push({ state: s.state, station: s.station?.name ?? null, error: s.error });
  playerApi = fresh;
});

let playerApi: typeof import("./player").player;

afterEach(() => {
  vi.useRealTimers();
});

const info = (candidates: string[]) => ({
  sessionId: 1,
  station: {
    stationuuid: "uuid-1", name: "Test FM", url: "", url_resolved: "", homepage: "", favicon: "",
    country: "", countrycode: "", state: "", language: "", languagecodes: "", tags: "", tagsList: [],
    codec: "", bitrate: 0, hls: 0, votes: 0, clickcount: 0, custom: false, favorite: false, inactive: false,
  },
  candidates,
});

function states(): string[] {
  return snapshots.map((s) => s.state);
}

describe("player state machine", () => {
  it("uses the backend media route for native audio while preserving HLS source addresses", () => {
    const original = "https://station.example/stream";
    const native = "http://127.0.0.1:12345/synthetic/media";
    playerApi.play({ ...info([original]), nativeCandidates: [native] });
    expect(audio.src).toBe(native.replace("/synthetic", "/play/1/1/synthetic"));
  });

  it("prefers the Go HLS loader for relayed HLS even when native HLS is available", async () => {
    const original = "https://station.example/live.m3u8";
    audio.canPlayType.mockReturnValue("probably");
    playerApi.play({ ...info([original]), nativeCandidates: ["http://127.0.0.1:12345/synthetic/media.m3u8"] });
    await vi.dynamicImportSettled();
    const { attachHls } = await import("./hls");
    expect(attachHls).toHaveBeenCalledWith(audio, original, expect.any(Function));
    expect(audio.src).toBe("");
    expect(audio.playCalls).toBe(1);
  });

  it("keeps native HLS on the relay when MSE is unavailable", async () => {
    const original = "https://station.example/live.m3u8";
    const native = "http://127.0.0.1:12345/synthetic/media.m3u8";
    audio.canPlayType.mockReturnValue("probably");
    const { supportsHls, attachHls } = await import("./hls");
    vi.mocked(supportsHls).mockReturnValue(false);
    playerApi.play({ ...info([original]), nativeCandidates: [native] });
    await vi.dynamicImportSettled();
    expect(attachHls).not.toHaveBeenCalled();
    expect(audio.src).toBe(native.replace("/synthetic", "/play/1/1/synthetic"));
    expect(audio.playCalls).toBe(1);
  });

  it.each(["direct URL", "relay", "probe"])("retries native HLS after a network error without MSE (%s)", async (source) => {
    const { supportsHls, attachHls } = await import("./hls");
    vi.mocked(supportsHls).mockReturnValue(false);
    audio.canPlayType.mockReturnValue("probably");
    const original = source === "probe" ? "https://a/live" : "https://a/live.m3u8";
    const native = "http://127.0.0.1:12345/synthetic/playlist.m3u8";
    probe.mockResolvedValue({ kind: "hls" });
    diagnostic.mockResolvedValue({ kind: "hls" });
    playerApi.play({ ...info([original]), nativeCandidates: [source === "relay" ? native : original] });
    await vi.dynamicImportSettled();
    for (const delay of [1000, 3000, 0]) {
      audio.error = { code: 2, message: "network" };
      audio.dispatch("error");
      audio.error = null;
      await vi.advanceTimersByTimeAsync(delay);
      expect(attachHls).not.toHaveBeenCalled();
      if (delay) {
        if (source === "relay") expect(audio.src).toContain("/synthetic/playlist.m3u8");
        else expect(audio.src).toBe(original);
      }
    }
    expect(audio.playCalls).toBe(3);
    expect(probe).toHaveBeenCalledTimes(source === "probe" ? 1 : 0);
    expect(snapshots.at(-1)?.error).toBe("radio:errorNetwork");
  });

  it("keeps the native HLS preference for automatic network settings", async () => {
    const original = "https://station.example/live.m3u8";
    audio.canPlayType.mockReturnValue("probably");
    playerApi.play({ ...info([original]), nativeCandidates: [original] });
    await vi.dynamicImportSettled();
    const { attachHls, supportsHls } = await import("./hls");
    expect(supportsHls).not.toHaveBeenCalled();
    expect(attachHls).not.toHaveBeenCalled();
    expect(audio.src).toBe(original);
  });

  it.each([2, 4])("loads the original extensionless URL with hls.js when the relay cannot rewrite HLS (code %i)", async (code) => {
    const original = "https://station.example/extensionless";
    diagnostic.mockResolvedValue({ kind: "hls" });
    playerApi.play({ ...info([original]), nativeCandidates: ["http://127.0.0.1:12345/synthetic/media"] });
    audio.error = { code, message: "relay rejected playlist rewrite" };
    audio.dispatch("error");
    await vi.advanceTimersByTimeAsync(0);
    const { attachHls } = await import("./hls");
    expect(diagnostic).toHaveBeenCalledWith(1, 0, 1);
    expect(probe).not.toHaveBeenCalled();
    expect(attachHls).toHaveBeenCalledWith(audio, original, expect.any(Function));
  });

  it("can recover successful listening sessions repeatedly without accumulating failures", async () => {
    playerApi.play(info(["https://a/1"]));
    audio.readyState = 3;
    audio.dispatch("playing");
    for (let i = 0; i < 4; i++) {
      await vi.advanceTimersByTimeAsync(60_001);
      playerApi.recover();
      await vi.advanceTimersByTimeAsync(1000);
      audio.dispatch("playing");
      expect(states().at(-1)).toBe("playing");
      expect(audio.src).toBe("https://a/1");
    }
    expect(audio.playCalls).toBe(5);
  });

  it("retains the sliding-window budget even when each recovery briefly plays", async () => {
    playerApi.play(info(["https://a/1", "https://a/2"]));
    audio.readyState = 3;
    audio.dispatch("playing");
    for (let i = 0; i < 7; i++) {
      playerApi.recover();
      await vi.advanceTimersByTimeAsync(7000);
      audio.dispatch("playing");
    }
    expect(audio.src).toBe("https://a/2");
    expect(states().at(-1)).toBe("playing");
  });

  it("coalesces wake/network signals into one normal retry without another play report", async () => {
    playerApi.play(info(["https://a/1"]));
    audio.dispatch("playing");
    playerApi.recover();
    playerApi.recover();
    expect(audio.playCalls).toBe(1);
    await vi.advanceTimersByTimeAsync(999);
    expect(audio.playCalls).toBe(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(audio.playCalls).toBe(2);
    audio.dispatch("playing");
    const { Service } = await import("./mygo");
    expect(Service.reportStarted).toHaveBeenCalledOnce();
  });

  it("keeps candidate order and stops recovery when the retry budget is exhausted", async () => {
    playerApi.play(info(["https://a/1", "https://a/2"]));
    for (let i = 0; i < 6; i++) {
      playerApi.recover();
      await vi.advanceTimersByTimeAsync(7000);
      if (i === 2) expect(audio.src).toBe("https://a/2");
    }
    expect(states().at(-1)).toBe("failed");
    const calls = audio.playCalls;
    playerApi.recover();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(audio.playCalls).toBe(calls);
  });

  it("does not recover idle, armed, or paused audio, including an unfinished pause fade", async () => {
    playerApi.recover();
    playerApi.arm(info([]).station, ["https://a/1"]);
    playerApi.recover();
    expect(audio.playCalls).toBe(0);
    playerApi.play(info(["https://a/1"]));
    audio.dispatch("playing");
    vi.stubGlobal("requestAnimationFrame", vi.fn());
    playerApi.toggle();
    playerApi.recover();
    await vi.advanceTimersByTimeAsync(1000);
    expect(audio.playCalls).toBe(1);
    expect(audio.pauseCalls).toBe(1);
    expect(states().at(-1)).toBe("paused");
    vi.unstubAllGlobals();
  });

  it("cancels recovery on stop and cancels a station-switch fade on recovery", async () => {
    playerApi.play(info(["https://a/1"]));
    audio.dispatch("playing");
    vi.stubGlobal("requestAnimationFrame", vi.fn());
    playerApi.play(info(["https://b/1"]));
    playerApi.recover();
    await vi.advanceTimersByTimeAsync(220);
    expect(audio.playCalls).toBe(1);
    await vi.advanceTimersByTimeAsync(780);
    expect(audio.playCalls).toBe(2);
    expect(audio.src).toBe("https://b/1");
    playerApi.recover();
    playerApi.stop();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(audio.playCalls).toBe(2);
    expect(states().at(-1)).toBe("idle");
    vi.unstubAllGlobals();
  });

  it("reaches playing once the element starts, and reports the play once", async () => {
    playerApi.play(info(["https://a/1", "https://a/2"]));
    expect(states()).toEqual(["connecting"]);
    expect(audio.src).toBe("https://a/1");

    audio.dispatch("playing");
    expect(states()).toEqual(["connecting", "playing"]);
    const { Service } = await import("./mygo");
    expect(Service.reportStarted).toHaveBeenCalledWith("uuid-1");

    // Buffering resumptions re-fire 'playing' without a second report.
    audio.dispatch("playing");
    expect(Service.reportStarted).toHaveBeenCalledTimes(1);
  });

  it("starts silent and fades in when playback starts", () => {
    playerApi.setVolume(100);
    playerApi.play(info(["https://a/1"]));
    expect(audio.volume).toBe(0);
    audio.dispatch("playing");
    expect(audio.volume).toBeGreaterThan(0.9);
  });

  it("pause fades out before pausing; resume reloads the stream fresh", () => {
    playerApi.play(info(["https://a/1"]));
    audio.dispatch("playing");

    playerApi.toggle();
    expect(states()).toEqual(["connecting", "playing", "paused"]);
    expect(audio.pauseCalls).toBe(1);
    expect(audio.volume).toBe(0);

    audio.playCalls = 0;
    playerApi.toggle();
    expect(states().slice(-1)).toEqual(["connecting"]);
    expect(audio.playCalls).toBe(1); // src reloaded, not resumed in place
  });

  it("falling back retries with backoff, then the next candidate, then fails", async () => {
    vi.useFakeTimers();
    playerApi.play(info(["https://a/1", "https://a/2"]));

    // Three failures move from candidate 1 to candidate 2.
    for (let i = 0; i < 3; i++) {
      audio.error = { code: 2, message: "network" };
      audio.dispatch("error");
      audio.error = null;
      await vi.advanceTimersByTimeAsync(10_000);
    }
    expect(audio.src).toBe("https://a/2");

    // Three more exhaust the list and land on failed.
    for (let i = 0; i < 3; i++) {
      audio.error = { code: 2, message: "network" };
      audio.dispatch("error");
      audio.error = null;
      await vi.advanceTimersByTimeAsync(10_000);
    }
    expect(states().slice(-1)).toEqual(["failed"]);
    playerApi.toggle();
    expect(states().slice(-1)).toEqual(["connecting"]);
    expect(audio.src).toBe("https://a/1");
  });

  it("finishes a fade when animation frames are suspended", () => {
    (globalThis as Record<string, unknown>).requestAnimationFrame = () => 0;
    playerApi.play(info(["https://a/1"]));
    audio.dispatch("playing");
    playerApi.toggle();
    vi.advanceTimersByTime(250);
    expect(audio.pauseCalls).toBe(1);
    expect(states().slice(-1)).toEqual(["paused"]);
  });

  it("retries a stream that makes no playback progress", () => {
    playerApi.play(info(["https://a/1"]));
    vi.advanceTimersByTime(21_000);
    expect(audio.playCalls).toBe(2);
  });

  it("keeps a live stream with a fixed clock while it has future data", () => {
    playerApi.play(info(["https://a/1"]));
    audio.readyState = 4;
    audio.dispatch("playing");
    vi.advanceTimersByTime(60_000);
    expect(audio.playCalls).toBe(1);
    audio.readyState = 2;
    audio.dispatch("waiting");
    vi.advanceTimersByTime(21_000);
    expect(audio.playCalls).toBe(2);
  });

  it("restores volume and cancels fades when stopped or armed", () => {
    (globalThis as Record<string, unknown>).requestAnimationFrame = () => 0;
    playerApi.setVolume(60);
    playerApi.play(info(["https://a/1"]));
    expect(audio.volume).toBe(0);
    playerApi.stop();
    expect(audio.volume).toBe(0.6);
    playerApi.play(info(["https://a/1"]));
    playerApi.arm(info([]).station, ["https://a/1"]);
    vi.advanceTimersByTime(1000);
    expect(audio.volume).toBe(0.6);
    expect(states().at(-1)).toBe("ready");
  });

  it("stop cancels a pending retry and returns to idle", () => {
    playerApi.play(info(["https://a/1"]));
    audio.error = { code: 2, message: "network" };
    audio.dispatch("error");
    audio.error = null;

    playerApi.stop();
    expect(states().slice(-1)).toEqual(["idle"]);

    vi.advanceTimersByTime(60_000);
    expect(audio.playCalls).toBe(1); // the retry never fired
  });

  it("reports blocked autoplay explicitly and cancels the watchdog", async () => {
    audio.play = () => Promise.reject(new DOMException("blocked", "NotAllowedError"));
    playerApi.play(info(["https://a/1"]));
    await vi.advanceTimersByTimeAsync(0);
    expect(states().slice(-1)).toEqual(["failed"]);
    expect(snapshots.at(-1)?.error).toContain("radio:errorBlocked");
    await vi.advanceTimersByTimeAsync(60_000);
    expect(states().at(-1)).toBe("failed");
    expect(audio.pauseCalls).toBe(0);
  });

  it("retries a rejected play without a media error instead of calling it ready", async () => {
    audio.play = vi.fn().mockRejectedValue(new DOMException("unsupported", "NotSupportedError"));
    playerApi.play(info(["https://a/1"]));
    await vi.advanceTimersByTimeAsync(10_000);
    expect(audio.play).toHaveBeenCalledTimes(3);
    expect(probe).toHaveBeenCalledOnce();
    expect(states().at(-1)).toBe("failed");
  });

  it.each([
    [1, "radio:errorAborted"],
    [2, "radio:errorNetwork"],
    [3, "radio:errorDecode"],
    [4, "radio:errorUnsupported"],
  ])("reports a stable identifier for media error %i", async (code, label) => {
    // A mounted HLS source also receives native media errors; code 4
    // must keep its format explanation rather than starting another HLS.
    playerApi.play(info(["https://a/live.m3u8"]));
    await vi.advanceTimersByTimeAsync(0);
    for (let i = 0; i < 3; i++) {
      audio.error = { code, message: "An engine-specific diagnostic" };
      audio.dispatch("error");
      audio.error = null;
      await vi.advanceTimersByTimeAsync(10_000);
    }
    expect(states().at(-1)).toBe("failed");
    expect(snapshots.at(-1)?.error).toContain(label);
  });

  it("uses native HLS when supported and hls.js otherwise", async () => {
    const { attachHls } = await import("./hls");
    audio.canPlayType.mockReturnValue("probably");
    playerApi.play(info(["https://a/live.m3u8?token=1"]));
    expect(audio.src).toBe("https://a/live.m3u8?token=1");
    expect(attachHls).not.toHaveBeenCalled();
    playerApi.stop();
    audio.canPlayType.mockReturnValue("");
    playerApi.play({ ...info(["https://a/hls"]), station: { ...info([]).station, hls: 1 } });
    await vi.advanceTimersByTimeAsync(0);
    expect(attachHls).toHaveBeenCalledWith(audio, "https://a/hls", expect.any(Function));
    audio.dispatch("playing");
    expect(states().at(-1)).toBe("playing");
  });

  it("tries hls.js when native loading rejects an extensionless HLS URL", async () => {
    const { attachHls } = await import("./hls");
    probe.mockResolvedValue({ kind: "hls" });
    playerApi.play(info(["https://a/redirect"]));
    audio.error = { code: 4, message: "unsupported" };
    audio.dispatch("error");
    audio.error = null;
    await vi.advanceTimersByTimeAsync(0);
    expect(attachHls).toHaveBeenCalledWith(audio, "https://a/redirect", expect.any(Function));
  });

  it("falls back for a known HLS source without probing headers", async () => {
    const { attachHls } = await import("./hls");
    audio.canPlayType.mockReturnValue("probably");
    playerApi.play(info(["https://a/live.m3u8"]));
    audio.error = { code: 4, message: "" };
    audio.dispatch("error");
    audio.error = null;
    await vi.advanceTimersByTimeAsync(0);
    expect(attachHls).toHaveBeenCalledWith(audio, "https://a/live.m3u8", expect.any(Function));
    expect(probe).not.toHaveBeenCalled();
  });

  it.each(["ogg", "flac", "mp3"])("does not send unsupported %s audio to hls.js or repeat probes", async (extension) => {
    const { attachHls } = await import("./hls");
    probe.mockResolvedValue({ kind: "media", relayUrl: "http://127.0.0.1:1234/token/encoded/media" });
    playerApi.play(info([`https://a/live.${extension}`]));
    for (let i = 0; i < 4; i++) {
      audio.error = { code: 4, message: "" };
      audio.dispatch("error");
      audio.error = null;
      await vi.advanceTimersByTimeAsync(10_000);
    }
    expect(attachHls).not.toHaveBeenCalled();
    expect(probe).toHaveBeenCalledOnce();
    expect(states().at(-1)).toBe("failed");
    expect(snapshots.at(-1)?.error).toBe("radio:errorUnsupported");
  });

  it("limits a stalled format probe and preserves the normal retry path", async () => {
    const { attachHls } = await import("./hls");
    probe.mockImplementation((_session, _candidate, signal) => new Promise((_resolve, reject) => {
      signal.addEventListener("abort", () => reject(new DOMException("timeout", "AbortError")));
    }));
    playerApi.play(info(["https://a/unknown"]));
    audio.error = { code: 4, message: "" };
    audio.dispatch("error");
    audio.error = null;
    await vi.advanceTimersByTimeAsync(5000);
    expect(probe.mock.calls[0]![2].aborted).toBe(true);
    await vi.advanceTimersByTimeAsync(1000);
    expect(audio.playCalls).toBe(2);
    expect(attachHls).not.toHaveBeenCalled();
    playerApi.stop();
  });

  it("cancels a format probe on stop and ignores its late HLS response", async () => {
    const { attachHls } = await import("./hls");
    let resolve!: (response: PlaybackFallback) => void;
    probe.mockImplementation(() => new Promise((done) => { resolve = done; }));
    playerApi.play(info(["https://a/unknown"]));
    audio.error = { code: 4, message: "" };
    audio.dispatch("error");
    audio.error = null;
    playerApi.stop();
    expect(probe.mock.calls[0]![2].aborted).toBe(true);
    resolve({ kind: "hls" });
    await vi.advanceTimersByTimeAsync(60_000);
    expect(attachHls).not.toHaveBeenCalled();
    expect(states().at(-1)).toBe("idle");
  });

  it("destroys HLS on retry, pause/resume, switch, arm and stop, ignoring old failures", async () => {
    const { attachHls } = await import("./hls");
    playerApi.play(info(["https://a/live.m3u8", "https://b/live.m3u8"]));
    await vi.advanceTimersByTimeAsync(0);
    const first = vi.mocked(attachHls).mock.results.at(-1)!.value!;
    const failed = vi.mocked(attachHls).mock.calls.at(-1)![2];
    failed("network");
    expect(first.destroy).toHaveBeenCalledOnce();
    await vi.advanceTimersByTimeAsync(1000);
    const second = vi.mocked(attachHls).mock.results.at(-1)!.value!;
    audio.dispatch("playing");
    playerApi.toggle();
    playerApi.toggle();
    await vi.advanceTimersByTimeAsync(0);
    expect(second.destroy).toHaveBeenCalledOnce();
    const third = vi.mocked(attachHls).mock.results.at(-1)!.value!;
    playerApi.play(info(["https://c/mp3"]));
    expect(third.destroy).toHaveBeenCalledOnce();
    failed("old error");
    expect(audio.src).toBe("https://c/mp3");
    playerApi.play(info(["https://d/live.m3u8"]));
    await vi.advanceTimersByTimeAsync(0);
    const fourth = vi.mocked(attachHls).mock.results.at(-1)!.value!;
    playerApi.arm(info([]).station, []);
    expect(fourth.destroy).toHaveBeenCalledOnce();
    playerApi.play(info(["https://e/live.m3u8"]));
    await vi.advanceTimersByTimeAsync(0);
    const fifth = vi.mocked(attachHls).mock.results.at(-1)!.value!;
    playerApi.stop();
    expect(fifth.destroy).toHaveBeenCalledOnce();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(states().at(-1)).toBe("idle");
  });

  it("does not attach HLS after stop or accept a rejection from an old load", async () => {
    const { attachHls } = await import("./hls");
    playerApi.play(info(["https://a/live.m3u8"]));
    playerApi.stop();
    await vi.advanceTimersByTimeAsync(0);
    expect(attachHls).not.toHaveBeenCalled();
    let reject!: (e: Error) => void;
    audio.play = () => new Promise<void>((_resolve, fail) => { reject = fail; });
    playerApi.play(info(["https://a/mp3"]));
    const rejectOld = reject;
    audio.dispatch("ended");
    await vi.advanceTimersByTimeAsync(1000);
    const rejectNew = reject;
    rejectOld(new DOMException("old load", "NotAllowedError"));
    await vi.advanceTimersByTimeAsync(0);
    expect(states().at(-1)).toBe("connecting");
    playerApi.stop();
    rejectNew(new DOMException("late", "NotAllowedError"));
    await vi.advanceTimersByTimeAsync(0);
    expect(states().at(-1)).toBe("idle");
  });

  it("switching stations while playing fades out, then loads the new source", () => {
    playerApi.play(info(["https://a/1"]));
    audio.dispatch("playing");

    playerApi.play(info(["https://b/1"]));
    expect(audio.src).toBe("https://b/1");
    expect(states().slice(-2)).toEqual(["playing", "connecting"]);
  });

  it("ignores late events from an outgoing station during switch fade-out", async () => {
    const { player } = await import("./player");
    playerApi.play({ ...info(["https://old/1"]), station: { ...info([]).station, stationuuid: "old", name: "Old" } });
    audio.dispatch("playing");

    // Hold rAF so the switch fade-out stays in flight.
    (globalThis as Record<string, unknown>).requestAnimationFrame = () => 0;
    playerApi.play({ ...info(["https://new/1"]), station: { ...info([]).station, stationuuid: "new", name: "New" } });
    // Old stream emits error while fade-out is still running; must not touch new station.
    audio.error = { code: 2, message: "old drop" };
    audio.dispatch("error");
    audio.error = null;
    vi.advanceTimersByTime(250);
    expect(audio.src).toBe("https://new/1");
    expect(player.state).toBe("connecting");
  });

  it("supports VOD pause/resume in-place, seek, skip, rate, natural completion, and skip-outro", async () => {
    const { player } = await import("./player");
    const ended = vi.fn();
    const threshold = vi.fn();
    player.onVodEnded = ended;
    player.onVodCompletionThreshold = threshold;
    const ep = {
      id: "ep-1", feedId: "f1", title: "Episode 1", description: "", url: "https://pod/1.mp3",
      positionMs: 30_000, durationMs: 600_000, completed: false, sourceOrder: 0,
      feedTitle: "Show", feedAuthor: "Host", feedImage: "", saved: false, queued: false, inInbox: false, offlineAvailable: false,
    };
    player.playVod({
      sessionId: 7,
      episode: ep,
      candidates: ["https://pod/1.mp3"],
      startMs: 30_000,
      rate: 1.5,
      skipIntroSec: 0,
      skipOutroSec: 15,
      completionSec: 30,
    });
    expect(audio.src).toBe("https://pod/1.mp3");
    audio.readyState = 4;
    audio.duration = 600;
    audio.dispatch("loadedmetadata");
    expect(audio.currentTime).toBe(30);
    expect(audio.playbackRate).toBe(1.5);
    audio.dispatch("playing");
    expect(player.state).toBe("playing");

    // Pause and resume in place without reloading src.
    audio.currentTime = 120;
    audio.dispatch("timeupdate");
    const loadsBefore = audio.playCalls;
    player.toggle();
    vi.advanceTimersByTime(200);
    expect(player.state).toBe("paused");
    expect(audio.src).toBe("https://pod/1.mp3");
    player.toggle();
    expect(player.state).toBe("playing");
    expect(audio.playCalls).toBe(loadsBefore + 1);
    expect(audio.currentTime).toBe(120);

    // Seek & skipBy accumulate cleanly.
    player.skipBy(30);
    expect(audio.currentTime).toBe(150);
    player.setPlaybackRate(2.0);
    expect(audio.playbackRate).toBe(2.0);

    // Pure scrub into tail does not prematurely fire completionSec.
    player.seek(575);
    audio.dispatch("timeupdate");
    expect(threshold).not.toHaveBeenCalled();

    // Actual playback progression into tail fires completionSec, then skipOutroSec ends episode.
    audio.currentTime = 576;
    audio.dispatch("timeupdate");
    expect(threshold).toHaveBeenCalledOnce();
    audio.currentTime = 586;
    audio.dispatch("timeupdate");
    expect(ended).toHaveBeenCalledExactlyOnceWith(ep, 7);
    expect(player.state).toBe("idle");
  });
});

it("reports actual candidate loads and disconnects with increasing source IDs", async () => {
  const { player } = await import("./player");
  const onSource = vi.fn();
  player.onSource = onSource;
  playerApi.play(info(["https://test/one", "https://test/two"]));
  expect(onSource.mock.calls.at(-1)?.slice(0, 3)).toEqual([1, expect.any(Number), 0]);
  for (let i = 0; i < 3; i++) {
    audio.dispatch("ended");
    expect(onSource.mock.calls.at(-1)?.[2]).toBe(-1);
    await vi.advanceTimersByTimeAsync(7000);
  }
  expect(onSource.mock.calls.some((call) => call[2] === 1)).toBe(true);
  const ids = onSource.mock.calls.map((call) => call[1]);
  expect(ids.every((id, i) => i === 0 || id > ids[i - 1])).toBe(true);
});

it("resets seeking on live switch and recovers when a VOD seek stalls without seeked", async () => {
  const ep = {
    id: "ep-seek", feedId: "f1", title: "Seek Ep", description: "", url: "https://example.test/vod.mp3",
    positionMs: 0, durationMs: 0, completed: false, sourceOrder: 0,
    feedTitle: "Show", feedAuthor: "Host", feedImage: "", saved: false, queued: false, inInbox: false, offlineAvailable: false,
  };
  playerApi.playVod({ sessionId: 1, episode: ep, candidates: ["https://example.test/vod.mp3"], rate: 1, startMs: 0, skipIntroSec: 0, skipOutroSec: 0, completionSec: 0 });
  audio.dispatch("playing");
  audio.dispatch("seeking");
  const vodCalls = audio.playCalls;
  await vi.advanceTimersByTimeAsync(90_000);
  expect(audio.playCalls).toBeGreaterThan(vodCalls);

  // Switching to live while seeking clears seeking so the live stall watchdog fires.
  playerApi.playVod({ sessionId: 2, episode: ep, candidates: ["https://example.test/vod.mp3"], rate: 1, startMs: 0, skipIntroSec: 0, skipOutroSec: 0, completionSec: 0 });
  audio.dispatch("playing");
  audio.dispatch("seeking");
  playerApi.play(info(["https://example.test/radio"]));
  const liveCalls = audio.playCalls;
  await vi.advanceTimersByTimeAsync(90_000);
  expect(audio.playCalls).toBeGreaterThan(liveCalls);
});

it("preserves measured audio duration on finishVod even when episode lacks RSS duration", () => {
  const ep = {
    id: "ep-nodur", feedId: "f1", title: "No RSS Duration", description: "", url: "https://example.test/vod.mp3",
    positionMs: 0, durationMs: 0, completed: false, sourceOrder: 0,
    feedTitle: "Show", feedAuthor: "Host", feedImage: "", saved: false, queued: false, inInbox: false, offlineAvailable: false,
  };
  let durInCallback = 0;
  playerApi.onVodEnded = () => {
    durInCallback = playerApi.durationSec();
  };
  playerApi.playVod({ sessionId: 3, episode: ep, candidates: ["https://example.test/vod.mp3"], rate: 1, startMs: 0, skipIntroSec: 0, skipOutroSec: 0, completionSec: 0 });
  audio.duration = 100;
  audio.readyState = 4;
  audio.dispatch("loadedmetadata");
  audio.dispatch("playing");
  audio.currentTime = 100;
  audio.dispatch("ended");
  expect(durInCallback).toBe(100);
  expect(playerApi.durationSec()).toBe(100);
  playerApi.skipBy(-15);
  expect(playerApi.currentTimeSec()).toBe(85);
  expect(playerApi.state).toBe("idle");
});

it("does not trigger finishVod when audio ends during pause fade-out", () => {
  const ep = {
    id: "ep-pause-eof", feedId: "f1", title: "Pause EOF", description: "", url: "https://example.test/vod.mp3",
    positionMs: 0, durationMs: 100_000, completed: false, sourceOrder: 0,
    feedTitle: "Show", feedAuthor: "Host", feedImage: "", saved: false, queued: false, inInbox: false, offlineAvailable: false,
  };
  const endedSpy = vi.fn();
  playerApi.onVodEnded = endedSpy;
  playerApi.playVod({ sessionId: 4, episode: ep, candidates: ["https://example.test/vod.mp3"], rate: 1, startMs: 0, skipIntroSec: 0, skipOutroSec: 0, completionSec: 0 });
  audio.duration = 100;
  audio.readyState = 4;
  audio.dispatch("loadedmetadata");
  audio.dispatch("playing");
  playerApi.toggle(); // emits "paused" immediately while fading out
  audio.currentTime = 100;
  audio.dispatch("ended"); // EOF during 100ms pause fade must be ignored
  expect(endedSpy).not.toHaveBeenCalled();
  expect(playerApi.state).toBe("paused");
});

it("emits exact live currentTime when pausing VOD playback so the scrubber never steps backwards", async () => {
  const ep = {
    id: "ep-pause-sync", feedId: "f1", title: "Short Rec", description: "", url: "https://example.test/short.m4a",
    positionMs: 0, durationMs: 12_870, completed: false, sourceOrder: 0,
    feedTitle: "Recordings", feedAuthor: "", feedImage: "", saved: false, queued: false, inInbox: false, offlineAvailable: true,
  };
  const times: number[] = [];
  playerApi.onTime = (t) => times.push(t.currentTime);
  playerApi.playVod({ sessionId: 5, episode: ep, candidates: ["https://example.test/short.m4a"], rate: 1, startMs: 0, skipIntroSec: 0, skipOutroSec: 0, completionSec: 0 });
  audio.duration = 12.87;
  audio.readyState = 4;
  audio.dispatch("loadedmetadata");
  audio.dispatch("playing");
  audio.currentTime = 4.0;
  audio.dispatch("timeupdate");

  // Defer rAF to simulate real pause fade-out advancing audio.currentTime from 4.21 to 4.29.
  const origRaf = globalThis.requestAnimationFrame;
  (globalThis as Record<string, unknown>).requestAnimationFrame = () => 0;
  try {
    audio.currentTime = 4.21;
    times.length = 0;
    playerApi.toggle();
    expect(times.at(-1)).toBe(4.21);

    audio.currentTime = 4.29;
    await vi.advanceTimersByTimeAsync(150);
    expect(times.at(-1)).toBe(4.29);
    expect(playerApi.currentTimeSec()).toBe(4.29);
  } finally {
    globalThis.requestAnimationFrame = origRaf;
  }
});

it("attributes source teardown to outgoing session when switching radio stations", () => {
  const onSource = vi.fn();
  playerApi.onSource = onSource;
  playerApi.play({ ...info(["https://a/1"]), sessionId: 10 });
  audio.dispatch("playing");
  onSource.mockClear();
  playerApi.play({ ...info(["https://b/1"]), sessionId: 20 });
  // Teardown (-1) must be attributed to outgoing session 10, never incoming session 20.
  expect(onSource.mock.calls.some((c) => c[0] === 10 && c[2] === -1)).toBe(true);
  expect(onSource.mock.calls.some((c) => c[0] === 20 && c[2] === -1)).toBe(false);
});

describe("playback fallback", () => {
  const original = "https://pod.example/episode.mp3?secret=value";
  const relayUrl = "http://127.0.0.1:1234/token/encoded/media";
  const media = { kind: "media", relayUrl };
  const vod = {
    sessionId: 42, candidates: [original], startMs: 30000, rate: 1.5,
    skipIntroSec: 0, skipOutroSec: 0, completionSec: 0,
    episode: {
      id: "ep", feedId: "feed", title: "Episode", description: "", url: original,
      positionMs: 30000, durationMs: 600000, completed: false, sourceOrder: 0,
      feedTitle: "Show", feedAuthor: "", feedImage: "", saved: false, queued: false, inInbox: false, offlineAvailable: false,
    },
  };

  function fail(code = 4) {
    audio.currentSrc = audio.src;
    audio.error = { code, message: "private data" };
    audio.dispatch("error");
    audio.error = null;
  }

  it("keeps pending VOD seeks, rate and relay across retries without charging the switch", async () => {
    probe.mockResolvedValue(media);
    playerApi.playVod(vod);
    audio.currentTime = 1;
    fail();
    fail();
    audio.readyState = 1;
    playerApi.seek(75);
    audio.currentTime = 0;
    audio.dispatch("timeupdate");
    await vi.advanceTimersByTimeAsync(0);
    expect(probe).toHaveBeenCalledExactlyOnceWith(42, 0, expect.anything());
    expect(audio.src).toMatch(/^http:\/\/127\.0\.0\.1:1234\/play\/42\/\d+\/token\/encoded\/media$/);
    expect(playerApi.currentTimeSec()).toBe(75);
    audio.readyState = 1;
    audio.dispatch("loadedmetadata");
    expect(audio.currentTime).toBe(75);
    expect(audio.playbackRate).toBe(1.5);
    for (let i = 0; i < 3; i++) {
      expect(audio.src).toContain("/play/42/");
      fail();
      await vi.advanceTimersByTimeAsync(8000);
    }
    expect(diagnostic).toHaveBeenCalledTimes(3);
    expect(probe).toHaveBeenCalledOnce();
    expect(audio.playCalls).toBe(4);
    expect(snapshots.at(-1)?.error).toBe("radio:errorUnsupported");
  });

  it.each([
    [4, "radio:errorUnsupported"],
    [2, "radio:errorNetwork"],
    [3, "radio:errorDecode"],
  ] as const)("drops a previous relay 503 when the next loads fail with native code %i", async (code, message) => {
    diagnostic.mockResolvedValueOnce({ kind: "http-error", status: 503 });
    playerApi.playVod({ ...vod, candidates: [relayUrl] });
    fail();
    await vi.advanceTimersByTimeAsync(1000);
    fail(code);
    await vi.advanceTimersByTimeAsync(3000);
    fail(code);
    await vi.advanceTimersByTimeAsync(0);
    expect(audio.playCalls).toBe(3);
    expect(probe).not.toHaveBeenCalled();
    expect(snapshots.at(-1)?.error).toBe(message);
  });

  it.each([401, 403, 404, 410])("skips a rejected candidate immediately on %i", async (status) => {
    probe.mockResolvedValue({ kind: "http-error", status });
    playerApi.play(info([original, "https://second/"]));
    fail();
    await vi.advanceTimersByTimeAsync(1);
    expect(audio.src).toBe("https://second/");
    fail();
    await vi.advanceTimersByTimeAsync(1);
    expect(audio.playCalls).toBe(2);
    expect(snapshots.at(-1)?.error).toBe(`radio:errorHttp: ${status}`);
  });

  it.each([
    [{ kind: "http-error", status: 503 }, "radio:errorHttp: 503"],
    [{ kind: "non-media" }, "radio:errorNonMedia"],
    [{ kind: "network-error" }, "radio:errorNetwork"],
  ] as const)("keeps %o across later code 4 events", async (result, message) => {
    probe.mockResolvedValue(result);
    playerApi.playVod(vod);
    for (let i = 0; i < 3; i++) {
      fail();
      await vi.advanceTimersByTimeAsync(8000);
    }
    expect(probe).toHaveBeenCalledOnce();
    expect(snapshots.at(-1)?.error).toBe(message);
  });

  it("reports repeated non-media responses from three distinct relay loads", async () => {
    diagnostic.mockResolvedValue({ kind: "non-media" });
    playerApi.playVod({ ...vod, candidates: [relayUrl] });
    for (const delay of [1000, 3000, 0]) {
      fail();
      await vi.advanceTimersByTimeAsync(delay);
    }
    expect(new Set(diagnostic.mock.calls.map(([, , load]) => load)).size).toBe(3);
    expect(snapshots.at(-1)?.error).toBe("radio:errorNonMedia");
  });

  it("reports the actual Range refusal after a successful audio probe and redacts both URLs", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    try {
      probe.mockResolvedValue(media);
      diagnostic.mockResolvedValue({ kind: "http-error", status: 403 });
      playerApi.playVod(vod);
      fail(2);
      await vi.advanceTimersByTimeAsync(0);
      const load = Number(new URL(audio.src).pathname.split("/")[3]);
      fail();
      await vi.advanceTimersByTimeAsync(0);
      expect(diagnostic).toHaveBeenCalledExactlyOnceWith(42, 0, load);
      expect(snapshots.at(-1)?.error).toBe("radio:errorHttp: 403");
      expect(JSON.stringify(warn.mock.calls)).not.toMatch(/secret|token|encoded|private data/);
    } finally {
      warn.mockRestore();
    }
  });

  it("never probes a local file or an already relayed VOD", async () => {
    const local = "http://127.0.0.1:9876/local/token/dir/file/mime";
    playerApi.playVod({ ...vod, candidates: [local, relayUrl], offline: true });
    for (let i = 0; i < 3; i++) {
      expect(audio.src).toBe(local);
      fail();
      await vi.advanceTimersByTimeAsync(8000);
    }
    expect(diagnostic).not.toHaveBeenCalled();
    expect(audio.src).toContain("/play/42/");
    diagnostic.mockResolvedValue({ kind: "hls" });
    fail();
    await vi.advanceTimersByTimeAsync(0);
    expect(diagnostic).toHaveBeenCalledWith(42, 1, expect.any(Number));
    expect(probe).not.toHaveBeenCalled();
    const { attachHls } = await import("./hls");
    expect(attachHls).toHaveBeenCalledWith(audio, original, expect.any(Function), { vod: true });
  });

  it("keeps live playback on the relay after a NotSupportedError without a media event", async () => {
    probe.mockResolvedValue(media);
    audio.play = vi.fn().mockRejectedValueOnce(new DOMException("unsupported", "NotSupportedError")).mockResolvedValue(undefined);
    playerApi.play(info([original]));
    await vi.advanceTimersByTimeAsync(0);
    expect(audio.src).toContain("/play/1/");
    audio.dispatch("playing");
    fail(2);
    await vi.advanceTimersByTimeAsync(1000);
    expect(audio.src).toContain("/play/1/");
    expect(probe).toHaveBeenCalledOnce();
    expect(diagnostic).not.toHaveBeenCalled();
  });

  it("does not probe ordinary disconnects, including failed reconnects", async () => {
    playerApi.play(info([original]));
    audio.dispatch("playing");
    fail(2);
    await vi.advanceTimersByTimeAsync(1000);
    fail(2);
    expect(probe).not.toHaveBeenCalled();
  });

  it.each(["pause", "switch", "arm", "armVod", "recover"])("discards a late result after %s", async (action) => {
    let resolve!: (value: PlaybackFallback) => void;
    probe.mockImplementation(() => new Promise((done) => { resolve = done; }));
    playerApi.playVod(vod);
    audio.dispatch("playing");
    fail();
    if (action === "pause") playerApi.toggle();
    if (action === "switch") playerApi.play(info(["https://new/"]));
    if (action === "arm") playerApi.arm(info([]).station, [original]);
    if (action === "armVod") playerApi.armVod(vod);
    if (action === "recover") playerApi.recover();
    expect(probe.mock.calls[0]![2].aborted).toBe(true);
    resolve(media);
    await vi.advanceTimersByTimeAsync(1100);
    expect(audio.src).not.toContain("127.0.0.1");
    if (action === "pause") expect(playerApi.state).toBe("paused");
    if (action === "switch") expect(audio.src).toBe("https://new/");
    if (action.startsWith("arm")) expect(playerApi.state).toBe("ready");
  });

  it("drops learned routes on arm, armVod and a new play of the same source", async () => {
    probe.mockResolvedValue(media);
    for (const action of ["arm", "armVod", "play", "stop"]) {
      playerApi.playVod(vod);
      fail();
      await vi.advanceTimersByTimeAsync(0);
      expect(audio.src).toContain("/play/42/");
      if (action === "arm") playerApi.arm(info([]).station, [original]);
      if (action === "armVod") playerApi.armVod(vod);
      if (action === "stop") playerApi.stop();
      if (action.startsWith("arm")) playerApi.toggle();
      else playerApi.play(info([original]));
      expect(audio.src).toBe(original);
    }
  });
});

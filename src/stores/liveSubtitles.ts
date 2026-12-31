import { create } from "zustand";
import {
  events, Service,
  type LiveSubtitleCuesEvent, type LiveSubtitleSnapshot, type LiveSubtitleState,
  type LiveSubtitleTranslationEvent, type PodcastTranscriptCue,
} from "../mygo";
import { computeCueKey } from "../utils/subtitles";
import { computeBoundedLiveClock, LIVE_MAX_EXTRAPOLATE_MS, type HighlightClockReading, type LiveClockAnchor } from "../utils/wordHighlight";
import { usePlaybackTime } from "./playbackTime";

const MAX_LIVE_TRANSLATIONS = 1200;
let trackedCuesRef: PodcastTranscriptCue[] | null = null;
let trackedCueKeySet = new Set<string>();
let trackedTranslationsRef: Record<string, string> | null = null;
let trackedTranslationCount = 0;
let listenersBound = false;
let asrToggleOpSeq = 0;

const nowMs = () => (typeof performance !== "undefined" ? performance.now() : Date.now());

function getCueKeySet(cues: PodcastTranscriptCue[]): Set<string> {
  if (cues === trackedCuesRef) return trackedCueKeySet;
  const next = new Set<string>();
  for (let i = 0; i < cues.length; i++) next.add(computeCueKey(cues[i]!));
  trackedCuesRef = cues;
  return (trackedCueKeySet = next);
}

function getTranslationCount(tr: Record<string, string>): number {
  if (tr === trackedTranslationsRef) return trackedTranslationCount;
  let count = 0;
  for (const _ in tr) count++;
  trackedTranslationsRef = tr;
  return (trackedTranslationCount = count);
}

const setTrackedTranslations = (tr: Record<string, string>, count: number) => {
  trackedTranslationsRef = tr;
  trackedTranslationCount = count;
};

function pruneTranslationsToCues(tr: Record<string, string>, cues: PodcastTranscriptCue[], keepSet?: Set<string>) {
  const prevCount = getTranslationCount(tr);
  if (prevCount === 0) return { map: tr, count: 0 };
  if (cues.length === 0) { const empty: Record<string, string> = {}; setTrackedTranslations(empty, 0); return { map: empty, count: 0 }; }
  const keep = keepSet ?? getCueKeySet(cues);
  let changed = false, nextCount = 0;
  const next: Record<string, string> = {};
  for (const k in tr) {
    if (keep.has(k)) { next[k] = tr[k]!; nextCount++; } else changed = true;
  }
  if (!changed) return { map: tr, count: prevCount };
  setTrackedTranslations(next, nextCount);
  return { map: next, count: nextCount };
}

export const EMPTY_LIVE_STATE: LiveSubtitleState = {
  revision: 0, sessionId: 0, stationUuid: "", stationName: "", active: false, asrEnabled: false, timeshiftEnabled: false, state: "idle",
  bufferedMs: 0, targetDelayMs: 8000, oldestMs: 0, writtenMs: 0, positionMs: 0, lagMs: 0, overflowCount: 0, asrStatus: "idle",
};
export const isLiveAsrActive = (st: LiveSubtitleState): boolean => st.active && (st.asrEnabled ?? true);
export const isLiveTimeshiftActive = (st: LiveSubtitleState): boolean => st.active && (st.timeshiftEnabled ?? true);
const EMPTY_CLOCK_ANCHOR: LiveClockAnchor = { positionMs: 0, receivedAtMs: 0, playing: false, stalled: false };
const EMPTY_LIVE_MEDIA = { cues: [] as PodcastTranscriptCue[], translations: {} as Record<string, string>, translationPackId: "", lastOverflowSeen: 0, overflowNoticeAt: 0 };

interface LiveSubtitlesStore {
  state: LiveSubtitleState;
  clockAnchor: LiveClockAnchor;
  timelineEpoch: number;
  expectedSessionId: number;
  blockedSessionId: number;
  cues: PodcastTranscriptCue[];
  cuesVersion: number;
  translations: Record<string, string>;
  translationPackId: string;
  lastOverflowSeen: number;
  overflowNoticeAt: number;
  initialized: boolean;
  init: () => void;
  startForSession: (sessionId: number) => Promise<void>;
  startTimeshiftForSession: (sessionId: number) => Promise<void>;
  setASREnabled: (enabled: boolean) => Promise<void>;
  stop: (targetSessionId?: number) => Promise<void>;
  clearLocal: () => void;
  togglePause: () => Promise<void>;
  seekByMs: (deltaMs: number) => Promise<void>;
  seekToMs: (targetMs: number) => Promise<void>;
  jumpToLive: () => Promise<void>;
  setVolume: (volume: number, muted: boolean) => void;
  dismissOverflowNotice: () => void;
  applyStateEvent: (next: LiveSubtitleState) => void;
  applySnapshot: (snap: LiveSubtitleSnapshot, requireSessionId?: number) => void;
  applyCuesEvent: (ev: LiveSubtitleCuesEvent) => void;
  applyTranslationEvent: (ev: LiveSubtitleTranslationEvent) => void;
}

function syncPlaybackClock(st: LiveSubtitleState) {
  if (!st.active) return;
  usePlaybackTime.getState().setSnapshot({
    currentTime: Math.max(0, st.positionMs / 1000), duration: 0,
    bufferedEnd: Math.max(0, (st.positionMs + st.lagMs) / 1000), playbackRate: 1, seeking: false,
  });
}

function shouldAcceptState(cur: LiveSubtitlesStore, next: LiveSubtitleState): boolean {
  if (next.active && next.sessionId > 0 && next.sessionId <= cur.blockedSessionId) return false;
  if (cur.expectedSessionId > 0 && next.sessionId !== cur.expectedSessionId) return false;
  if (next.sessionId === cur.state.sessionId && next.revision <= cur.state.revision) {
    if (!(cur.state.revision === 0 && next.revision === 0 && next.active !== cur.state.active)) return false;
  }
  return true;
}

function nextLiveClockAnchor(cur: LiveSubtitlesStore, next: LiveSubtitleState) {
  const now = nowMs(), prev = cur.state;
  const reset = !next.active || next.sessionId !== prev.sessionId || next.positionMs < prev.positionMs || next.overflowCount > prev.overflowCount;
  const timelineEpoch = reset ? cur.timelineEpoch + 1 : cur.timelineEpoch;
  if (!next.active || next.state !== "playing") {
    return { timelineEpoch, clockAnchor: { positionMs: Math.max(0, next.positionMs), receivedAtMs: now, playing: false, stalled: false } };
  }
  if (reset || prev.state !== "playing" || next.positionMs > prev.positionMs) {
    return { timelineEpoch, clockAnchor: { positionMs: Math.max(0, next.positionMs), receivedAtMs: now, playing: true, stalled: false } };
  }
  return {
    timelineEpoch,
    clockAnchor: { positionMs: Math.max(0, next.positionMs), receivedAtMs: cur.clockAnchor.receivedAtMs, playing: true, stalled: now - cur.clockAnchor.receivedAtMs >= LIVE_MAX_EXTRAPOLATE_MS },
  };
}

export const useLiveSubtitles = create<LiveSubtitlesStore>((set, get) => ({
  state: EMPTY_LIVE_STATE, clockAnchor: EMPTY_CLOCK_ANCHOR, timelineEpoch: 0,
  expectedSessionId: 0, blockedSessionId: 0, cuesVersion: 0, initialized: false, ...EMPTY_LIVE_MEDIA,

  applyStateEvent: (next) => {
    const cur = get();
    if (!shouldAcceptState(cur, next)) return;
    const overflowJumped = next.active && next.overflowCount > 0 && next.overflowCount > cur.lastOverflowSeen;
    set({
      state: next, ...nextLiveClockAnchor(cur, next),
      expectedSessionId: next.active ? next.sessionId : cur.expectedSessionId === next.sessionId ? 0 : cur.expectedSessionId,
      lastOverflowSeen: next.active ? Math.max(cur.lastOverflowSeen, next.overflowCount) : 0,
      overflowNoticeAt: overflowJumped ? Date.now() : next.active ? cur.overflowNoticeAt : 0,
      ...(next.active ? {} : { cues: [], translations: {}, translationPackId: "" }),
    });
    syncPlaybackClock(next);
  },

  applySnapshot: (snap, requireSessionId) => {
    const cur = get();
    if ((requireSessionId !== undefined && cur.expectedSessionId !== requireSessionId) || !shouldAcceptState(cur, snap.state)) return;
    set({
      state: snap.state, ...nextLiveClockAnchor(cur, snap.state),
      expectedSessionId: snap.state.active ? snap.state.sessionId : 0,
      cues: snap.cues ?? [], cuesVersion: cur.cuesVersion + 1,
      translations: snap.translations ?? {}, translationPackId: snap.translationPackId ?? "",
      lastOverflowSeen: snap.state.overflowCount ?? 0, overflowNoticeAt: 0,
    });
    syncPlaybackClock(snap.state);
  },

  applyCuesEvent: (ev) => {
    const cur = get();
    if (!cur.state.active || ev.sessionId <= 0 || ev.sessionId !== cur.state.sessionId) return;
    if (ev.reset) {
      const nextCues = ev.cues ?? [], nextKeep = new Set<string>();
      for (let i = 0; i < nextCues.length; i++) nextKeep.add(computeCueKey(nextCues[i]!));
      trackedCuesRef = nextCues; trackedCueKeySet = nextKeep;
      set({
        cues: nextCues, cuesVersion: cur.cuesVersion + 1,
        timelineEpoch: nextCues.length === 0 ? cur.timelineEpoch + 1 : cur.timelineEpoch,
        translations: pruneTranslationsToCues(cur.translations, nextCues, nextKeep).map,
      });
      return;
    }
    if (!ev.cues?.length) return;
    const keySet = getCueKeySet(cur.cues);
    for (let i = 0; i < ev.cues.length; i++) keySet.add(computeCueKey(ev.cues[i]!));
    const nextCues = [...cur.cues, ...ev.cues];
    trackedCuesRef = nextCues; trackedCueKeySet = keySet;
    set({ cues: nextCues, cuesVersion: cur.cuesVersion + 1 });
  },

  applyTranslationEvent: (ev) => {
    const cur = get();
    if (!cur.state.active || ev.sessionId <= 0 || ev.sessionId !== cur.state.sessionId) return;
    if (ev.reset) {
      const base = ev.entries ?? {};
      const nextTranslations = cur.cues.length > 0 ? pruneTranslationsToCues(base, cur.cues).map : base;
      setTrackedTranslations(nextTranslations, Object.keys(nextTranslations).length);
      set({ translations: nextTranslations, translationPackId: ev.packId ?? "" });
      return;
    }
    if (!ev.entries) return;
    const validKeys = getCueKeySet(cur.cues);
    let count = getTranslationCount(cur.translations), added = false, merged = cur.translations;
    for (const k in ev.entries) {
      if (validKeys.size > 0 && !validKeys.has(k)) continue;
      if (merged === cur.translations) merged = { ...cur.translations };
      if (!(k in merged)) count++;
      merged[k] = ev.entries[k]!;
      added = true;
    }
    if (!added) return;
    if (count > MAX_LIVE_TRANSLATIONS) {
      merged = pruneTranslationsToCues(merged, cur.cues, validKeys).map;
    } else setTrackedTranslations(merged, count);
    set({ translations: merged, translationPackId: ev.packId || cur.translationPackId });
  },

  init: () => {
    if (listenersBound) return;
    listenersBound = true;
    events.liveSubtitleState?.on?.((next) => get().applyStateEvent(next));
    events.liveSubtitleCues?.on?.((ev) => get().applyCuesEvent(ev));
    events.liveSubtitleTranslation?.on?.((ev) => get().applyTranslationEvent(ev));
    set({ initialized: true });
    void Service.getLiveSubtitleSnapshot?.().then((snap) => {
      if (snap && get().expectedSessionId === 0 && get().blockedSessionId === 0) get().applySnapshot(snap);
    }).catch(() => {});
  },

  startForSession: async (sessionId) => {
    get().init();
    set((cur) => ({
      expectedSessionId: sessionId,
      blockedSessionId: cur.blockedSessionId >= sessionId ? 0 : cur.blockedSessionId,
      state: { ...EMPTY_LIVE_STATE, revision: 0, sessionId, active: true, asrEnabled: true, timeshiftEnabled: true, state: "connecting", asrStatus: "loading" },
      cuesVersion: cur.cuesVersion + 1, ...EMPTY_LIVE_MEDIA,
    }));
    try {
      get().applySnapshot(await Service.startLiveSubtitlePlayback(sessionId), sessionId);
    } catch (e) {
      const cur = get();
      if (cur.expectedSessionId === sessionId && cur.state.sessionId === sessionId && cur.state.revision === 0) {
        set({
          expectedSessionId: 0, blockedSessionId: Math.max(cur.blockedSessionId, sessionId),
          state: { ...EMPTY_LIVE_STATE, revision: 1, sessionId, active: false, state: "failed", error: String(e) },
        });
      }
      throw e;
    }
  },

  startTimeshiftForSession: async (sessionId) => {
    get().init();
    set((cur) => ({
      expectedSessionId: sessionId,
      blockedSessionId: cur.blockedSessionId >= sessionId ? 0 : cur.blockedSessionId,
      state: { ...EMPTY_LIVE_STATE, revision: 0, sessionId, active: true, asrEnabled: false, timeshiftEnabled: true, targetDelayMs: 2000, state: "connecting", asrStatus: "idle" },
      cuesVersion: cur.cuesVersion + 1, ...EMPTY_LIVE_MEDIA,
    }));
    try {
      get().applySnapshot(await Service.startLiveTimeshiftPlayback(sessionId), sessionId);
    } catch (e) {
      const cur = get();
      if (cur.expectedSessionId === sessionId && cur.state.sessionId === sessionId && cur.state.revision === 0) {
        set({
          expectedSessionId: 0, blockedSessionId: Math.max(cur.blockedSessionId, sessionId),
          state: { ...EMPTY_LIVE_STATE, revision: 1, sessionId, active: false, state: "failed", error: String(e) },
        });
      }
      throw e;
    }
  },

  setASREnabled: async (enabled) => {
    const sid = get().state.sessionId || get().expectedSessionId;
    if (sid <= 0) return;
    const opSeq = ++asrToggleOpSeq;
    const st = await Service.setLiveASREnabled(sid, enabled);
    const cur = get();
    if (opSeq !== asrToggleOpSeq) return;
    const activeSid = cur.state.sessionId || cur.expectedSessionId;
    if (activeSid > 0 && activeSid !== sid) return;
    if (!enabled && !st.asrEnabled) set({ cues: [], translations: {}, translationPackId: "" });
    get().applyStateEvent(st);
  },

  clearLocal: () => set((cur) => ({
    expectedSessionId: 0, blockedSessionId: Math.max(cur.blockedSessionId, cur.state.sessionId, cur.expectedSessionId),
    clockAnchor: EMPTY_CLOCK_ANCHOR, timelineEpoch: cur.timelineEpoch + 1,
    state: { ...EMPTY_LIVE_STATE, revision: cur.state.revision + 1, sessionId: cur.state.sessionId },
    cuesVersion: cur.cuesVersion + 1, ...EMPTY_LIVE_MEDIA,
  })),

  stop: async (targetSessionId) => {
    const cur = get(), sessionToStop = targetSessionId ?? (cur.state.sessionId || cur.expectedSessionId);
    get().clearLocal();
    if (sessionToStop > 0) await Service.stopLiveSubtitlePlayback?.(sessionToStop)?.catch(() => {});
  },

  togglePause: async () => get().applyStateEvent(await Service.toggleLiveSubtitlePause(get().state.sessionId || get().expectedSessionId)),
  seekByMs: async (deltaMs) => {
    const st = await Service.seekLivePlaybackByMs(get().state.sessionId || get().expectedSessionId, deltaMs);
    get().applyStateEvent(st);
  },
  seekToMs: async (targetMs) => {
    const st = await Service.seekLivePlaybackToMs(get().state.sessionId || get().expectedSessionId, targetMs);
    get().applyStateEvent(st);
  },
  jumpToLive: async () => {
    const st = await Service.jumpLiveSubtitleToLive(get().state.sessionId || get().expectedSessionId);
    set({ overflowNoticeAt: 0 });
    get().applyStateEvent(st);
  },
  setVolume: (volume, muted) => { void Service.setLiveSubtitleVolume?.(volume, muted)?.catch(() => {}); },
  dismissOverflowNotice: () => set({ overflowNoticeAt: 0 }),
}));

export function readLiveClock(): HighlightClockReading { return computeBoundedLiveClock(useLiveSubtitles.getState().clockAnchor, nowMs()); }
export function readLivePositionMs(): number { return readLiveClock().positionMs; }

import { create } from "zustand";
import {
  Service,
  events,
  type LiveSubtitleCuesEvent,
  type LiveSubtitleSnapshot,
  type LiveSubtitleState,
  type LiveSubtitleTranslationEvent,
  type PodcastTranscriptCue,
} from "../mygo";
import { computeCueKey } from "../utils/subtitles";
import {
  computeBoundedLiveClock,
  LIVE_MAX_EXTRAPOLATE_MS,
  type HighlightClockReading,
  type LiveClockAnchor,
} from "../utils/wordHighlight";
import { usePlaybackTime } from "./playbackTime";

const MAX_LIVE_TRANSLATIONS = 1200;

// Persistent incremental caches keyed by current store array/object identity.
// Falls back cleanly to a one-time sync if external code (e.g. tests) mutates
// cues or translations directly via setState.
let trackedCuesRef: PodcastTranscriptCue[] | null = null;
let trackedCueKeySet = new Set<string>();
let trackedTranslationsRef: Record<string, string> | null = null;
let trackedTranslationCount = 0;

function getCueKeySet(cues: PodcastTranscriptCue[]): Set<string> {
  if (cues === trackedCuesRef) return trackedCueKeySet;
  const next = new Set<string>();
  for (let i = 0; i < cues.length; i++) {
    next.add(computeCueKey(cues[i]!));
  }
  trackedCuesRef = cues;
  trackedCueKeySet = next;
  return next;
}

function getTranslationCount(translations: Record<string, string>): number {
  if (translations === trackedTranslationsRef) return trackedTranslationCount;
  let count = 0;
  for (const _ in translations) count++;
  trackedTranslationsRef = translations;
  trackedTranslationCount = count;
  return count;
}

function setTrackedTranslations(translations: Record<string, string>, count: number) {
  trackedTranslationsRef = translations;
  trackedTranslationCount = count;
}

function pruneTranslationsToCues(
  translations: Record<string, string>,
  cues: PodcastTranscriptCue[],
  keepSet?: Set<string>,
): { map: Record<string, string>; count: number } {
  const prevCount = getTranslationCount(translations);
  if (prevCount === 0) return { map: translations, count: 0 };
  if (cues.length === 0) {
    const empty: Record<string, string> = {};
    setTrackedTranslations(empty, 0);
    return { map: empty, count: 0 };
  }
  const keep = keepSet ?? getCueKeySet(cues);
  let changed = false;
  let nextCount = 0;
  const next: Record<string, string> = {};
  for (const k in translations) {
    if (keep.has(k)) {
      next[k] = translations[k]!;
      nextCount++;
    } else {
      changed = true;
    }
  }
  if (!changed) return { map: translations, count: prevCount };
  setTrackedTranslations(next, nextCount);
  return { map: next, count: nextCount };
}

export const EMPTY_LIVE_STATE: LiveSubtitleState = {
  revision: 0,
  sessionId: 0,
  stationUuid: "",
  stationName: "",
  active: false,
  state: "idle",
  bufferedMs: 0,
  targetDelayMs: 8000,
  positionMs: 0,
  lagMs: 0,
  overflowCount: 0,
  asrStatus: "idle",
};

interface LiveSubtitlesStore {
  state: LiveSubtitleState;
  clockAnchor: LiveClockAnchor;
  timelineEpoch: number;
  expectedSessionId: number;
  // Sessions <= blockedSessionId were explicitly stopped locally and must
  // never resurrect via late active events arriving after stop().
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
  stop: (targetSessionId?: number) => Promise<void>;
  clearLocal: () => void;
  togglePause: () => Promise<void>;
  jumpToLive: () => Promise<void>;
  setVolume: (volume: number, muted: boolean) => void;
  dismissOverflowNotice: () => void;
  // Unified admission & version-guarded reducers (exported for deterministic tests).
  applyStateEvent: (next: LiveSubtitleState) => void;
  applySnapshot: (snap: LiveSubtitleSnapshot, requireSessionId?: number) => void;
  applyCuesEvent: (ev: LiveSubtitleCuesEvent) => void;
  applyTranslationEvent: (ev: LiveSubtitleTranslationEvent) => void;
}

function syncPlaybackClock(st: LiveSubtitleState) {
  if (!st.active) return;
  usePlaybackTime.getState().setSnapshot({
    currentTime: Math.max(0, st.positionMs / 1000),
    duration: 0,
    bufferedEnd: Math.max(0, (st.positionMs + st.lagMs) / 1000),
    playbackRate: 1,
    seeking: false,
  });
}

function shouldAcceptState(cur: LiveSubtitlesStore, next: LiveSubtitleState): boolean {
  // Never let an explicitly stopped session resurrect via a late active event.
  if (next.active && next.sessionId > 0 && next.sessionId <= cur.blockedSessionId) {
    return false;
  }
  // When a specific session is expected, ignore events belonging to other sessions.
  if (cur.expectedSessionId > 0 && next.sessionId !== cur.expectedSessionId) {
    return false;
  }
  // Never regress to an older revision for the same session.
  if (next.sessionId === cur.state.sessionId && next.revision <= cur.state.revision) {
    // Allow same-revision update only when bootstrapping an empty revision=0 state.
    if (!(cur.state.revision === 0 && next.revision === 0 && next.active !== cur.state.active)) {
      return false;
    }
  }
  return true;
}

const EMPTY_CLOCK_ANCHOR: LiveClockAnchor = {
  positionMs: 0,
  receivedAtMs: 0,
  playing: false,
  stalled: false,
};

function nowMs(): number {
  return typeof performance !== "undefined" ? performance.now() : Date.now();
}

function nextLiveClockAnchor(
  cur: LiveSubtitlesStore,
  next: LiveSubtitleState,
): { clockAnchor: LiveClockAnchor; timelineEpoch: number } {
  const now = nowMs();
  const prev = cur.state;
  const resetTimeline =
    !next.active ||
    next.sessionId !== prev.sessionId ||
    next.positionMs < prev.positionMs ||
    next.overflowCount > prev.overflowCount;
  const timelineEpoch = resetTimeline ? cur.timelineEpoch + 1 : cur.timelineEpoch;

  if (!next.active || next.state !== "playing") {
    return {
      timelineEpoch,
      clockAnchor: {
        positionMs: Math.max(0, next.positionMs),
        receivedAtMs: now,
        playing: false,
        stalled: false,
      },
    };
  }

  const advanced =
    resetTimeline ||
    prev.state !== "playing" ||
    next.positionMs > prev.positionMs;
  if (advanced) {
    return {
      timelineEpoch,
      clockAnchor: {
        positionMs: Math.max(0, next.positionMs),
        receivedAtMs: now,
        playing: true,
        stalled: false,
      },
    };
  }

  // Position did not advance while playing: preserve prior receivedAtMs and
  // freeze extrapolation once LIVE_MAX_EXTRAPOLATE_MS has elapsed (underrun stall).
  const stalled = now - cur.clockAnchor.receivedAtMs >= LIVE_MAX_EXTRAPOLATE_MS;
  return {
    timelineEpoch,
    clockAnchor: {
      positionMs: Math.max(0, next.positionMs),
      receivedAtMs: cur.clockAnchor.receivedAtMs,
      playing: true,
      stalled,
    },
  };
}

let listenersBound = false;

export const useLiveSubtitles = create<LiveSubtitlesStore>((set, get) => ({
  state: EMPTY_LIVE_STATE,
  clockAnchor: EMPTY_CLOCK_ANCHOR,
  timelineEpoch: 0,
  expectedSessionId: 0,
  blockedSessionId: 0,
  cues: [],
  cuesVersion: 0,
  translations: {},
  translationPackId: "",
  lastOverflowSeen: 0,
  overflowNoticeAt: 0,
  initialized: false,

  applyStateEvent: (next: LiveSubtitleState) => {
    const cur = get();
    if (!shouldAcceptState(cur, next)) {
      return;
    }
    const overflowJumped =
      next.active && next.overflowCount > 0 && next.overflowCount > cur.lastOverflowSeen;
    const { clockAnchor, timelineEpoch } = nextLiveClockAnchor(cur, next);
    set({
      state: next,
      clockAnchor,
      timelineEpoch,
      expectedSessionId: next.active
        ? next.sessionId
        : cur.expectedSessionId === next.sessionId
          ? 0
          : cur.expectedSessionId,
      lastOverflowSeen: next.active ? Math.max(cur.lastOverflowSeen, next.overflowCount) : 0,
      overflowNoticeAt: overflowJumped ? Date.now() : next.active ? cur.overflowNoticeAt : 0,
      ...(next.active
        ? {}
        : {
            cues: [],
            translations: {},
            translationPackId: "",
          }),
    });
    syncPlaybackClock(next);
  },

  applySnapshot: (snap: LiveSubtitleSnapshot, requireSessionId?: number) => {
    const cur = get();
    if (requireSessionId !== undefined && cur.expectedSessionId !== requireSessionId) {
      return;
    }
    if (!shouldAcceptState(cur, snap.state)) {
      // Even when a newer event already advanced state (e.g. paused rev=6 arrived
      // before startForSession returned connecting rev=3), preserve the newer state
      // without letting the older snapshot regress it.
      return;
    }
    const { clockAnchor, timelineEpoch } = nextLiveClockAnchor(cur, snap.state);
    set({
      state: snap.state,
      clockAnchor,
      timelineEpoch,
      expectedSessionId: snap.state.active ? snap.state.sessionId : 0,
      cues: snap.cues ?? [],
      cuesVersion: cur.cuesVersion + 1,
      translations: snap.translations ?? {},
      translationPackId: snap.translationPackId ?? "",
      lastOverflowSeen: snap.state.overflowCount ?? 0,
      overflowNoticeAt: 0,
    });
    syncPlaybackClock(snap.state);
  },

  applyCuesEvent: (ev: LiveSubtitleCuesEvent) => {
    const cur = get();
    if (!cur.state.active || ev.sessionId <= 0 || ev.sessionId !== cur.state.sessionId) {
      return;
    }
    if (ev.reset) {
      const nextCues = ev.cues ?? [];
      const nextKeep = new Set<string>();
      for (let i = 0; i < nextCues.length; i++) {
        nextKeep.add(computeCueKey(nextCues[i]!));
      }
      trackedCuesRef = nextCues;
      trackedCueKeySet = nextKeep;
      const pruned = pruneTranslationsToCues(cur.translations, nextCues, nextKeep);
      set({
        cues: nextCues,
        cuesVersion: cur.cuesVersion + 1,
        timelineEpoch: nextCues.length === 0 ? cur.timelineEpoch + 1 : cur.timelineEpoch,
        translations: pruned.map,
      });
      return;
    }
    if (!ev.cues || ev.cues.length === 0) return;
    const keySet = getCueKeySet(cur.cues);
    for (let i = 0; i < ev.cues.length; i++) {
      keySet.add(computeCueKey(ev.cues[i]!));
    }
    const nextCues = [...cur.cues, ...ev.cues];
    trackedCuesRef = nextCues;
    trackedCueKeySet = keySet;
    set({
      cues: nextCues,
      cuesVersion: cur.cuesVersion + 1,
    });
  },

  applyTranslationEvent: (ev: LiveSubtitleTranslationEvent) => {
    const cur = get();
    if (!cur.state.active || ev.sessionId <= 0 || ev.sessionId !== cur.state.sessionId) {
      return;
    }
    if (ev.reset) {
      const base = ev.entries ?? {};
      const nextTranslations =
        cur.cues.length > 0 ? pruneTranslationsToCues(base, cur.cues).map : base;
      setTrackedTranslations(nextTranslations, Object.keys(nextTranslations).length);
      set({
        translations: nextTranslations,
        translationPackId: ev.packId ?? "",
      });
      return;
    }
    if (!ev.entries) return;
    let hasIncoming = false;
    for (const _ in ev.entries) {
      hasIncoming = true;
      break;
    }
    if (!hasIncoming) return;
    // Ignore late translations for cues already trimmed out of the active window
    // while keeping translations for all cues currently retained in memory.
    const validKeys = getCueKeySet(cur.cues);
    let count = getTranslationCount(cur.translations);
    let added = false;
    let merged: Record<string, string> = cur.translations;
    for (const k in ev.entries) {
      if (validKeys.size > 0 && !validKeys.has(k)) continue;
      const v = ev.entries[k]!;
      if (merged === cur.translations) {
        merged = { ...cur.translations };
      }
      if (!(k in merged)) count++;
      merged[k] = v;
      added = true;
    }
    if (!added) return;
    if (count > MAX_LIVE_TRANSLATIONS) {
      const pruned = pruneTranslationsToCues(merged, cur.cues, validKeys);
      merged = pruned.map;
      count = pruned.count;
    } else {
      setTrackedTranslations(merged, count);
    }
    set({
      translations: merged,
      translationPackId: ev.packId || cur.translationPackId,
    });
  },

  init: () => {
    if (listenersBound) return;
    listenersBound = true;

    events.liveSubtitleState?.on?.((next) => get().applyStateEvent(next));
    events.liveSubtitleCues?.on?.((ev) => get().applyCuesEvent(ev));
    events.liveSubtitleTranslation?.on?.((ev) => get().applyTranslationEvent(ev));

    set({ initialized: true });
    void Service.getLiveSubtitleSnapshot?.()
      .then((snap) => {
        if (!snap) return;
        const cur = get();
        // Normal cold-start recovery: accept snapshot only if nothing has
        // already claimed or blocked a session while the RPC was in flight.
        if (cur.expectedSessionId === 0 && cur.blockedSessionId === 0) {
          get().applySnapshot(snap);
        }
      })
      .catch(() => {});
  },

  startForSession: async (sessionId: number) => {
    get().init();
    set((cur) => ({
      expectedSessionId: sessionId,
      // New session strictly supersedes any prior stop block for older sessions.
      blockedSessionId: cur.blockedSessionId >= sessionId ? 0 : cur.blockedSessionId,
      state: {
        ...EMPTY_LIVE_STATE,
        revision: 0,
        sessionId,
        active: true,
        state: "connecting",
        asrStatus: "loading",
      },
      cues: [],
      cuesVersion: cur.cuesVersion + 1,
      translations: {},
      translationPackId: "",
      lastOverflowSeen: 0,
      overflowNoticeAt: 0,
    }));
    try {
      const snap = await Service.startLiveSubtitlePlayback(sessionId);
      get().applySnapshot(snap, sessionId);
    } catch (e) {
      // Roll back ONLY if this optimistic start still owns the store and no
      // newer session or real backend revision superseded it.
      const cur = get();
      if (
        cur.expectedSessionId === sessionId &&
        cur.state.sessionId === sessionId &&
        cur.state.revision === 0
      ) {
        set({
          expectedSessionId: 0,
          blockedSessionId: Math.max(cur.blockedSessionId, sessionId),
          state: {
            ...EMPTY_LIVE_STATE,
            revision: 1,
            sessionId,
            active: false,
            state: "failed",
            error: String(e),
          },
        });
      }
      throw e;
    }
  },

  clearLocal: () => {
    set((cur) => {
      const blocked = Math.max(cur.blockedSessionId, cur.state.sessionId, cur.expectedSessionId);
      return {
        expectedSessionId: 0,
        blockedSessionId: blocked,
        clockAnchor: EMPTY_CLOCK_ANCHOR,
        timelineEpoch: cur.timelineEpoch + 1,
        state: {
          ...EMPTY_LIVE_STATE,
          revision: cur.state.revision + 1,
          sessionId: cur.state.sessionId,
        },
        cues: [],
        cuesVersion: cur.cuesVersion + 1,
        translations: {},
        translationPackId: "",
        lastOverflowSeen: 0,
        overflowNoticeAt: 0,
      };
    });
  },

  stop: async (targetSessionId?: number) => {
    const cur = get();
    const sessionToStop = targetSessionId ?? (cur.state.sessionId || cur.expectedSessionId);
    get().clearLocal();
    if (sessionToStop > 0) {
      await Service.stopLiveSubtitlePlayback?.(sessionToStop)?.catch(() => {});
    }
  },

  togglePause: async () => {
    const cur = get();
    const sessionId = cur.state.sessionId || cur.expectedSessionId;
    const st = await Service.toggleLiveSubtitlePause(sessionId);
    get().applyStateEvent(st);
  },

  jumpToLive: async () => {
    const cur = get();
    const sessionId = cur.state.sessionId || cur.expectedSessionId;
    const st = await Service.jumpLiveSubtitleToLive(sessionId);
    set({ overflowNoticeAt: 0 });
    get().applyStateEvent(st);
  },

  setVolume: (volume: number, muted: boolean) => {
    void Service.setLiveSubtitleVolume?.(volume, muted)?.catch(() => {});
  },

  dismissOverflowNotice: () => set({ overflowNoticeAt: 0 }),
}));

/**
 * Returns the bounded live radio clock reading (positionMs + advancing flag),
 * freezing monotonically at base + min(450ms, elapsed) when stalled so main
 * window and desktop overlay stay aligned without rewinding or spinning timers.
 */
export function readLiveClock(): HighlightClockReading {
  return computeBoundedLiveClock(useLiveSubtitles.getState().clockAnchor, nowMs());
}

/**
 * Returns the bounded live radio playback position in ms.
 */
export function readLivePositionMs(): number {
  return readLiveClock().positionMs;
}

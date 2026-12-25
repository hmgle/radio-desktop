import { create } from "zustand";
import {
  Service,
  events,
  type LiveSubtitleCuesEvent,
  type LiveSubtitleState,
  type LiveSubtitleTranslationEvent,
  type PodcastTranscriptCue,
} from "../mygo";
import { usePlaybackTime } from "./playbackTime";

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
  expectedSessionId: number;
  cues: PodcastTranscriptCue[];
  cuesVersion: number;
  translations: Record<string, string>;
  translationPackId: string;
  lastOverflowSeen: number;
  overflowNoticeAt: number;
  initialized: boolean;
  init: () => void;
  startForSession: (sessionId: number) => Promise<void>;
  stop: () => Promise<void>;
  togglePause: () => Promise<void>;
  jumpToLive: () => Promise<void>;
  setVolume: (volume: number, muted: boolean) => void;
  dismissOverflowNotice: () => void;
  // Internal/testable event reducers with strict session & revision isolation.
  applyStateEvent: (next: LiveSubtitleState) => void;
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

let listenersBound = false;

export const useLiveSubtitles = create<LiveSubtitlesStore>((set, get) => ({
  state: EMPTY_LIVE_STATE,
  expectedSessionId: 0,
  cues: [],
  cuesVersion: 0,
  translations: {},
  translationPackId: "",
  lastOverflowSeen: 0,
  overflowNoticeAt: 0,
  initialized: false,

  applyStateEvent: (next: LiveSubtitleState) => {
    const cur = get();
    // Ignore stale events belonging to an older session when a newer session is expected.
    if (cur.expectedSessionId > 0 && next.sessionId !== cur.expectedSessionId) {
      return;
    }
    // Reject regressive revisions for the same session.
    if (next.sessionId === cur.state.sessionId && next.revision < cur.state.revision) {
      return;
    }
    const overflowJumped =
      next.active && next.overflowCount > 0 && next.overflowCount > cur.lastOverflowSeen;
    set({
      state: next,
      expectedSessionId: next.active ? next.sessionId : cur.expectedSessionId === next.sessionId ? 0 : cur.expectedSessionId,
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

  applyCuesEvent: (ev: LiveSubtitleCuesEvent) => {
    const cur = get();
    if (!cur.state.active || ev.sessionId <= 0 || ev.sessionId !== cur.state.sessionId) {
      return;
    }
    if (ev.reset) {
      set({
        cues: ev.cues ?? [],
        cuesVersion: cur.cuesVersion + 1,
      });
      return;
    }
    if (!ev.cues || ev.cues.length === 0) return;
    set({
      cues: [...cur.cues, ...ev.cues],
      cuesVersion: cur.cuesVersion + 1,
    });
  },

  applyTranslationEvent: (ev: LiveSubtitleTranslationEvent) => {
    const cur = get();
    if (!cur.state.active || ev.sessionId <= 0 || ev.sessionId !== cur.state.sessionId) {
      return;
    }
    if (ev.reset) {
      set({
        translations: ev.entries ?? {},
        translationPackId: ev.packId ?? "",
      });
      return;
    }
    if (!ev.entries || Object.keys(ev.entries).length === 0) return;
    set({
      translations: { ...cur.translations, ...ev.entries },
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
        if (cur.expectedSessionId > 0 && snap.state.sessionId !== cur.expectedSessionId) {
          return;
        }
        if (snap.state.revision >= cur.state.revision) {
          set({
            state: snap.state,
            expectedSessionId: snap.state.active ? snap.state.sessionId : 0,
            cues: snap.cues ?? [],
            cuesVersion: cur.cuesVersion + 1,
            translations: snap.translations ?? {},
            translationPackId: snap.translationPackId ?? "",
            lastOverflowSeen: snap.state.overflowCount ?? 0,
          });
          syncPlaybackClock(snap.state);
        }
      })
      .catch(() => {});
  },

  startForSession: async (sessionId: number) => {
    get().init();
    set((cur) => ({
      expectedSessionId: sessionId,
      state: {
        ...EMPTY_LIVE_STATE,
        revision: cur.state.revision,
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
    const snap = await Service.startLiveSubtitlePlayback(sessionId);
    // Drop late RPC response if a stop or newer session superseded this start.
    if (get().expectedSessionId !== sessionId) {
      return;
    }
    set((cur) => ({
      state: snap.state,
      expectedSessionId: snap.state.active ? snap.state.sessionId : 0,
      cues: snap.cues ?? [],
      cuesVersion: cur.cuesVersion + 1,
      translations: snap.translations ?? {},
      translationPackId: snap.translationPackId ?? "",
      lastOverflowSeen: snap.state.overflowCount ?? 0,
      overflowNoticeAt: 0,
    }));
    syncPlaybackClock(snap.state);
  },

  stop: async () => {
    set((cur) => ({
      expectedSessionId: 0,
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
    }));
    await Service.stopLiveSubtitlePlayback?.().catch(() => {});
  },

  togglePause: async () => {
    const st = await Service.toggleLiveSubtitlePause();
    get().applyStateEvent(st);
  },

  jumpToLive: async () => {
    const st = await Service.jumpLiveSubtitleToLive();
    set({ overflowNoticeAt: 0 });
    get().applyStateEvent(st);
  },

  setVolume: (volume: number, muted: boolean) => {
    void Service.setLiveSubtitleVolume?.(volume, muted)?.catch(() => {});
  },

  dismissOverflowNotice: () => set({ overflowNoticeAt: 0 }),
}));

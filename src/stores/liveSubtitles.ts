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
  cues: [],
  cuesVersion: 0,
  translations: {},
  translationPackId: "",
  lastOverflowSeen: 0,
  overflowNoticeAt: 0,
  initialized: false,

  init: () => {
    if (listenersBound) return;
    listenersBound = true;

    const applyState = (next: LiveSubtitleState) => {
      const cur = get();
      if (next.revision < cur.state.revision && next.sessionId === cur.state.sessionId) {
        return;
      }
      const overflowJumped =
        next.active && next.overflowCount > 0 && next.overflowCount > cur.lastOverflowSeen;
      set({
        state: next,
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
    };

    const applyCues = (ev: LiveSubtitleCuesEvent) => {
      const cur = get();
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
    };

    const applyTranslation = (ev: LiveSubtitleTranslationEvent) => {
      const cur = get();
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
    };

    events.liveSubtitleState?.on?.(applyState);
    events.liveSubtitleCues?.on?.(applyCues);
    events.liveSubtitleTranslation?.on?.(applyTranslation);

    set({ initialized: true });
    void Service.getLiveSubtitleSnapshot?.()
      .then((snap) => {
        if (!snap) return;
        const cur = get();
        if (snap.state.revision >= cur.state.revision) {
          set({
            state: snap.state,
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
    const snap = await Service.startLiveSubtitlePlayback(sessionId);
    set((cur) => ({
      state: snap.state,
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
    await Service.stopLiveSubtitlePlayback?.().catch(() => {});
    set((cur) => ({
      state: { ...EMPTY_LIVE_STATE, revision: cur.state.revision + 1 },
      cues: [],
      cuesVersion: cur.cuesVersion + 1,
      translations: {},
      translationPackId: "",
      lastOverflowSeen: 0,
      overflowNoticeAt: 0,
    }));
  },

  togglePause: async () => {
    const st = await Service.toggleLiveSubtitlePause();
    set({ state: st });
    syncPlaybackClock(st);
  },

  jumpToLive: async () => {
    const st = await Service.jumpLiveSubtitleToLive();
    set({ state: st, overflowNoticeAt: 0 });
    syncPlaybackClock(st);
  },

  setVolume: (volume: number, muted: boolean) => {
    void Service.setLiveSubtitleVolume?.(volume, muted)?.catch(() => {});
  },

  dismissOverflowNotice: () => set({ overflowNoticeAt: 0 }),
}));

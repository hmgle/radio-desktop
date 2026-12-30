import { create } from "zustand";
import type { PlaybackTimeSnapshot } from "../player";

interface PlaybackTimeState extends PlaybackTimeSnapshot {
  setSnapshot: (snap: PlaybackTimeSnapshot) => void;
  reset: () => void;
}

const initial: PlaybackTimeSnapshot = {
  currentTime: 0,
  duration: 0,
  bufferedEnd: 0,
  playbackRate: 1.0,
  seeking: false,
  buffering: false,
};

/**
 * Isolated high-frequency timeline store updated by RadioPlayer during VOD playback.
 * Keeps rapid timeupdate ticks from re-rendering unrelated station/podcast lists.
 */
export const usePlaybackTime = create<PlaybackTimeState>((set) => ({
  ...initial,
  setSnapshot: (snap) =>
    set((cur) =>
      cur.currentTime === snap.currentTime &&
      cur.duration === snap.duration &&
      cur.bufferedEnd === snap.bufferedEnd &&
      cur.playbackRate === snap.playbackRate &&
      cur.seeking === snap.seeking &&
      Boolean(cur.buffering) === Boolean(snap.buffering)
        ? cur
        : snap,
    ),
  reset: () => set(initial),
}));

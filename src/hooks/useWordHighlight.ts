import { useEffect, useState } from "react";
import { player } from "../player";
import { usePlaybackTime } from "../stores/playbackTime";
import type { HighlightClockReading } from "../utils/wordHighlight";

export { usePrefersReducedMotion } from "./useReducedMotion";

export function hasLiveVodClock(): boolean {
  return typeof player.liveVodTimeSec === "function" && player.liveVodTimeSec() !== null;
}

/**
 * Reads the most accurate available VOD playback position in milliseconds:
 * live <audio>.currentTime when attached to an active VOD stream, falling back
 * to the Zustand playbackTime snapshot when paused/unloaded or in unit tests.
 */
export function readVodPositionMs(): number {
  const liveSec = typeof player.liveVodTimeSec === "function" ? player.liveVodTimeSec() : null;
  if (liveSec !== null) {
    return liveSec * 1000;
  }
  return Math.max(0, usePlaybackTime.getState().currentTime * 1000);
}

/**
 * Returns the live VOD clock reading along with whether playback is actively
 * advancing (false while paused, seeking, buffering, or without live <audio>).
 */
export function readVodClock(playing: boolean): HighlightClockReading {
  const pt = usePlaybackTime.getState();
  const liveSec = typeof player.liveVodTimeSec === "function" ? player.liveVodTimeSec() : null;
  const positionMs = liveSec !== null ? liveSec * 1000 : Math.max(0, pt.currentTime * 1000);
  const advancing = playing && !pt.seeking && !pt.buffering && liveSec !== null;
  return { positionMs, advancing };
}

/**
 * Subscribes to playback clock discontinuities (seeks, rate changes, buffering,
 * pause/resume transitions, paused scrubs, or synthetic test time updates)
 * without re-rendering on steady 4Hz playing timeupdate ticks at 0.5x–3.0x speed.
 */
export function useVodClockRevision(active: boolean, playing: boolean): number {
  const [rev, setRev] = useState(0);

  // Re-evaluate cue and word position whenever playing toggles (e.g. seek + pause).
  useEffect(() => {
    if (!active) return;
    setRev((n) => n + 1);
  }, [active, playing]);

  useEffect(() => {
    if (!active) return;
    const init = usePlaybackTime.getState();
    let lastTime = init.currentTime;
    let lastWallMs = performance.now();
    let lastRate = init.playbackRate;
    let lastSeeking = init.seeking;
    let lastBuffering = Boolean(init.buffering);
    let lastHasLiveAudio = hasLiveVodClock();

    return usePlaybackTime.subscribe((snap) => {
      const nowWallMs = performance.now();
      const elapsedWallSec = Math.max(0, (nowWallMs - lastWallMs) / 1000);
      const rateChanged = snap.playbackRate !== lastRate;
      const seekingChanged = snap.seeking !== lastSeeking;
      const bufferingChanged = Boolean(snap.buffering) !== lastBuffering;
      const timeChanged = snap.currentTime !== lastTime;
      const hasLiveAudio = hasLiveVodClock();
      const liveAudioChanged = hasLiveAudio !== lastHasLiveAudio;
      // Compare actual media delta against expected wall-time advancement so
      // 1.5x–3.0x normal playback is never misclassified as a scrub.
      const deltaMedia = snap.currentTime - lastTime;
      const expectedMedia = playing && !lastSeeking && !lastBuffering ? elapsedWallSec * lastRate : 0;
      const jumped = timeChanged && Math.abs(deltaMedia - expectedMedia) > 0.35;

      lastTime = snap.currentTime;
      lastWallMs = nowWallMs;
      lastRate = snap.playbackRate;
      lastSeeking = snap.seeking;
      lastBuffering = Boolean(snap.buffering);
      lastHasLiveAudio = hasLiveAudio;

      if (
        rateChanged ||
        seekingChanged ||
        bufferingChanged ||
        liveAudioChanged ||
        (timeChanged && (!playing || !hasLiveAudio || jumped || snap.seeking || Boolean(snap.buffering)))
      ) {
        setRev((n) => n + 1);
      }
    });
  }, [active, playing]);

  return rev;
}

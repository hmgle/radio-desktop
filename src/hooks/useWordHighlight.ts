import { useEffect, useState } from "react";
import { player } from "../player";
import { usePlaybackTime } from "../stores/playbackTime";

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
 * Subscribes inside a single active caption component to detect VOD seeks,
 * rate changes, paused scrubs, or synthetic test time updates without causing
 * parent lists/bars to re-render on steady 4Hz playing timeupdate ticks.
 */
export function useVodClockRevision(active: boolean, playing: boolean): number {
  const [rev, setRev] = useState(0);

  useEffect(() => {
    if (!active) return;
    let lastTime = usePlaybackTime.getState().currentTime;
    let lastRate = usePlaybackTime.getState().playbackRate;
    let lastSeeking = usePlaybackTime.getState().seeking;

    return usePlaybackTime.subscribe((snap) => {
      const rateChanged = snap.playbackRate !== lastRate;
      const seekingChanged = snap.seeking !== lastSeeking;
      const timeChanged = snap.currentTime !== lastTime;
      const hasLiveAudio = typeof player.liveVodTimeSec === "function" && player.liveVodTimeSec() !== null;
      const jumped = Math.abs(snap.currentTime - lastTime) > 0.35;

      lastTime = snap.currentTime;
      lastRate = snap.playbackRate;
      lastSeeking = snap.seeking;

      if (rateChanged || seekingChanged || (timeChanged && (!playing || !hasLiveAudio || jumped))) {
        setRev((n) => n + 1);
      }
    });
  }, [active, playing]);

  return rev;
}

function readReducedMotion(): boolean {
  if (typeof window === "undefined" || typeof window.matchMedia !== "function") {
    return false;
  }
  return window.matchMedia("(prefers-reduced-motion: reduce)").matches;
}

/**
 * Reactively tracks the OS/browser prefers-reduced-motion preference.
 */
export function usePrefersReducedMotion(): boolean {
  const [reduced, setReduced] = useState(readReducedMotion);

  useEffect(() => {
    if (typeof window === "undefined" || typeof window.matchMedia !== "function") return;
    const mq = window.matchMedia("(prefers-reduced-motion: reduce)");
    const onChange = () => setReduced(mq.matches);
    onChange();
    if (typeof mq.addEventListener === "function") {
      mq.addEventListener("change", onChange);
      return () => mq.removeEventListener("change", onChange);
    }
    return undefined;
  }, []);

  return reduced;
}

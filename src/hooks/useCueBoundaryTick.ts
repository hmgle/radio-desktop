import { useEffect } from "react";
import type { PodcastTranscriptCue } from "../mygo";
import type { SubtitleIndex } from "../utils/subtitleCore";
import { nextSortedCueBoundaryDelayMs, type HighlightClockReading } from "../utils/wordHighlight";

export function sameCueSelection(a: number[], aAnchor: number, b: number[], bAnchor: number): boolean {
  if (aAnchor !== bAnchor || a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    if (a[i] !== b[i]) return false;
  }
  return true;
}

/**
 * Schedules a single timer at the exact next cue boundary while playback is
 * actively advancing. Zero dependencies on locales/mygo so overlay stays small.
 */
export function useCueBoundaryScheduler(opts: {
  enabled: boolean;
  cues: PodcastTranscriptCue[];
  index: SubtitleIndex;
  activeIndices: number[];
  anchorIndex: number;
  rate: number;
  readClock: () => HighlightClockReading;
  onBoundary: () => void;
  revision?: unknown;
  computeDelay?: (posMs: number, advancing: boolean) => number | null;
}): void {
  const { enabled, cues, index, activeIndices, anchorIndex, rate, readClock, onBoundary, revision, computeDelay } = opts;
  useEffect(() => {
    if (!enabled || cues.length === 0) return;
    const nowReading = readClock();
    const nowLookup = index.query(nowReading.positionMs);
    if (!sameCueSelection(nowLookup.activeIndices, nowLookup.anchorIndex, activeIndices, anchorIndex)) {
      const id = window.setTimeout(onBoundary, 0);
      return () => window.clearTimeout(id);
    }
    const delay = computeDelay
      ? computeDelay(nowReading.positionMs, nowReading.advancing)
      : nextSortedCueBoundaryDelayMs(cues, activeIndices, nowReading.positionMs, rate, nowReading.advancing);
    if (delay === null) return;
    const id = window.setTimeout(onBoundary, delay);
    return () => window.clearTimeout(id);
  }, [enabled, cues, index, activeIndices, anchorIndex, rate, readClock, onBoundary, revision, computeDelay]);
}

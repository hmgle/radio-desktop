import { useEffect, useLayoutEffect, useState, type RefObject } from "react";
import type { PodcastTranscriptCue } from "../../mygo";
import { usePrefersReducedMotion } from "../../hooks/useWordHighlight";
import {
  getValidatedWordUnits,
  nextWordBoundaryDelayMs,
  resolveActiveWordIndex,
} from "../../utils/wordHighlight";

export type TimedCaptionVariant = "bar" | "zen" | "overlay";

export interface TimedCaptionTextProps {
  cue: PodcastTranscriptCue;
  enabled: boolean;
  playing: boolean;
  rate: number;
  getPositionMs: () => number;
  /** Changes whenever an external seek, pause, rate change, or live clock update occurs. */
  clockRevision: number | string;
  variant: TimedCaptionVariant;
  /** Optional ref to the enclosing line-clamped paragraph for truncation fallback. */
  containerRef?: RefObject<HTMLElement | null>;
  /** Extra layout dependency (e.g. font size or viewport width) to re-check truncation. */
  layoutKey?: number | string;
}

const VARIANT_CLASSES: Record<TimedCaptionVariant, { read: string; active: string; unread: string }> = {
  bar: {
    read: "text-neutral-900 dark:text-neutral-100",
    active: "text-[var(--accent)]",
    unread: "text-neutral-400 dark:text-neutral-500",
  },
  zen: {
    read: "text-white/90",
    active: "text-white",
    unread: "text-white/45",
  },
  overlay: {
    read: "text-white/95",
    active: "text-white",
    unread: "text-white/50",
  },
};

/**
 * Renders a single active caption cue with cumulative word/character-level
 * highlighting driven by a single per-boundary setTimeout isolated to this
 * component (zero parent/list re-renders, zero layout shift, aria-live safe).
 * Automatically falls back to plain text when disabled, reduced motion is
 * active, timings are absent/invalid, or the enclosing container truncates text.
 */
export function TimedCaptionText({
  cue,
  enabled,
  playing,
  rate,
  getPositionMs,
  clockRevision,
  variant,
  containerRef,
  layoutKey,
}: TimedCaptionTextProps) {
  const reducedMotion = usePrefersReducedMotion();
  const units = enabled && !reducedMotion ? getValidatedWordUnits(cue) : null;
  const [truncated, setTruncated] = useState(false);
  const [tick, setTick] = useState(0);

  // Detect line-clamp truncation only when cue text or container layout changes.
  useLayoutEffect(() => {
    const el = containerRef?.current;
    if (!el || !units) {
      setTruncated(false);
      return;
    }
    const isClamped =
      (el.clientHeight > 0 && el.scrollHeight > el.clientHeight + 2) ||
      (el.clientWidth > 0 && el.scrollWidth > el.clientWidth + 2);
    setTruncated(isClamped);
  }, [containerRef, cue, units, layoutKey]);

  const activeUnits = units && !truncated ? units : null;
  const posMs = activeUnits ? getPositionMs() : 0;
  const activeIdx = activeUnits ? resolveActiveWordIndex(activeUnits, posMs) : -1;

  // Schedule a single timer for the exact next word boundary while playing.
  // Including `tick` guarantees rescheduling even if a timer fires 1-2ms early.
  useEffect(() => {
    if (!activeUnits || !playing) return;
    const delay = nextWordBoundaryDelayMs(activeUnits, getPositionMs(), rate, playing);
    if (delay === null) return;
    const id = window.setTimeout(() => setTick((n) => n + 1), delay);
    return () => window.clearTimeout(id);
  }, [activeUnits, playing, rate, activeIdx, clockRevision, tick, getPositionMs]);

  if (!activeUnits) {
    return <>{cue.text}</>;
  }

  const palette = VARIANT_CLASSES[variant];
  return (
    <>
      {activeUnits.map((unit, idx) => {
        const state = idx < activeIdx ? "read" : idx === activeIdx ? "active" : "unread";
        return (
          <span
            key={unit.startUtf16}
            data-word-state={state}
            className={palette[state]}
          >
            {cue.text.slice(unit.startUtf16, unit.endUtf16)}
          </span>
        );
      })}
    </>
  );
}

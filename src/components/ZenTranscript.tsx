import { memo, useCallback, useEffect, useEffectEvent, useLayoutEffect, useMemo, useReducer, useRef, useState } from "react";
import { readVodClock } from "../hooks/useWordHighlight";
import { messages as m } from "../locales";
import type { PodcastTranscriptCue } from "../mygo";
import {
  buildStableCueKeys,
  computeCueKey,
  resolveCueTranslationDisplay,
  type TranslationDisplayMode,
} from "../utils/subtitles";
import { canHighlightCueWords, type HighlightClockReading } from "../utils/wordHighlight";
import { VirtualHeightIndex } from "../utils/virtualHeightIndex";
import { TimedCaptionText } from "./podcast/TimedCaptionText";
import { formatTimeSec } from "./podcast/format";

function ZenVodTimedText({
  cue,
  playing,
  rate,
  clockRevision,
}: {
  cue: PodcastTranscriptCue;
  playing: boolean;
  rate: number;
  clockRevision: number | string;
}) {
  const readClock = useCallback(() => readVodClock(playing), [playing]);
  return (
    <TimedCaptionText
      cue={cue}
      enabled
      rate={rate}
      readClock={readClock}
      clockRevision={clockRevision}
      variant="zen"
    />
  );
}

interface ZenCueRowProps {
  cue: PodcastTranscriptCue;
  mainText: string;
  subText: string;
  isCurrent: boolean;
  isWordTimed: boolean;
  playing: boolean;
  playbackRate: number;
  readClock?: () => HighlightClockReading;
  clockRevision?: number | string;
  showTimestamps: boolean;
  fontSizePx: number;
  onSelect: (startMs: number) => void;
  rowRef: React.RefCallback<HTMLButtonElement>;
}

const ZenCueRow = memo(function ZenCueRow({
  cue,
  mainText,
  subText,
  isCurrent,
  isWordTimed,
  playing,
  playbackRate,
  readClock,
  clockRevision,
  showTimestamps,
  fontSizePx,
  onSelect,
  rowRef,
}: ZenCueRowProps) {
  const subFontPx = Math.max(13, Math.round(fontSizePx * 0.78));
  return (
    <button
      ref={rowRef}
      type="button"
      aria-current={isCurrent ? "true" : undefined}
      aria-live={isCurrent ? "polite" : undefined}
      onClick={() => onSelect(cue.startMs)}
      style={{ fontSize: `${fontSizePx}px` }}
      className={`block w-full rounded-2xl px-4 py-2 text-left leading-snug transition-colors duration-200 motion-reduce:transition-none ${
        isCurrent
          ? "bg-white/10 font-semibold text-white"
          : "text-white/45 hover:bg-white/5 hover:text-white/80"
      }`}
    >
      {showTimestamps && (
        <span className="mr-3 inline-block align-middle font-mono text-xs tabular-nums text-white/45">
          {formatTimeSec(cue.startMs / 1000)}
        </span>
      )}
      <span className="align-middle">
        {isWordTimed ? (
          readClock ? (
            <TimedCaptionText
              cue={cue}
              enabled
              rate={playbackRate}
              readClock={readClock}
              clockRevision={clockRevision ?? 0}
              variant="zen"
            />
          ) : (
            <ZenVodTimedText
              cue={cue}
              playing={playing}
              rate={playbackRate}
              clockRevision={clockRevision ?? 0}
            />
          )
        ) : (
          mainText
        )}
      </span>
      {subText && (
        <span
          data-testid="zen-cue-translation"
          style={{ fontSize: `${subFontPx}px` }}
          className={`mt-1 block font-normal leading-snug ${isCurrent ? "text-white/85" : "text-white/45"}`}
        >
          {subText}
        </span>
      )}
    </button>
  );
});

const GAP = 16; // space-y-4
const OVERSCAN = 12;

function estimateTextHeight(text: string, width: number, px: number, bold: boolean, firstLineIndent: number) {
  let advance = firstLineIndent;
  for (let i = 0; i < text.length; i++) {
    advance += px * (text.charCodeAt(i) >= 0x2e80 ? 1 : bold ? 0.58 : 0.53);
  }
  const lines = Math.max(1, Math.ceil(advance / Math.max(1, width - 32)));
  return lines * px * 1.375;
}

function estimateHeight(
  cue: PodcastTranscriptCue,
  mainText: string,
  subText: string,
  width: number,
  px: number,
  bold: boolean,
  timestamps: boolean,
) {
  const indent = timestamps ? formatTimeSec(cue.startMs / 1000).length * 7.2 + 12 : 0;
  let total = 16 + estimateTextHeight(mainText, width, px, bold, indent);
  if (subText) {
    const subPx = Math.max(13, Math.round(px * 0.78));
    total += 4 + estimateTextHeight(subText, width, subPx, false, 0);
  }
  return total;
}

interface ZenTranscriptProps {
  cues: PodcastTranscriptCue[];
  activeIndices: number[];
  anchorIndex: number;
  showTimestamps: boolean;
  basePx: number;
  fontStack: string;
  seekPodcast: (seconds: number) => void;
  translationMode?: TranslationDisplayMode;
  translationEntries?: Record<string, string>;
  wordHighlight?: boolean;
  playing?: boolean;
  playbackRate?: number;
  readClock?: () => HighlightClockReading;
  clockRevision?: number | string;
}

type ReadingAnchor = "end" | { key: string; index: number; offset: number; rowHeight: number };

export const ZenTranscript = memo(function ZenTranscript({
  cues,
  activeIndices,
  anchorIndex,
  showTimestamps,
  basePx,
  fontStack,
  seekPodcast,
  translationMode = "off",
  translationEntries,
  wordHighlight = false,
  playing = false,
  playbackRate = 1,
  readClock,
  clockRevision,
}: ZenTranscriptProps) {
  const listRef = useRef<HTMLDivElement>(null);
  const innerRef = useRef<HTMLDivElement>(null);
  const [viewport, setViewport] = useState({ width: 768, height: 480, padding: window.innerHeight * 0.24 });
  const { width, height, padding } = viewport;
  const [reading, setReading] = useState<ReadingAnchor | null>(null);
  const [, refresh] = useReducer((n) => n + 1, 0);
  const focus = activeIndices[0] ?? anchorIndex;
  const active = useMemo(() => new Set(activeIndices.length ? activeIndices : focus >= 0 ? [focus] : []),
    [activeIndices, focus]);
  const inactivePx = Math.max(15, Math.round(basePx * 0.68));
  const keys = useMemo(() => buildStableCueKeys(cues), [cues]);
  const indices = useMemo(() => new Map(keys.map((key, i) => [key, i])), [keys]);

  const translationEntriesRef = useRef(translationEntries);
  translationEntriesRef.current = translationEntries;
  const prevTranslationEntriesRef = useRef<Record<string, string> | undefined>(translationEntries);

  // Lazy cueKey -> cue indices lookup used only when translationMode !== "off"
  // so streaming translation batches patch ONLY the changed rows in O(k log N).
  const cueKeyToIndices = useMemo(() => {
    if (translationMode === "off") return null;
    const map = new Map<string, number[]>();
    for (let i = 0; i < cues.length; i++) {
      const ck = computeCueKey(cues[i]!);
      let arr = map.get(ck);
      if (!arr) {
        arr = [];
        map.set(ck, arr);
      }
      arr.push(i);
    }
    return map;
  }, [cues, translationMode]);

  // Keep normal-size measurements across streamed cue & translation updates.
  // Cue transitions and translation batches patch only affected rows, never rebuild.
  const layout = useMemo(() => ({
    measured: new Map<string, number>(),
    style: { fontFamily: fontStack, overflowAnchor: "none" } as const,
    estimate: (cue: PodcastTranscriptCue, bold: boolean) => {
      const display = resolveCueTranslationDisplay(
        cue.text,
        translationMode !== "off" ? translationEntriesRef.current?.[computeCueKey(cue)] : undefined,
        translationMode,
      );
      return estimateHeight(cue, display.main, display.sub, width, bold ? basePx : inactivePx, bold, showTimestamps);
    },
  }), [width, basePx, inactivePx, fontStack, showTimestamps, translationMode]);
  const prevModelStateRef = useRef<{
    layout: typeof layout;
    cues: PodcastTranscriptCue[];
    model: { table: VirtualHeightIndex; normal: (i: number) => number; highlights: Set<number> };
  } | null>(null);

  const model = useMemo(() => {
    const normal = (i: number) => layout.measured.get(keys[i]!) ?? layout.estimate(cues[i]!, false);
    const prev = prevModelStateRef.current;
    if (prev && prev.layout === layout && cues.length > prev.cues.length && prev.cues.length > 0) {
      let strictAppend = true;
      for (let i = 0; i < prev.cues.length; i++) {
        if (cues[i] !== prev.cues[i]) {
          strictAppend = false;
          break;
        }
      }
      if (strictAppend) {
        const addCount = cues.length - prev.cues.length;
        const extra = new Float64Array(addCount);
        for (let j = 0; j < addCount; j++) {
          extra[j] = normal(prev.cues.length + j);
        }
        prev.model.table.append(extra);
        const nextModel = { table: prev.model.table, normal, highlights: prev.model.highlights };
        prevModelStateRef.current = { layout, cues, model: nextModel };
        return nextModel;
      }
    }
    const table = new VirtualHeightIndex(cues.map((_, i) => normal(i)), GAP);
    const nextModel = { table, normal, highlights: new Set<number>() };
    prevModelStateRef.current = { layout, cues, model: nextModel };
    return nextModel;
  }, [cues, keys, layout]);
  const { table } = model;

  // Incrementally patch only rows whose translated text actually changed.
  const prevTableRef = useRef(table);
  if (prevTableRef.current !== table) {
    prevTableRef.current = table;
    prevTranslationEntriesRef.current = translationEntries;
  } else if (translationMode !== "off" && translationEntries !== prevTranslationEntriesRef.current) {
    const prevMap = prevTranslationEntriesRef.current;
    const nextMap = translationEntries;
    prevTranslationEntriesRef.current = nextMap;
    if (cueKeyToIndices) {
      const patchKey = (ck: string) => {
        const list = cueKeyToIndices.get(ck);
        if (!list) return;
        for (let j = 0; j < list.length; j++) {
          const i = list[j]!;
          layout.measured.delete(keys[i]!);
          const isBold = model.highlights.has(i);
          table.setHeight(i, layout.estimate(cues[i]!, isBold));
        }
      };
      if (nextMap) {
        for (const ck in nextMap) {
          if (nextMap[ck] !== prevMap?.[ck]) patchKey(ck);
        }
      }
      if (prevMap) {
        for (const ck in prevMap) {
          if (!nextMap || !(ck in nextMap)) patchKey(ck);
        }
      }
    }
  }
  const maxTop = Math.max(0, table.totalHeight() + padding * 2 - height);
  const clamp = (top: number) => Math.min(maxTop, Math.max(0, top));
  let top = 0;
  if (reading === "end") {
    top = maxTop;
  } else if (reading) {
    const i = indices.get(reading.key) ?? Math.min(reading.index, cues.length - 1);
    // Keep pixel offsets (including gaps) unless the row would scroll out
    // of view. Use the original fraction for both estimates and measurements.
    const rowHeight = table.heightOf(i);
    const offset = reading.offset >= rowHeight
      ? Math.min(rowHeight - 1, reading.offset / reading.rowHeight * rowHeight)
      : reading.offset;
    top = clamp(padding + table.offsetOf(i) + offset);
  } else if (focus >= 0) {
    top = clamp(padding + table.offsetOf(focus) + (table.heightOf(focus) - height) / 2);
  }
  const { start, end, paddingTop, paddingBottom } = table.computeRange(top - padding, height, OVERSCAN);

  const observer = useRef<ResizeObserver | null>(null);
  const rowRef = useCallback((row: HTMLButtonElement | null) => {
    if (!row) return;
    observer.current?.observe(row);
    return () => {
      if (document.activeElement === row) listRef.current?.focus({ preventScroll: true });
      observer.current?.unobserve(row);
    };
  }, []);

  useLayoutEffect(() => {
    const list = listRef.current!;
    const inner = innerRef.current!;
    const syncSize = () => {
      const width = inner.clientWidth || 768;
      const height = list.clientHeight || 480;
      const padding = window.innerHeight * 0.24;
      setViewport((v) => v.width === width && v.height === height && v.padding === padding
        ? v : { width, height, padding });
    };
    syncSize();
    window.addEventListener("resize", syncSize);
    if (typeof ResizeObserver !== "undefined") {
      const ro = new ResizeObserver((entries) => {
        syncSize();
        if (entries.some(({ target }) => target.parentElement === inner)) refresh();
      });
      observer.current = ro;
      ro.observe(list);
      ro.observe(inner);
      for (const row of inner.children) ro.observe(row);
    }
    return () => {
      window.removeEventListener("resize", syncSize);
      observer.current?.disconnect();
      observer.current = null;
    };
  }, []);

  const lastTop = useRef(0);
  const smoothTarget = useRef<number | null>(null);
  const lastFocus = useRef<string | undefined>(undefined);
  const focusKey = reading ? undefined : keys[focus];

  useLayoutEffect(() => {
    const list = listRef.current!;
    const rows = innerRef.current!.children;
    let changed = false;
    const update = (i: number, h: number) => {
      if (table.setHeight(i, h)) changed = true;
    };
    for (const i of model.highlights) {
      if (!active.has(i)) update(i, model.normal(i));
    }
    for (const i of active) {
      if (!model.highlights.has(i)) update(i, layout.estimate(cues[i]!, true));
    }
    model.highlights = active;
    for (let i = start; i < end; i++) {
      const row = rows[i - start] as HTMLElement;
      const h = row.getBoundingClientRect().height || row.offsetHeight;
      if (!h) continue;
      if (!active.has(i)) layout.measured.set(keys[i]!, h);
      update(i, h);
    }
    // Commit corrected spacers before scrolling, especially at the bottom
    // where the browser clamps writes against the current scrollHeight.
    if (changed) {
      refresh();
      return;
    }

    const moved = lastFocus.current !== focusKey;
    lastFocus.current = focusKey;
    // WebKit can report both integer neighbours of a fractional destination
    // on consecutive animation frames. Give it a single integer target.
    const target = reading === "end" && list.scrollHeight
      ? Math.max(0, list.scrollHeight - list.clientHeight)
      : Math.round(top);
    if (smoothTarget.current === target) return;
    const distance = Math.abs(list.scrollTop - target);
    if (focusKey && moved && distance >= 1 && distance < Math.min(height, OVERSCAN * 48) &&
        list.scrollTo && !window.matchMedia?.("(prefers-reduced-motion: reduce)").matches) {
      lastTop.current = list.scrollTop;
      smoothTarget.current = target;
      list.scrollTo({ top: target, behavior: "smooth" });
    } else {
      if (smoothTarget.current !== null || distance >= 0.5) list.scrollTop = target;
      smoothTarget.current = null;
      lastTop.current = list.scrollTop;
    }
  });

  function readAt(position: number | "end") {
    const list = listRef.current!;
    if (smoothTarget.current !== null) {
      smoothTarget.current = null;
      const current = list.scrollTop;
      list.scrollTop = current;
    }
    // Explicit End also pins a partial transcript before it overflows.
    if (position === "end" || (position > 0 && maxTop - position <= 1)) {
      setReading("end");
    } else {
      const y = clamp(position);
      const i = table.findFirstVisibleIndex(y - padding);
      setReading({
        key: keys[i]!,
        index: i,
        offset: y - padding - table.offsetOf(i),
        rowHeight: table.heightOf(i),
      });
    }
  }

  function pauseFollow() {
    if (!reading) readAt(listRef.current!.scrollTop);
  }

  function onScroll() {
    const list = listRef.current!;
    const y = list.scrollTop;
    const prev = lastTop.current;
    lastTop.current = y;
    const target = smoothTarget.current;
    if (target !== null && y >= Math.min(prev, target) - 1 && y <= Math.max(prev, target) + 1) {
      if (Math.abs(y - target) < 0.5) smoothTarget.current = null;
      return;
    }
    // Native scrollbars can consume pointerdown. Ignore our own writes and
    // geometry changes delivered before the container resize notification.
    if (Math.abs(y - prev) < 0.5 || (list.clientHeight && list.clientHeight !== height) ||
        (innerRef.current!.clientWidth && innerRef.current!.clientWidth !== width)) return;
    readAt(y);
  }

  const navigate = useEffectEvent((e: KeyboardEvent) => {
    if (!["Home", "End", "PageUp", "PageDown", "ArrowUp", "ArrowDown"].includes(e.key)) return;
    if ((e.target as HTMLElement)?.closest?.("input, textarea, select")) return;
    e.preventDefault();
    const list = listRef.current!;
    if (!list.contains(document.activeElement)) list.focus({ preventScroll: true });
    const step = e.key.startsWith("Page") ? height * 0.9 : 40;
    if (e.key === "Home") readAt(0);
    else if (e.key === "End") readAt("end");
    else readAt(list.scrollTop + (e.key.endsWith("Up") ? -step : step));
  });
  useEffect(() => {
    window.addEventListener("keydown", navigate, true);
    return () => window.removeEventListener("keydown", navigate, true);
  }, []);

  const select = useCallback((startMs: number) => {
    seekPodcast(startMs / 1000);
    setReading(null);
  }, [seekPodcast]);

  return (
    <>
      <div
        ref={listRef}
        tabIndex={0}
        onScroll={onScroll}
        onWheel={pauseFollow}
        onTouchMove={pauseFollow}
        onPointerDown={(e) => {
          const list = e.currentTarget;
          if (e.target !== list) return;
          const x = e.clientX - list.getBoundingClientRect().left - list.clientLeft;
          if (x < 0 || x >= list.clientWidth) pauseFollow();
        }}
        className="relative z-10 min-h-0 flex-1 overflow-y-auto px-6 sm:px-14"
        style={layout.style}
      >
        <div
          ref={innerRef}
          className="mx-auto max-w-3xl space-y-4"
          style={{ paddingTop: padding + paddingTop, paddingBottom: padding + paddingBottom }}
        >
          {cues.slice(start, end).map((cue, offset) => {
            const i = start + offset;
            const current = active.has(i);
            const isWordTimed =
              activeIndices.length === 1 &&
              activeIndices[0] === i &&
              canHighlightCueWords({
                enabled: wordHighlight,
                reducedMotion: false,
                activeCount: activeIndices.length,
                showingOriginal: translationMode !== "translated",
                cue,
              });
            const display = resolveCueTranslationDisplay(
              cue.text,
              translationMode !== "off" ? translationEntries?.[computeCueKey(cue)] : undefined,
              translationMode,
            );
            return (
              <ZenCueRow
                key={keys[i]}
                cue={cue}
                mainText={display.main}
                subText={display.sub}
                isCurrent={current}
                isWordTimed={isWordTimed}
                playing={isWordTimed ? playing : false}
                playbackRate={isWordTimed ? playbackRate : 1}
                readClock={isWordTimed ? readClock : undefined}
                clockRevision={isWordTimed ? clockRevision : undefined}
                showTimestamps={showTimestamps}
                fontSizePx={current ? basePx : inactivePx}
                onSelect={select}
                rowRef={rowRef}
              />
            );
          })}
        </div>
      </div>
      {reading && (
        <div className="pointer-events-none relative z-20 flex justify-center pb-2">
          <button
            type="button"
            onClick={() => {
              listRef.current?.focus({ preventScroll: true });
              setReading(null);
            }}
            className="pointer-events-auto rounded-full bg-[var(--accent)] px-4 py-1.5 text-xs font-medium text-white shadow-lg"
          >
            {m.zenBackToCurrent()}
          </button>
        </div>
      )}
    </>
  );
});

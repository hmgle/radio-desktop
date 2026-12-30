import { useCallback, useEffect, useEffectEvent, useLayoutEffect, useMemo, useReducer, useRef, useState } from "react";
import type { PodcastTranscriptCue } from "../mygo";
import { computeCueKey, type TranslationDisplayMode } from "../utils/subtitles";
import { VirtualHeightIndex } from "../utils/virtualHeightIndex";

export interface VirtualTranscriptItem { cue: PodcastTranscriptCue; idx: number; key: string; }
type ReadingAnchor = "end" | { key: string; index: number; offset: number; rowHeight: number; domOffset?: number };

export interface UseVirtualizedTranscriptOptions {
  items: VirtualTranscriptItem[];
  activeSet: Set<number>;
  focusIndex: number;
  gap: number;
  overscan?: number;
  getPaddingY: () => number;
  fallbackWidth: number;
  fallbackHeight: number;
  widthPad?: number;
  measureInnerWidth?: boolean;
  quantizeWidth?: boolean;
  layoutKey: string;
  highlightChangesHeight?: boolean;
  estimateRow: (cue: PodcastTranscriptCue, highlighted: boolean, width: number, translations: Record<string, string> | undefined) => number;
  translationMode: TranslationDisplayMode;
  translationEntries: Record<string, string> | undefined;
  keyboardMode: "window" | "element";
}

const NAV_KEYS = new Set(["Home", "End", "PageUp", "PageDown", "ArrowUp", "ArrowDown"]);
const FOLLOW_EPSILON = 1;
const nearTarget = (y: number, target: number) => Math.abs(y - target) <= FOLLOW_EPSILON;
const measureHeight = (el: HTMLElement) => {
  const r = el.getBoundingClientRect?.().height ?? 0;
  return Number.isFinite(r) && r > 0 ? r : Number.isFinite(el.offsetHeight) && el.offsetHeight > 0 ? el.offsetHeight : 0;
};

export function useVirtualizedTranscript(opts: UseVirtualizedTranscriptOptions) {
  const {
    items, activeSet, focusIndex, gap, overscan = 12, getPaddingY, fallbackWidth, fallbackHeight,
    widthPad = 0, measureInnerWidth = false, quantizeWidth = false, layoutKey, highlightChangesHeight = false,
    estimateRow, translationMode, translationEntries, keyboardMode,
  } = opts;

  const listRef = useRef<HTMLDivElement>(null);
  const innerRef = useRef<HTMLDivElement>(null);
  const [viewport, setViewport] = useState(() => ({ width: fallbackWidth, height: fallbackHeight, measuredH: 0, padding: getPaddingY() }));
  const { width, padding } = viewport;
  const height = listRef.current?.clientHeight || viewport.height;
  const [reading, setReading] = useState<ReadingAnchor | null>(null);
  const isFollowing = reading === null;
  const [, refresh] = useReducer((n: number) => n + 1, 0);

  const keyToIndex = useMemo(() => new Map(items.map((it, i) => [it.key, i])), [items]);
  const translationEntriesRef = useRef(translationEntries);
  translationEntriesRef.current = translationEntries;
  const prevTranslationEntriesRef = useRef(translationEntries);

  const cueKeyToIndices = useMemo(() => {
    if (translationMode === "off") return null;
    const map = new Map<string, number[]>();
    for (let i = 0; i < items.length; i++) {
      const ck = computeCueKey(items[i]!.cue);
      (map.get(ck) ?? map.set(ck, []).get(ck)!).push(i);
    }
    return map;
  }, [items, translationMode]);

  const widthBucket = quantizeWidth ? Math.round(width / 8) * 8 : width;
  const fullLayoutKey = `${layoutKey}|${widthBucket}|${translationMode}`;
  const layout = useMemo(() => ({
    key: fullLayoutKey,
    measured: new Map<string, number>(),
    estimate: (cue: PodcastTranscriptCue, bold: boolean) => estimateRow(cue, bold, widthBucket, translationEntriesRef.current),
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }), [fullLayoutKey, estimateRow]);

  const prevModelRef = useRef<{ layout: typeof layout; items: VirtualTranscriptItem[]; model: { table: VirtualHeightIndex; normal: (i: number) => number; highlights: Set<number> } } | null>(null);
  const model = useMemo(() => {
    const normal = (i: number) => layout.measured.get(items[i]!.key) ?? layout.estimate(items[i]!.cue, false);
    const prev = prevModelRef.current;
    if (prev && prev.layout === layout && items.length > prev.items.length && prev.items.length > 0 && prev.items.every((it, i) => items[i]!.key === it.key)) {
      const addCount = items.length - prev.items.length, extra = new Float64Array(addCount);
      for (let j = 0; j < addCount; j++) extra[j] = normal(prev.items.length + j);
      prev.model.table.append(extra);
      const nextModel = { table: prev.model.table, normal, highlights: prev.model.highlights };
      prevModelRef.current = { layout, items, model: nextModel };
      return nextModel;
    }
    const heights = new Float64Array(items.length);
    for (let i = 0; i < items.length; i++) heights[i] = normal(i);
    const nextModel = { table: new VirtualHeightIndex(heights, gap), normal, highlights: new Set<number>() };
    prevModelRef.current = { layout, items, model: nextModel };
    return nextModel;
  }, [items, layout, gap]);
  const { table } = model;

  const prevTableRef = useRef(table);
  if (prevTableRef.current !== table) {
    prevTableRef.current = table; prevTranslationEntriesRef.current = translationEntries;
  } else if (translationMode !== "off" && translationEntries !== prevTranslationEntriesRef.current) {
    const prevMap = prevTranslationEntriesRef.current, nextMap = translationEntries;
    prevTranslationEntriesRef.current = nextMap;
    if (cueKeyToIndices) {
      const patchKey = (ck: string) => {
        for (const i of cueKeyToIndices.get(ck) ?? []) {
          layout.measured.delete(items[i]!.key);
          table.setHeight(i, layout.estimate(items[i]!.cue, highlightChangesHeight && model.highlights.has(i)));
        }
      };
      if (nextMap) for (const ck in nextMap) if (nextMap[ck] !== prevMap?.[ck]) patchKey(ck);
      if (prevMap) for (const ck in prevMap) if (!nextMap || !(ck in nextMap)) patchKey(ck);
    }
  }

  const maxTop = Math.max(0, table.totalHeight() + padding * 2 - height);
  const clamp = (t: number) => Math.min(maxTop, Math.max(0, t));
  let top = 0;
  if (reading === "end") top = maxTop;
  else if (reading && items.length > 0) {
    const i = keyToIndex.get(reading.key) ?? Math.min(reading.index, items.length - 1);
    const rh = table.heightOf(i);
    const offset = reading.offset >= rh && reading.rowHeight > 0 ? Math.min(rh - 1, (reading.offset / reading.rowHeight) * rh) : reading.offset;
    top = clamp(padding + table.offsetOf(i) + offset);
  } else if (focusIndex >= 0 && focusIndex < items.length) {
    top = clamp(padding + table.offsetOf(focusIndex) + (table.heightOf(focusIndex) - height) / 2);
  }
  const range = table.computeRange(top - padding, height, overscan);
  const { start, end } = range;

  const observer = useRef<ResizeObserver | null>(null);
  const rowRef = useCallback((row: HTMLButtonElement | null) => {
    if (!row) return;
    observer.current?.observe(row);
    return () => {
      if (document.activeElement === row) listRef.current?.focus({ preventScroll: true });
      observer.current?.unobserve(row);
    };
  }, []);

  const hasItems = items.length > 0;
  useLayoutEffect(() => {
    const list = listRef.current, inner = innerRef.current;
    if (!list || !inner) return;
    const syncSize = () => {
      const nextW = measureInnerWidth ? (inner.clientWidth || fallbackWidth) : list.clientWidth > 0 ? Math.max(0, list.clientWidth - widthPad) : fallbackWidth;
      const nextH = list.clientHeight || fallbackHeight, nextMeasuredH = list.clientHeight, nextPad = getPaddingY();
      setViewport((v) => v.width === nextW && v.height === nextH && v.measuredH === nextMeasuredH && v.padding === nextPad ? v : { width: nextW, height: nextH, measuredH: nextMeasuredH, padding: nextPad });
    };
    syncSize();
    window.addEventListener("resize", syncSize);
    if (typeof ResizeObserver !== "undefined") {
      const ro = new ResizeObserver((entries) => {
        syncSize();
        if (entries.length === 0 || entries.some(({ target }) => target.parentElement === inner)) refresh();
      });
      observer.current = ro;
      ro.observe(list);
      if (measureInnerWidth) ro.observe(inner);
      for (const row of inner.children) ro.observe(row);
    }
    return () => { window.removeEventListener("resize", syncSize); observer.current?.disconnect(); observer.current = null; };
  }, [hasItems, measureInnerWidth, fallbackWidth, fallbackHeight, widthPad, getPaddingY]);

  const lastTop = useRef(0), followTarget = useRef<number | null>(null);
  const smoothTarget = useRef<number | null>(null), interruptedTarget = useRef<number | null>(null);
  const interruptedRafs = useRef<number[]>([]);
  const lastFocus = useRef<string | undefined>(undefined), prevLayoutKeyRef = useRef(fullLayoutKey), pendingDomAnchorRef = useRef(false);
  const focusKey = reading ? undefined : items[focusIndex]?.key;

  const clearInterrupted = useCallback(() => {
    interruptedTarget.current = null;
    if (interruptedRafs.current.length > 0) {
      for (const id of interruptedRafs.current) window.cancelAnimationFrame?.(id);
      interruptedRafs.current = [];
    }
  }, []);

  const armInterrupted = useCallback((target: number) => {
    clearInterrupted();
    if (typeof window === "undefined" || typeof window.requestAnimationFrame !== "function") return;
    interruptedTarget.current = target;
    const id1 = window.requestAnimationFrame(() => {
      interruptedRafs.current = interruptedRafs.current.filter((x) => x !== id1);
      const id2 = window.requestAnimationFrame(() => {
        interruptedRafs.current = interruptedRafs.current.filter((x) => x !== id2);
        if (interruptedTarget.current === target) interruptedTarget.current = null;
      });
      interruptedRafs.current.push(id2);
    });
    interruptedRafs.current.push(id1);
  }, [clearInterrupted]);

  useEffect(() => clearInterrupted, [clearInterrupted]);

  useLayoutEffect(() => {
    const list = listRef.current, inner = innerRef.current;
    if (!list || !inner || items.length === 0) {
      prevLayoutKeyRef.current = fullLayoutKey;
      pendingDomAnchorRef.current = false;
      lastFocus.current = undefined;
      followTarget.current = null;
      smoothTarget.current = null;
      clearInterrupted();
      return;
    }
    if (prevLayoutKeyRef.current !== fullLayoutKey) { prevLayoutKeyRef.current = fullLayoutKey; pendingDomAnchorRef.current = true; }
    const rows = inner.children;
    let changed = false;
    const update = (i: number, h: number) => { if (table.setHeight(i, h)) changed = true; };
    if (highlightChangesHeight) {
      for (const i of model.highlights) if (!activeSet.has(i)) update(i, model.normal(i));
      for (const i of activeSet) if (!model.highlights.has(i) && i < items.length) update(i, layout.estimate(items[i]!.cue, true));
      model.highlights = activeSet;
    }
    for (let i = start; i < end; i++) {
      const row = rows[i - start] as HTMLElement | undefined;
      const h = row ? measureHeight(row) : 0;
      if (!h) continue;
      if (!highlightChangesHeight || !activeSet.has(i)) layout.measured.set(items[i]!.key, h);
      update(i, h);
    }
    if (changed) { refresh(); return; }

    if (reading) {
      lastFocus.current = undefined;
      followTarget.current = null;
      smoothTarget.current = null;
      clearInterrupted();
      if (reading !== "end" && reading.domOffset !== undefined && start === 0 && end === items.length) {
        const doShift = pendingDomAnchorRef.current;
        pendingDomAnchorRef.current = false;
        if (doShift) {
          const idx = keyToIndex.get(reading.key), anchorRow = idx !== undefined ? (rows[idx] as HTMLElement | undefined) : undefined;
          const boxRect = list.getBoundingClientRect(), rowRect = anchorRow?.getBoundingClientRect();
          if (boxRect.height > 0 && rowRect && rowRect.height > 0) {
            const shift = rowRect.top - boxRect.top - reading.domOffset;
            if (shift !== 0) { list.scrollTop = Math.max(0, lastTop.current + shift); lastTop.current = list.scrollTop; }
            return;
          }
        } else return;
      }
      pendingDomAnchorRef.current = false;
      const target = reading === "end" && list.scrollHeight ? Math.max(0, list.scrollHeight - list.clientHeight) : top;
      if (Math.abs(list.scrollTop - target) >= 0.5) list.scrollTop = target;
      lastTop.current = list.scrollTop;
      return;
    }
    pendingDomAnchorRef.current = false;

    const previousFocus = lastFocus.current;
    const moved = previousFocus !== undefined && focusKey !== undefined && previousFocus !== focusKey;
    lastFocus.current = focusKey;
    const target = Math.round(top);
    if (smoothTarget.current === target) {
      followTarget.current = target;
      return;
    }
    const distance = Math.abs(list.scrollTop - target);
    if (focusKey && moved && distance >= 1 && distance < Math.min(height, overscan * 48) && list.scrollTo && !window.matchMedia?.("(prefers-reduced-motion: reduce)").matches) {
      clearInterrupted();
      lastTop.current = list.scrollTop;
      smoothTarget.current = target;
      followTarget.current = target;
      list.scrollTo({ top: target, behavior: "smooth" });
    } else {
      const interrupting = smoothTarget.current !== null;
      if (interrupting || distance >= 0.5) {
        list.scrollTop = target;
      }
      smoothTarget.current = null;
      lastTop.current = list.scrollTop;
      const settled = list.scrollTop;
      followTarget.current = settled;
      if (interrupting || (interruptedTarget.current !== null && distance >= 0.5)) {
        armInterrupted(settled);
      }
    }
  });

  const readAt = useCallback((position: number | "end") => {
    const list = listRef.current;
    if (!list || items.length === 0) return;
    if (smoothTarget.current !== null) { smoothTarget.current = null; const c = list.scrollTop; list.scrollTop = c; }
    clearInterrupted();
    followTarget.current = null;
    lastFocus.current = undefined;
    const atBottom = position === "end" || (position > 0 && (maxTop - position <= 1 || (list.scrollHeight > 0 && Math.abs(list.scrollHeight - (list.clientHeight || height) - position) <= 1)));
    if (atBottom) setReading("end");
    else {
      const y = clamp(position), i = table.findFirstVisibleIndex(y - padding);
      setReading({ key: items[i]!.key, index: i, offset: y - padding - table.offsetOf(i), rowHeight: table.heightOf(i) });
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [items, table, maxTop, height, padding, clearInterrupted]);

  const pauseFollow = useCallback(() => {
    const list = listRef.current, inner = innerRef.current;
    if (reading || !list || items.length === 0) return;
    if (smoothTarget.current !== null) { smoothTarget.current = null; const c = list.scrollTop; list.scrollTop = c; }
    clearInterrupted();
    followTarget.current = null;
    lastFocus.current = undefined;
    if (start === 0 && end === items.length && inner) {
      const boxRect = list.getBoundingClientRect();
      if (boxRect.height > 0) {
        for (let i = 0; i < items.length; i++) {
          const rect = (inner.children[i] as HTMLElement | undefined)?.getBoundingClientRect();
          if (rect && rect.height > 0 && rect.bottom > boxRect.top) {
            lastTop.current = list.scrollTop;
            setReading({ key: items[i]!.key, index: i, offset: Math.max(0, list.scrollTop - padding - table.offsetOf(i)), rowHeight: table.heightOf(i), domOffset: rect.top - boxRect.top });
            return;
          }
        }
      }
    }
    readAt(list.scrollTop);
  }, [reading, items, start, end, padding, table, readAt, clearInterrupted]);

  const resumeFollow = useCallback(() => {
    if (isFollowing) return;
    clearInterrupted();
    smoothTarget.current = null;
    lastFocus.current = undefined;
    setReading(null);
  }, [isFollowing, clearInterrupted]);
  const resetScroll = useCallback(() => { clearInterrupted(); smoothTarget.current = null; followTarget.current = 0; lastFocus.current = undefined; lastTop.current = 0; if (listRef.current) listRef.current.scrollTop = 0; setReading(null); }, [clearInterrupted]);

  const onScroll = useCallback(() => {
    const list = listRef.current;
    if (!list) return;
    const y = list.scrollTop, prev = lastTop.current;
    lastTop.current = y;
    const curW = measureInnerWidth ? (innerRef.current?.clientWidth || 0) : list.clientWidth > 0 ? Math.max(0, list.clientWidth - widthPad) : 0;
    const resizing = (viewport.measuredH > 0 && list.clientHeight > 0 && list.clientHeight !== viewport.measuredH) || (curW > 0 && Math.abs(curW - width) >= (quantizeWidth ? 4 : 1));

    if (reading) {
      if (Math.abs(y - prev) < 0.5 || resizing) return;
      readAt(y);
      return;
    }

    const smooth = smoothTarget.current;
    if (smooth !== null && y >= Math.min(prev, smooth) - 1 && y <= Math.max(prev, smooth) + 1) {
      if (nearTarget(y, smooth)) smoothTarget.current = null;
      return;
    }

    const stableTarget = followTarget.current;
    if (stableTarget !== null && nearTarget(y, stableTarget)) return;

    if (resizing) return;

    const interrupted = interruptedTarget.current;
    if (interrupted !== null) {
      if (Math.abs(y - interrupted) < 0.5) return;
      if (focusIndex >= 0) {
        const vp = list.clientHeight || height;
        const nextRange = table.computeRange(Math.max(0, y - padding), vp, overscan);
        if (focusIndex < nextRange.start || focusIndex >= nextRange.end) {
          clearInterrupted();
          readAt(y);
          return;
        }
      }
      list.scrollTop = interrupted;
      const settled = list.scrollTop;
      lastTop.current = settled;
      followTarget.current = settled;
      armInterrupted(settled);
      return;
    }

    if (stableTarget === null && Math.abs(y - prev) < 0.5) return;
    readAt(y);
  }, [viewport.measuredH, width, measureInnerWidth, widthPad, quantizeWidth, reading, readAt, focusIndex, height, table, padding, overscan, clearInterrupted, armInterrupted]);

  const onPointerDown = useCallback((e: React.PointerEvent<HTMLDivElement>) => {
    const list = e.currentTarget;
    if (e.target !== list) return;
    const x = e.clientX - list.getBoundingClientRect().left - list.clientLeft;
    if (x < 0 || x >= list.clientWidth) pauseFollow();
  }, [pauseFollow]);

  const onElementKeyDown = useCallback((e: React.KeyboardEvent<HTMLDivElement>) => {
    if (keyboardMode === "element" && NAV_KEYS.has(e.key)) pauseFollow();
  }, [keyboardMode, pauseFollow]);

  const navigateWindow = useEffectEvent((e: KeyboardEvent) => {
    if (keyboardMode !== "window" || !NAV_KEYS.has(e.key) || (e.target as HTMLElement)?.closest?.("input, textarea, select")) return;
    e.preventDefault();
    const list = listRef.current;
    if (!list) return;
    if (!list.contains(document.activeElement)) list.focus({ preventScroll: true });
    const step = e.key.startsWith("Page") ? height * 0.9 : 40;
    if (e.key === "Home") readAt(0);
    else if (e.key === "End") readAt("end");
    else readAt(list.scrollTop + (e.key.endsWith("Up") ? -step : step));
  });

  useEffect(() => {
    if (keyboardMode !== "window") return;
    window.addEventListener("keydown", navigateWindow, true);
    return () => window.removeEventListener("keydown", navigateWindow, true);
  }, [keyboardMode]);

  return {
    listRef, innerRef, rowRef, range, padding, isFollowing, pauseFollow, resumeFollow, resetScroll,
    listProps: { onScroll, onWheel: pauseFollow, onTouchMove: pauseFollow, onPointerDown, onKeyDown: keyboardMode === "element" ? onElementKeyDown : undefined },
  };
}

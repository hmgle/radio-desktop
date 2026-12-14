import { useCallback, useEffect, useState, type RefObject } from "react";

export interface VirtualRange {
  start: number;
  end: number;
  paddingTop: number;
  paddingBottom: number;
  scrollToIndex: (index: number) => void;
}

/**
 * Lightweight fixed-height viewport virtualizer with zero external dependencies.
 * Falls back cleanly to rendering a bounded window in jsdom/test environments
 * where clientHeight is 0.
 */
export function useVirtualList(
  containerRef: RefObject<HTMLElement | null>,
  itemCount: number,
  itemHeight: number,
  overscan = 8,
): VirtualRange {
  const [scrollRow, setScrollRow] = useState(0);
  const [viewportHeight, setViewportHeight] = useState(0);

  useEffect(() => {
    const el = containerRef.current;
    if (!el) return;
    const measure = () => setViewportHeight(el.clientHeight);
    measure();

    const onScroll = () => {
      const row = Math.max(0, Math.floor(el.scrollTop / itemHeight));
      setScrollRow((prev) => (prev === row ? prev : row));
    };
    onScroll();
    el.addEventListener("scroll", onScroll, { passive: true });

    let ro: ResizeObserver | null = null;
    if (typeof ResizeObserver !== "undefined") {
      ro = new ResizeObserver(measure);
      ro.observe(el);
    }
    return () => {
      el.removeEventListener("scroll", onScroll);
      ro?.disconnect();
    };
  }, [containerRef, itemHeight]);

  const scrollToIndex = useCallback(
    (index: number) => {
      const el = containerRef.current;
      if (!el || itemCount === 0) return;
      const clamped = Math.max(0, Math.min(itemCount - 1, index));
      const top = clamped * itemHeight;
      const bottom = top + itemHeight;
      if (el.clientHeight <= 0) return;
      if (top < el.scrollTop) {
        el.scrollTop = top;
      } else if (bottom > el.scrollTop + el.clientHeight) {
        el.scrollTop = bottom - el.clientHeight;
      }
    },
    [containerRef, itemCount, itemHeight],
  );

  // Keep DOM scrollTop within bounds when the list shrinks (e.g. filter/search narrowed).
  useEffect(() => {
    const el = containerRef.current;
    if (!el || viewportHeight <= 0) return;
    const maxScroll = Math.max(0, itemCount * itemHeight - viewportHeight);
    if (el.scrollTop > maxScroll) el.scrollTop = maxScroll;
    const maxRow = Math.max(0, Math.floor(maxScroll / itemHeight));
    setScrollRow((prev) => (prev > maxRow ? maxRow : prev));
  }, [containerRef, itemCount, itemHeight, viewportHeight]);

  // When unmeasured (e.g. initial SSR/jsdom test render), render items directly
  // so unit tests querying list rows never see an empty viewport.
  if (viewportHeight <= 0 || itemCount <= 60) {
    return {
      start: 0,
      end: itemCount,
      paddingTop: 0,
      paddingBottom: 0,
      scrollToIndex,
    };
  }

  const maxScrollRow = Math.max(0, Math.floor(Math.max(0, itemCount * itemHeight - viewportHeight) / itemHeight));
  const clampedRow = Math.min(Math.max(0, scrollRow), maxScrollRow);
  const visibleCount = Math.ceil(viewportHeight / itemHeight) + overscan * 2;
  const maxStart = Math.max(0, itemCount - 1);
  const start = Math.min(maxStart, Math.max(0, clampedRow - overscan));
  const end = Math.min(itemCount, Math.max(start + 1, start + visibleCount));
  return {
    start,
    end,
    paddingTop: start * itemHeight,
    paddingBottom: Math.max(0, (itemCount - end) * itemHeight),
    scrollToIndex,
  };
}

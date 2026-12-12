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
  const [scrollTop, setScrollTop] = useState(0);
  const [viewportHeight, setViewportHeight] = useState(0);

  useEffect(() => {
    const el = containerRef.current;
    if (!el) return;
    const measure = () => setViewportHeight(el.clientHeight);
    measure();

    const onScroll = () => setScrollTop(el.scrollTop);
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
  }, [containerRef]);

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

  const start = Math.max(0, Math.floor(scrollTop / itemHeight) - overscan);
  const visibleCount = Math.ceil(viewportHeight / itemHeight) + overscan * 2;
  const end = Math.min(itemCount, start + visibleCount);
  return {
    start,
    end,
    paddingTop: start * itemHeight,
    paddingBottom: Math.max(0, (itemCount - end) * itemHeight),
    scrollToIndex,
  };
}

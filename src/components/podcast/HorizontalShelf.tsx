import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { messages as m } from "../../locales";

export interface HorizontalShelfProps {
  title: string;
  count?: number;
  itemCount: number;
  expandable?: boolean;
  expanded?: boolean;
  onToggleExpand?: () => void;
  gridClassName?: string;
  children: ReactNode;
}

export function HorizontalShelf({
  title,
  count,
  itemCount,
  expandable = false,
  expanded = false,
  onToggleExpand,
  gridClassName = "grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3",
  children,
}: HorizontalShelfProps) {
  const scrollerRef = useRef<HTMLDivElement>(null);
  const [canLeft, setCanLeft] = useState(false);
  const [canRight, setCanRight] = useState(false);

  const updateScroll = useCallback(() => {
    const el = scrollerRef.current;
    if (!el || expanded) {
      setCanLeft(false);
      setCanRight(false);
      return;
    }
    const max = el.scrollWidth - el.clientWidth;
    setCanLeft(el.scrollLeft > 1);
    setCanRight(max > 1 && el.scrollLeft < max - 1);
  }, [expanded]);

  useEffect(() => {
    const el = scrollerRef.current;
    if (!el || expanded) {
      setCanLeft(false);
      setCanRight(false);
      return;
    }
    updateScroll();
    const onWheel = (e: WheelEvent) => {
      if (e.ctrlKey || e.metaKey) return;
      const max = el.scrollWidth - el.clientWidth;
      if (max <= 1 || Math.abs(e.deltaX) > Math.abs(e.deltaY)) return;
      const delta = e.deltaMode === 1 ? e.deltaY * 32 : e.deltaMode === 2 ? e.deltaY * el.clientWidth : e.deltaY;
      if (!delta || (delta < 0 && el.scrollLeft <= 1) || (delta > 0 && el.scrollLeft >= max - 1)) return;
      e.preventDefault();
      el.scrollLeft = Math.max(0, Math.min(max, el.scrollLeft + delta));
      updateScroll();
    };
    el.addEventListener("scroll", updateScroll, { passive: true });
    el.addEventListener("wheel", onWheel, { passive: false });
    window.addEventListener("resize", updateScroll);
    const ro = typeof ResizeObserver !== "undefined" ? new ResizeObserver(updateScroll) : null;
    ro?.observe(el);
    return () => {
      el.removeEventListener("scroll", updateScroll);
      el.removeEventListener("wheel", onWheel);
      window.removeEventListener("resize", updateScroll);
      ro?.disconnect();
    };
  }, [expanded, itemCount, updateScroll]);

  const scrollByPage = (dir: -1 | 1) => {
    const el = scrollerRef.current;
    if (!el) return;
    const step = Math.max(240, Math.round(el.clientWidth * 0.78));
    if (typeof el.scrollBy === "function") el.scrollBy({ left: dir * step, behavior: "smooth" });
    else el.scrollLeft = Math.max(0, Math.min(el.scrollWidth - el.clientWidth, el.scrollLeft + dir * step));
    updateScroll();
  };

  return (
    <section aria-label={title} className="space-y-2.5">
      <div className="flex items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <h2 className="text-sm font-semibold tracking-tight text-neutral-900 dark:text-neutral-100">{title}</h2>
          {count !== undefined && count > 0 && (
            <span className="rounded-full bg-neutral-200/80 px-2 py-0.5 text-[11px] font-medium text-neutral-600 dark:bg-neutral-800 dark:text-neutral-400">
              {count}
            </span>
          )}
        </div>
        {expandable && onToggleExpand && (
          <button type="button" onClick={onToggleExpand} className="rounded-lg px-2 py-1 text-xs font-medium text-[var(--accent)] hover:bg-[var(--accent)]/10">
            {expanded ? m.podcastCollapse() : m.podcastSeeAll()}
          </button>
        )}
      </div>

      {expanded ? (
        <div className={gridClassName}>{children}</div>
      ) : (
        <div className="group/shelf relative">
          {(
            [
              [-1, canLeft, m.podcastScrollLeft(), "left-0 bg-gradient-to-r", "left-1.5", "M12.5 5 7.5 10l5 5"],
              [1, canRight, m.podcastScrollRight(), "right-0 bg-gradient-to-l", "right-1.5", "m7.5 5 5 5-5 5"],
            ] as const
          ).map(
            ([dir, visible, label, fadeCls, btnPos, path]) =>
              visible && (
                <div key={dir}>
                  <div aria-hidden="true" className={`pointer-events-none absolute inset-y-0 z-10 w-10 from-[var(--app-bg)] to-transparent ${fadeCls}`} />
                  <button
                    type="button"
                    aria-label={`${title}: ${label}`}
                    title={label}
                    onClick={() => scrollByPage(dir)}
                    className={`absolute top-1/2 z-20 flex h-8 w-8 -translate-y-1/2 items-center justify-center rounded-full border border-neutral-200/90 bg-white/95 text-neutral-700 shadow-md backdrop-blur transition hover:scale-105 hover:bg-white dark:border-neutral-700 dark:bg-neutral-900/95 dark:text-neutral-200 dark:hover:bg-neutral-800 ${btnPos}`}
                  >
                    <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth={2} className="h-4 w-4" aria-hidden="true">
                      <path strokeLinecap="round" strokeLinejoin="round" d={path} />
                    </svg>
                  </button>
                </div>
              ),
          )}
          <div ref={scrollerRef} data-shelf-scroller="true" className="no-scrollbar flex gap-3 overflow-x-auto pb-1">
            {children}
          </div>
        </div>
      )}
    </section>
  );
}

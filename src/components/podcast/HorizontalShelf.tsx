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

  const updateScrollState = useCallback(() => {
    const el = scrollerRef.current;
    if (!el || expanded) {
      setCanLeft(false);
      setCanRight(false);
      return;
    }
    const maxScroll = el.scrollWidth - el.clientWidth;
    setCanLeft(el.scrollLeft > 1);
    setCanRight(maxScroll > 1 && el.scrollLeft < maxScroll - 1);
  }, [expanded]);

  useEffect(() => {
    const el = scrollerRef.current;
    if (!el || expanded) {
      setCanLeft(false);
      setCanRight(false);
      return;
    }

    updateScrollState();

    const onScroll = () => updateScrollState();
    const onWheel = (e: WheelEvent) => {
      if (e.ctrlKey || e.metaKey) return;
      const maxScroll = el.scrollWidth - el.clientWidth;
      if (maxScroll <= 1) return;
      // Preserve native horizontal scrolling (trackpad gestures, tilt wheel, Shift+wheel).
      if (Math.abs(e.deltaX) > Math.abs(e.deltaY)) return;
      let delta = e.deltaY;
      if (e.deltaMode === 1) delta *= 32;
      else if (e.deltaMode === 2) delta *= el.clientWidth;
      if (delta === 0) return;
      // Release vertical scrolling once the shelf reaches its start/end edge.
      if ((delta < 0 && el.scrollLeft <= 1) || (delta > 0 && el.scrollLeft >= maxScroll - 1)) {
        return;
      }
      e.preventDefault();
      el.scrollLeft = Math.max(0, Math.min(maxScroll, el.scrollLeft + delta));
      updateScrollState();
    };

    el.addEventListener("scroll", onScroll, { passive: true });
    el.addEventListener("wheel", onWheel, { passive: false });
    window.addEventListener("resize", updateScrollState);

    let ro: ResizeObserver | null = null;
    if (typeof ResizeObserver !== "undefined") {
      ro = new ResizeObserver(() => updateScrollState());
      ro.observe(el);
    }

    return () => {
      el.removeEventListener("scroll", onScroll);
      el.removeEventListener("wheel", onWheel);
      window.removeEventListener("resize", updateScrollState);
      ro?.disconnect();
    };
  }, [expanded, itemCount, updateScrollState]);

  const scrollByPage = (dir: -1 | 1) => {
    const el = scrollerRef.current;
    if (!el) return;
    const step = Math.max(240, Math.round(el.clientWidth * 0.78));
    if (typeof el.scrollBy === "function") {
      el.scrollBy({ left: dir * step, behavior: "smooth" });
    } else {
      el.scrollLeft = Math.max(0, Math.min(el.scrollWidth - el.clientWidth, el.scrollLeft + dir * step));
    }
    updateScrollState();
  };

  return (
    <section aria-label={title} className="space-y-2.5">
      <div className="flex items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <h2 className="text-sm font-semibold tracking-tight text-neutral-900 dark:text-neutral-100">
            {title}
          </h2>
          {count !== undefined && count > 0 && (
            <span className="rounded-full bg-neutral-200/80 px-2 py-0.5 text-[11px] font-medium text-neutral-600 dark:bg-neutral-800 dark:text-neutral-400">
              {count}
            </span>
          )}
        </div>
        {expandable && onToggleExpand && (
          <button
            type="button"
            onClick={onToggleExpand}
            className="rounded-lg px-2 py-1 text-xs font-medium text-[var(--accent)] hover:bg-[var(--accent)]/10"
          >
            {expanded ? m.podcastCollapse() : m.podcastSeeAll()}
          </button>
        )}
      </div>

      {expanded ? (
        <div className={gridClassName}>{children}</div>
      ) : (
        <div className="group/shelf relative">
          {canLeft && (
            <>
              <div
                aria-hidden="true"
                className="pointer-events-none absolute inset-y-0 left-0 z-10 w-10 bg-gradient-to-r from-[var(--app-bg)] to-transparent"
              />
              <button
                type="button"
                aria-label={`${title}: ${m.podcastScrollLeft()}`}
                title={m.podcastScrollLeft()}
                onClick={() => scrollByPage(-1)}
                className="absolute left-1.5 top-1/2 z-20 flex h-8 w-8 -translate-y-1/2 items-center justify-center rounded-full border border-neutral-200/90 bg-white/95 text-neutral-700 shadow-md backdrop-blur transition hover:scale-105 hover:bg-white dark:border-neutral-700 dark:bg-neutral-900/95 dark:text-neutral-200 dark:hover:bg-neutral-800"
              >
                <ChevronLeftIcon className="h-4 w-4" />
              </button>
            </>
          )}

          <div
            ref={scrollerRef}
            data-shelf-scroller="true"
            className="no-scrollbar flex gap-3 overflow-x-auto pb-1"
          >
            {children}
          </div>

          {canRight && (
            <>
              <div
                aria-hidden="true"
                className="pointer-events-none absolute inset-y-0 right-0 z-10 w-10 bg-gradient-to-l from-[var(--app-bg)] to-transparent"
              />
              <button
                type="button"
                aria-label={`${title}: ${m.podcastScrollRight()}`}
                title={m.podcastScrollRight()}
                onClick={() => scrollByPage(1)}
                className="absolute right-1.5 top-1/2 z-20 flex h-8 w-8 -translate-y-1/2 items-center justify-center rounded-full border border-neutral-200/90 bg-white/95 text-neutral-700 shadow-md backdrop-blur transition hover:scale-105 hover:bg-white dark:border-neutral-700 dark:bg-neutral-900/95 dark:text-neutral-200 dark:hover:bg-neutral-800"
              >
                <ChevronRightIcon className="h-4 w-4" />
              </button>
            </>
          )}
        </div>
      )}
    </section>
  );
}

function ChevronLeftIcon({ className }: { className?: string }) {
  return (
    <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth={2} className={className} aria-hidden="true">
      <path strokeLinecap="round" strokeLinejoin="round" d="M12.5 5 7.5 10l5 5" />
    </svg>
  );
}

function ChevronRightIcon({ className }: { className?: string }) {
  return (
    <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth={2} className={className} aria-hidden="true">
      <path strokeLinecap="round" strokeLinejoin="round" d="m7.5 5 5 5-5 5" />
    </svg>
  );
}

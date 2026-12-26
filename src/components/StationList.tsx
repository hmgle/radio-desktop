import { messages as m } from "../locales";
import { useLocaleTag } from "../i18n";
import { memo, useEffect, useRef, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { useRadio } from "../store";
import type { Station } from "../mygo";
import { useVirtualList } from "../hooks/useVirtualList";
import { EqBars, HeartIcon, RadioIcon, CountryFlag } from "./ui";
import { ErrorDetails } from "./ErrorDetails";

const STATION_ROW_HEIGHT = 64; // 60px row + 4px gap-1

export const StationRow = memo(function StationRow(props: {
  station: Station;
  selected: boolean;
  optionId?: string;
  index?: number;
  onSelect?: (index: number) => void;
}) {
  useLocaleTag();
  const { station, selected, optionId, index, onSelect } = props;
  const playStation = useRadio((s) => s.playStation);
  const toggleFavorite = useRadio((s) => s.toggleFavorite);
  const playState = useRadio((s) => (s.mediaKind === "radio" && s.station?.stationuuid === station.stationuuid ? s.playState : null));
  const active = playState !== null;
  const playing = active && playState === "playing";
  const history = useRadio((s) => s.source === "history");
  const removeHistory = useRadio((s) => s.removeHistory);
  const removeCustomStation = useRadio((s) => s.removeCustomStation);

  const [failedFavicon, setFailedFavicon] = useState("");
  const imgFailed = failedFavicon !== "" && failedFavicon === station.favicon;

  const meta: string[] = [];
  if (station.countrycode) meta.push(station.country || station.countrycode);
  if (station.bitrate) meta.push(`${station.bitrate}kbps`);
  if (station.codec) meta.push(station.codec.toUpperCase());
  if (station.custom) meta.push(m.custom());

  return (
    <div
      id={optionId}
      role="option"
      aria-selected={selected}
      data-uuid={station.stationuuid}
      onClick={() => {
        if (index !== undefined) onSelect?.(index);
        void playStation(station);
      }}
      className={`group flex h-[60px] shrink-0 cursor-pointer items-center gap-3 rounded-xl px-3 transition-colors ${
        active
          ? "bg-[var(--accent)]/8 dark:bg-[var(--accent)]/15"
          : selected
            ? "bg-neutral-200/70 dark:bg-neutral-800/70"
            : "hover:bg-neutral-200/50 dark:hover:bg-neutral-800/60"
      } ${selected ? "ring-1 ring-[var(--accent)]/40" : ""}`}
    >
      <div className="relative flex h-10 w-10 shrink-0 items-center justify-center overflow-hidden rounded-lg bg-neutral-200 text-neutral-500 dark:bg-neutral-800 dark:text-neutral-400">
        {station.favicon && !imgFailed ? (
          <img
            src={station.favicon}
            alt=""
            onError={() => setFailedFavicon(station.favicon)}
            className="h-10 w-10 object-contain"
          />
        ) : (
          <RadioIcon className="h-5 w-5" />
        )}
        {playing && (
          <span className="absolute inset-0 flex items-center justify-center bg-black/45">
            <EqBars />
          </span>
        )}
      </div>

      <div className="min-w-0 flex-1">
        <p title={station.name} className={`truncate text-sm ${active ? "font-medium text-[var(--accent)]" : ""}`}>
          {station.name}
          {station.inactive && (
            <span title={station.sourceId ? m.inactiveSubscriptionHint() : m.inactiveHint()} className="ml-2 inline-block rounded bg-amber-500/15 px-1.5 py-0.5 text-[10px] font-normal text-amber-700 dark:text-amber-400">
              {m.inactiveStation()}
            </span>
          )}
        </p>
        <p className="mt-0.5 flex items-center gap-1.5 truncate text-[11px] text-neutral-500 dark:text-neutral-400">
          {station.countrycode && <CountryFlag code={station.countrycode} />}
          {meta.length > 0 && <span className="truncate">{meta.join(" · ")}</span>}
          {station.tagsList.length > 0 && (
            <span className="truncate opacity-70">
              {" · "}
              {station.tagsList.slice(0, 3).join(" / ")}
            </span>
          )}
        </p>
      </div>

      {active && playState === "connecting" && (
        <span className="shrink-0 text-[11px] text-neutral-400">{m.connecting()}</span>
      )}
      {active && playState === "failed" && (
        <span className="shrink-0 text-[11px] text-red-500">{m.failed()}</span>
      )}

      <button
        type="button"
        onClick={(e) => {
          e.stopPropagation();
          void toggleFavorite(station);
        }}
        aria-label={station.favorite ? m.unfavorite() : m.favorite()}
        aria-pressed={station.favorite}
        className={`shrink-0 rounded-lg p-1.5 transition-colors ${
          station.favorite
            ? "text-[var(--accent)]"
            : "text-neutral-400 opacity-0 hover:text-neutral-600 group-hover:opacity-100 group-focus-within:opacity-100 dark:text-neutral-500 dark:hover:text-neutral-300"
        }`}
        title={station.favorite ? m.unfavorite() : m.favorite()}
      >
        <HeartIcon filled={station.favorite} />
      </button>

      {history && (
        <button
          type="button"
          aria-label={m.removeHistory()}
          title={m.removeHistory()}
          onClick={(e) => {
            e.stopPropagation();
            void removeHistory(station);
          }}
          className="shrink-0 rounded-lg p-1.5 text-neutral-400 hover:text-red-500"
        >
          ×
        </button>
      )}

      {station.custom && (
        <button
          type="button"
          onClick={(e) => {
            e.stopPropagation();
            void removeCustomStation(station);
          }}
          aria-label={m.removeCustom()}
          className="shrink-0 rounded-lg p-1.5 text-neutral-400 opacity-0 transition-colors hover:text-red-500 group-hover:opacity-100 group-focus-within:opacity-100 dark:text-neutral-500"
          title={m.removeCustom()}
        >
          <svg aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" className="h-4 w-4">
            <path d="M6 6l12 12M18 6L6 18" strokeLinecap="round" />
          </svg>
        </button>
      )}
    </div>
  );
});

export function StationList() {
  const { items, total, loading, loadingMore, loadMore, source, refresh, playStation } = useRadio(
    useShallow((s) => ({
      items: s.items,
      total: s.total,
      loading: s.loading,
      loadingMore: s.loadingMore,
      loadMore: s.loadMore,
      source: s.source,
      refresh: s.refresh,
      playStation: s.playStation,
    })),
  );
  const query = useRadio((s) => s.query);
  const country = useRadio((s) => s.country);
  const language = useRadio((s) => s.language);
  const tag = useRadio((s) => s.tag);
  const minBitrate = useRadio((s) => s.minBitrate);
  const sort = useRadio((s) => s.sort);
  const random = sort === "random" && source !== "history" && source !== "subscriptions";
  const searchError = useRadio((s) => s.searchError);
  const clearSearch = useRadio((s) => s.clearSearch);
  const filtered = source === "subscriptions" ? Boolean(query) : Boolean(query || country || language || tag || minBitrate);
  const sentinelRef = useRef<HTMLDivElement>(null);
  const listRef = useRef<HTMLDivElement>(null);
  const [selectedIdx, setSelectedIdx] = useState(-1);
  const { scrollToIndex, start, end, paddingTop, paddingBottom } = useVirtualList(listRef, items.length, STATION_ROW_HEIGHT);

  useEffect(() => setSelectedIdx(-1), [source, query, country, language, tag, minBitrate, sort]);

  useEffect(() => {
    if (selectedIdx < 0 || !items[selectedIdx]) return;
    scrollToIndex(selectedIdx);
    listRef.current
      ?.querySelector(`[data-uuid="${CSS.escape(items[selectedIdx]!.stationuuid)}"]`)
      ?.scrollIntoView({ block: "nearest" });
  }, [selectedIdx, items, scrollToIndex]);

  const onKey = (e: React.KeyboardEvent) => {
    if (items.length === 0) return;
    const clamp = (i: number) => Math.min(items.length - 1, Math.max(0, i));
    let next: number;
    if (e.key === "ArrowDown") next = clamp(selectedIdx < 0 ? 0 : selectedIdx + 1);
    else if (e.key === "ArrowUp") next = clamp(selectedIdx < 0 ? items.length - 1 : selectedIdx - 1);
    else if (e.key === "Home") next = 0;
    else if (e.key === "End") next = items.length - 1;
    else if (e.key === "Enter" && selectedIdx >= 0 && items[selectedIdx]) {
      if (e.target !== e.currentTarget) return;
      e.preventDefault();
      void playStation(items[selectedIdx]!);
      return;
    } else return;
    e.preventDefault();
    setSelectedIdx(next);
  };

  const hasItems = !loading && items.length > 0;
  useEffect(() => {
    const el = sentinelRef.current;
    if (!el || !hasItems || items.length >= total || searchError || random) return;
    const io = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) void loadMore();
      },
      { root: listRef.current, rootMargin: "400px" },
    );
    io.observe(el);
    return () => io.disconnect();
  }, [loadMore, hasItems, items.length, total, searchError, random]);

  const emptyHint =
    source === "all"
      ? m.emptyAll()
      : source === "favorites"
        ? m.emptyFavorites()
        : source === "history"
          ? m.emptyHistory()
          : source === "subscriptions"
            ? m.playlistEmptyState()
            : m.emptyCustom();

  const activeDescendant =
    selectedIdx >= 0 && items[selectedIdx] ? `station-opt-${items[selectedIdx]!.stationuuid}` : undefined;

  return (
    <div
      ref={listRef}
      tabIndex={0}
      role="listbox"
      aria-activedescendant={activeDescendant}
      onKeyDown={onKey}
      aria-label={m.stationList()}
      aria-busy={loading || loadingMore}
      className="min-h-0 flex-1 overflow-y-auto px-3 py-3 outline-none focus-visible:ring-1 focus-visible:ring-inset focus-visible:ring-[var(--accent)]/30"
    >
      {loading ? (
        <div className="flex flex-col gap-2 px-0">
          {Array.from({ length: 10 }, (_, i) => (
            <div key={i} className="h-14 animate-pulse rounded-xl bg-neutral-200/60 dark:bg-neutral-800/60" />
          ))}
        </div>
      ) : items.length === 0 && !searchError ? (
        <div className="flex h-full flex-col items-center justify-center gap-3 text-center">
          <RadioIcon className="h-10 w-10 text-neutral-300 dark:text-neutral-600" />
          <p role="status" className="max-w-64 text-xs leading-relaxed text-neutral-500 dark:text-neutral-400">
            {filtered ? m.noMatches() : emptyHint}
          </p>
          {(filtered || source === "all") && (
            <button
              type="button"
              onClick={() => (filtered ? clearSearch() : void refresh())}
              className="rounded-lg border border-neutral-300 px-3 py-1 text-xs text-neutral-600 hover:bg-neutral-100 dark:border-neutral-700 dark:text-neutral-300 dark:hover:bg-neutral-800"
            >
              {filtered ? m.resetSearch() : m.refresh()}
            </button>
          )}
        </div>
      ) : (
        <>
          <div style={{ paddingTop, paddingBottom }} className="flex flex-col gap-1">
            {items.slice(start, end).map((st, offset) => {
              const idx = start + offset;
              return (
                <StationRow
                  key={st.stationuuid}
                  optionId={`station-opt-${st.stationuuid}`}
                  station={st}
                  selected={idx === selectedIdx}
                  index={idx}
                  onSelect={setSelectedIdx}
                />
              );
            })}
          </div>
          <div ref={sentinelRef} className="h-4" />
          {!searchError && (
            <p className="py-2 text-center text-[11px] text-neutral-400">
              {loadingMore
                ? m.loading()
                : random
                  ? m.randomSample(items.length, total)
                  : items.length >= total
                    ? m.stations(total)
                    : m.shown(items.length, total)}
            </p>
          )}
        </>
      )}
      {searchError && (
        <div role="alert" className="my-3 rounded-xl border border-red-200 bg-red-50 p-4 text-sm text-red-700 dark:border-red-900 dark:bg-red-950/30 dark:text-red-300">
          <p>{m.searchFailed()}</p>
          <ErrorDetails error={searchError} />
          <button
            type="button"
            onClick={() => void (items.length ? loadMore() : refresh())}
            className="mt-3 rounded-lg border border-current px-3 py-1.5 text-xs hover:bg-red-100 dark:hover:bg-red-900/30"
          >
            {m.retry()}
          </button>
        </div>
      )}
    </div>
  );
}

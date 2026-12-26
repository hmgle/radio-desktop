import { useEffect, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { errorText, useLocaleTag } from "../i18n";
import { messages as m } from "../locales";
import type { StationSource } from "../mygo";
import { useRadio } from "../store";
import { StationList } from "./StationList";
import { RadioIcon } from "./ui";

function formatSyncedAt(unixSeconds: number, locale: string): string {
  if (!unixSeconds) return m.playlistNeverSynced();
  try {
    const formatted = new Date(unixSeconds * 1000).toLocaleString(locale, {
      month: "short",
      day: "numeric",
      hour: "2-digit",
      minute: "2-digit",
    });
    return m.playlistLastSynced(formatted);
  } catch {
    return m.playlistLastSynced(new Date(unixSeconds * 1000).toLocaleString());
  }
}

function SourceToolbarCard(props: { source: StationSource }) {
  const locale = useLocaleTag();
  const { source } = props;
  const refreshing = useRadio((s) => Boolean(s.refreshingSourceIds[source.id]));
  const refreshStationSource = useRadio((s) => s.refreshStationSource);
  const setStationSourceAutoRefresh = useRadio((s) => s.setStationSourceAutoRefresh);
  const unsubscribeStationSource = useRadio((s) => s.unsubscribeStationSource);
  const [confirmingSourceId, setConfirmingSourceId] = useState("");
  const confirming = confirmingSourceId === source.id;

  return (
    <div className="flex flex-col gap-2 border-b border-neutral-200 bg-neutral-50/80 px-4 py-2.5 dark:border-neutral-800 dark:bg-neutral-900/40">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="min-w-0 flex-1">
          <p className="truncate text-xs font-semibold text-neutral-800 dark:text-neutral-200" title={source.url}>
            {source.name}
          </p>
          <p className="truncate text-[11px] text-neutral-500 dark:text-neutral-400">
            {m.playlistCountBadge(source.stationCount)} · {formatSyncedAt(source.lastSyncedAt, locale)}
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <label className="flex cursor-pointer items-center gap-1.5 text-xs text-neutral-600 dark:text-neutral-300">
            <input
              type="checkbox"
              checked={source.autoRefresh}
              onChange={(e) => void setStationSourceAutoRefresh(source.id, e.target.checked)}
              className="rounded border-neutral-300 accent-[var(--accent)]"
            />
            <span>{m.playlistAutoRefresh()}</span>
          </label>
          <button
            type="button"
            disabled={refreshing}
            onClick={() => void refreshStationSource(source.id)}
            className="h-7 rounded-lg border border-neutral-300 px-2.5 text-xs hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800"
          >
            {refreshing ? m.playlistRefreshing() : m.playlistRefresh()}
          </button>
          {!confirming ? (
            <button
              type="button"
              onClick={() => setConfirmingSourceId(source.id)}
              className="h-7 rounded-lg border border-red-300 px-2.5 text-xs text-red-600 hover:bg-red-50 dark:border-red-900/60 dark:text-red-400 dark:hover:bg-red-950/30"
            >
              {m.playlistUnsubscribe()}
            </button>
          ) : (
            <div className="flex items-center gap-1.5">
              <button
                type="button"
                onClick={() => {
                  setConfirmingSourceId("");
                  void unsubscribeStationSource(source.id);
                }}
                className="h-7 rounded-lg bg-red-600 px-2.5 text-xs font-medium text-white hover:opacity-90"
              >
                {m.playlistUnsubscribe()}
              </button>
              <button
                type="button"
                onClick={() => setConfirmingSourceId("")}
                className="h-7 rounded-lg border border-neutral-300 px-2 text-xs dark:border-neutral-700"
              >
                {m.cancel()}
              </button>
            </div>
          )}
        </div>
      </div>

      {confirming && (
        <p role="status" className="text-[11px] text-amber-700 dark:text-amber-400">
          {m.playlistUnsubscribeConfirm(source.name)}
        </p>
      )}
      {source.lastError && (
        <p role="alert" className="text-[11px] text-red-600 dark:text-red-400">
          {errorText(source.lastError)}
        </p>
      )}
    </div>
  );
}

export function StationSubscriptionsView() {
  useLocaleTag();
  const {
    stationSources,
    selectedSourceId,
    stationSourcesLoading,
    query,
    setQuery,
    openDialog,
    loadStationSources,
    selectStationSource,
  } = useRadio(
    useShallow((s) => ({
      stationSources: s.stationSources,
      selectedSourceId: s.selectedSourceId,
      stationSourcesLoading: s.stationSourcesLoading,
      query: s.query,
      setQuery: s.setQuery,
      openDialog: s.openDialog,
      loadStationSources: s.loadStationSources,
      selectStationSource: s.selectStationSource,
    })),
  );

  useEffect(() => {
    void loadStationSources();
  }, [loadStationSources]);

  const activeSource = stationSources.find((src) => src.id === selectedSourceId) ?? null;

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex flex-wrap items-center gap-2 border-b border-neutral-200 bg-white/70 px-4 py-3 dark:border-neutral-800 dark:bg-neutral-900/50">
        <div className="relative min-w-44 flex-1">
          <input
            data-search-input="true"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder={m.playlistSearchPlaceholder()}
            aria-label={m.playlistSearchPlaceholder()}
            className="h-9 w-full rounded-xl border border-neutral-300 bg-white px-3 text-sm outline-none focus:border-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-900"
          />
        </div>
        <button
          type="button"
          onClick={() => openDialog("add-playlist")}
          className="h-9 rounded-lg bg-[var(--accent)] px-3 text-xs font-medium text-white hover:opacity-90"
        >
          {m.subscribePlaylist()}
        </button>
      </div>

      {stationSources.length > 0 && (
        <div className="flex flex-wrap items-center gap-1.5 border-b border-neutral-200 bg-white/50 px-4 py-2 dark:border-neutral-800 dark:bg-neutral-900/30">
          <button
            type="button"
            aria-pressed={selectedSourceId === ""}
            onClick={() => selectStationSource("")}
            className={`rounded-full px-2.5 py-1 text-xs transition-colors ${
              selectedSourceId === ""
                ? "bg-[var(--accent)] font-medium text-white"
                : "bg-neutral-200/70 text-neutral-700 hover:bg-neutral-200 dark:bg-neutral-800 dark:text-neutral-300"
            }`}
          >
            {m.playlistAllSources()}
          </button>
          {stationSources.map((src) => (
            <button
              key={src.id}
              type="button"
              aria-pressed={selectedSourceId === src.id}
              onClick={() => selectStationSource(src.id)}
              className={`flex items-center gap-1.5 rounded-full px-2.5 py-1 text-xs transition-colors ${
                selectedSourceId === src.id
                  ? "bg-[var(--accent)] font-medium text-white"
                  : "bg-neutral-200/70 text-neutral-700 hover:bg-neutral-200 dark:bg-neutral-800 dark:text-neutral-300"
              }`}
            >
              <span className="max-w-44 truncate">{src.name}</span>
              <span className="tabular-nums opacity-75">{src.stationCount}</span>
              {src.lastError && <span aria-label={errorText(src.lastError)} className="h-1.5 w-1.5 rounded-full bg-red-500" />}
            </button>
          ))}
        </div>
      )}

      {activeSource && <SourceToolbarCard key={activeSource.id} source={activeSource} />}

      {!activeSource && stationSources.length === 1 && (
        <SourceToolbarCard key={stationSources[0]!.id} source={stationSources[0]!} />
      )}

      {!stationSourcesLoading && stationSources.length === 0 ? (
        <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
          <RadioIcon className="h-10 w-10 text-neutral-300 dark:text-neutral-600" />
          <p className="text-sm font-medium text-neutral-700 dark:text-neutral-200">{m.playlistEmptyState()}</p>
          <p className="max-w-72 text-xs leading-relaxed text-neutral-500 dark:text-neutral-400">
            {m.playlistEmptyHint()}
          </p>
          <button
            type="button"
            onClick={() => openDialog("add-playlist")}
            className="rounded-lg bg-[var(--accent)] px-3.5 py-2 text-xs font-medium text-white hover:opacity-90"
          >
            {m.subscribePlaylist()}
          </button>
        </div>
      ) : (
        <StationList />
      )}
    </div>
  );
}

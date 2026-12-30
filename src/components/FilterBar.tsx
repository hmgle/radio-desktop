import { useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { useLocaleTag } from "../i18n";
import { messages as m } from "../locales";
import type { Facet } from "../mygo";
import { useRadio, type SortKey } from "../store";
import { CloseIcon } from "./shared";
import { countryFacetLabel, FacetSelect } from "./ui";

const BITRATES = [0, 64, 96, 128, 192, 320];
const chevron = (
  <svg viewBox="0 0 16 16" className="pointer-events-none absolute top-2.5 right-1.5 h-3 w-3 opacity-60" fill="none" stroke="currentColor" strokeWidth="1.8">
    <path d="M4 6l4 4 4-4" strokeLinecap="round" />
  </svg>
);

export function FilterBar() {
  const { query, setQuery, country, language, tag, minBitrate, sort, setFilter, total, source, loading } = useRadio(
    useShallow((s) => ({
      query: s.query,
      setQuery: s.setQuery,
      country: s.country,
      language: s.language,
      tag: s.tag,
      minBitrate: s.minBitrate,
      sort: s.sort,
      setFilter: s.setFilter,
      total: s.total,
      source: s.source,
      loading: s.loading,
    })),
  );
  const locale = useLocaleTag();
  const [labels, setLabels] = useState({ country: "", language: "", tag: "" });
  const [countryFacet, setCountryFacet] = useState<Facet | null>(null);
  const resolvedCountry = country && countryFacet?.value === country ? countryFacetLabel(countryFacet, locale) : labels.country;
  const hasFilter = Boolean(country || language || tag || minBitrate > 0);
  const searchLabel =
    source === "all" ? m.searchAll() : source === "favorites" ? m.searchFavorites() : source === "history" ? m.searchHistory() : m.searchCustom();

  const sorts: [SortKey, string][] = [
    ["popularity", m.sortPopularity()],
    ["votes", m.sortVotes()],
    ["name", m.sortName()],
    ["bitrate", m.sortBitrate()],
    ["random", m.sortRandom()],
  ];

  return (
    <div className="flex flex-col gap-2 border-b border-neutral-200 bg-white/70 px-4 py-3 dark:border-neutral-800 dark:bg-neutral-900/50">
      <div className="flex items-center gap-2">
        <div className="relative min-w-0 flex-1">
          <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.6" className="absolute top-2.5 left-2.5 h-4 w-4 text-neutral-400">
            <circle cx="9" cy="9" r="5.5" />
            <path d="m13.5 13.5 3 3" strokeLinecap="round" />
          </svg>
          <input
            id="search-input"
            data-search-input="true"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            aria-label={searchLabel}
            placeholder={searchLabel}
            className="h-9 w-full rounded-xl border border-neutral-300 bg-white pr-9 pl-8 text-sm outline-none transition-colors focus:border-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-900"
          />
          {query && (
            <button
              type="button"
              aria-label={m.clearSearch()}
              title={m.clearSearch()}
              onClick={() => {
                setQuery("");
                document.getElementById("search-input")?.focus();
              }}
              className="absolute right-1 top-1 flex h-7 w-7 items-center justify-center rounded-lg text-neutral-500 hover:bg-neutral-100 dark:hover:bg-neutral-800"
            >
              <CloseIcon className="h-3.5 w-3.5" />
            </button>
          )}
        </div>
        <span className="shrink-0 text-xs text-neutral-400">{m.results(total)}</span>
      </div>

      <div className="flex flex-wrap items-center gap-1.5">
        {(
          [
            ["country", m.country(), country, resolvedCountry],
            ["language", m.language(), language, labels.language],
            ["tag", m.tag(), tag, labels.tag],
          ] as const
        ).map(([kind, label, val, display]) => (
          <FacetSelect
            key={`${source}-${kind}`}
            source={source}
            label={label}
            kind={kind}
            value={val}
            display={display}
            onSelectFacet={kind === "country" ? setCountryFacet : undefined}
            onChange={(v, lbl) => {
              setLabels((prev) => ({ ...prev, [kind]: lbl }));
              if (kind === "country" && !v) setCountryFacet(null);
              setFilter({ [kind]: v });
            }}
          />
        ))}
        <div className="relative">
          <select
            aria-label={m.bitrate()}
            value={minBitrate}
            onChange={(e) => setFilter({ minBitrate: Number(e.target.value) })}
            className={`h-8 appearance-none rounded-lg border px-2.5 pr-6 text-xs transition-colors ${
              minBitrate > 0
                ? "border-[var(--accent)]/50 bg-[var(--accent)]/10 text-[var(--accent)]"
                : "border-neutral-300 bg-white text-neutral-600 hover:bg-neutral-50 dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-300 dark:hover:bg-neutral-800"
            }`}
          >
            {BITRATES.map((b) => (
              <option key={b} value={b}>{b === 0 ? m.unlimitedBitrate() : `≥ ${b}kbps`}</option>
            ))}
          </select>
          {chevron}
        </div>
        <div className="relative">
          <select
            aria-label={m.sortOrder()}
            value={sort}
            onChange={(e) => setFilter({ sort: e.target.value as SortKey })}
            className="h-8 appearance-none rounded-lg border border-neutral-300 bg-white px-2.5 pr-6 text-xs text-neutral-600 hover:bg-neutral-50 dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-300 dark:hover:bg-neutral-800"
          >
            {sorts.map(([k, lbl]) => <option key={k} value={k}>{m.sortBy(lbl)}</option>)}
          </select>
          {chevron}
        </div>
        {sort === "random" && source !== "history" && (
          <button
            type="button"
            disabled={loading}
            onClick={() => void useRadio.getState().refresh()}
            className="h-8 rounded-lg border border-neutral-300 px-2.5 text-xs hover:bg-neutral-100 disabled:opacity-50 dark:border-neutral-700 dark:hover:bg-neutral-800"
          >
            {m.shuffle()}
          </button>
        )}
        {hasFilter && (
          <button
            type="button"
            onClick={() => {
              setLabels({ country: "", language: "", tag: "" });
              setCountryFacet(null);
              setFilter({ country: "", language: "", tag: "", minBitrate: 0 });
            }}
            className="h-8 rounded-lg px-2 text-xs text-neutral-500 hover:bg-neutral-200/60 dark:text-neutral-400 dark:hover:bg-neutral-800"
          >
            {m.reset()}
          </button>
        )}
      </div>
    </div>
  );
}

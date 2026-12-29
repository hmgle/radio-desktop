import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import { currentLocale } from "mygo-runtime/i18n";
import { callWithSignal, isAbortError } from "../cancellable";
import { countryFlagUrl } from "../flags";
import { messages as m } from "../locales";
import { Service, type Facet } from "../mygo";
import type { Source } from "../store";

export { EqBars } from "./EqBars";

export function CountryFlag({ code, className = "" }: { code?: string; className?: string }) {
  const cc = (code ?? "").trim().toUpperCase();
  const [failedSrc, setFailedSrc] = useState("");
  if (!/^[A-Z]{2}$/.test(cc) || cc === "XX") return null;
  const src = countryFlagUrl(cc);
  if (src && failedSrc !== src) {
    return <img src={src} alt="" width="36" height="26" aria-hidden="true" onError={() => setFailedSrc(src)} className={`inline-block h-3 w-auto shrink-0 align-middle ${className}`} />;
  }
  return <span aria-hidden="true" className={`inline-flex h-3 w-4 shrink-0 items-center justify-center rounded-[2px] border border-neutral-300 text-[8px] font-medium leading-none text-neutral-400 dark:border-neutral-600 dark:text-neutral-500 ${className}`}>{cc}</span>;
}

export const RadioIcon = ({ className = "" }: { className?: string }) => (
  <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" className={className}>
    <circle cx="12" cy="12" r="2" />
    <path d="M7.8 16.2a6 6 0 0 1 0-8.4M16.2 7.8a6 6 0 0 1 0 8.4M4.9 19.1a10 10 0 0 1 0-14.2M19.1 4.9a10 10 0 0 1 0 14.2" strokeLinecap="round" />
  </svg>
);

export const HeartIcon = ({ filled }: { filled: boolean }) => (
  <svg viewBox="0 0 24 24" className="h-4 w-4" fill={filled ? "currentColor" : "none"} stroke="currentColor" strokeWidth="2">
    <path d="M12 21s-7.5-4.7-9.7-9.1C.8 8.9 2.7 5.5 6 5.5c2 0 3.4 1.1 4.2 2.4h3.6c.8-1.3 2.2-2.4 4.2-2.4 3.3 0 5.2 3.4 3.7 6.4C19.5 16.3 12 21 12 21z" strokeLinejoin="round" />
  </svg>
);

type FacetUpdate = { rows: Facet[] } | { error: true };

export const countryFacetLabel = (facet: Facet, locale: string) =>
  locale === "zh-CN" && facet.labelZh ? `${facet.labelZh} (${facet.value})` : facet.label || facet.value;

export function FacetSelect(props: {
  label: string; kind: "country" | "language" | "tag"; source?: Source; value: string; display?: string;
  onChange: (value: string, label: string) => void; onSelectFacet?: (facet: Facet | null) => void;
}) {
  const { label, kind, source = "all", value, display, onChange, onSelectFacet } = props;
  const [open, setOpen] = useState(false), [facets, setFacets] = useState<Facet[] | null>(null);
  const [failed, setFailed] = useState(false), [pending, setPending] = useState(false), [prefix, setPrefix] = useState("");
  const [selectedCountry, setSelectedCountry] = useState<Facet | null>(null);
  const rootRef = useRef<HTMLDivElement>(null), triggerRef = useRef<HTMLButtonElement>(null), panelRef = useRef<HTMLDivElement>(null), searchRef = useRef<HTMLInputElement>(null);
  const pressing = useRef(false), queued = useRef<FacetUpdate | null>(null), focusInside = useRef(false), restoreFocus = useRef(false);
  const panelId = useId();
  const close = useCallback(() => { restoreFocus.current = true; setOpen(false); }, []);

  useLayoutEffect(() => { if (!open && restoreFocus.current) { restoreFocus.current = false; triggerRef.current?.focus(); } }, [open]);

  const apply = useCallback((u: FacetUpdate) => {
    focusInside.current = panelRef.current?.contains(document.activeElement) ?? false;
    if ("rows" in u) { setFacets(u.rows); setFailed(false); } else setFailed(true);
    setPending(false);
  }, []);
  const deliver = useCallback((u: FacetUpdate) => { if (pressing.current) queued.current = u; else apply(u); }, [apply]);

  useEffect(() => {
    if (!open) return;
    let active = true;
    const ctrl = new AbortController();
    queued.current = null; setFailed(false); setPending(true);
    const fn = kind === "country" ? Service.countries : kind === "language" ? Service.languages : Service.tags;
    const timer = setTimeout(() => {
      void callWithSignal(fn, ctrl.signal, prefix, source).then((rows) => { if (active) deliver({ rows }); }).catch((e) => {
        if (!active || ctrl.signal.aborted || isAbortError(e)) return;
        console.error("facets failed", e); deliver({ error: true });
      });
    }, prefix ? 200 : 0);
    return () => { active = false; clearTimeout(timer); ctrl.abort(); };
  }, [open, kind, source, prefix, deliver]);

  useEffect(() => {
    if (!open) return;
    let timer: ReturnType<typeof setTimeout> | null = null;
    const release = () => {
      if (!pressing.current) return;
      pressing.current = false;
      const u = queued.current; queued.current = null;
      if (u) timer = setTimeout(() => apply(u), 0);
    };
    const evts = ["pointerup", "pointercancel", "mouseup"] as const;
    evts.forEach((ev) => document.addEventListener(ev, release, true));
    return () => { evts.forEach((ev) => document.removeEventListener(ev, release, true)); if (timer) clearTimeout(timer); };
  }, [open, apply]);

  useEffect(() => {
    if (open && focusInside.current) { focusInside.current = false; if (!panelRef.current?.contains(document.activeElement)) searchRef.current?.focus(); }
  }, [facets, failed, open]);

  useEffect(() => {
    if (!open) { setPrefix(""); setFacets(null); setFailed(false); setPending(false); pressing.current = false; queued.current = null; focusInside.current = false; return; }
    pressing.current = false;
    const onDown = (e: MouseEvent) => { if (rootRef.current && !rootRef.current.contains(e.target as Node)) setOpen(false); };
    const onKey = (e: KeyboardEvent) => { if (e.key === "Escape") { e.preventDefault(); close(); } };
    document.addEventListener("mousedown", onDown); document.addEventListener("keydown", onKey);
    return () => { document.removeEventListener("mousedown", onDown); document.removeEventListener("keydown", onKey); };
  }, [open, close]);

  const shown = facets ?? [], locale = currentLocale();
  const currentCountry = shown.find((f) => f.value === value) ?? (selectedCountry?.value === value ? selectedCountry : null);
  const selectedLabel = kind === "country" && currentCountry ? countryFacetLabel(currentCountry, locale) : display || value;

  return (
    <div ref={rootRef} className="relative"
      onMouseDown={() => { pressing.current = true; }} onPointerDown={() => { pressing.current = true; }}
      onBlur={(e) => { const next = e.relatedTarget as Node | null; if ((!next && pressing.current) || (next && e.currentTarget.contains(next))) return; setOpen(false); }}
      onKeyDown={(e) => {
        if (e.altKey || e.ctrlKey || e.metaKey || !["ArrowDown", "ArrowUp", "Home", "End"].includes(e.key)) return;
        if (!open) { if (e.key === "ArrowDown" || e.key === "ArrowUp") { e.preventDefault(); setOpen(true); } return; }
        if ((e.key === "Home" || e.key === "End") && e.target instanceof HTMLInputElement) return;
        const options = [...(panelRef.current?.querySelectorAll<HTMLButtonElement>("button:not(:disabled)") ?? [])];
        if (!options.length) return;
        e.preventDefault();
        const index = options.indexOf(document.activeElement as HTMLButtonElement);
        options[e.key === "Home" ? 0 : e.key === "End" ? options.length - 1 : e.key === "ArrowDown" ? (index + 1) % options.length : (index <= 0 ? options.length : index) - 1]?.focus();
      }}
    >
      <button ref={triggerRef} type="button" aria-label={value ? `${label}: ${selectedLabel}` : label} title={value ? selectedLabel : label} aria-expanded={open} aria-controls={open ? panelId : undefined} aria-haspopup="dialog" onClick={() => setOpen((o) => !o)} className={`flex h-8 max-w-48 items-center gap-1 rounded-lg border px-2.5 text-xs transition-colors ${value ? "border-[var(--accent)]/50 bg-[var(--accent)]/10 text-[var(--accent)]" : "border-neutral-300 bg-white text-neutral-600 hover:bg-neutral-50 dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-300 dark:hover:bg-neutral-800"}`}>
        <span className="truncate">{value ? selectedLabel : label}</span>
        <svg viewBox="0 0 16 16" className="h-3 w-3 shrink-0 opacity-60" fill="none" stroke="currentColor" strokeWidth="1.8"><path d="M4 6l4 4 4-4" strokeLinecap="round" /></svg>
      </button>
      {open && (
        <div ref={panelRef} id={panelId} role="dialog" aria-label={label} className="absolute top-9 left-0 z-30 flex max-h-[min(20rem,calc(100vh-15rem))] w-64 max-w-[calc(100vw-2rem)] flex-col overflow-hidden rounded-xl border border-neutral-200 bg-white shadow-xl dark:border-neutral-700 dark:bg-neutral-900">
          <div className="border-b border-neutral-100 p-2 dark:border-neutral-800">
            <input ref={searchRef} autoFocus aria-label={m.searchFacet(label)} value={prefix} onChange={(e) => setPrefix(e.target.value)} placeholder={kind === "country" ? m.searchCountryPrefix() : m.searchFacet(label)} className="h-7 w-full rounded-md bg-neutral-100 px-2 text-xs outline-none dark:bg-neutral-800" />
          </div>
          <div className="min-h-20 flex-1 overflow-y-auto overscroll-contain py-1" aria-busy={pending}>
            {failed && facets !== null && <p role="status" className="px-3 py-1.5 text-[11px] text-red-500">{m.loadFailed()}</p>}
            {facets === null ? <p className={`p-3 text-center text-xs ${failed ? "text-red-500" : "text-neutral-400"}`}>{failed ? m.loadFailed() : m.loading()}</p>
              : !shown.length ? <p className="p-3 text-center text-xs text-neutral-400">{m.noMatches()}</p>
              : shown.map((f) => {
                const txt = kind === "country" ? countryFacetLabel(f, locale) : f.label;
                return (
                  <button key={f.value} type="button" onMouseDown={(e) => e.preventDefault()} onClick={() => { if (kind === "country") setSelectedCountry(f); onSelectFacet?.(f); onChange(f.value, f.label); close(); }} title={txt} className={`flex w-full items-center justify-between px-3 py-1.5 text-left text-xs hover:bg-neutral-100 dark:hover:bg-neutral-800 ${f.value === value ? "font-medium text-[var(--accent)]" : ""}`}>
                    <span className="flex items-center gap-1.5 truncate">{kind === "country" && <CountryFlag code={f.value} />}<span className="truncate">{txt}</span></span>
                    <span className="ml-2 shrink-0 text-[10px] text-neutral-400">{f.count}</span>
                  </button>
                );
              })}
          </div>
          {value && (
            <button type="button" onMouseDown={(e) => e.preventDefault()} onClick={() => { onSelectFacet?.(null); onChange("", ""); close(); }} className="border-t border-neutral-100 py-1.5 text-center text-xs text-neutral-500 hover:bg-neutral-50 dark:border-neutral-800 dark:hover:bg-neutral-800">{m.clearFilter()}</button>
          )}
        </div>
      )}
    </div>
  );
}

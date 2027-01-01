import { useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { errorText } from "../i18n";
import { messages as m } from "../locales";
import { Service } from "../mygo";
import { notifyError, registerNoticeModal } from "../notifications";
import { useRadio } from "../store";
import { formatDurationMs } from "./podcast/format";
import { CLS, useMounted } from "./shared";
import { Toast } from "./Toast";

const FOCUSABLE_SEL = 'a[href]:not([tabindex="-1"]), summary:not([tabindex="-1"]), button:not(:disabled):not([tabindex="-1"]), input:not(:disabled):not([tabindex="-1"]), select:not(:disabled):not([tabindex="-1"]), textarea:not(:disabled):not([tabindex="-1"]), [tabindex="0"]';
const cancelBtn = "rounded-lg px-3 py-1.5 text-sm text-neutral-500 hover:bg-neutral-100 dark:hover:bg-neutral-800";
const primaryBtn = "rounded-lg bg-[var(--accent)] px-3.5 py-1.5 text-sm font-medium text-white disabled:opacity-50";

export function Modal(props: { title: string; onClose: () => void; children: React.ReactNode; className?: string; "data-now-playing"?: string }) {
  const previousFocus = useRef(document.activeElement as HTMLElement | null);
  const titleId = useId(), panel = useRef<HTMLDivElement>(null), close = useRef(props.onClose);
  close.current = props.onClose;
  useLayoutEffect(registerNoticeModal, []);
  useEffect(() => {
    const previous = previousFocus.current;
    const focusable = () => [...(panel.current?.querySelectorAll<HTMLElement>(FOCUSABLE_SEL) ?? [])];
    if (!panel.current?.contains(document.activeElement)) (focusable()[0] ?? panel.current)?.focus();
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") { if (e.defaultPrevented) return; e.preventDefault(); close.current(); }
      if (e.key !== "Tab") return;
      const fields = focusable(), index = fields.indexOf(document.activeElement as HTMLElement);
      if (!fields.length) { e.preventDefault(); panel.current?.focus(); }
      else if (e.shiftKey && index <= 0) { e.preventDefault(); fields.at(-1)?.focus(); }
      else if (!e.shiftKey && (index < 0 || index === fields.length - 1)) { e.preventDefault(); fields[0]?.focus(); }
    };
    document.addEventListener("keydown", onKey);
    return () => { document.removeEventListener("keydown", onKey); if (previous?.isConnected) previous.focus(); else document.querySelector<HTMLElement>("main")?.focus(); };
  }, []);

  return (
    <div className="fixed inset-x-0 bottom-0 top-[var(--app-titlebar-height)] z-50 flex items-center justify-center bg-black/40 backdrop-blur-[2px]" onMouseDown={(e) => { if (e.target === e.currentTarget) props.onClose(); }}>
      <div ref={panel} role="dialog" aria-modal="true" aria-labelledby={titleId} data-now-playing={props["data-now-playing"]} tabIndex={-1} className={props.className ?? "max-h-[calc(100vh-var(--app-titlebar-height)-2rem)] w-88 max-w-[calc(100vw-2rem)] overflow-y-auto rounded-2xl border border-neutral-200 bg-white p-4 shadow-2xl dark:border-neutral-700 dark:bg-neutral-900"}>
        <h2 id={titleId} className="mb-3 text-sm font-semibold">{props.title}</h2>
        {props.children}
        <Toast modal />
      </div>
    </div>
  );
}

export function AddStationDialog({ onClose }: { onClose: () => void }) {
  const mounted = useMounted();
  const [name, setName] = useState(""), [url, setURL] = useState(""), [homepage, setHomepage] = useState("");
  const [error, setError] = useState(""), [busy, setBusy] = useState(false);
  const submit = async (e: React.FormEvent) => {
    e.preventDefault(); setError(""); setBusy(true);
    try {
      await Service.addCustomStation(name.trim(), url.trim(), homepage.trim());
      const st = useRadio.getState(), active = mounted.current && st.dialog === "add";
      if (active && st.source !== "custom") st.setSource("custom"); else if (st.source === "custom") void st.refresh();
      if (active) onClose();
    } catch (err) { if (mounted.current) { setError(String(err)); notifyError(err); } } finally { if (mounted.current) setBusy(false); }
  };
  return (
    <Modal title={m.addCustom()} onClose={onClose}>
      <form onSubmit={(e) => void submit(e)} className="flex flex-col gap-2.5">
        <input autoFocus required aria-label={m.stationName()} value={name} onChange={(e) => setName(e.target.value)} placeholder={m.stationName()} className={CLS.inputMd} />
        <input required aria-label={m.streamURL()} value={url} onChange={(e) => setURL(e.target.value)} placeholder={m.streamURL()} className={CLS.inputMd} />
        <input aria-label={m.homepage()} value={homepage} onChange={(e) => setHomepage(e.target.value)} placeholder={m.homepage()} className={CLS.inputMd} />
        {error && <p role="alert" className="text-xs text-red-500">{errorText(error)}</p>}
        <div className="mt-1 flex justify-end gap-2">
          <button type="button" onClick={onClose} className={cancelBtn}>{m.cancel()}</button>
          <button type="submit" disabled={busy} className={primaryBtn}>{busy ? m.adding() : m.addSave()}</button>
        </div>
      </form>
    </Modal>
  );
}

export function PlayURLDialog({ onClose }: { onClose: () => void }) {
  const mounted = useMounted();
  const [url, setURL] = useState(""), [error, setError] = useState(""), [busy, setBusy] = useState(false);
  const submit = async (e: React.FormEvent) => {
    e.preventDefault(); if (busy) return; setError(""); setBusy(true);
    try { await useRadio.getState().playURL(url.trim()); if (mounted.current) onClose(); }
    catch (err) { if (mounted.current) setError(String(err)); } finally { if (mounted.current) setBusy(false); }
  };
  return (
    <Modal title={m.playURL()} onClose={onClose}>
      <form onSubmit={(e) => void submit(e)} className="flex flex-col gap-2.5">
        <input autoFocus required aria-label={m.streamAddress()} value={url} onChange={(e) => setURL(e.target.value)} placeholder="https://example.com/live.mp3" className={CLS.inputMd} />
        <p className="text-[11px] text-neutral-400">{m.previewHint()}</p>
        {error && <p role="alert" className="text-xs text-red-500">{errorText(error)}</p>}
        <div className="mt-1 flex justify-end gap-2">
          <button type="button" onClick={onClose} className={cancelBtn}>{m.cancel()}</button>
          <button type="submit" disabled={busy} className={primaryBtn}>{m.play()}</button>
        </div>
      </form>
    </Modal>
  );
}

export function DeepLinkConfirmDialog() {
  const { target, resolvedEpisode, busy, confirmDeepLink, playResolved, dismiss } = useRadio(
    useShallow((s) => ({ target: s.pendingDeepLink, resolvedEpisode: s.resolvedDeepLinkEpisode, busy: s.deepLinkBusy, confirmDeepLink: s.confirmDeepLink, playResolved: s.playResolvedDeepLinkEpisode, dismiss: s.dismissDeepLink })),
  );
  if (!target) return null;
  if (resolvedEpisode) {
    const startLabel = formatDurationMs(resolvedEpisode.startAtMs);
    return (
      <Modal title={resolvedEpisode.title || m.deepLinkConfirmTitle()} onClose={dismiss}>
        <div className="space-y-3 text-sm">
          {resolvedEpisode.feedTitle && <p className={CLS.muted}>{resolvedEpisode.feedTitle}</p>}
          <p className="break-all rounded-lg bg-neutral-100 px-2.5 py-1.5 font-mono text-xs text-neutral-600 dark:bg-neutral-800 dark:text-neutral-300">{resolvedEpisode.url}</p>
          <div className="flex justify-end gap-2 pt-1">
            <button type="button" onClick={dismiss} className={cancelBtn}>{m.cancel()}</button>
            <button type="button" onClick={() => void playResolved()} className={primaryBtn}>{startLabel ? m.deepLinkPlayAtTime(startLabel) : m.deepLinkPlayEpisode()}</button>
          </div>
        </div>
      </Modal>
    );
  }
  const host = target.host || "";
  const description = target.kind === "custom_station_confirm" ? m.deepLinkConfirmCustomStation(target.customName || host, host) : target.kind === "podcast_show_confirm" ? m.deepLinkConfirmPodcastShow(host) : m.deepLinkConfirmPodcastEpisode(host);
  return (
    <Modal title={m.deepLinkConfirmTitle()} onClose={dismiss}>
      <div className="space-y-3 text-sm">
        <p>{description}</p>
        {host && <p className="rounded-lg bg-neutral-100 px-2.5 py-1.5 font-mono text-xs text-neutral-600 dark:bg-neutral-800 dark:text-neutral-300">{m.deepLinkConfirmHost(host)}</p>}
        <div className="flex flex-wrap justify-end gap-2 pt-1">
          <button type="button" onClick={dismiss} className={cancelBtn}>{m.cancel()}</button>
          {target.kind === "custom_station_confirm" ? (
            <>
              <button type="button" disabled={busy} onClick={() => void confirmDeepLink("play")} className="rounded-lg border border-neutral-300 px-3 py-1.5 text-sm font-medium hover:bg-neutral-100 disabled:opacity-50 dark:border-neutral-700 dark:hover:bg-neutral-800">{m.deepLinkPlayOnce()}</button>
              <button type="button" disabled={busy} onClick={() => void confirmDeepLink("save")} className={primaryBtn}>{m.deepLinkSaveAndPlay()}</button>
            </>
          ) : (
            <button type="button" disabled={busy} onClick={() => void confirmDeepLink("play")} className={primaryBtn}>{busy ? m.loading() : m.deepLinkPreview()}</button>
          )}
        </div>
      </div>
    </Modal>
  );
}

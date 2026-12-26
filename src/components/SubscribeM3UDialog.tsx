import { useLayoutEffect, useRef, useState } from "react";
import { errorText } from "../i18n";
import { messages as m } from "../locales";
import { Service, type StationSourcePreview } from "../mygo";
import { notifyError } from "../notifications";
import { useRadio } from "../store";
import { Modal } from "./Dialogs";

const inputClass =
  "h-9 w-full rounded-lg border border-neutral-300 bg-white px-2.5 text-sm outline-none transition-colors focus:border-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-800";

function useMounted() {
  const mounted = useRef(true);
  useLayoutEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);
  return mounted;
}

export function SubscribeM3UDialog(props: { onClose: () => void }) {
  const mounted = useMounted();
  const [url, setURL] = useState("");
  const urlRef = useRef("");
  const previewSeqRef = useRef(0);
  const [preview, setPreview] = useState<StationSourcePreview | null>(null);
  const [name, setName] = useState("");
  const [autoRefresh, setAutoRefresh] = useState(true);
  const [error, setError] = useState("");
  const [previewing, setPreviewing] = useState(false);
  const [subscribing, setSubscribing] = useState(false);

  const handleURLChange = (next: string) => {
    if (subscribing) return;
    urlRef.current = next;
    previewSeqRef.current++;
    setURL(next);
    setError("");
    setPreview(null);
    setPreviewing(false);
  };

  const runPreview = async (e: React.FormEvent) => {
    e.preventDefault();
    const trimmed = urlRef.current.trim();
    if (!trimmed || subscribing) return;
    const seq = ++previewSeqRef.current;
    setError("");
    setPreview(null);
    setPreviewing(true);
    try {
      const res = await Service.previewStationSource(trimmed);
      if (!mounted.current || seq !== previewSeqRef.current || urlRef.current.trim() !== trimmed) {
        return;
      }
      setPreview(res);
      setName(res.suggestedName);
    } catch (err) {
      if (mounted.current && seq === previewSeqRef.current && urlRef.current.trim() === trimmed) {
        setPreview(null);
        setError(String(err));
        notifyError(err);
      }
    } finally {
      if (mounted.current && seq === previewSeqRef.current) setPreviewing(false);
    }
  };

  const openExisting = () => {
    if (!preview?.existingSource || urlRef.current.trim() !== preview.url) return;
    const st = useRadio.getState();
    void st.loadStationSources();
    st.selectStationSource(preview.existingSource.id);
    props.onClose();
  };

  const confirmSubscribe = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!preview || preview.existingSource || urlRef.current.trim() !== preview.url || subscribing) return;
    setError("");
    setSubscribing(true);
    try {
      const created = await Service.subscribeStationSource(name.trim() || preview.suggestedName, preview.url, autoRefresh);
      const st = useRadio.getState();
      await st.loadStationSources();
      st.selectStationSource(created.id);
      if (mounted.current) props.onClose();
    } catch (err) {
      if (mounted.current) {
        setError(String(err));
        notifyError(err);
      }
    } finally {
      if (mounted.current) setSubscribing(false);
    }
  };

  const canConfirm = Boolean(preview && !preview.existingSource && url.trim() === preview.url);

  return (
    <Modal title={m.subscribePlaylistTitle()} onClose={props.onClose} className="max-h-[calc(100vh-var(--app-titlebar-height)-2rem)] w-104 max-w-[calc(100vw-2rem)] overflow-y-auto rounded-2xl border border-neutral-200 bg-white p-4 shadow-2xl dark:border-neutral-700 dark:bg-neutral-900">
      <form onSubmit={(e) => void (canConfirm ? confirmSubscribe(e) : runPreview(e))} className="flex flex-col gap-3">
        <div className="flex flex-col gap-1">
          <label htmlFor="m3u-url-input" className="text-xs text-neutral-600 dark:text-neutral-300">
            {m.playlistURL()}
          </label>
          <div className="flex gap-2">
            <input
              id="m3u-url-input"
              autoFocus
              required
              disabled={subscribing}
              type="url"
              value={url}
              onChange={(e) => handleURLChange(e.target.value)}
              placeholder={m.playlistURLPlaceholder()}
              className={inputClass}
            />
            {!canConfirm && (
              <button
                type="submit"
                disabled={previewing || subscribing || !url.trim()}
                className="h-9 shrink-0 rounded-lg bg-[var(--accent)] px-3 text-xs font-medium text-white hover:opacity-90 disabled:opacity-40"
              >
                {previewing ? m.playlistPreviewing() : m.playlistPreview()}
              </button>
            )}
          </div>
        </div>

        {preview?.existingSource && url.trim() === preview.url && (
          <div role="status" className="rounded-xl border border-amber-200 bg-amber-50 p-3 text-xs text-amber-800 dark:border-amber-900/60 dark:bg-amber-950/30 dark:text-amber-300">
            <p className="font-medium">{m.playlistAlreadyExistsNotice()}</p>
            <p className="mt-1 opacity-85">
              {preview.existingSource.name} · {m.playlistCountBadge(preview.existingSource.stationCount)}
            </p>
            <div className="mt-2.5 flex justify-end gap-2">
              <button
                type="button"
                onClick={props.onClose}
                className="rounded-lg px-3 py-1.5 text-xs text-neutral-600 hover:bg-neutral-100 dark:text-neutral-300 dark:hover:bg-neutral-800"
              >
                {m.cancel()}
              </button>
              <button
                type="button"
                onClick={openExisting}
                className="rounded-lg bg-[var(--accent)] px-3 py-1.5 text-xs font-medium text-white hover:opacity-90"
              >
                {m.playlistOpenExisting()}
              </button>
            </div>
          </div>
        )}

        {canConfirm && preview && (
          <div className="flex flex-col gap-3 rounded-xl border border-neutral-200 bg-neutral-50 p-3 dark:border-neutral-800 dark:bg-neutral-800/40">
            <p role="status" className="text-xs font-medium text-emerald-700 dark:text-emerald-400">
              {m.playlistStationsFound(preview.stationCount)}
            </p>
            <div className="flex flex-col gap-1">
              <label htmlFor="m3u-name-input" className="text-xs text-neutral-600 dark:text-neutral-300">
                {m.playlistSourceName()}
              </label>
              <input
                id="m3u-name-input"
                required
                disabled={subscribing}
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder={m.playlistSourceName()}
                className={inputClass}
              />
            </div>
            <label className="flex items-start gap-2 text-xs text-neutral-700 dark:text-neutral-300">
              <input
                type="checkbox"
                disabled={subscribing}
                checked={autoRefresh}
                onChange={(e) => setAutoRefresh(e.target.checked)}
                className="mt-0.5 rounded border-neutral-300 accent-[var(--accent)]"
              />
              <span>
                <span className="font-medium">{m.playlistAutoRefresh()}</span>
                <span className="mt-0.5 block text-[11px] text-neutral-500 dark:text-neutral-400">
                  {m.playlistAutoRefreshHint()}
                </span>
              </span>
            </label>
            <div className="flex justify-end gap-2 pt-1">
              <button
                type="button"
                onClick={props.onClose}
                className="rounded-lg px-3 py-1.5 text-xs text-neutral-600 hover:bg-neutral-200/70 dark:text-neutral-300 dark:hover:bg-neutral-800"
              >
                {m.cancel()}
              </button>
              <button
                type="submit"
                disabled={subscribing}
                className="rounded-lg bg-[var(--accent)] px-3 py-1.5 text-xs font-medium text-white hover:opacity-90 disabled:opacity-40"
              >
                {subscribing ? m.playlistSubscribing() : m.playlistSubscribeAction()}
              </button>
            </div>
          </div>
        )}

        {error && (
          <p role="alert" className="text-xs text-red-500">
            {errorText(error)}
          </p>
        )}

        {!preview && (
          <div className="flex justify-end">
            <button
              type="button"
              onClick={props.onClose}
              className="rounded-lg px-3 py-1.5 text-xs text-neutral-600 hover:bg-neutral-100 dark:text-neutral-300 dark:hover:bg-neutral-800"
            >
              {m.cancel()}
            </button>
          </div>
        )}
      </form>
    </Modal>
  );
}

import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { errorText } from "../i18n";
import { messages as m } from "../locales";
import { dismissNotice, notifyError, useNotifications, type Notice } from "../notifications";

export function Toast({ modal = false }: { modal?: boolean }) {
  const notice = useNotifications((s) => s.notice);
  const modalCount = useNotifications((s) => s.modalCount);
  const visible = modal || !modalCount ? notice : null;
  // Keep the live region mounted; announce the reason even when the visual
  // details are collapsed. Polite delivery avoids interrupting other speech.
  return <>
    <span role="status" aria-atomic="true" className="sr-only">
      {visible ? (visible.kind === "info" ? visible.error : `${m.actionFailed()} ${errorText(visible.error)}`) : ""}
    </span>
    {visible && <Message key={visible.id} notice={visible} modal={modal} />}
  </>;
}

function Message({ notice, modal }: { notice: Notice; modal: boolean }) {
  const [hovered, setHovered] = useState(false);
  const [focused, setFocused] = useState(false);
  const [expanded, setExpanded] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const returnFocus = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    const message = root.current;
    if (document.activeElement instanceof HTMLElement) returnFocus.current = document.activeElement;
    return () => {
      // Layout cleanup runs before the focused control is removed. This also
      // handles replacement by a new notice and leaves focus elsewhere alone.
      if (!message?.contains(document.activeElement)) return;
      const dialog = message.closest<HTMLElement>('[role="dialog"][aria-modal="true"]');
      const previous = returnFocus.current;
      if (previous?.isConnected && !message.contains(previous) && (!dialog || dialog.contains(previous))) {
        previous.focus({ preventScroll: true });
      }
      if (message.contains(document.activeElement)) {
        (dialog ?? document.querySelector("main"))?.focus({ preventScroll: true });
      }
    };
  }, []);
  useEffect(() => {
    if (hovered || focused || expanded) return;
    const timer = setTimeout(() => dismissNotice(notice.id), 4000);
    return () => clearTimeout(timer);
  }, [notice.id, hovered, focused, expanded]);

  const isInfo = notice.kind === "info";
  return <div ref={root} className={`${modal ? "my-3 w-full shrink-0" : "fixed bottom-20 right-4 z-[60] w-96 max-w-[calc(100vw-2rem)]"} max-h-[35vh] overflow-y-auto rounded-xl border ${isInfo ? "border-neutral-200 dark:border-neutral-700" : "border-red-300 dark:border-red-900"} bg-white p-3 text-sm shadow-lg dark:bg-neutral-900`}
    onMouseEnter={() => setHovered(true)} onMouseLeave={() => setHovered(false)}
    onFocus={(e) => {
      if (e.relatedTarget instanceof HTMLElement && !e.currentTarget.contains(e.relatedTarget)) {
        returnFocus.current = e.relatedTarget;
      }
      setFocused(true);
    }} onBlur={(e) => { if (!e.currentTarget.contains(e.relatedTarget)) setFocused(false); }}>
    <div className="flex items-center gap-3">
      <p className={`flex-1 ${isInfo ? "text-neutral-800 dark:text-neutral-100" : "text-red-700 dark:text-red-400"}`}>
        {isInfo ? notice.error : m.actionFailed()}
      </p>
      {notice.retry && <button type="button" className="shrink-0 text-[var(--accent)] hover:underline" onClick={() => {
        dismissNotice(notice.id);
        void Promise.resolve().then(notice.retry).catch((error) => notifyError(error, notice.retry));
      }}>{notice.actionLabel ?? m.retry()}</button>}
      <button type="button" aria-label={m.dismissMessage()} onClick={() => dismissNotice(notice.id)} className="rounded p-1 hover:bg-neutral-100 dark:hover:bg-neutral-800">×</button>
    </div>
    {!isInfo && (
      <details className="mt-1 text-xs" onToggle={(e) => setExpanded(e.currentTarget.open)}>
        <summary className="cursor-pointer">{m.errorDetails()}</summary>
        <p className="mt-2 whitespace-pre-wrap break-words">{errorText(notice.error)}</p>
      </details>
    )}
  </div>;
}

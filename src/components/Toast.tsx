import { useEffect, useState } from "react";
import { errorText } from "../i18n";
import { messages as m } from "../locales";
import { dismissNotice, notifyError, useNotifications, type Notice } from "../notifications";

export function Toast({ modal = false }: { modal?: boolean }) {
  const notice = useNotifications((s) => s.notice);
  const modalCount = useNotifications((s) => s.modalCount);
  return notice && (modal || !modalCount) ? <Message key={notice.id} notice={notice} modal={modal} /> : null;
}

function Message({ notice, modal }: { notice: Notice; modal: boolean }) {
  const [hovered, setHovered] = useState(false);
  const [focused, setFocused] = useState(false);
  const [expanded, setExpanded] = useState(false);
  useEffect(() => {
    if (hovered || focused || expanded) return;
    const timer = setTimeout(() => dismissNotice(notice.id), 4000);
    return () => clearTimeout(timer);
  }, [notice.id, hovered, focused, expanded]);

  return <div role="status" className={`${modal ? "my-3 w-full shrink-0" : "fixed bottom-20 right-4 z-[60] w-96 max-w-[calc(100vw-2rem)]"} max-h-[35vh] overflow-y-auto rounded-xl border border-red-300 bg-white p-3 text-sm shadow-lg dark:border-red-900 dark:bg-neutral-900`}
    onMouseEnter={() => setHovered(true)} onMouseLeave={() => setHovered(false)}
    onFocus={() => setFocused(true)} onBlur={(e) => { if (!e.currentTarget.contains(e.relatedTarget)) setFocused(false); }}>
    <div className="flex items-center gap-3">
      <p className="flex-1 text-red-700 dark:text-red-400">{m.actionFailed()}</p>
      {notice.retry && <button type="button" className="text-[var(--accent)] hover:underline" onClick={() => {
        dismissNotice(notice.id);
        void Promise.resolve().then(notice.retry).catch((error) => notifyError(error, notice.retry));
      }}>{m.retry()}</button>}
      <button type="button" aria-label={m.dismissMessage()} onClick={() => dismissNotice(notice.id)} className="rounded p-1 hover:bg-neutral-100 dark:hover:bg-neutral-800">×</button>
    </div>
    <details className="mt-1 text-xs" onToggle={(e) => setExpanded(e.currentTarget.open)}>
      <summary className="cursor-pointer">{m.errorDetails()}</summary>
      <p className="mt-2 whitespace-pre-wrap break-words">{errorText(notice.error)}</p>
    </details>
  </div>;
}

import { create } from "zustand";

export interface Notice {
  id: number;
  kind?: "error" | "info";
  error: string;
  retry?: () => unknown;
  actionLabel?: string;
  background: boolean;
}

export const useNotifications = create<{
  notice: Notice | null;
  pendingBackground: Notice | null;
  modalCount: number;
}>(() => ({ notice: null, pendingBackground: null, modalCount: 0 }));
let sequence = 0;

export function notifyError(error: unknown, retry?: () => unknown, priority: "action" | "background" = "action") {
  const notice: Notice = { id: ++sequence, kind: "error", error: String(error), retry, background: priority === "background" };
  useNotifications.setState((s) => notice.background && s.notice && !s.notice.background
    ? { pendingBackground: notice }
    : { notice });
}

export function notifyInfo(message: string, action?: () => unknown, actionLabel?: string) {
  const notice: Notice = {
    id: ++sequence,
    kind: "info",
    error: message,
    retry: action,
    actionLabel,
    background: false,
  };
  useNotifications.setState({ notice });
}

export function dismissNotice(id: number) {
  useNotifications.setState((s) => s.notice?.id === id
    ? { notice: s.pendingBackground, pendingBackground: null }
    : s);
}

// Keep the single visible notice within the active modal's focus scope.
export function registerNoticeModal() {
  useNotifications.setState((s) => ({ modalCount: s.modalCount + 1 }));
  return () => useNotifications.setState((s) => ({ modalCount: Math.max(0, s.modalCount - 1) }));
}

import { create } from "zustand";

export interface Notice {
  id: number;
  error: string;
  retry?: () => unknown;
}

export const useNotifications = create<{ notice: Notice | null; modalCount: number }>(() => ({ notice: null, modalCount: 0 }));
let sequence = 0;

export function notifyError(error: unknown, retry?: () => unknown) {
  useNotifications.setState({ notice: { id: ++sequence, error: String(error), retry } });
}

export function dismissNotice(id: number) {
  if (useNotifications.getState().notice?.id === id) useNotifications.setState({ notice: null });
}

// Keep the single visible notice within the active modal's focus scope.
export function registerNoticeModal() {
  useNotifications.setState((s) => ({ modalCount: s.modalCount + 1 }));
  return () => useNotifications.setState((s) => ({ modalCount: Math.max(0, s.modalCount - 1) }));
}

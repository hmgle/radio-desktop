import { create } from "zustand";

export interface Notice {
  id: number;
  error: string;
  retry?: () => unknown;
}

export const useNotifications = create<{ notice: Notice | null }>(() => ({ notice: null }));
let sequence = 0;

export function notifyError(error: unknown, retry?: () => unknown) {
  useNotifications.setState({ notice: { id: ++sequence, error: String(error), retry } });
}

export function dismissNotice(id: number) {
  if (useNotifications.getState().notice?.id === id) useNotifications.setState({ notice: null });
}

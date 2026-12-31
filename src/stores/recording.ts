import { create } from "zustand";
import { errorText } from "../i18n";
import { messages as m } from "../locales";
import { events, Service, type LocalAudioItem, type RecordingResult, type RecordingState } from "../mygo";
import { notifyError, notifyInfo } from "../notifications";
import { formatDurationMs } from "../components/podcast/format";
import type { PodcastStatusFilter } from "./podcast";

export const EMPTY_RECORDING_STATE: RecordingState = {
  revision: 0,
  active: false,
  status: "idle",
  sessionId: 0,
  stationUuid: "",
  stationName: "",
  durationMs: 0,
  bytes: 0,
};

export type RecordingSort = "newest" | "oldest" | "title" | "recent";
export type RecordingStartMode = "now" | "preroll" | "playback";

interface RecordingStore {
  state: RecordingState;
  items: LocalAudioItem[];
  loading: boolean;
  query: string;
  status: PodcastStatusFilter;
  sort: RecordingSort;
  clipBusy: boolean;
  initialized: boolean;
  init: () => void;
  applyStateEvent: (next: RecordingState) => void;
  loadRecordings: () => Promise<void>;
  setFilter: (patch: Partial<Pick<RecordingStore, "query" | "status" | "sort">>) => void;
  startRecording: (sessionId: number, mode?: RecordingStartMode, preRollSecs?: number) => Promise<RecordingState | null>;
  stopRecording: () => Promise<RecordingResult | null>;
  saveClip: (sessionId: number, durationSecs?: number) => Promise<RecordingResult | null>;
  removeRecording: (itemId: string, deleteFile: boolean) => Promise<void>;
  recoverRecordings: () => Promise<void>;
}

let listenersBound = false;
let recoveryChecked = false;
let loadSeq = 0;
let manualStartInFlight = false;
let manualStopInFlight = false;

function formatRecordingWarning(warning: string, path?: string): string {
  const base = errorText(warning);
  if (warning === "radio:recordingSavedUnindexed" && path) {
    return `${base}: ${path}`;
  }
  return base;
}

export const useRecording = create<RecordingStore>((set, get) => ({
  state: EMPTY_RECORDING_STATE,
  items: [],
  loading: false,
  query: "",
  status: "all",
  sort: "newest",
  clipBusy: false,
  initialized: false,

  applyStateEvent: (next) => {
    const cur = get().state;
    if (cur.revision > 0 && next.revision <= cur.revision) return;
    const prevWarning = cur.warning;
    const prevError = cur.error;
    const wasActive = cur.active;
    set({ state: next });
    if (next.error && next.error !== prevError && next.status === "failed" && !manualStopInFlight && !manualStartInFlight) {
      notifyError(next.error);
    }
    if (next.warning && next.warning !== prevWarning && !manualStopInFlight) {
      notifyInfo(formatRecordingWarning(next.warning, next.lastPath));
    }
    if (!next.active && wasActive) {
      if (!manualStopInFlight) {
        if (next.status === "idle" && next.durationMs > 0 && next.lastPath && !next.warning) {
          notifyInfo(m.recordingSavedToast(formatDurationMs(next.durationMs)));
        }
        if (next.hadGap && next.status === "idle") {
          notifyInfo(m.recordingGapWarning());
        }
      }
      if (next.lastItemId) {
        void get().loadRecordings();
      }
    }
  },

  init: () => {
    if (listenersBound) return;
    listenersBound = true;
    events.recordingState?.on?.((next) => get().applyStateEvent(next));
    events.localAudioChanged?.on?.(() => {
      if (get().items.length > 0 || get().loading) void get().loadRecordings();
    });
    set({ initialized: true });
    void Service.getRecordingState?.().then((st) => {
      if (st) get().applyStateEvent(st);
    }).catch(() => {});
    if (!recoveryChecked) {
      recoveryChecked = true;
      void get().recoverRecordings();
    }
  },

  loadRecordings: async () => {
    if (typeof Service.recordingsList !== "function") return;
    const seq = ++loadSeq;
    const { query, status, sort } = get();
    set({ loading: true });
    try {
      const items = (await Service.recordingsList(query, status === "all" ? "" : status, sort)) ?? [];
      if (seq === loadSeq) set({ items, loading: false });
    } catch (e) {
      if (seq === loadSeq) set({ loading: false });
      notifyError(e);
    }
  },

  setFilter: (patch) => {
    set(patch);
    void get().loadRecordings();
  },

  startRecording: async (sessionId, mode = "now", preRollSecs = 0) => {
    get().init();
    manualStartInFlight = true;
    try {
      const st = await Service.startRadioRecording(sessionId, mode, preRollSecs);
      get().applyStateEvent(st);
      if (st.temporaryLive) {
        notifyInfo(m.recordingTakeoverNotice());
      }
      return st;
    } catch (e) {
      notifyError(e);
      return null;
    } finally {
      manualStartInFlight = false;
    }
  },

  stopRecording: async () => {
    manualStopInFlight = true;
    try {
      const res = await Service.stopRadioRecording();
      if (res.durationMs > 0) {
        notifyInfo(m.recordingSavedToast(formatDurationMs(res.durationMs)));
      }
      if (res.hadGap) {
        notifyInfo(m.recordingGapWarning());
      }
      if (res.warning) {
        notifyInfo(formatRecordingWarning(res.warning, res.path));
      }
      void get().loadRecordings();
      return res;
    } catch (e) {
      notifyError(e);
      return null;
    } finally {
      manualStopInFlight = false;
    }
  },

  saveClip: async (sessionId, durationSecs = 30) => {
    if (get().clipBusy) return null;
    set({ clipBusy: true });
    try {
      const res = await Service.saveRadioClip(sessionId, durationSecs);
      if (res.durationMs > 0) {
        notifyInfo(m.recordingClipSavedToast(formatDurationMs(res.durationMs)));
      }
      if (res.warning) {
        notifyInfo(formatRecordingWarning(res.warning, res.path));
      }
      void get().loadRecordings();
      return res;
    } catch (e) {
      notifyError(e);
      return null;
    } finally {
      set({ clipBusy: false });
    }
  },

  removeRecording: async (itemId, deleteFile) => {
    try {
      await Service.recordingRemove(itemId, deleteFile);
      set((s) => ({ items: s.items.filter((it) => it.id !== itemId) }));
    } catch (e) {
      notifyError(e);
    }
  },

  recoverRecordings: async () => {
    if (typeof Service.recoverRecordings !== "function") return;
    try {
      const res = await Service.recoverRecordings();
      const recovered = res?.recovered ?? [];
      if (recovered.length > 0) {
        notifyInfo(m.recordingRecoveredToast(recovered.length));
        void get().loadRecordings();
      }
      if ((res?.failedCount ?? 0) > 0) {
        notifyInfo(m.recordingRecoveryFailedToast(res.failedCount));
      }
    } catch {
      /* best-effort startup recovery */
    }
  },
}));

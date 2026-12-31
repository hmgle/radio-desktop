import { create } from "zustand";
import { Service, events, type Settings, type SettingsPatch } from "./mygo";
import { notifyError } from "./notifications";

export const defaultSettings: Settings = {
  language: "system", appearance: "system", resume: "selection", autoSyncDays: 7, closeBehavior: "hide",
  playbackAnimations: true,
  proxyMode: "auto", proxyURL: "",
  podcastCountry: "", podcastRefreshHours: 6, podcastSpeed: 1.0, podcastAutoNext: false, podcastDownloadDir: "",
  podcastMaxStorageMB: 0,
  subtitleModel: "sensevoice-small-int8", subtitleLanguage: "auto", subtitleThreads: 0,
  subtitleMaxSegmentSecs: 8, subtitleVADProfile: "high-recall", subtitleModelMirror: "", subtitleUvPath: "uv", subtitleFfmpegPath: "ffmpeg",
  subtitleShowBar: false, subtitleWordHighlight: false, subtitleFontSize: 14, subtitleFontFamily: "system",
  subtitleTranslationMode: "off", subtitleTranslationDirection: "auto", translationModelMirror: "",
  captionOverlayEnabled: false, captionOverlayLocked: false, captionOverlayFontSize: 28,
  captionOverlayOpacity: 90, captionOverlayBackground: "translucent", captionOverlayLines: "currentNext",
  captionOverlayToggleShortcut: "", captionOverlayLockShortcut: "",
  zenFontScale: 100, zenKeepAwake: false,
  liveSubtitleEnabled: false, liveSubtitleDelaySecs: 8, liveSubtitlePauseBufferSecs: 60, liveSubtitleModel: "",
  timeshiftEnabled: false, timeshiftBufferSecs: 60, recordingDir: "",
};

interface SettingsState {
  value: Settings;
  ready: boolean;
  saving: boolean;
  error: string;
  load: () => Promise<void>;
  update: (patch: SettingsPatch) => Promise<void>;
}

let initialized = false;
let revision = 0;
let pending = 0;
let queue = Promise.resolve();
export const useSettings = create<SettingsState>((set) => ({
  value: defaultSettings, ready: false, saving: false, error: "",
  load: async () => {
    if (!initialized) {
      initialized = true;
      events.settingsChanged.on((value) => { revision++; set({ value, ready: true, error: "" }); });
    }
    const seq = revision;
    try {
      const value = await Service.getSettings();
      if (revision === seq) set({ value, ready: true, error: "" });
    } catch (e) {
      set({ error: String(e) });
      notifyError(e, () => useSettings.getState().load());
    }
  },
  update: (patch) => {
    pending++;
    set({ saving: true, error: "" });
    const task = queue.then(async () => {
      try {
        const seq = revision;
        const value = await Service.updateSettings(patch);
        if (revision === seq) {
          revision++;
          set({ value, error: "" });
        }
      } catch (e) {
        set({ error: String(e) });
        notifyError(e, () => useSettings.getState().update(patch));
      } finally {
        pending--;
        set({ saving: pending > 0 });
      }
    });
    queue = task;
    return task;
  },
}));

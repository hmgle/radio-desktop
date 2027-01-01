import { create } from "zustand";
import { messages as m } from "../locales";
import { useRadio } from "../store";

export type SettingsCategoryId =
  | "general"
  | "playback"
  | "podcast"
  | "subtitles"
  | "translation"
  | "storage"
  | "network"
  | "about";

export const SETTINGS_CATEGORIES: readonly { id: SettingsCategoryId; label: () => string }[] = [
  { id: "general", label: () => m.general() },
  { id: "playback", label: () => m.playbackGroup() },
  { id: "podcast", label: () => m.podcastGroup() },
  { id: "subtitles", label: () => m.settingsCatSubtitles() },
  { id: "translation", label: () => m.settingsCatTranslation() },
  { id: "storage", label: () => m.settingsCatStorage() },
  { id: "network", label: () => m.settingsCatNetwork() },
  { id: "about", label: () => m.settingsCatAbout() },
];

export const SETTINGS_SECTION_CATEGORY: Record<string, SettingsCategoryId> = {
  general: "general",
  playback: "playback",
  podcast: "podcast",
  subtitles: "subtitles",
  translation: "translation",
  storage: "storage",
  network: "network",
  about: "about",
  "subtitle-settings": "subtitles",
  "subtitle-style-settings": "subtitles",
  "subtitle-recognition-settings": "subtitles",
  "desktop-captions-settings": "subtitles",
  "live-subtitle-settings": "subtitles",
  "translation-settings": "translation",
  "storage-settings": "storage",
  "data-settings": "storage",
  "proxy-settings": "network",
  "local-control-settings": "network",
  "updates-settings": "about",
  "shortcuts-settings": "about",
};

let pendingSettingsSection: string | null = null;
let unsubscribeSettingsClose: (() => void) | null = null;
const settingsSectionListeners = new Set<() => void>();

export function clearPendingSettingsSection() {
  pendingSettingsSection = null;
  unsubscribeSettingsClose?.();
  unsubscribeSettingsClose = null;
}

export function peekPendingSettingsSection(): string | null {
  return pendingSettingsSection;
}

export function consumePendingSettingsSection(): string | null {
  const sectionId = pendingSettingsSection;
  clearPendingSettingsSection();
  return sectionId;
}

export function subscribePendingSettingsSection(listener: () => void): () => void {
  settingsSectionListeners.add(listener);
  return () => { settingsSectionListeners.delete(listener); };
}

export const useSettingsNav = create<{
  category: SettingsCategoryId;
  searchQuery: string;
  setCategory: (category: SettingsCategoryId) => void;
  setSearchQuery: (searchQuery: string) => void;
}>((set) => ({
  category: "general",
  searchQuery: "",
  setCategory: (category) => {
    clearPendingSettingsSection();
    set({ category, searchQuery: "" });
  },
  setSearchQuery: (searchQuery) => set({ searchQuery }),
}));

export function openSettingsSection(sectionId: string) {
  const targetCategory = SETTINGS_SECTION_CATEGORY[sectionId];
  const isCategoryOnly = SETTINGS_CATEGORIES.some((c) => c.id === sectionId);
  if (targetCategory) {
    useSettingsNav.setState({ category: targetCategory, searchQuery: "" });
  } else {
    useSettingsNav.setState({ searchQuery: "" });
  }
  useRadio.getState().openSettings(true);
  if (isCategoryOnly) {
    clearPendingSettingsSection();
    return;
  }
  const el = typeof document !== "undefined" ? document.getElementById(sectionId) : null;
  if (el) {
    clearPendingSettingsSection();
    el.scrollIntoView?.({ behavior: "smooth", block: "start" });
    return;
  }
  clearPendingSettingsSection();
  pendingSettingsSection = sectionId;
  unsubscribeSettingsClose = useRadio.subscribe((s) => {
    if (!s.settingsOpen) clearPendingSettingsSection();
  });
  for (const listener of settingsSectionListeners) listener();
}

import { useLayoutEffect, useMemo, useRef, useState, type ReactNode, type RefObject } from "react";
import { useShallow } from "zustand/react/shallow";
import { useLocale } from "../i18n";
import { messages as m } from "../locales";
import { Service } from "../mygo";
import { useSettings } from "../settings";
import { useRadio } from "../store";
import { usePodcast } from "../stores/podcast";
import { ClearHistoryRow } from "./ClearHistoryRow";
import { ErrorDetails } from "./ErrorDetails";
import { LocalControlSettings } from "./LocalControlSettings";
import { REGION_PRESETS, SPEED_PRESETS } from "./podcast/format";
import { ProxySettings } from "./ProxySettings";
import {
  CLS,
  consumePendingSettingsSection,
  openSettingsSection,
  peekPendingSettingsSection,
  SETTINGS_CATEGORIES,
  subscribePendingSettingsSection,
  useSettingsNav,
  type SettingsCategoryId,
} from "./shared";
import { SleepTimerControl } from "./SleepTimerControl";
import { StorageSettings } from "./StorageSettings";
import { SubtitleSettings } from "./SubtitleSettings";
import { TranslationSettings } from "./TranslationSettings";
import { UpdateSettings } from "./UpdateSettings";

export const settingsControl = "max-w-full rounded-lg border border-neutral-300 bg-white px-2.5 py-2 text-sm outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent)] disabled:opacity-50 dark:border-neutral-700 dark:bg-neutral-800";

export const SettingsGroup = ({ id, title, children }: { id?: string; title?: string; children: ReactNode }) => (
  <section id={id} className={`mb-6${id ? " scroll-mt-4" : ""}`}>
    {title && <h2 className="mb-2 px-1 text-xs font-semibold text-neutral-500 dark:text-neutral-400">{title}</h2>}
    <div className="divide-y divide-neutral-200 overflow-hidden rounded-xl border border-neutral-200 bg-white dark:divide-neutral-800 dark:border-neutral-800 dark:bg-neutral-900">{children}</div>
  </section>
);

export const SettingsRow = ({ label, hint, children }: { label: string; hint?: string; children: ReactNode }) => (
  <div className="flex flex-wrap items-center justify-between gap-3 px-4 py-3">
    <div className="min-w-40 flex-1">
      <div className="text-sm font-medium">{label}</div>
      {hint && <p className="mt-1 text-xs leading-relaxed text-neutral-500 dark:text-neutral-400">{hint}</p>}
    </div>
    {children}
  </div>
);

export const SettingsSelectRow = ({ label, hint, value, options, onChange, disabled }: {
  label: string; hint?: string; value: string | number; options: readonly { value: string | number; label: string }[]; onChange: (value: string) => void; disabled?: boolean;
}) => (
  <SettingsRow label={label} hint={hint}>
    <select aria-label={label} className={settingsControl} disabled={disabled} value={value} onChange={(e) => onChange(e.target.value)}>
      {options.map((o) => <option key={String(o.value)} value={o.value}>{o.label}</option>)}
    </select>
  </SettingsRow>
);

export function SettingInputForm({
  name, type = "text", defaultValue, ariaLabel, placeholder, min, max, step, required,
  inputClassName = "w-20", formClassName, inputRef, onSubmitValue,
}: {
  name: string; type?: "text" | "number" | "url"; defaultValue: string | number; ariaLabel?: string; placeholder?: string;
  min?: number; max?: number; step?: number; required?: boolean; inputClassName?: string; formClassName?: string;
  inputRef?: RefObject<HTMLInputElement | null>; onSubmitValue: (raw: string) => Promise<void> | void;
}) {
  const [reset, setReset] = useState(0);
  return (
    <form className={formClassName} onSubmit={async (e) => {
      e.preventDefault();
      const input = e.currentTarget.elements.namedItem(name) as HTMLInputElement;
      if (required && !input.reportValidity()) return;
      await onSubmitValue(input.value);
      if (useSettings.getState().error) setReset((n) => n + 1);
    }}>
      <input ref={inputRef} key={`${defaultValue}-${reset}`} name={name} type={type} required={required} min={min} max={max} step={step} placeholder={placeholder} aria-label={ariaLabel} defaultValue={defaultValue} className={`${settingsControl} ${inputClassName}`} />
      <button type="submit" className={formClassName ? settingsControl : `${settingsControl} ml-2`}>{m.apply()}</button>
    </form>
  );
}

interface SettingsSearchEntry {
  key: string;
  category: SettingsCategoryId;
  sectionId?: string;
  label: () => string;
  hint?: () => string;
  keywords?: string;
}

const SETTINGS_SEARCH_ENTRIES: readonly SettingsSearchEntry[] = [
  { key: "language", category: "general", label: () => m.uiLanguage(), hint: () => m.languageHint(), keywords: "locale english chinese zh" },
  { key: "close", category: "general", label: () => m.closeBehavior(), hint: () => m.closeHint(), keywords: "tray hide quit window" },
  { key: "appearance", category: "general", label: () => m.appearance(), hint: () => m.appearanceHint(), keywords: "theme dark light system" },
  { key: "animations", category: "general", label: () => m.playbackAnimations(), hint: () => m.playbackAnimationsHint(), keywords: "motion cpu eq" },

  { key: "sleep", category: "playback", label: () => m.sleepTimer(), hint: () => m.sleepHint(), keywords: "timer stop" },
  { key: "resume", category: "playback", label: () => m.resume(), hint: () => m.resumeHint(), keywords: "startup autoplay restore" },
  { key: "timeshift", category: "playback", label: () => m.timeshiftEnable(), hint: () => m.timeshiftEnableHint(), keywords: "buffer rewind live" },
  { key: "recording", category: "playback", label: () => m.recordingDir(), hint: () => m.recordingDirHint(), keywords: "record folder path" },

  { key: "pod-country", category: "podcast", label: () => m.podcastDefaultCountry(), hint: () => m.podcastDefaultCountryHint(), keywords: "region charts" },
  { key: "pod-speed", category: "podcast", label: () => m.podcastDefaultSpeed(), hint: () => m.podcastDefaultSpeedHint(), keywords: "rate playback" },
  { key: "pod-autonext", category: "podcast", label: () => m.podcastAutoNext(), hint: () => m.podcastAutoNextHint(), keywords: "queue episode" },
  { key: "pod-refresh", category: "podcast", label: () => m.podcastRefreshHours(), hint: () => m.podcastRefreshHoursHint(), keywords: "rss feed interval" },
  { key: "pod-opml", category: "podcast", label: () => "OPML", hint: () => `${m.podcastImportOPML()} / ${m.podcastExportOPML()}`, keywords: "import export subscriptions backup" },

  { key: "sub-env", category: "subtitles", sectionId: "subtitle-settings", label: () => m.subtitleEnvTitle(), hint: () => m.subtitleModelsTitle(), keywords: "asr speech sherpa onnx sensevoice qwen3 model runtime" },
  { key: "sub-style", category: "subtitles", sectionId: "subtitle-style-settings", label: () => m.subtitleStyleGroup(), hint: () => `${m.subtitleFontSize()} · ${m.subtitleFontFamily()} · ${m.subtitleWordHighlight()}`, keywords: "font size serif mono highlight" },
  { key: "sub-recog", category: "subtitles", sectionId: "subtitle-recognition-settings", label: () => m.subtitleRecognitionGroup(), hint: () => `${m.subtitleLanguage()} · ${m.subtitleVADProfile()} · ${m.subtitleAdvanced()}`, keywords: "vad threads segment ffmpeg mirror path" },
  { key: "sub-desktop", category: "subtitles", sectionId: "desktop-captions-settings", label: () => m.desktopCaptionsSettingsTitle(), hint: () => m.desktopCaptionsSettingsHint(), keywords: "overlay floating opacity zen awake shortcut" },
  { key: "sub-live", category: "subtitles", sectionId: "live-subtitle-settings", label: () => m.liveSubtitleGroup(), hint: () => m.liveSubtitleEnableHint(), keywords: "radio live delay pause buffer model" },

  { key: "tr-mode", category: "translation", sectionId: "translation-settings", label: () => m.translationSectionTitle(), hint: () => m.translationSectionHint(), keywords: "bilingual translate direction models mirror en-zh zh-en" },

  { key: "storage", category: "storage", sectionId: "storage-settings", label: () => m.storageGroup(), hint: () => `${m.storageLimit()} · ${m.storageCleanupTitle()}`, keywords: "cache disk quota clean offline audio" },
  { key: "history", category: "storage", sectionId: "data-settings", label: () => m.clearHistory(), hint: () => m.clearHistoryHint(), keywords: "clear recent" },
  { key: "catalog", category: "storage", sectionId: "data-settings", label: () => m.dataGroup(), hint: () => m.autoSyncHint(), keywords: "sync stations interval days" },

  { key: "proxy", category: "network", sectionId: "proxy-settings", label: () => m.networkProxy(), hint: () => m.proxyScope(), keywords: "http https socks5 direct manual" },
  { key: "local-control", category: "network", sectionId: "local-control-settings", label: () => m.localControlGroup(), hint: () => m.localControlMCPHint(), keywords: "cli mcp ai api" },

  { key: "updates", category: "about", sectionId: "updates-settings", label: () => m.updatesGroup(), hint: () => m.updateAutoCheckHint(), keywords: "version release check download" },
  { key: "shortcuts", category: "about", sectionId: "shortcuts-settings", label: () => m.shortcuts(), keywords: "keyboard hotkey space esc" },
];

export function SettingsPage() {
  const locale = useLocale();
  const zh = locale.toLowerCase().startsWith("zh");
  const catalogSize = useRadio((s) => s.status?.catalogSize ?? 0);
  const { category, searchQuery, setSearchQuery } = useSettingsNav(
    useShallow((s) => ({ category: s.category, searchQuery: s.searchQuery, setSearchQuery: s.setSearchQuery })),
  );
  const { language, closeBehavior, appearance, playbackAnimations, resume, timeshiftEnabled, timeshiftBufferSecs, recordingDir, podcastCountry, podcastSpeed, podcastAutoNext, podcastRefreshHours, autoSyncDays, ready, saving, error } = useSettings(
    useShallow((s) => ({
      language: s.value.language, closeBehavior: s.value.closeBehavior, appearance: s.value.appearance,
      playbackAnimations: s.value.playbackAnimations, resume: s.value.resume,
      timeshiftEnabled: s.value.timeshiftEnabled, timeshiftBufferSecs: s.value.timeshiftBufferSecs,
      recordingDir: s.value.recordingDir,
      podcastCountry: s.value.podcastCountry,
      podcastSpeed: s.value.podcastSpeed, podcastAutoNext: s.value.podcastAutoNext, podcastRefreshHours: s.value.podcastRefreshHours,
      autoSyncDays: s.value.autoSyncDays, ready: s.ready, saving: s.saving, error: s.error,
    })),
  );
  const update = (patch: Parameters<ReturnType<typeof useSettings.getState>["update"]>[0]) => useSettings.getState().update(patch);
  const scrollRef = useRef<HTMLDivElement>(null);

  const trimmedQuery = searchQuery.trim();
  const searching = trimmedQuery.length > 0;

  useLayoutEffect(() => {
    const scrollPending = () => {
      const sectionId = peekPendingSettingsSection();
      if (!sectionId) return false;
      const el = document.getElementById(sectionId);
      if (!el) return false;
      consumePendingSettingsSection();
      el.scrollIntoView?.({ behavior: "smooth", block: "start" });
      return true;
    };
    if (!scrollPending() && !searching && scrollRef.current) {
      scrollRef.current.scrollTop = 0;
    }
    return subscribePendingSettingsSection(() => { scrollPending(); });
  }, [category, searching]);

  const categoryLabels = useMemo(
    () => Object.fromEntries(SETTINGS_CATEGORIES.map((c) => [c.id, c.label()])) as Record<SettingsCategoryId, string>,
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [locale],
  );

  const searchResults = useMemo(() => {
    if (!trimmedQuery) return [];
    const tokens = trimmedQuery.toLowerCase().split(/\s+/).filter(Boolean);
    return SETTINGS_SEARCH_ENTRIES.flatMap((entry) => {
      const label = entry.label();
      const hint = entry.hint?.() ?? "";
      const catLabel = categoryLabels[entry.category];
      const haystack = `${label} ${hint} ${catLabel} ${entry.keywords ?? ""}`.toLowerCase();
      if (!tokens.every((t) => haystack.includes(t))) return [];
      return [{ ...entry, labelText: label, hintText: hint, categoryLabel: catLabel }];
    });
  }, [trimmedQuery, categoryLabels]);

  const pageTitle = trimmedQuery ? m.settings() : categoryLabels[category];

  return (
    <div ref={scrollRef} className="flex-1 overflow-y-auto p-6" aria-label={m.settings()}>
      <div className="mx-auto max-w-2xl">
        <div className="mb-5 flex flex-wrap items-center justify-between gap-3">
          <h1 className="text-xl font-semibold">{pageTitle}</h1>
          <div className="relative w-56 max-w-full">
            <input
              type="text"
              data-settings-search="true"
              value={searchQuery}
              onChange={(e) => setSearchQuery(e.target.value)}
              placeholder={m.settingsSearchPlaceholder()}
              aria-label={m.settingsSearchPlaceholder()}
              className={`${settingsControl} w-full py-1.5 pr-7 text-xs`}
            />
            {searchQuery && (
              <button
                type="button"
                aria-label={m.settingsSearchClear()}
                onClick={() => setSearchQuery("")}
                className="absolute top-1/2 right-1.5 -translate-y-1/2 rounded p-0.5 text-xs text-neutral-400 hover:text-neutral-700 dark:hover:text-neutral-200"
              >
                ×
              </button>
            )}
          </div>
        </div>
        <div aria-live="polite" className="mb-3 text-xs text-neutral-500">{saving ? m.saving() : ""}</div>
        {error && (
          <div role="alert" className="mb-4 rounded-lg bg-red-500/10 p-3 text-sm text-red-600">
            <p>{m.saveFailed()}</p>
            <ErrorDetails error={error} />
            {!ready && <button type="button" onClick={() => void useSettings.getState().load()} className={settingsControl}>{m.refresh()}</button>}
          </div>
        )}

        {trimmedQuery ? (
          searchResults.length > 0 ? (
            <SettingsGroup>
              {searchResults.map((item) => (
                <button
                  key={item.key}
                  type="button"
                  onClick={() => openSettingsSection(item.sectionId ?? item.category)}
                  className="flex w-full items-center justify-between gap-3 px-4 py-3 text-left transition-colors hover:bg-neutral-50 dark:hover:bg-neutral-800/60"
                >
                  <div className="min-w-0 flex-1">
                    <div className="text-sm font-medium">{item.labelText}</div>
                    {item.hintText && <p className="mt-0.5 truncate text-xs text-neutral-500 dark:text-neutral-400">{item.hintText}</p>}
                  </div>
                  <span className={`shrink-0 ${CLS.badge}`}>{item.categoryLabel}</span>
                </button>
              ))}
            </SettingsGroup>
          ) : (
            <p className="py-10 text-center text-sm text-neutral-500 dark:text-neutral-400">{m.settingsSearchEmpty()}</p>
          )
        ) : (
          <>
            {category === "general" && (
              <fieldset disabled={!ready} className="min-w-0">
                <SettingsGroup title={m.general()}>
                  <SettingsSelectRow label={m.uiLanguage()} hint={m.languageHint()} value={language} onChange={(v) => void update({ language: v })} options={[{ value: "system", label: m.system() }, { value: "en", label: "English" }, { value: "zh-CN", label: "简体中文" }]} />
                  <SettingsSelectRow label={m.closeBehavior()} hint={m.closeHint()} value={closeBehavior} onChange={(v) => void update({ closeBehavior: v })} options={[{ value: "hide", label: m.closeHide() }, { value: "quit", label: m.closeQuit() }]} />
                </SettingsGroup>
                <SettingsGroup title={m.appearanceGroup()}>
                  <SettingsSelectRow label={m.appearance()} hint={m.appearanceHint()} value={appearance} onChange={(v) => void update({ appearance: v })} options={[{ value: "system", label: m.system() }, { value: "light", label: m.light() }, { value: "dark", label: m.dark() }]} />
                  <SettingsSelectRow label={m.playbackAnimations()} hint={m.playbackAnimationsHint()} value={String(playbackAnimations)} onChange={(v) => void update({ playbackAnimations: v === "true" })} options={[{ value: "false", label: m.playbackAnimationsOff() }, { value: "true", label: m.playbackAnimationsOn() }]} />
                </SettingsGroup>
              </fieldset>
            )}

            {category === "playback" && (
              <fieldset disabled={!ready} className="min-w-0">
                <SettingsGroup title={m.playbackGroup()}>
                  <SettingsRow label={m.sleepTimer()} hint={m.sleepHint()}><SleepTimerControl /></SettingsRow>
                  <SettingsSelectRow label={m.resume()} hint={m.resumeHint()} value={resume} onChange={(v) => void update({ resume: v })} options={[{ value: "off", label: m.resumeOff() }, { value: "selection", label: m.resumeSelection() }, { value: "play", label: m.resumePlay() }]} />
                  <SettingsSelectRow label={m.timeshiftEnable()} hint={m.timeshiftEnableHint()} value={String(timeshiftEnabled)} onChange={(v) => void useRadio.getState().setTimeshiftEnabled(v === "true")} options={[{ value: "false", label: m.disabled() }, { value: "true", label: m.enabled() }]} />
                  {timeshiftEnabled && (
                    <SettingsSelectRow label={m.timeshiftBuffer()} hint={m.timeshiftBufferHint()} value={timeshiftBufferSecs} onChange={(v) => void update({ timeshiftBufferSecs: Number(v) })} options={[30, 60, 90, 120].map((s) => ({ value: s, label: m.liveSubtitleSeconds(String(s)) }))} />
                  )}
                  <SettingsRow label={m.recordingDir()} hint={recordingDir || m.recordingDirHint()}>
                    <div className="flex flex-wrap items-center gap-2">
                      <button type="button" onClick={() => void Service.selectRecordingDirDialog?.().catch(() => {})} className={settingsControl}>{m.recordingChooseDir()}</button>
                      {recordingDir && <button type="button" onClick={() => void update({ recordingDir: "" })} className={settingsControl}>{m.recordingResetDir()}</button>}
                    </div>
                  </SettingsRow>
                </SettingsGroup>
              </fieldset>
            )}

            {category === "podcast" && (
              <fieldset disabled={!ready} className="min-w-0">
                <SettingsGroup title={m.podcastGroup()}>
                  <SettingsSelectRow label={m.podcastDefaultCountry()} hint={m.podcastDefaultCountryHint()} value={REGION_PRESETS.some((r) => r.code === podcastCountry) ? podcastCountry : ""} onChange={(v) => void update({ podcastCountry: v })} options={REGION_PRESETS.map((r) => ({ value: r.code, label: zh ? r.labelZh : r.labelEn }))} />
                  <SettingsSelectRow label={m.podcastDefaultSpeed()} hint={m.podcastDefaultSpeedHint()} value={podcastSpeed} onChange={(v) => void update({ podcastSpeed: Number(v) })} options={SPEED_PRESETS.map((r) => ({ value: r, label: `${r}x` }))} />
                  <SettingsSelectRow label={m.podcastAutoNext()} hint={m.podcastAutoNextHint()} value={String(podcastAutoNext)} onChange={(v) => void update({ podcastAutoNext: v === "true" })} options={[{ value: "false", label: m.disabled() }, { value: "true", label: m.enabled() }]} />
                  <SettingsRow label={m.podcastRefreshHours()} hint={m.podcastRefreshHoursHint()}>
                    <SettingInputForm name="refreshHours" type="number" required min={0} max={168} step={1} ariaLabel={m.podcastRefreshHours()} defaultValue={podcastRefreshHours} onSubmitValue={(v) => update({ podcastRefreshHours: Number(v) })} />
                  </SettingsRow>
                  <SettingsRow label="OPML">
                    <div className="flex gap-2">
                      <button type="button" onClick={() => void usePodcast.getState().importOPML()} className={settingsControl}>{m.podcastImportOPML()}</button>
                      <button type="button" onClick={() => void usePodcast.getState().exportOPML()} className={settingsControl}>{m.podcastExportOPML()}</button>
                    </div>
                  </SettingsRow>
                </SettingsGroup>
              </fieldset>
            )}

            {category === "subtitles" && (
              <fieldset disabled={!ready} className="min-w-0">
                <SubtitleSettings />
              </fieldset>
            )}

            {category === "translation" && (
              <fieldset disabled={!ready} className="min-w-0">
                <TranslationSettings />
              </fieldset>
            )}

            {category === "storage" && (
              <fieldset disabled={!ready} className="min-w-0">
                <StorageSettings />
                <SettingsGroup id="data-settings" title={m.dataGroup()}>
                  <ClearHistoryRow />
                  <SettingsRow label={m.autoSyncDays()} hint={m.autoSyncHint()}>
                    <SettingInputForm name="days" type="number" required min={0} max={365} step={1} ariaLabel={m.autoSyncDays()} defaultValue={autoSyncDays} onSubmitValue={(v) => update({ autoSyncDays: Number(v) })} />
                  </SettingsRow>
                  <SettingsRow label={m.catalogCount(catalogSize)}><SyncButton /></SettingsRow>
                </SettingsGroup>
              </fieldset>
            )}

            {category === "network" && (
              <>
                <fieldset disabled={!ready} className="min-w-0">
                  <ProxySettings />
                </fieldset>
                <LocalControlSettings />
              </>
            )}

            {category === "about" && (
              <>
                <UpdateSettings />
                <SettingsGroup id="shortcuts-settings" title={m.shortcuts()}>
                  {([
                    ["Space", m.shortcutPlay()], ["Cmd/Ctrl+F", m.shortcutSearch()], ["Cmd/Ctrl+N", m.shortcutAdd()],
                    ["Cmd/Ctrl+L", m.shortcutURL()], ["Cmd/Ctrl+,", m.shortcutSettings()], ["↑ / ↓ / Home / End / Enter", m.shortcutList()],
                    ["Alt+← / Alt+→", m.shortcutPodcastSkip()], ["[ / ]", m.shortcutPodcastSpeed()], ["C", m.shortcutPodcastSubtitles()], ["Esc", m.shortcutEsc()],
                  ] as const).map(([key, label]) => (
                    <SettingsRow key={key} label={label}><kbd className="text-xs text-neutral-500">{key}</kbd></SettingsRow>
                  ))}
                </SettingsGroup>
              </>
            )}
          </>
        )}
      </div>
    </div>
  );
}

function SyncButton() {
  const syncing = useRadio((s) => !!s.syncProgress || !!s.status?.syncing);
  return <button type="button" className={settingsControl} disabled={syncing} onClick={() => useRadio.getState().syncNow()}>{syncing ? m.syncBusy() : m.syncNow()}</button>;
}

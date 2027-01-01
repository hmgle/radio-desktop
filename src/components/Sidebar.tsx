import type { ReactNode } from "react";
import { useShallow } from "zustand/react/shallow";
import { errorText } from "../i18n";
import { messages as m } from "../locales";
import { useRadio, type Source } from "../store";
import { usePodcast } from "../stores/podcast";
import { useRecording } from "../stores/recording";
import { SETTINGS_CATEGORIES, useSettingsNav, type SettingsCategoryId } from "./settingsNav";

function Icon({ children, viewBox = "0 0 20 20", fill = "none", strokeWidth = "1.6", cls = "h-4 w-4" }: { children: ReactNode; viewBox?: string; fill?: string; strokeWidth?: string; cls?: string }) {
  return (
    <span aria-hidden="true" className="flex h-4 w-4 shrink-0 items-center justify-center">
      <svg viewBox={viewBox} fill={fill} stroke={fill === "none" ? "currentColor" : "none"} strokeWidth={strokeWidth} className={cls}>
        {children}
      </svg>
    </span>
  );
}

const ICONS = {
  globe: <Icon><circle cx="10" cy="10" r="7.5" /><path d="M2.5 10h15M10 2.5a11 11 0 0 1 0 15M10 2.5a11 11 0 0 0 0 15" /></Icon>,
  heart: <Icon><path d="M10 16.5s-6.5-4-6.5-8.3A3.7 3.7 0 0 1 10 5.8a3.7 3.7 0 0 1 6.5 2.4c0 4.3-6.5 8.3-6.5 8.3z" strokeLinejoin="round" /></Icon>,
  clock: <Icon><circle cx="10" cy="10" r="7.5" /><path d="M10 6v4.2l2.8 1.8" strokeLinecap="round" strokeLinejoin="round" /></Icon>,
  edit: <Icon><path d="M13.5 3.5l3 3L7 16H4v-3l9.5-9.5z" strokeLinejoin="round" /></Icon>,
  playlist: <Icon><path d="M3.5 5.5h13M3.5 10h9.5M3.5 14.5h7.5" strokeLinecap="round" /><circle cx="15" cy="13.5" r="2" /></Icon>,
  recording: <Icon><circle cx="10" cy="10" r="6.5" /><circle cx="10" cy="10" r="2.6" fill="currentColor" stroke="none" /></Icon>,
  podcast: <Icon><circle cx="10" cy="9" r="1.8" fill="currentColor" stroke="none" /><path d="M7 12a4.3 4.3 0 1 1 6 0M4.5 14.5a7.5 7.5 0 1 1 11 0M10 11v6.5" strokeLinecap="round" /></Icon>,
  compass: <Icon><circle cx="10" cy="10" r="7.5" /><polygon points="13 7 11.2 11.2 7 13 8.8 8.8 13 7" fill="currentColor" stroke="none" /></Icon>,
  library: <Icon><path d="M4 4.5h12v11H4zM8 4.5v11M12 4.5v11" strokeLinejoin="round" /></Icon>,
  queue: <Icon><path d="M3.5 5.5h13M3.5 10h13M3.5 14.5h8.5" strokeLinecap="round" /></Icon>,
  download: <Icon><path d="M10 3.5v9m0 0-3.2-3.2M10 12.5l3.2-3.2M4 16h12" strokeLinecap="round" strokeLinejoin="round" /></Icon>,
  localAudio: <Icon><path d="M3.5 6.5A1.5 1.5 0 0 1 5 5h3.4l1.5 1.5H15A1.5 1.5 0 0 1 16.5 8v6.5A1.5 1.5 0 0 1 15 16H5a1.5 1.5 0 0 1-1.5-1.5V6.5z" strokeLinejoin="round" /><path d="M9.5 13a1.2 1.2 0 1 1-1.2-1.2V9.2l3.2-.7v3.3a1.2 1.2 0 1 1-1.2-1.2" strokeLinecap="round" strokeLinejoin="round" /></Icon>,
  plus: <Icon strokeWidth="1.8"><path d="M10 4.5v11M4.5 10h11" strokeLinecap="round" /></Icon>,
  play: <Icon fill="currentColor" cls="h-3.5 w-3.5"><path d="M6.5 4.8v10.4a.5.5 0 0 0 .77.42l8.2-5.2a.5.5 0 0 0 0-.84l-8.2-5.2a.5.5 0 0 0-.77.42z" /></Icon>,
  settings: <Icon><circle cx="10" cy="10" r="2.6" /><path d="M10 2.5v2M10 15.5v2M2.5 10h2M15.5 10h2M4.7 4.7l1.4 1.4M13.9 13.9l1.4 1.4M15.3 4.7l-1.4 1.4M6.1 13.9l-1.4 1.4" strokeLinecap="round" /></Icon>,
  arrowLeft: <Icon><path d="M12.5 4.5 7 10l5.5 5.5" strokeLinecap="round" strokeLinejoin="round" /></Icon>,
  sliders: <Icon><path d="M3.5 6h13M3.5 10h13M3.5 14h13" strokeLinecap="round" /><circle cx="7" cy="6" r="1.5" fill="currentColor" stroke="none" /><circle cx="13" cy="10" r="1.5" fill="currentColor" stroke="none" /><circle cx="9" cy="14" r="1.5" fill="currentColor" stroke="none" /></Icon>,
  playback: <Icon><circle cx="10" cy="10" r="7.5" /><path d="M8.5 7.2v5.6l4.5-2.8-4.5-2.8z" fill="currentColor" stroke="none" /></Icon>,
  subtitles: <Icon><rect x="3" y="4.5" width="14" height="11" rx="2" /><path d="M6.5 10.5h3M11.5 10.5h2M6.5 13h2M10.5 13h3" strokeLinecap="round" /></Icon>,
  translation: <Icon><path d="M3.5 5.5h7M7 4v1.5M5 5.5c.6 2.5 2.2 4.5 4.2 5.8M9 5.5c-.7 2.5-2.4 4.5-4.8 5.8" strokeLinecap="round" strokeLinejoin="round" /><path d="M11 15.5l2.5-6.5 2.5 6.5M11.8 13.5h3.4" strokeLinecap="round" strokeLinejoin="round" /></Icon>,
  storage: <Icon><ellipse cx="10" cy="5.5" rx="6" ry="2.2" /><path d="M4 5.5v9c0 1.2 2.7 2.2 6 2.2s6-1 6-2.2v-9M4 10c0 1.2 2.7 2.2 6 2.2s6-1 6-2.2" /></Icon>,
  info: <Icon><circle cx="10" cy="10" r="7.5" /><path d="M10 9.2v4.3" strokeLinecap="round" /><circle cx="10" cy="6.6" r="0.9" fill="currentColor" stroke="none" /></Icon>,
};

const SETTINGS_CATEGORY_ICONS: Record<SettingsCategoryId, ReactNode> = {
  general: ICONS.sliders,
  playback: ICONS.playback,
  podcast: ICONS.podcast,
  subtitles: ICONS.subtitles,
  translation: ICONS.translation,
  storage: ICONS.storage,
  network: ICONS.globe,
  about: ICONS.info,
};

export function Sidebar({ onAddStation, onPlayURL, onAddPodcast }: { onAddStation: () => void; onPlayURL: () => void; onAddPodcast?: () => void }) {
  const recordingActive = useRecording((s) => s.state.active);
  const queueCount = usePodcast((s) => s.queue.length);
  const activeDownloads = usePodcast((s) => {
    let n = 0;
    for (let i = 0; i < s.downloads.length; i++) {
      const st = s.downloads[i]!.downloadState;
      if (st === "downloading" || st === "queued") n++;
    }
    return n;
  });
  const { settingsOpen, source, setSource, status, syncProgress, lastSyncResult, syncNow } = useRadio(
    useShallow((s) => ({
      settingsOpen: s.settingsOpen,
      source: s.source,
      setSource: s.setSource,
      status: s.status,
      syncProgress: s.syncProgress,
      lastSyncResult: s.lastSyncResult,
      syncNow: s.syncNow,
    })),
  );

  const radioItems: { key: Source; label: string; icon: ReactNode; badge?: number; liveDot?: boolean }[] = [
    { key: "all", label: m.all(), icon: ICONS.globe },
    { key: "favorites", label: m.favorite(), icon: ICONS.heart },
    { key: "history", label: m.history(), icon: ICONS.clock },
    { key: "custom", label: m.customStations(), icon: ICONS.edit },
    { key: "subscriptions", label: m.stationSubscriptions(), icon: ICONS.playlist },
    { key: "recordings", label: m.recordingNav(), icon: ICONS.recording, liveDot: recordingActive },
  ];
  const podcastItems: { key: Source; label: string; icon: ReactNode; badge?: number }[] = [
    { key: "podcast-subscriptions", label: m.podcastSubscriptions(), icon: ICONS.podcast },
    { key: "podcast-discover", label: m.podcastDiscover(), icon: ICONS.compass },
    { key: "podcast-library", label: m.podcastLibrary(), icon: ICONS.library },
    { key: "podcast-queue", label: m.podcastQueue(), icon: ICONS.queue, badge: queueCount || undefined },
    { key: "podcast-downloads", label: m.podcastDownloads(), icon: ICONS.download, badge: activeDownloads || undefined },
    { key: "podcast-local", label: m.localAudioNav(), icon: ICONS.localAudio },
  ];

  const { category: settingsCategory, searchQuery: settingsSearchQuery, setCategory: setSettingsCategory } = useSettingsNav(
    useShallow((s) => ({ category: s.category, searchQuery: s.searchQuery, setCategory: s.setCategory })),
  );
  const settingsSearching = settingsSearchQuery.trim().length > 0;

  const lastSync = status?.lastSyncAt ? new Date(status.lastSyncAt * 1000) : null;
  const syncing = Boolean(syncProgress || status?.syncing);
  const idleRow = "text-neutral-600 hover:bg-neutral-200/60 dark:text-neutral-300 dark:hover:bg-neutral-800";

  const renderNav = (title: string, items: typeof radioItems, bordered = false) => (
    <nav aria-label={title} className={`flex flex-col gap-0.5 p-2 ${bordered ? "border-t border-neutral-200 dark:border-neutral-800" : "pt-3"}`}>
      <p className="px-2.5 pb-1 text-[10px] font-semibold uppercase tracking-wider text-neutral-400 dark:text-neutral-500">{title}</p>
      {items.map((item) => (
        <button
          key={item.key}
          type="button"
          onClick={() => {
            if (item.key === "podcast-subscriptions") void usePodcast.getState().openShow(null);
            setSource(item.key);
          }}
          aria-current={!settingsOpen && source === item.key ? "page" : undefined}
          className={`flex items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[13px] transition-colors ${
            !settingsOpen && source === item.key ? "bg-[var(--accent)]/10 font-medium text-[var(--accent)]" : idleRow
          }`}
        >
          {item.icon}
          <span className="min-w-0 flex-1 truncate">{item.label}</span>
          {item.liveDot && <span aria-hidden="true" className="h-2 w-2 shrink-0 animate-pulse rounded-full bg-red-500" />}
          {item.badge !== undefined && (
            <span className="rounded-full bg-[var(--accent)]/15 px-1.5 text-[10px] font-medium tabular-nums text-[var(--accent)]">
              {item.badge}
            </span>
          )}
        </button>
      ))}
    </nav>
  );

  if (settingsOpen) {
    return (
      <aside className="flex min-h-0 w-44 shrink-0 flex-col border-r border-neutral-200 bg-white/60 dark:border-neutral-800 dark:bg-neutral-900/40">
        <div className="sidebar-navigation min-h-0 flex-1 overflow-y-auto">
          <div className="p-2 pt-3">
            <button
              type="button"
              onClick={() => useRadio.getState().openSettings(false)}
              className={`flex w-full items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[13px] font-medium transition-colors ${idleRow}`}
            >
              {ICONS.arrowLeft}
              <span className="min-w-0 flex-1 truncate">{m.settingsBack()}</span>
            </button>
          </div>

          <nav aria-label={m.settings()} className="flex flex-col gap-0.5 border-t border-neutral-200 p-2 dark:border-neutral-800">
            <p className="px-2.5 pb-1 text-[10px] font-semibold uppercase tracking-wider text-neutral-400 dark:text-neutral-500">{m.settings()}</p>
            {SETTINGS_CATEGORIES.map((item) => {
              const active = !settingsSearching && settingsCategory === item.id;
              return (
                <button
                  key={item.id}
                  type="button"
                  onClick={() => setSettingsCategory(item.id)}
                  aria-current={active ? "page" : undefined}
                  className={`flex items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[13px] transition-colors ${
                    active ? "bg-[var(--accent)]/10 font-medium text-[var(--accent)]" : idleRow
                  }`}
                >
                  {SETTINGS_CATEGORY_ICONS[item.id]}
                  <span className="min-w-0 flex-1 truncate">{item.label()}</span>
                </button>
              );
            })}
          </nav>
        </div>
      </aside>
    );
  }

  return (
    <aside className="flex min-h-0 w-44 shrink-0 flex-col border-r border-neutral-200 bg-white/60 dark:border-neutral-800 dark:bg-neutral-900/40">
      <div className="sidebar-navigation min-h-0 flex-1 overflow-y-auto">
        {renderNav(m.radioSection(), radioItems)}
        {renderNav(m.podcastsSection(), podcastItems, true)}

        <div className="sidebar-actions mt-1 flex flex-col gap-0.5 border-t border-neutral-200 p-2 dark:border-neutral-800">
          {[
            [ICONS.plus, m.addStation(), onAddStation],
            [ICONS.play, m.playLink(), onPlayURL],
            [ICONS.plus, m.podcastAddFeed(), () => (onAddPodcast ? onAddPodcast() : useRadio.getState().openDialog("add-podcast"))],
          ].map(([icon, label, fn], i) => (
            <button key={i} type="button" onClick={fn as () => void} className={`flex items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[13px] ${idleRow}`}>
              {icon as ReactNode}
              <span className="truncate">{label as string}</span>
            </button>
          ))}
        </div>

        <button
          type="button"
          onClick={() => useRadio.getState().openSettings(true)}
          aria-current={settingsOpen ? "page" : undefined}
          className={`sidebar-settings mx-2 mb-3 flex w-[calc(100%_-_1rem)] items-center gap-2 rounded-lg px-2.5 py-2 text-left text-sm ${
            settingsOpen ? "bg-[var(--accent)]/10 font-medium text-[var(--accent)]" : idleRow
          }`}
        >
          {ICONS.settings}
          <span>{m.settings()}</span>
        </button>
      </div>

      <div className="shrink-0 break-words border-t border-neutral-200 p-3 text-[11px] leading-relaxed text-neutral-500 dark:border-neutral-800 dark:text-neutral-400">
        {syncProgress ? (
          <p className="text-[var(--accent)]">{m.syncProgress(syncProgress.accepted)}</p>
        ) : syncing ? (
          <p className="text-[var(--accent)]">{m.syncing()}</p>
        ) : lastSyncResult?.error ? (
          <p className="text-red-500" title={lastSyncResult.error}>{m.syncFailed(errorText(lastSyncResult.error))}</p>
        ) : (
          <p>
            {m.catalogCount(status?.catalogSize ?? 0)}
            {lastSync && <span className="block text-neutral-400 dark:text-neutral-500">{m.updated(lastSync)}</span>}
          </p>
        )}
        <button
          type="button"
          onClick={syncNow}
          disabled={syncing}
          className="mt-1.5 w-full rounded-md border border-neutral-300 py-1 hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800"
        >
          {syncing ? m.syncBusy() : m.syncNow()}
        </button>
      </div>
    </aside>
  );
}

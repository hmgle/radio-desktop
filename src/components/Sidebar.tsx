import type { ReactNode } from "react";
import { errorText } from "../i18n";
import { messages as m } from "../locales";
import { useRadio, type Source } from "../store";
import { usePodcast } from "../stores/podcast";

function NavIcon({ children }: { children: ReactNode }) {
  return (
    <span aria-hidden="true" className="flex h-4 w-4 shrink-0 items-center justify-center">
      {children}
    </span>
  );
}

const ICONS = {
  globe: (
    <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.6" className="h-4 w-4">
      <circle cx="10" cy="10" r="7.5" />
      <path d="M2.5 10h15M10 2.5a11 11 0 0 1 0 15M10 2.5a11 11 0 0 0 0 15" />
    </svg>
  ),
  heart: (
    <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.6" className="h-4 w-4">
      <path d="M10 16.5s-6.5-4-6.5-8.3A3.7 3.7 0 0 1 10 5.8a3.7 3.7 0 0 1 6.5 2.4c0 4.3-6.5 8.3-6.5 8.3z" strokeLinejoin="round" />
    </svg>
  ),
  clock: (
    <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.6" className="h-4 w-4">
      <circle cx="10" cy="10" r="7.5" />
      <path d="M10 6v4.2l2.8 1.8" strokeLinecap="round" strokeLinejoin="round" />
    </svg>
  ),
  edit: (
    <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.6" className="h-4 w-4">
      <path d="M13.5 3.5l3 3L7 16H4v-3l9.5-9.5z" strokeLinejoin="round" />
    </svg>
  ),
  playlist: (
    <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.6" className="h-4 w-4">
      <path d="M3.5 5.5h13M3.5 10h9.5M3.5 14.5h7.5" strokeLinecap="round" />
      <circle cx="15" cy="13.5" r="2" />
    </svg>
  ),
  podcast: (
    <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.6" className="h-4 w-4">
      <circle cx="10" cy="9" r="1.8" fill="currentColor" stroke="none" />
      <path d="M7 12a4.3 4.3 0 1 1 6 0M4.5 14.5a7.5 7.5 0 1 1 11 0M10 11v6.5" strokeLinecap="round" />
    </svg>
  ),
  compass: (
    <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.6" className="h-4 w-4">
      <circle cx="10" cy="10" r="7.5" />
      <polygon points="13 7 11.2 11.2 7 13 8.8 8.8 13 7" fill="currentColor" stroke="none" />
    </svg>
  ),
  library: (
    <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.6" className="h-4 w-4">
      <path d="M4 4.5h12v11H4zM8 4.5v11M12 4.5v11" strokeLinejoin="round" />
    </svg>
  ),
  queue: (
    <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.6" className="h-4 w-4">
      <path d="M3.5 5.5h13M3.5 10h13M3.5 14.5h8.5" strokeLinecap="round" />
    </svg>
  ),
  download: (
    <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.6" className="h-4 w-4">
      <path d="M10 3.5v9m0 0-3.2-3.2M10 12.5l3.2-3.2M4 16h12" strokeLinecap="round" strokeLinejoin="round" />
    </svg>
  ),
  localAudio: (
    <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.6" className="h-4 w-4">
      <path d="M3.5 6.5A1.5 1.5 0 0 1 5 5h3.4l1.5 1.5H15A1.5 1.5 0 0 1 16.5 8v6.5A1.5 1.5 0 0 1 15 16H5a1.5 1.5 0 0 1-1.5-1.5V6.5z" strokeLinejoin="round" />
      <path d="M9.5 13a1.2 1.2 0 1 1-1.2-1.2V9.2l3.2-.7v3.3a1.2 1.2 0 1 1-1.2-1.2" strokeLinecap="round" strokeLinejoin="round" />
    </svg>
  ),
  plus: (
    <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.8" className="h-4 w-4">
      <path d="M10 4.5v11M4.5 10h11" strokeLinecap="round" />
    </svg>
  ),
  play: (
    <svg viewBox="0 0 20 20" fill="currentColor" className="h-3.5 w-3.5">
      <path d="M6.5 4.8v10.4a.5.5 0 0 0 .77.42l8.2-5.2a.5.5 0 0 0 0-.84l-8.2-5.2a.5.5 0 0 0-.77.42z" />
    </svg>
  ),
  settings: (
    <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.6" className="h-4 w-4">
      <circle cx="10" cy="10" r="2.6" />
      <path d="M10 2.5v2M10 15.5v2M2.5 10h2M15.5 10h2M4.7 4.7l1.4 1.4M13.9 13.9l1.4 1.4M15.3 4.7l-1.4 1.4M6.1 13.9l-1.4 1.4" strokeLinecap="round" />
    </svg>
  ),
};

export function Sidebar(props: {
  onAddStation: () => void;
  onPlayURL: () => void;
  onAddPodcast?: () => void;
}) {
  const RADIO_SOURCES: { key: Source; label: string; icon: ReactNode }[] = [
    { key: "all", label: m.all(), icon: ICONS.globe },
    { key: "favorites", label: m.favorite(), icon: ICONS.heart },
    { key: "history", label: m.history(), icon: ICONS.clock },
    { key: "custom", label: m.customStations(), icon: ICONS.edit },
    { key: "subscriptions", label: m.stationSubscriptions(), icon: ICONS.playlist },
  ];

  const queueCount = usePodcast((s) => s.queue.length);
  const activeDownloads = usePodcast((s) => {
    let count = 0;
    for (let i = 0; i < s.downloads.length; i++) {
      const st = s.downloads[i]!.downloadState;
      if (st === "downloading" || st === "queued") count++;
    }
    return count;
  });

  const PODCAST_SOURCES: { key: Source; label: string; icon: ReactNode; badge?: number }[] = [
    { key: "podcast-subscriptions", label: m.podcastSubscriptions(), icon: ICONS.podcast },
    { key: "podcast-discover", label: m.podcastDiscover(), icon: ICONS.compass },
    { key: "podcast-library", label: m.podcastLibrary(), icon: ICONS.library },
    { key: "podcast-queue", label: m.podcastQueue(), icon: ICONS.queue, badge: queueCount || undefined },
    { key: "podcast-downloads", label: m.podcastDownloads(), icon: ICONS.download, badge: activeDownloads || undefined },
    { key: "podcast-local", label: m.localAudioNav(), icon: ICONS.localAudio },
  ];

  const settingsOpen = useRadio((s) => s.settingsOpen);
  const source = useRadio((s) => s.source);
  const setSource = useRadio((s) => s.setSource);
  const status = useRadio((s) => s.status);
  const syncProgress = useRadio((s) => s.syncProgress);
  const lastSyncResult = useRadio((s) => s.lastSyncResult);
  const syncNow = useRadio((s) => s.syncNow);

  const catalogSize = status?.catalogSize ?? 0;
  const lastSync = status?.lastSyncAt ? new Date(status.lastSyncAt * 1000) : null;
  const syncing = !!syncProgress || !!status?.syncing;

  const navBtn = (item: { key: Source; label: string; icon: ReactNode; badge?: number }) => (
    <button
      key={item.key}
      type="button"
      onClick={() => {
        if (item.key === "podcast-subscriptions") {
          void usePodcast.getState().openShow(null);
        }
        setSource(item.key);
      }}
      aria-current={!settingsOpen && source === item.key ? "page" : undefined}
      className={`flex items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[13px] transition-colors ${
        !settingsOpen && source === item.key
          ? "bg-[var(--accent)]/10 font-medium text-[var(--accent)]"
          : "text-neutral-600 hover:bg-neutral-200/60 dark:text-neutral-300 dark:hover:bg-neutral-800"
      }`}
    >
      <NavIcon>{item.icon}</NavIcon>
      <span className="min-w-0 flex-1 truncate">{item.label}</span>
      {item.badge !== undefined && (
        <span className="rounded-full bg-[var(--accent)]/15 px-1.5 text-[10px] font-medium tabular-nums text-[var(--accent)]">
          {item.badge}
        </span>
      )}
    </button>
  );

  return (
    <aside className="flex min-h-0 w-44 shrink-0 flex-col border-r border-neutral-200 bg-white/60 dark:border-neutral-800 dark:bg-neutral-900/40">
      <div className="sidebar-navigation min-h-0 flex-1 overflow-y-auto">
        <nav aria-label={m.radioSection()} className="flex flex-col gap-0.5 p-2 pt-3">
          <p className="px-2.5 pb-1 text-[10px] font-semibold uppercase tracking-wider text-neutral-400 dark:text-neutral-500">
            {m.radioSection()}
          </p>
          {RADIO_SOURCES.map(navBtn)}
        </nav>

        <nav aria-label={m.podcastsSection()} className="flex flex-col gap-0.5 border-t border-neutral-200 p-2 dark:border-neutral-800">
          <p className="px-2.5 pb-1 text-[10px] font-semibold uppercase tracking-wider text-neutral-400 dark:text-neutral-500">
            {m.podcastsSection()}
          </p>
          {PODCAST_SOURCES.map(navBtn)}
        </nav>

        <div className="sidebar-actions mt-1 flex flex-col gap-0.5 border-t border-neutral-200 p-2 dark:border-neutral-800">
          <button
            type="button"
            onClick={props.onAddStation}
            className="flex items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[13px] text-neutral-600 hover:bg-neutral-200/60 dark:text-neutral-300 dark:hover:bg-neutral-800"
          >
            <NavIcon>{ICONS.plus}</NavIcon>
            <span className="truncate">{m.addStation()}</span>
          </button>
          <button
            type="button"
            onClick={props.onPlayURL}
            className="flex items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[13px] text-neutral-600 hover:bg-neutral-200/60 dark:text-neutral-300 dark:hover:bg-neutral-800"
          >
            <NavIcon>{ICONS.play}</NavIcon>
            <span className="truncate">{m.playLink()}</span>
          </button>
          <button
            type="button"
            onClick={() => (props.onAddPodcast ? props.onAddPodcast() : useRadio.getState().openDialog("add-podcast"))}
            className="flex items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[13px] text-neutral-600 hover:bg-neutral-200/60 dark:text-neutral-300 dark:hover:bg-neutral-800"
          >
            <NavIcon>{ICONS.plus}</NavIcon>
            <span className="truncate">{m.podcastAddFeed()}</span>
          </button>
        </div>

        <button
          type="button"
          onClick={() => useRadio.getState().openSettings(true)}
          aria-current={settingsOpen ? "page" : undefined}
          className={`sidebar-settings mx-2 mb-3 flex w-[calc(100%_-_1rem)] items-center gap-2 rounded-lg px-2.5 py-2 text-left text-sm ${
            settingsOpen
              ? "bg-[var(--accent)]/10 font-medium text-[var(--accent)]"
              : "text-neutral-600 hover:bg-neutral-200/60 dark:text-neutral-300 dark:hover:bg-neutral-800"
          }`}
        >
          <NavIcon>{ICONS.settings}</NavIcon>
          <span>{m.settings()}</span>
        </button>
      </div>

      <div className="shrink-0 break-words border-t border-neutral-200 p-3 text-[11px] leading-relaxed text-neutral-500 dark:border-neutral-800 dark:text-neutral-400">
        {syncProgress ? (
          <p className="text-[var(--accent)]">{m.syncProgress(syncProgress.accepted)}</p>
        ) : syncing ? (
          <p className="text-[var(--accent)]">{m.syncing()}</p>
        ) : lastSyncResult?.error ? (
          <p className="text-red-500" title={lastSyncResult.error}>
            {m.syncFailed(errorText(lastSyncResult.error))}
          </p>
        ) : (
          <p>
            {m.catalogCount(catalogSize)}
            {lastSync && (
              <span className="block text-neutral-400 dark:text-neutral-500">{m.updated(lastSync)}</span>
            )}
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

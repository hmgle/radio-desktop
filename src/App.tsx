import { lazy, Suspense, useEffect } from "react";
import { currentWindow } from "mygo-runtime";
import { useLocale } from "./i18n";
import { isPodcastSource, useRadio } from "./store";
import { useSettings } from "./settings";
import { useLiveSubtitles } from "./stores/liveSubtitles";
import { player } from "./player";
import { Sidebar } from "./components/Sidebar";
import { FilterBar } from "./components/FilterBar";
import { StationList } from "./components/StationList";
import { PlayerBar } from "./components/PlayerBar";
import { PodcastSubtitleBar } from "./components/podcast/PodcastSubtitleBar";
import { AddStationDialog, DeepLinkConfirmDialog, PlayURLDialog } from "./components/Dialogs";
import { StationSubscriptionsView } from "./components/StationSubscriptionsView";
import { SubscribeM3UDialog } from "./components/SubscribeM3UDialog";
import { CaptionPublisher } from "./utils/captionPublisher";
import { TitleBar } from "./components/TitleBar";
import { Toast } from "./components/Toast";
import {
  AddPodcastDialog,
  PodcastPreviewDialog,
  PodcastShowSettingsDialog,
} from "./components/podcast/PodcastDialogs";

const LazySettingsPage = lazy(() =>
  import("./components/SettingsPage").then((m) => ({ default: m.SettingsPage })),
);
const LazyNowPlayingLayer = lazy(() =>
  import("./components/NowPlayingLayer").then((m) => ({ default: m.NowPlayingLayer })),
);
const LazyZenMode = lazy(() =>
  import("./components/ZenMode").then((m) => ({ default: m.ZenMode })),
);
const LazyPodcastView = lazy(() =>
  import("./components/podcast/PodcastView").then((m) => ({ default: m.PodcastView })),
);

/** 0-DOM leaf component so ICY track title & playState changes never re-render <App>. */
function WindowTitleSync() {
  const mediaKind = useRadio((s) => s.mediaKind);
  const titleStation = useRadio((s) => s.station?.name);
  const titleEpisode = useRadio((s) => s.episode?.title);
  const titleShow = useRadio((s) => s.episode?.feedTitle);
  const titleTrack = useRadio((s) => s.title);
  const titlePlaying = useRadio((s) => s.playState === "playing");

  useEffect(() => {
    let title = "Radio Desktop";
    if (mediaKind === "podcast" && titleEpisode) {
      title = titleShow ? `${titleEpisode} - ${titleShow} — Radio Desktop` : `${titleEpisode} — Radio Desktop`;
    } else if (titleStation) {
      title = titlePlaying && titleTrack ? `${titleTrack} - ${titleStation}` : titleStation;
      title += " — Radio Desktop";
    }
    currentWindow.setTitle(title).catch(() => {});
  }, [mediaKind, titleStation, titleEpisode, titleShow, titleTrack, titlePlaying]);

  return null;
}

function NowPlayingHost() {
  const open = useRadio((s) => s.nowPlayingOpen);
  if (!open) return null;
  return (
    <Suspense fallback={null}>
      <LazyNowPlayingLayer />
    </Suspense>
  );
}

function ZenModeHost() {
  const open = useRadio((s) => s.zenOpen);
  if (!open) return null;
  return (
    <Suspense fallback={null}>
      <LazyZenMode />
    </Suspense>
  );
}

export default function App() {
  useLocale();
  const settingsOpen = useRadio((s) => s.settingsOpen);
  const source = useRadio((s) => s.source);
  const init = useRadio((s) => s.init);
  const dialog = useRadio((s) => s.dialog);
  const openDialog = useRadio((s) => s.openDialog);
  const podcastViewActive = isPodcastSource(source);
  const subscriptionsViewActive = source === "subscriptions";

  useEffect(() => {
    void init();
  }, [init]);

  // Global shortcuts: Space play/pause, Cmd/Ctrl+F search (also dismisses Now Playing),
  // Cmd/Ctrl+,/N/L navigation, Alt+Left/Right & [/] podcast seek/speed.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const el = e.target as HTMLElement;
      const interactive =
        el.closest?.('input, textarea, select, button, summary, a[href], [role="button"]') || el.isContentEditable;
      const state = useRadio.getState();
      const key = e.key.toLowerCase();
      const command = (e.metaKey || e.ctrlKey) && !e.shiftKey && !e.altKey;
      const navigation = command && [",", "n", "l", "f"].includes(key);
      const closeSettings = e.key === "Escape" && state.settingsOpen;
      const togglePlayback = e.code === "Space" && !interactive && !state.settingsOpen;
      const podcastSkip =
        state.mediaKind === "podcast" &&
        state.episode &&
        e.altKey &&
        !e.metaKey &&
        !e.ctrlKey &&
        (e.key === "ArrowLeft" || e.key === "ArrowRight");
      const podcastSpeed =
        state.mediaKind === "podcast" &&
        state.episode &&
        !interactive &&
        !e.metaKey &&
        !e.ctrlKey &&
        !e.altKey &&
        (e.key === "[" || e.key === "]");
      const podcastSubtitles =
        state.mediaKind === "podcast" &&
        state.episode &&
        !state.podcastEphemeral &&
        !interactive &&
        !state.settingsOpen &&
        !e.metaKey &&
        !e.ctrlKey &&
        !e.altKey &&
        !e.shiftKey &&
        (key === "c" || key === "z");
      const liveRadioSubtitles =
        state.mediaKind === "radio" &&
        state.station !== null &&
        !interactive &&
        !state.settingsOpen &&
        !e.metaKey &&
        !e.ctrlKey &&
        !e.altKey &&
        !e.shiftKey &&
        (key === "c" || (key === "z" && useLiveSubtitles.getState().state.active));

      if (
        !navigation &&
        !closeSettings &&
        !togglePlayback &&
        !podcastSkip &&
        !podcastSpeed &&
        !podcastSubtitles &&
        !liveRadioSubtitles
      )
        return;

      // Allow Cmd/Ctrl+F (and other top-level navigation commands) to dismiss NowPlayingLayer,
      // while blocking when a real form/confirmation modal dialog is open.
      const blockingModal = document.querySelector('[role="dialog"][aria-modal="true"]:not([data-now-playing="true"])');
      if (state.dialog || blockingModal) return;

      if (podcastSkip) {
        e.preventDefault();
        state.skipPodcast(e.key === "ArrowLeft" ? -state.skipBack : state.skipForward);
        return;
      }
      if (podcastSpeed) {
        e.preventDefault();
        const cur = player.getPlaybackRate();
        state.setPodcastRate(e.key === "[" ? cur - 0.25 : cur + 0.25);
        return;
      }
      if (podcastSubtitles) {
        e.preventDefault();
        if (key === "z") {
          state.openZen(!state.zenOpen);
          return;
        }
        const cur = useSettings.getState().value.subtitleShowBar;
        void useSettings.getState().update({ subtitleShowBar: !cur });
        return;
      }
      if (liveRadioSubtitles) {
        e.preventDefault();
        if (key === "z") {
          state.openZen(!state.zenOpen);
          return;
        }
        void state.toggleLiveSubtitles();
        return;
      }
      if (command && key === ",") {
        e.preventDefault();
        state.openSettings(true);
        return;
      }
      if (command && (key === "n" || key === "l")) {
        e.preventDefault();
        state.openDialog(key === "n" ? "add" : "url");
        return;
      }
      if (closeSettings) {
        state.openSettings(false);
        return;
      }
      if (togglePlayback && !state.nowPlayingOpen) {
        e.preventDefault();
        useRadio.getState().togglePlay();
        return;
      }
      if (command && key === "f") {
        e.preventDefault();
        state.openSettings(false);
        requestAnimationFrame(() => {
          const current = useRadio.getState();
          const modal = document.querySelector('[role="dialog"][aria-modal="true"]');
          if (current.settingsOpen || current.nowPlayingOpen || current.dialog || modal) return;
          const inputs = [...document.querySelectorAll<HTMLInputElement>('input[data-search-input="true"], #search-input')];
          const input = inputs.find((el) => !el.closest("[hidden]") && !el.disabled) ?? null;
          input?.focus();
          input?.select();
        });
      }
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, []);

  // Flush pending preferences & podcast progress when unloading.
  useEffect(() => {
    const onBeforeUnload = () => {
      void useRadio.getState().flushVolume();
      void useRadio.getState().flushPodcastProgress(false);
      player.stop();
    };
    window.addEventListener("beforeunload", onBeforeUnload);
    return () => window.removeEventListener("beforeunload", onBeforeUnload);
  }, []);

  return (
    <div className="flex h-full flex-col">
      <WindowTitleSync />
      <TitleBar />
      <div className="flex min-h-0 flex-1">
        <Sidebar
          onAddStation={() => openDialog("add")}
          onPlayURL={() => openDialog("url")}
          onAddPodcast={() => openDialog("add-podcast")}
        />
        <main tabIndex={-1} className="flex min-w-0 flex-1 flex-col">
          <div className="flex min-h-0 flex-1 flex-col" hidden={settingsOpen || podcastViewActive || subscriptionsViewActive}>
            <FilterBar />
            {!podcastViewActive && !subscriptionsViewActive && <StationList />}
          </div>
          {!settingsOpen && subscriptionsViewActive && <StationSubscriptionsView />}
          {!settingsOpen && podcastViewActive && (
            <Suspense fallback={null}>
              <LazyPodcastView />
            </Suspense>
          )}
          {settingsOpen && (
            <Suspense fallback={null}>
              <LazySettingsPage />
            </Suspense>
          )}
        </main>
      </div>
      <PodcastSubtitleBar />
      <PlayerBar />
      <NowPlayingHost />
      <ZenModeHost />
      <CaptionPublisher />
      <Toast />
      {dialog === "add" && <AddStationDialog onClose={() => openDialog(null)} />}
      {dialog === "url" && <PlayURLDialog onClose={() => openDialog(null)} />}
      {dialog === "add-podcast" && <AddPodcastDialog onClose={() => openDialog(null)} />}
      {dialog === "add-playlist" && <SubscribeM3UDialog onClose={() => openDialog(null)} />}
      <PodcastPreviewDialog />
      <PodcastShowSettingsDialog />
      <DeepLinkConfirmDialog />
    </div>
  );
}

import { lazy, Suspense, useEffect } from "react";
import { currentWindow } from "mygo-runtime";
import { useLocale } from "./i18n";
import { isPodcastSource, useRadio } from "./store";
import { useSettings } from "./settings";
import { isLiveAsrActive, useLiveSubtitles } from "./stores/liveSubtitles";
import { player } from "./player";
import { Sidebar } from "./components/Sidebar";
import { FilterBar } from "./components/FilterBar";
import { useSettingsNav } from "./components/settingsNav";
import { StationList } from "./components/StationList";
import { PlayerBar } from "./components/PlayerBar";
import { PodcastSubtitleBar } from "./components/podcast/PodcastSubtitleBar";
import { AddStationDialog, DeepLinkConfirmDialog, PlayURLDialog } from "./components/Dialogs";
import { StationSubscriptionsView } from "./components/StationSubscriptionsView";
import { RecordingsView } from "./components/RecordingsView";
import { SubscribeM3UDialog } from "./components/SubscribeM3UDialog";
import { CaptionPublisher } from "./utils/captionPublisher";
import { TitleBar } from "./components/TitleBar";
import { Toast } from "./components/Toast";
import { AddPodcastDialog, PodcastPreviewDialog, PodcastShowSettingsDialog } from "./components/podcast/PodcastDialogs";

const LazySettingsPage = lazy(() => import("./components/SettingsPage").then((m) => ({ default: m.SettingsPage })));
const LazyNowPlayingLayer = lazy(() => import("./components/NowPlayingLayer").then((m) => ({ default: m.NowPlayingLayer })));
const LazyZenMode = lazy(() => import("./components/ZenMode").then((m) => ({ default: m.ZenMode })));
const LazyPodcastView = lazy(() => import("./components/podcast/PodcastView").then((m) => ({ default: m.PodcastView })));

function WindowTitleSync() {
  const mediaKind = useRadio((s) => s.mediaKind);
  const titleStation = useRadio((s) => s.station?.name);
  const titleEpisode = useRadio((s) => s.episode?.title);
  const titleShow = useRadio((s) => s.episode?.feedTitle);
  const titleTrack = useRadio((s) => s.title);
  const titlePlaying = useRadio((s) => s.playState === "playing");

  useEffect(() => {
    const title =
      mediaKind === "podcast" && titleEpisode
        ? titleShow ? `${titleEpisode} - ${titleShow} — Radio Desktop` : `${titleEpisode} — Radio Desktop`
        : titleStation
          ? `${titlePlaying && titleTrack ? `${titleTrack} - ${titleStation}` : titleStation} — Radio Desktop`
          : "Radio Desktop";
    currentWindow.setTitle(title).catch(() => {});
  }, [mediaKind, titleStation, titleEpisode, titleShow, titleTrack, titlePlaying]);
  return null;
}

function NowPlayingHost() {
  return useRadio((s) => s.nowPlayingOpen) ? <Suspense fallback={null}><LazyNowPlayingLayer /></Suspense> : null;
}

function ZenModeHost() {
  return useRadio((s) => s.zenOpen) ? <Suspense fallback={null}><LazyZenMode /></Suspense> : null;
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
  const recordingsViewActive = source === "recordings";

  useEffect(() => {
    void init();
  }, [init]);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const el = e.target as HTMLElement;
      const interactive = Boolean(
        el.closest?.('input, textarea, select, button, summary, a[href], [role="button"]') || el.isContentEditable,
      );
      const st = useRadio.getState();
      const key = e.key.toLowerCase();
      const noMods = !e.metaKey && !e.ctrlKey && !e.altKey;
      const command = (e.metaKey || e.ctrlKey) && !e.shiftKey && !e.altKey;
      const hasPod = st.mediaKind === "podcast" && Boolean(st.episode);

      const podcastSkip = hasPod && e.altKey && !e.metaKey && !e.ctrlKey && (e.key === "ArrowLeft" || e.key === "ArrowRight");
      const podcastSpeed = hasPod && !interactive && noMods && (e.key === "[" || e.key === "]");
      const subKey = !interactive && !st.settingsOpen && noMods && !e.shiftKey;
      const podcastSubtitles = hasPod && !st.podcastEphemeral && subKey && (key === "c" || key === "z");
      const liveRadioSubtitles =
        st.mediaKind === "radio" && st.station !== null && subKey && (key === "c" || (key === "z" && isLiveAsrActive(useLiveSubtitles.getState().state)));
      const navigation = command && [",", "n", "l", "f"].includes(key);
      const closeSettings = e.key === "Escape" && st.settingsOpen;
      const togglePlayback = e.code === "Space" && !interactive && !st.settingsOpen;

      if (!navigation && !closeSettings && !togglePlayback && !podcastSkip && !podcastSpeed && !podcastSubtitles && !liveRadioSubtitles) return;
      if (st.dialog || document.querySelector('[role="dialog"][aria-modal="true"]:not([data-now-playing="true"])')) return;

      if (podcastSkip) {
        e.preventDefault();
        st.skipPodcast(e.key === "ArrowLeft" ? -st.skipBack : st.skipForward);
      } else if (podcastSpeed) {
        e.preventDefault();
        st.setPodcastRate(player.getPlaybackRate() + (e.key === "[" ? -0.25 : 0.25));
      } else if (podcastSubtitles || liveRadioSubtitles) {
        e.preventDefault();
        if (key === "z") st.openZen(!st.zenOpen);
        else if (podcastSubtitles) void useSettings.getState().update({ subtitleShowBar: !useSettings.getState().value.subtitleShowBar });
        else void st.toggleLiveSubtitles();
      } else if (command && key === ",") {
        e.preventDefault();
        st.openSettings(true);
      } else if (command && (key === "n" || key === "l")) {
        e.preventDefault();
        st.openDialog(key === "n" ? "add" : "url");
      } else if (closeSettings) {
        if (useSettingsNav.getState().searchQuery) {
          useSettingsNav.getState().setSearchQuery("");
        } else {
          st.openSettings(false);
        }
      } else if (togglePlayback && !st.nowPlayingOpen) {
        e.preventDefault();
        st.togglePlay();
      } else if (command && key === "f") {
        e.preventDefault();
        if (st.settingsOpen) {
          const settingsInput = document.querySelector<HTMLInputElement>('input[data-settings-search="true"]');
          if (settingsInput) {
            settingsInput.focus();
            settingsInput.select();
            return;
          }
        }
        st.openSettings(false);
        requestAnimationFrame(() => {
          const cur = useRadio.getState();
          if (cur.settingsOpen || cur.nowPlayingOpen || cur.dialog || document.querySelector('[role="dialog"][aria-modal="true"]')) return;
          const input = [...document.querySelectorAll<HTMLInputElement>('input[data-search-input="true"], #search-input')].find(
            (i) => !i.closest("[hidden]") && !i.disabled,
          );
          input?.focus();
          input?.select();
        });
      }
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, []);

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
        <Sidebar onAddStation={() => openDialog("add")} onPlayURL={() => openDialog("url")} onAddPodcast={() => openDialog("add-podcast")} />
        <main tabIndex={-1} className="flex min-w-0 flex-1 flex-col">
          <div className="flex min-h-0 flex-1 flex-col" hidden={settingsOpen || podcastViewActive || subscriptionsViewActive || recordingsViewActive}>
            <FilterBar />
            {!podcastViewActive && !subscriptionsViewActive && !recordingsViewActive && <StationList />}
          </div>
          {!settingsOpen && subscriptionsViewActive && <StationSubscriptionsView />}
          {!settingsOpen && recordingsViewActive && <RecordingsView />}
          {!settingsOpen && podcastViewActive && <Suspense fallback={null}><LazyPodcastView /></Suspense>}
          {settingsOpen && <Suspense fallback={null}><LazySettingsPage /></Suspense>}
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

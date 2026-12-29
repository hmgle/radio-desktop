import { memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type CSSProperties } from "react";
import { useShallow } from "zustand/react/shallow";
import { errorText } from "../i18n";
import { messages as m } from "../locales";
import { Service, type PodcastBookmark, type PodcastChapter, type PodcastTranscriptCue } from "../mygo";
import { useSettings } from "../settings";
import {
  buildStableCueKeys,
  clampSubtitleFontSize,
  computeCueKey,
  getSubtitleIndex,
  isLocalAudioId,
  isSpeechSetupError,
  normalizeTranslationMode,
  resolveCueTranslationDisplay,
  SUBTITLE_FONT_SIZE_MAX,
  SUBTITLE_FONT_SIZE_MIN,
  subtitleTextStyle,
} from "../utils/subtitles";
import { estimateSubtitleCueHeight, VirtualHeightIndex } from "../utils/virtualHeightIndex";

const EMPTY_CHAPTERS: PodcastChapter[] = [];
const EMPTY_BOOKMARKS: PodcastBookmark[] = [];
const EMPTY_CUES: PodcastTranscriptCue[] = [];
const SUBTITLE_ROW_GAP = 4;
const SUBTITLE_LIST_PADDING = 8;
const SUBTITLE_FALLBACK_VIEWPORT_HEIGHT = 384;
const SUBTITLE_OVERSCAN = 12;
import { useRadio } from "../store";
import { usePlaybackTime } from "../stores/playbackTime";
import { findSubscribedFeedId, isAnyUrlSubscribing, usePodcast } from "../stores/podcast";
import { notifyError, notifyInfo } from "../notifications";
import {
  buildPodcastEpisodeShareLink,
  buildPodcastEpisodeShareText,
  buildStationShareLink,
  buildStationShareText,
  copyToClipboard,
} from "../utils/shareLink";
import { Modal } from "./Dialogs";
import { EqBars, HeartIcon, RadioIcon, CountryFlag } from "./ui";
import { PodcastIcon } from "./podcast/EpisodeRow";
import { formatDurationMs, formatPublished, formatTimeSec, resolveScrubberSeekSec, SPEED_PRESETS } from "./podcast/format";

export function NowPlayingLayer() {
  const open = useRadio((s) => s.nowPlayingOpen);
  if (!open) return null;
  return <NowPlayingLayerContent />;
}

function NowPlayingLayerContent() {
  const { mediaKind, station, episode, openNowPlaying } = useRadio(
    useShallow((s) => ({
      mediaKind: s.mediaKind,
      station: s.station,
      episode: s.episode,
      openNowPlaying: s.openNowPlaying,
    })),
  );

  const isPodcast = mediaKind === "podcast" && episode !== null;
  if (!station && !isPodcast) return null;

  return (
    <Modal
      title={isPodcast ? m.podcastEpisodeDetails() : m.stationDetails()}
      onClose={() => openNowPlaying(false)}
      data-now-playing="true"
      className="np-layer relative flex h-full w-full flex-col bg-[var(--app-bg)] px-6 pt-5 text-[var(--app-text)] sm:px-8"
    >
      <button
        type="button"
        onClick={() => openNowPlaying(false)}
        className="absolute right-6 top-3 rounded-full p-2 text-neutral-500 transition-colors hover:bg-neutral-200 dark:hover:bg-neutral-800"
        aria-label={m.closeEsc()}
        title={m.closeEsc()}
      >
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" className="h-5 w-5" aria-hidden="true">
          <path d="M6 6l12 12M18 6L6 18" strokeLinecap="round" />
        </svg>
      </button>
      {isPodcast ? (
        <EpisodeDetails key={episode.id} />
      ) : (
        <StationDetails key={station!.stationuuid || station!.url} />
      )}
    </Modal>
  );
}

function StationDetails() {
  const { station, title, icyName, playState, playbackError, artworkUrl, volume, togglePlay, setVolume, toggleFavorite } =
    useRadio(
      useShallow((s) => ({
        station: s.station,
        title: s.title,
        icyName: s.icyName,
        playState: s.playState,
        playbackError: s.playbackError,
        artworkUrl: s.artworkUrl,
        volume: s.volume,
        togglePlay: s.togglePlay,
        setVolume: s.setVolume,
        toggleFavorite: s.toggleFavorite,
      })),
    );
  if (!station) return null;

  const playing = playState === "playing";
  const active = playing || playState === "connecting";
  const status = {
    playing: m.playing(),
    connecting: m.connecting(),
    paused: m.paused(),
    ready: m.ready(),
    idle: m.notPlaying(),
    failed: m.failed(),
  }[playState];
  const location = [station.country || station.countrycode, station.state].filter(Boolean).join(" · ");
  const tags = [
    ...new Set(
      (station.tagsList?.length ? station.tagsList : (station.tags || "").split(","))
        .map((tag) => tag.trim())
        .filter(Boolean),
    ),
  ];
  const streamURL = station.url_resolved || station.url;
  const unknown = m.unknown();

  return (
    <div className="np-layer-body min-h-0 flex-1 overflow-y-auto overscroll-contain pb-8 pt-3">
      <div className="mx-auto grid max-w-5xl gap-8 min-[560px]:grid-cols-[200px_minmax(0,1fr)] md:grid-cols-[250px_minmax(0,1fr)] lg:gap-12">
        <section aria-label={m.nowPlaying()} className="flex min-w-0 flex-col items-center gap-5 pt-1">
          <CoverBig artwork={active ? artworkUrl : ""} favicon={station.favicon} />
          <div className="w-full text-center">
            <p
              role="status"
              className={`flex items-center justify-center gap-2 text-xs font-medium ${
                playState === "failed" ? "text-red-600 dark:text-red-400" : "text-neutral-500 dark:text-neutral-400"
              }`}
            >
              {playing && <EqBars />}
              {status}
            </p>
            <p key={title} className="metadata-in mt-2 break-words text-base font-medium leading-relaxed">
              {playState === "failed" ? errorText(playbackError) || m.failed() : active ? title || m.noTrackInfo() : m.notPlaying()}
            </p>
            {icyName && icyName !== station.name && (
              <p className="mt-1 break-words text-xs text-neutral-500 dark:text-neutral-400">{icyName}</p>
            )}
          </div>
          <div className="flex items-center justify-center gap-5">
            {station.stationuuid && (
              <button
                type="button"
                onClick={() => void toggleFavorite(station)}
                aria-label={station.favorite ? m.unfavorite() : m.favorite()}
                title={station.favorite ? m.unfavorite() : m.favorite()}
                className={`rounded-full p-3 hover:bg-neutral-200 dark:hover:bg-neutral-800 ${
                  station.favorite ? "text-[var(--accent)]" : "text-neutral-500"
                }`}
              >
                <HeartIcon filled={station.favorite} />
              </button>
            )}
            <button
              type="button"
              onClick={togglePlay}
              aria-label={active ? m.pause() : m.play()}
              title={active ? m.pause() : m.play()}
              className="flex h-14 w-14 items-center justify-center rounded-full bg-[var(--accent)] text-white shadow-lg transition-transform hover:scale-105 active:scale-95"
            >
              <svg viewBox="0 0 24 24" fill="currentColor" className="h-6 w-6" aria-hidden="true">
                {active ? (
                  <>
                    <rect x="6" y="5" width="4" height="14" rx="1" />
                    <rect x="14" y="5" width="4" height="14" rx="1" />
                  </>
                ) : (
                  <path d="M8 5.5v13a.6.6 0 0 0 .92.5l10.2-6.5a.6.6 0 0 0 0-1L8.92 5A.6.6 0 0 0 8 5.5z" />
                )}
              </svg>
            </button>
            <button
              type="button"
              disabled={playState === "idle" || playState === "ready"}
              onClick={() => useRadio.getState().handleUICommand("stop")}
              aria-label={m.stop()}
              title={m.stop()}
              className="rounded-full p-3 text-neutral-500 hover:bg-neutral-200 disabled:opacity-30 dark:hover:bg-neutral-800"
            >
              <svg viewBox="0 0 24 24" fill="currentColor" className="h-4 w-4" aria-hidden="true">
                <rect x="5" y="5" width="14" height="14" rx="2" />
              </svg>
            </button>
          </div>
          <label className="flex w-full items-center gap-3 text-xs text-neutral-500 dark:text-neutral-400">
            <span>{m.volume()}</span>
            <input
              aria-label={m.volume()}
              type="range"
              min={0}
              max={100}
              value={volume}
              onChange={(e) => setVolume(Number(e.target.value))}
              className="h-1 min-w-0 flex-1 cursor-pointer accent-[var(--accent)]"
            />
            <span className="w-8 text-right tabular-nums">{volume}%</span>
          </label>
        </section>

        <section aria-label={m.stationInfo()} className="min-w-0">
          <p className="mb-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
            {!station.stationuuid ? m.temporaryStation() : station.custom ? m.custom() : m.stationInfo()}
          </p>
          <h3 className="break-words text-2xl font-semibold tracking-tight">{station.name}</h3>

          <dl className="mt-6 grid grid-cols-2 gap-x-5 gap-y-5 rounded-2xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-900">
            <InfoItem label={m.region()}>
              <CountryFlag code={station.countrycode} className="mr-1.5" />
              {location || unknown}
            </InfoItem>
            <InfoItem label={m.language()}>{station.language || unknown}</InfoItem>
            <InfoItem label={m.audioFormat()}>
              {[station.codec?.toUpperCase(), station.hls ? "HLS" : ""].filter(Boolean).join(" · ") || unknown}
            </InfoItem>
            <InfoItem label={m.bitrate()}>{station.bitrate > 0 ? `${station.bitrate} kbps` : unknown}</InfoItem>
          </dl>

          <div className="mt-6">
            <h4 className="mb-2.5 text-xs font-medium text-neutral-500 dark:text-neutral-400">{m.tags()}</h4>
            {tags.length ? (
              <div className="flex flex-wrap gap-1.5">
                {tags.map((tag) => (
                  <span
                    key={tag}
                    className="max-w-full break-words rounded-lg bg-neutral-200/70 px-2.5 py-1 text-xs text-neutral-600 dark:bg-neutral-800 dark:text-neutral-300"
                  >
                    {tag}
                  </span>
                ))}
              </div>
            ) : (
              <p className="text-sm text-neutral-500 dark:text-neutral-400">{m.noTags()}</p>
            )}
          </div>

          <div className="mt-6 space-y-4 border-t border-neutral-200 pt-5 dark:border-neutral-800">
            {station.stationuuid && (
              <div className="flex flex-wrap items-center gap-2">
                <button
                  type="button"
                  onClick={async () => {
                    if (await copyToClipboard(buildStationShareLink(station))) {
                      notifyInfo(m.shareLinkCopied());
                    }
                  }}
                  className="rounded-lg border border-neutral-300 px-2.5 py-1 text-xs font-medium hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
                >
                  {m.shareCopyLink()}
                </button>
                <button
                  type="button"
                  onClick={async () => {
                    if (await copyToClipboard(buildStationShareText(station))) {
                      notifyInfo(m.shareTextCopied());
                    }
                  }}
                  className="rounded-lg border border-neutral-300 px-2.5 py-1 text-xs font-medium hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
                >
                  {m.shareCopyAsText()}
                </button>
              </div>
            )}
            <AddressRow key={`stream:${streamURL}`} label={m.streamAddress()} value={streamURL} />
            {station.url && station.url !== streamURL && (
              <AddressRow key={`original:${station.url}`} label={m.originalStreamAddress()} value={station.url} />
            )}
            {station.homepage && <AddressRow key={`home:${station.homepage}`} label={m.stationHomepage()} value={station.homepage} homepage />}
          </div>
        </section>
      </div>
    </div>
  );
}

function EpisodeScrubber({
  episodeDurationMs,
  seekPodcast,
}: {
  episodeDurationMs?: number;
  seekPodcast: (seconds: number) => void;
}) {
  const { currentTime, duration } = usePlaybackTime(
    useShallow((s) => ({ currentTime: s.currentTime, duration: s.duration })),
  );
  const [scrub, setScrub] = useState<number | null>(null);
  const displayTime = scrub ?? currentTime;
  const maxDur = duration > 0 ? duration : Math.max(displayTime, (episodeDurationMs || 0) / 1000, 1);

  return (
    <div className="w-full space-y-1">
      <input
        type="range"
        aria-label={m.podcastEpisodeDetails()}
        min={0}
        max={maxDur}
        step={1}
        value={Math.min(maxDur, displayTime)}
        onChange={(e) => setScrub(Number(e.target.value))}
        onMouseUp={() => {
          if (scrub !== null) {
            seekPodcast(resolveScrubberSeekSec(scrub, duration));
            setScrub(null);
          }
        }}
        onKeyUp={() => {
          if (scrub !== null) {
            seekPodcast(resolveScrubberSeekSec(scrub, duration));
            setScrub(null);
          }
        }}
        onTouchEnd={() => {
          if (scrub !== null) {
            seekPodcast(resolveScrubberSeekSec(scrub, duration));
            setScrub(null);
          }
        }}
        className="h-1.5 w-full cursor-pointer appearance-none rounded-full bg-neutral-300 accent-[var(--accent)] dark:bg-neutral-700"
      />
      <div className="flex justify-between text-[11px] tabular-nums text-neutral-500 dark:text-neutral-400">
        <span>{formatTimeSec(displayTime)}</span>
        <span>{duration > 0 ? formatTimeSec(duration) : formatDurationMs(episodeDurationMs) || "--:--"}</span>
      </div>
    </div>
  );
}

function EpisodeSpeedSelect({ setPodcastRate }: { setPodcastRate: (rate: number) => void }) {
  const playbackRate = usePlaybackTime((s) => s.playbackRate);
  return (
    <select
      aria-label={m.podcastSpeed()}
      value={playbackRate}
      onChange={(e) => setPodcastRate(Number(e.target.value))}
      className="h-8 rounded-lg border border-neutral-300 bg-white px-2 text-xs tabular-nums dark:border-neutral-700 dark:bg-neutral-800"
    >
      {SPEED_PRESETS.map((r) => (
        <option key={r} value={r}>
          {r}x
        </option>
      ))}
    </select>
  );
}

function EpisodeDetails() {
  const {
    episode,
    podcastOffline,
    podcastEphemeral,
    podcastSubscriptionUrl,
    podcastTransientRequest,
    playState,
    playbackError,
    volume,
    skipBack,
    skipForward,
    nowPlayingTab,
    setNowPlayingTab,
    openNowPlaying,
    togglePlay,
    setVolume,
    seekPodcast,
    skipPodcast,
    setPodcastRate,
    playPodcastEpisode,
    playTransientPodcastEpisode,
  } = useRadio(
    useShallow((s) => ({
      episode: s.episode,
      podcastOffline: s.podcastOffline,
      podcastEphemeral: s.podcastEphemeral,
      podcastSubscriptionUrl: s.podcastSubscriptionUrl,
      podcastTransientRequest: s.podcastTransientRequest,
      playState: s.playState,
      playbackError: s.playbackError,
      volume: s.volume,
      skipBack: s.skipBack,
      skipForward: s.skipForward,
      nowPlayingTab: s.nowPlayingTab,
      setNowPlayingTab: s.setNowPlayingTab,
      openNowPlaying: s.openNowPlaying,
      togglePlay: s.togglePlay,
      setVolume: s.setVolume,
      seekPodcast: s.seekPodcast,
      skipPodcast: s.skipPodcast,
      setPodcastRate: s.setPodcastRate,
      playPodcastEpisode: s.playPodcastEpisode,
      playTransientPodcastEpisode: s.playTransientPodcastEpisode,
    })),
  );

  const showSubscribeUrls = useMemo(
    () =>
      [podcastSubscriptionUrl, podcastTransientRequest?.feedUrl, podcastTransientRequest?.subscriptionUrl].filter(
        (u): u is string => Boolean(u),
      ),
    [podcastSubscriptionUrl, podcastTransientRequest?.feedUrl, podcastTransientRequest?.subscriptionUrl],
  );
  const resolvedSubscribedId = usePodcast((s) =>
    podcastEphemeral && showSubscribeUrls.length > 0 ? findSubscribedFeedId(s, showSubscribeUrls) : "",
  );
  const subscribingShow = usePodcast((s) =>
    podcastEphemeral && showSubscribeUrls.length > 0 ? isAnyUrlSubscribing(s.subscribingUrls, showSubscribeUrls) : false,
  );

  const tab = podcastEphemeral && (nowPlayingTab === "bookmarks" || nowPlayingTab === "subtitles")
    ? "notes"
    : nowPlayingTab;
  const setTab = setNowPlayingTab;

  useEffect(() => {
    if (!podcastEphemeral || showSubscribeUrls.length === 0) return;
    const st = usePodcast.getState();
    if (!st.feedsLoaded && !st.feedsLoading && typeof Service.podcastListFeeds === "function") {
      void st.loadFeeds();
    }
  }, [podcastEphemeral, showSubscribeUrls]);

  const episodeId = episode?.id;
  useEffect(() => {
    if (episodeId === undefined) return;
    void usePodcast.getState().loadChapters(episodeId);
    if (!podcastEphemeral) {
      void usePodcast.getState().loadBookmarks(episodeId);
    }
  }, [episodeId, podcastEphemeral]);

  useEffect(() => {
    if (episodeId === undefined || podcastEphemeral || tab !== "subtitles") return;
    const st = usePodcast.getState();
    if (st.transcriptEpisodeId !== episodeId) {
      void st.loadTranscript(episodeId);
    }
  }, [episodeId, podcastEphemeral, tab]);

  if (!episode) return null;

  const isLocalAudio = isLocalAudioId(episode.id);
  const playing = playState === "playing";
  const active = playing || playState === "connecting";

  return (
    <div className="np-layer-body min-h-0 flex-1 overflow-y-auto overscroll-contain pb-4 pt-3">
      <div
        className={`mx-auto grid max-w-[88rem] gap-8 min-[640px]:grid-cols-[260px_minmax(0,1fr)] lg:gap-12 ${
          tab === "subtitles" ? "min-[640px]:min-h-full" : ""
        }`}
      >
        {/* Left column: cover, scrubber, transport */}
        <section aria-label={m.nowPlaying()} className="flex min-w-0 flex-col items-center gap-4 pt-1">
          <CoverBig artwork={episode.feedImage} isPodcast />
          <div className="w-full text-center">
            <p className="truncate text-xs font-medium text-neutral-500 dark:text-neutral-400">
              {episode.feedTitle}
              {podcastEphemeral
                ? ` · ${m.podcastPreviewBadge()}`
                : podcastOffline
                  ? ` · ${m.podcastOffline()}`
                  : ""}
            </p>
            {playState === "failed" && (
              <p role="alert" className="mt-1 text-xs text-red-500">
                {errorText(playbackError) || m.failed()}
              </p>
            )}
          </div>

          {/* Scrubber (isolated so playback ticks do not re-render transcript panels) */}
          <EpisodeScrubber episodeDurationMs={episode.durationMs} seekPodcast={seekPodcast} />

          {/* Transport */}
          <div className="flex items-center justify-center gap-3">
            <button
              type="button"
              onClick={() => skipPodcast(-skipBack)}
              aria-label={m.podcastSkipBack(skipBack)}
              className="rounded-lg border border-neutral-300 px-2.5 py-1.5 text-xs font-medium tabular-nums hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
            >
              -{skipBack}s
            </button>
            <button
              type="button"
              onClick={togglePlay}
              aria-label={active ? m.pause() : m.play()}
              className="flex h-14 w-14 items-center justify-center rounded-full bg-[var(--accent)] text-white shadow-lg transition-transform hover:scale-105 active:scale-95"
            >
              <svg viewBox="0 0 24 24" fill="currentColor" className="h-6 w-6" aria-hidden="true">
                {active ? (
                  <>
                    <rect x="6" y="5" width="4" height="14" rx="1" />
                    <rect x="14" y="5" width="4" height="14" rx="1" />
                  </>
                ) : (
                  <path d="M8 5.5v13a.6.6 0 0 0 .92.5l10.2-6.5a.6.6 0 0 0 0-1L8.92 5A.6.6 0 0 0 8 5.5z" />
                )}
              </svg>
            </button>
            <button
              type="button"
              onClick={() => skipPodcast(skipForward)}
              aria-label={m.podcastSkipForward(skipForward)}
              className="rounded-lg border border-neutral-300 px-2.5 py-1.5 text-xs font-medium tabular-nums hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
            >
              +{skipForward}s
            </button>
          </div>

          {/* Speed & Quick Actions */}
          <div className="flex w-full flex-wrap items-center justify-center gap-1.5 text-xs">
            <EpisodeSpeedSelect setPodcastRate={setPodcastRate} />
            <button
              type="button"
              onClick={() => {
                if (podcastEphemeral) {
                  if (playState === "playing") {
                    seekPodcast(0);
                  } else if (playState === "paused") {
                    seekPodcast(0);
                    togglePlay();
                  } else if (podcastTransientRequest) {
                    void playTransientPodcastEpisode(podcastTransientRequest);
                  }
                } else {
                  void playPodcastEpisode(episode.id, { fromStart: true });
                }
              }}
              className="h-8 rounded-lg border border-neutral-300 px-2.5 text-xs hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
            >
              {m.podcastPlayFromStart()}
            </button>
            {!podcastEphemeral && !isLocalAudio && !episode.offlineAvailable && (
              <button
                type="button"
                onClick={() => void usePodcast.getState().downloadEnqueue(episode.id)}
                className="h-8 rounded-lg border border-neutral-300 px-2.5 text-xs hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
              >
                {m.podcastDownload()}
              </button>
            )}
            {!isLocalAudio && <EpisodeShareButtons episode={episode} subscriptionUrl={podcastSubscriptionUrl} />}
            {podcastEphemeral && podcastSubscriptionUrl && (
              resolvedSubscribedId ? (
                <button
                  type="button"
                  onClick={() => {
                    openNowPlaying(false);
                    useRadio.getState().setSource("podcast-subscriptions");
                    void usePodcast.getState().openShow(resolvedSubscribedId);
                  }}
                  className="h-8 rounded-lg bg-emerald-500/15 px-2.5 text-xs font-medium text-emerald-700 hover:bg-emerald-500/25 dark:text-emerald-400"
                >
                  {m.podcastSubscribed()} →
                </button>
              ) : (
                <button
                  type="button"
                  disabled={subscribingShow}
                  onClick={() => {
                    const primary = podcastTransientRequest?.feedUrl || podcastSubscriptionUrl;
                    const fallback = primary !== podcastSubscriptionUrl ? podcastSubscriptionUrl : "";
                    void usePodcast.getState().subscribeShowByUrl(primary, fallback, {
                      title: episode.feedTitle,
                      author: episode.feedAuthor,
                      image: episode.feedImage,
                    });
                  }}
                  className="h-8 rounded-lg bg-[var(--accent)] px-3 text-xs font-medium text-white hover:opacity-95 disabled:opacity-50"
                >
                  {subscribingShow ? m.podcastSubscribing() : m.podcastSubscribeShow()}
                </button>
              )
            )}
          </div>

          <label className="flex w-full items-center gap-3 text-xs text-neutral-500 dark:text-neutral-400">
            <span>{m.volume()}</span>
            <input
              aria-label={m.volume()}
              type="range"
              min={0}
              max={100}
              value={volume}
              onChange={(e) => setVolume(Number(e.target.value))}
              className="h-1 min-w-0 flex-1 cursor-pointer accent-[var(--accent)]"
            />
            <span className="w-8 text-right tabular-nums">{volume}%</span>
          </label>
        </section>

        {/* Right column: tabs (Show Notes / Chapters / Bookmarks / Subtitles) */}
        <section className="flex min-w-0 flex-col">
          <h3 className="break-words text-xl font-semibold tracking-tight">{episode.title}</h3>
          <p className="mt-1 break-words text-xs text-neutral-500 dark:text-neutral-400">
            {[episode.feedTitle, episode.feedAuthor, formatPublished(episode.published)].filter(Boolean).join(" · ")}
          </p>

          <div className="mt-4 flex flex-wrap gap-1 border-b border-neutral-200 pb-2 dark:border-neutral-800">
            {(
              podcastEphemeral
                ? ([
                    ["notes", m.podcastShowNotes()],
                    ["chapters", m.podcastChapters()],
                  ] as const)
                : ([
                    ["notes", m.podcastShowNotes()],
                    ["chapters", m.podcastChapters()],
                    ["bookmarks", m.podcastBookmarks()],
                    ["subtitles", m.podcastSubtitles()],
                  ] as const)
            ).map(([key, label]) => (
              <button
                key={key}
                type="button"
                onClick={() => {
                  setTab(key);
                  if (key === "subtitles") void usePodcast.getState().loadTranscript(episode.id);
                }}
                className={`rounded-lg px-3 py-1.5 text-xs font-medium transition-colors ${
                  tab === key
                    ? "bg-[var(--accent)] text-white"
                    : "text-neutral-600 hover:bg-neutral-200/70 dark:text-neutral-300 dark:hover:bg-neutral-800"
                }`}
              >
                {label}
              </button>
            ))}
          </div>

          <div className="mt-4 flex flex-auto flex-col">
            {tab === "notes" && (
              <div className="max-w-[716px] space-y-4">
                <p className="whitespace-pre-line text-sm leading-relaxed text-neutral-700 dark:text-neutral-300">
                  {episode.description || m.unknown()}
                </p>
                {episode.website && <AddressRow label={m.stationHomepage()} value={episode.website} homepage />}
              </div>
            )}

            {tab === "chapters" && <ChaptersPanel episodeId={episode.id} />}
            {!podcastEphemeral && tab === "bookmarks" && <BookmarksPanel episodeId={episode.id} />}
            {!podcastEphemeral && tab === "subtitles" && <SubtitlesPanel episodeId={episode.id} isLocalAudio={isLocalAudio} />}
          </div>
        </section>
      </div>
    </div>
  );
}

function ChaptersPanel({ episodeId }: { episodeId: string }) {
  const chapters = usePodcast((s) => (s.chaptersEpisodeId === episodeId ? s.chapters : EMPTY_CHAPTERS));
  const loading = usePodcast((s) => s.chaptersEpisodeId === episodeId && s.chaptersLoading);
  const seekPodcast = useRadio((s) => s.seekPodcast);
  // Derive activeIdx inside selector via binary search so playback ticks only
  // re-render on chapter boundaries in O(log N).
  const activeIdx = usePlaybackTime((s) => {
    const len = chapters.length;
    if (len === 0) return -1;
    const curMs = s.currentTime * 1000;
    if (chapters[0]!.positionMs > curMs) return -1;
    let lo = 0;
    let hi = len - 1;
    while (lo < hi) {
      const mid = (lo + hi + 1) >>> 1;
      if (chapters[mid]!.positionMs <= curMs) lo = mid;
      else hi = mid - 1;
    }
    return lo;
  });

  if (loading) return <p className="text-xs text-neutral-500">{m.loading()}</p>;
  if (chapters.length === 0) return <p className="text-xs text-neutral-500">{m.podcastNoChapters()}</p>;

  return (
    <div className="space-y-1">
      {chapters.map((ch, idx) => (
        <button
          key={`${ch.positionMs}-${idx}`}
          type="button"
          onClick={() => seekPodcast(ch.positionMs / 1000)}
          className={`flex w-full items-center gap-3 rounded-lg px-3 py-2 text-left text-xs transition-colors ${
            idx === activeIdx
              ? "bg-[var(--accent)]/12 font-medium text-[var(--accent)]"
              : "hover:bg-neutral-200/60 dark:hover:bg-neutral-800"
          }`}
        >
          <span className="w-14 shrink-0 font-mono tabular-nums text-neutral-400">
            {formatTimeSec(ch.positionMs / 1000)}
          </span>
          <span className="min-w-0 flex-1 truncate">{ch.title || `Chapter ${idx + 1}`}</span>
        </button>
      ))}
    </div>
  );
}

function AddBookmarkSubmitButton() {
  const currentSec = usePlaybackTime((s) => Math.floor(Math.max(0, s.currentTime)));
  return (
    <button type="submit" className="h-8 rounded-lg bg-[var(--accent)] px-3 text-xs font-medium text-white">
      {m.podcastAddBookmark()} ({formatTimeSec(currentSec)})
    </button>
  );
}

function BookmarksPanel({ episodeId }: { episodeId: string }) {
  const bookmarks = usePodcast((s) => (s.bookmarksEpisodeId === episodeId ? s.bookmarks : EMPTY_BOOKMARKS));
  const seekPodcast = useRadio((s) => s.seekPodcast);
  const [note, setNote] = useState("");

  const add = async (e: React.FormEvent) => {
    e.preventDefault();
    const posMs = Math.round(usePlaybackTime.getState().currentTime * 1000);
    await usePodcast.getState().addBookmark(episodeId, posMs, note);
    setNote("");
  };

  return (
    <div className="space-y-3">
      <form onSubmit={(e) => void add(e)} className="flex gap-2">
        <input
          value={note}
          onChange={(e) => setNote(e.target.value)}
          placeholder={m.podcastBookmarkNote()}
          aria-label={m.podcastBookmarkNote()}
          className="h-8 min-w-0 flex-1 rounded-lg border border-neutral-300 bg-white px-2.5 text-xs outline-none focus:border-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-800"
        />
        <AddBookmarkSubmitButton />
      </form>

      {bookmarks.length === 0 ? (
        <p className="text-xs text-neutral-500">{m.podcastNoBookmarks()}</p>
      ) : (
        <div className="space-y-1.5">
          {bookmarks.map((bm) => (
            <div
              key={bm.id}
              className="flex items-center gap-2 rounded-lg border border-neutral-200 bg-white px-3 py-2 text-xs dark:border-neutral-800 dark:bg-neutral-900"
            >
              <button
                type="button"
                onClick={() => seekPodcast(bm.positionMs / 1000)}
                className="font-mono font-medium tabular-nums text-[var(--accent)] hover:underline"
              >
                {formatTimeSec(bm.positionMs / 1000)}
              </button>
              <span className="min-w-0 flex-1 break-words">{bm.note || "—"}</span>
              <button
                type="button"
                onClick={() => void usePodcast.getState().deleteBookmark(bm.id)}
                aria-label={m.podcastDeleteBookmark()}
                title={m.podcastDeleteBookmark()}
                className="rounded px-1.5 py-0.5 text-neutral-400 hover:text-red-500"
              >
                ×
              </button>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}

function subtitleSourceLabel(source: string): string {
  switch (source) {
    case "feed":
      return m.podcastSubtitleSourceFeed();
    case "import":
      return m.podcastSubtitleSourceImport();
    case "local-asr":
      return m.podcastSubtitleSourceASR();
    case "partial":
      return m.podcastSubtitleSourcePartial();
    default:
      return "";
  }
}

function measureElementHeight(el: HTMLElement): number {
  const rectH = el.getBoundingClientRect?.().height ?? 0;
  if (Number.isFinite(rectH) && rectH > 0) return rectH;
  const offsetH = el.offsetHeight;
  return Number.isFinite(offsetH) && offsetH > 0 ? offsetH : 0;
}

const SubtitleCueRow = memo(function SubtitleCueRow({
  cue,
  cueKey,
  mainText,
  subText,
  isActive,
  textStyle,
  onSeek,
  onRowRef,
}: {
  cue: PodcastTranscriptCue;
  cueKey: string;
  mainText: string;
  subText: string;
  isActive: boolean;
  textStyle: CSSProperties;
  onSeek: (sec: number) => void;
  onRowRef: (key: string, el: HTMLButtonElement | null) => void;
}) {
  const setButtonRef = useCallback(
    (el: HTMLButtonElement | null) => {
      onRowRef(cueKey, el);
    },
    [onRowRef, cueKey],
  );
  return (
    <button
      data-cue-key={cueKey}
      ref={setButtonRef}
      type="button"
      onClick={() => onSeek(cue.startMs / 1000)}
      className={`flex w-full items-start gap-2.5 rounded-lg px-2.5 py-1.5 text-left leading-relaxed transition-colors ${
        isActive
          ? "bg-[var(--accent)]/12 font-semibold text-[var(--accent)]"
          : "text-neutral-600 hover:bg-neutral-100 dark:text-neutral-300 dark:hover:bg-neutral-800"
      }`}
    >
      <span className="mt-0.5 w-12 shrink-0 font-mono text-[10px] tabular-nums text-neutral-400">
        {formatTimeSec(cue.startMs / 1000)}
      </span>
      <span style={textStyle} className="min-w-0 flex-1 select-text break-words">
        {subText ? (
          <>
            <span style={textStyle} className="block">
              {mainText}
            </span>
            <span
              data-testid="subtitle-cue-translation"
              style={{
                fontSize: `${Math.max(11, parseInt(String(textStyle.fontSize || "14"), 10) - 1)}px`,
              }}
              className={`mt-0.5 block font-normal ${
                isActive ? "text-[var(--accent)]/85" : "text-neutral-500 dark:text-neutral-400"
              }`}
            >
              {subText}
            </span>
          </>
        ) : (
          mainText
        )}
      </span>
    </button>
  );
});

function centeredCueTop(table: VirtualHeightIndex, idx: number, viewport: number) {
  const center = SUBTITLE_LIST_PADDING + table.offsetOf(idx) + table.heightOf(idx) / 2;
  const maxTop = table.totalHeight() + SUBTITLE_LIST_PADDING * 2 - viewport;
  return Math.max(0, Math.min(maxTop, center - viewport / 2));
}

const EMPTY_TRANSLATION_MAP: Record<string, string> = {};

const SubtitlesPanel = memo(function SubtitlesPanel({
  episodeId,
  isLocalAudio = false,
}: {
  episodeId: string;
  isLocalAudio?: boolean;
}) {
  const { cues, transcriptVersion, source, complete, loading, error, job, translationEntries, translationJob } = usePodcast(
    useShallow((s) => ({
      cues: s.transcriptEpisodeId === episodeId ? s.transcript : EMPTY_CUES,
      transcriptVersion: s.transcriptEpisodeId === episodeId ? s.transcriptVersion : 0,
      source: s.transcriptEpisodeId === episodeId ? s.transcriptSource : "",
      complete: s.transcriptEpisodeId === episodeId && s.transcriptComplete,
      loading: s.transcriptEpisodeId === episodeId && s.transcriptLoading,
      error: s.transcriptEpisodeId === episodeId ? s.transcriptError : "",
      job: s.subtitleJob,
      translationEntries: s.translationEpisodeId === episodeId ? s.translationEntries : EMPTY_TRANSLATION_MAP,
      translationJob: s.translationJob,
    })),
  );
  const { subtitleFontSize, subtitleFontFamily, subtitleTranslationMode, subtitleTranslationDirection } = useSettings(
    useShallow((s) => ({
      subtitleFontSize: s.value.subtitleFontSize,
      subtitleFontFamily: s.value.subtitleFontFamily,
      subtitleTranslationMode: s.value.subtitleTranslationMode,
      subtitleTranslationDirection: s.value.subtitleTranslationDirection,
    })),
  );
  const translationMode = normalizeTranslationMode(subtitleTranslationMode);
  const clampedFontSize = clampSubtitleFontSize(subtitleFontSize);
  const cueTextStyle = useMemo(
    () => subtitleTextStyle(subtitleFontSize, subtitleFontFamily, "list"),
    [subtitleFontSize, subtitleFontFamily],
  );
  const seekPodcast = useRadio((s) => s.seekPodcast);
  const [follow, setFollow] = useState(true);
  const [search, setSearch] = useState("");
  const [exportedNote, setExportedNote] = useState(false);

  const hasCues = cues.length > 0;
  useEffect(() => {
    if (!episodeId || translationMode === "off" || !hasCues) return;
    const posMs = Math.round(usePlaybackTime.getState().currentTime * 1000);
    void usePodcast.getState().syncTranslation(episodeId, posMs);
  }, [episodeId, translationMode, subtitleTranslationDirection, transcriptVersion, hasCues]);
  const [viewportHeight, setViewportHeight] = useState(0);
  const [contentWidth, setContentWidth] = useState(0);
  const [, refreshRange] = useState(0);

  const listRef = useRef<HTMLDivElement | null>(null);
  const innerRef = useRef<HTMLDivElement | null>(null);
  const rowElementsRef = useRef<Map<string, HTMLButtonElement>>(new Map());
  const measuredHeightsRef = useRef<Map<string, number>>(new Map());
  const layoutSigRef = useRef<string>("");
  const followRef = useRef(follow);
  followRef.current = follow;
  const scrollTopRef = useRef(0);
  const atEndRef = useRef(false);
  const programmaticScrollTopRef = useRef<number | null>(null);
  const smoothTargetRef = useRef<number | null>(null);
  const interruptedTargetRef = useRef<number | null>(null);
  const anchorStateRef = useRef<{ key: string; viewportOffset: number; mode: "virtual" | "dom" } | null>(null);
  const committedRangeRef = useRef<{ start: number; end: number }>({ start: 0, end: 0 });
  const prevVisibleItemsRef = useRef<{ cue: PodcastTranscriptCue; idx: number; key: string }[] | null>(null);
  const prevLayoutSigRef = useRef<string>("");
  const prevFollowRef = useRef(follow);
  const prevPrimaryIdxRef = useRef<number>(-1);
  const rowResizeObserverRef = useRef<ResizeObserver | null>(null);

  const index = useMemo(() => getSubtitleIndex(cues), [cues]);
  const stableKeys = useMemo(() => buildStableCueKeys(cues), [cues]);

  // Subscribe to a derived active-cue signature rather than raw currentTime so
  // playback ticks within the same cue cause zero React re-renders.
  const activeSig = usePlaybackTime((s) => {
    const res = index.query(s.currentTime * 1000);
    return `${res.activeIndices.join(",")}|${res.anchorIndex}`;
  });
  const { activeSet, anchorIndex, primaryIdx } = useMemo(() => {
    const [activePart, anchorPart] = activeSig.split("|");
    const activeList = activePart ? activePart.split(",").map(Number) : [];
    const anchor = Number(anchorPart ?? -1);
    return {
      activeSet: new Set(activeList),
      anchorIndex: anchor,
      primaryIdx: activeList[0] ?? anchor,
    };
  }, [activeSig]);

  const trimmedSearch = search.trim().toLowerCase();
  const searchTranslations = trimmedSearch && translationMode !== "off" ? translationEntries : EMPTY_TRANSLATION_MAP;
  const { visibleItems, keyToIndex } = useMemo(() => {
    const items: { cue: PodcastTranscriptCue; idx: number; key: string }[] = [];
    const indexByKey = new Map<string, number>();
    if (!trimmedSearch) {
      for (let i = 0; i < cues.length; i++) {
        const key = stableKeys[i]!;
        indexByKey.set(key, i);
        items.push({ cue: cues[i]!, idx: i, key });
      }
    } else {
      for (let i = 0; i < cues.length; i++) {
        const cue = cues[i]!;
        const tr = translationMode !== "off" ? searchTranslations[computeCueKey(cue)] : "";
        if (cue.text.toLowerCase().includes(trimmedSearch) || (tr && tr.toLowerCase().includes(trimmedSearch))) {
          const key = stableKeys[i]!;
          indexByKey.set(key, items.length);
          items.push({ cue, idx: i, key });
        }
      }
    }
    return { visibleItems: items, keyToIndex: indexByKey };
  }, [cues, stableKeys, trimmedSearch, translationMode, searchTranslations]);

  const primaryVisibleIdx =
    !trimmedSearch && primaryIdx >= 0 && primaryIdx < visibleItems.length ? primaryIdx : -1;

  const translationEntriesRef = useRef(translationEntries);
  translationEntriesRef.current = translationEntries;
  const prevTranslationEntriesRef = useRef(translationEntries);

  const cueKeyToVisibleIndices = useMemo(() => {
    if (translationMode === "off") return null;
    const map = new Map<string, number[]>();
    for (let i = 0; i < visibleItems.length; i++) {
      const ck = computeCueKey(visibleItems[i]!.cue);
      let arr = map.get(ck);
      if (!arr) {
        arr = [];
        map.set(ck, arr);
      }
      arr.push(i);
    }
    return map;
  }, [visibleItems, translationMode]);

  const estimateRowHeight = useCallback(
    (cue: PodcastTranscriptCue, entries: Record<string, string>) => {
      const display = resolveCueTranslationDisplay(
        cue.text,
        translationMode !== "off" ? entries[computeCueKey(cue)] : undefined,
        translationMode,
      );
      let h = estimateSubtitleCueHeight(display.main, clampedFontSize, contentWidth);
      if (display.sub) {
        h += estimateSubtitleCueHeight(display.sub, Math.max(11, clampedFontSize - 1), contentWidth) - 8;
      }
      return h;
    },
    [translationMode, clampedFontSize, contentWidth],
  );

  const prevTableStateRef = useRef<{
    layoutSig: string;
    items: { cue: PodcastTranscriptCue; idx: number; key: string }[];
    table: VirtualHeightIndex;
  } | null>(null);

  const widthBucket = contentWidth > 0 ? Math.round(contentWidth / 8) * 8 : 0;
  const layoutSig = `${clampedFontSize}|${subtitleFontFamily}|${widthBucket}|${translationMode}`;
  const heightTable = useMemo(() => {
    if (layoutSigRef.current !== layoutSig) {
      measuredHeightsRef.current.clear();
      layoutSigRef.current = layoutSig;
    }
    const measured = measuredHeightsRef.current;
    const entries = translationEntriesRef.current;
    const prev = prevTableStateRef.current;
    if (prev && prev.layoutSig === layoutSig && visibleItems.length > prev.items.length && prev.items.length > 0) {
      let strictAppend = true;
      for (let i = 0; i < prev.items.length; i++) {
        if (visibleItems[i]!.key !== prev.items[i]!.key) {
          strictAppend = false;
          break;
        }
      }
      if (strictAppend) {
        const addCount = visibleItems.length - prev.items.length;
        const extra = new Float64Array(addCount);
        for (let j = 0; j < addCount; j++) {
          const item = visibleItems[prev.items.length + j]!;
          const cached = measured.get(item.key);
          extra[j] = cached !== undefined ? cached : estimateRowHeight(item.cue, entries);
        }
        prev.table.append(extra);
        prevTableStateRef.current = { layoutSig, items: visibleItems, table: prev.table };
        return prev.table;
      }
    }
    const heights = new Float64Array(visibleItems.length);
    for (let i = 0; i < visibleItems.length; i++) {
      const item = visibleItems[i]!;
      const cached = measured.get(item.key);
      heights[i] = cached !== undefined ? cached : estimateRowHeight(item.cue, entries);
    }
    const table = new VirtualHeightIndex(heights, SUBTITLE_ROW_GAP);
    prevTableStateRef.current = { layoutSig, items: visibleItems, table };
    return table;
  }, [visibleItems, layoutSig, estimateRowHeight]);

  // Incrementally patch only cues whose translation changed without rebuilding
  // the Fenwick tree or wiping cached row measurements.
  const prevHeightTableRef = useRef(heightTable);
  let translationsPatchedThisRender = false;
  if (prevHeightTableRef.current !== heightTable) {
    prevHeightTableRef.current = heightTable;
    prevTranslationEntriesRef.current = translationEntries;
  } else if (translationMode !== "off" && translationEntries !== prevTranslationEntriesRef.current) {
    const prevMap = prevTranslationEntriesRef.current;
    const nextMap = translationEntries;
    prevTranslationEntriesRef.current = nextMap;
    if (cueKeyToVisibleIndices) {
      const patchKey = (ck: string) => {
        const list = cueKeyToVisibleIndices.get(ck);
        if (!list) return;
        for (let j = 0; j < list.length; j++) {
          const i = list[j]!;
          const item = visibleItems[i]!;
          measuredHeightsRef.current.delete(item.key);
          heightTable.setHeight(i, estimateRowHeight(item.cue, nextMap));
          translationsPatchedThisRender = true;
        }
      };
      for (const ck in nextMap) {
        if (nextMap[ck] !== prevMap[ck]) patchKey(ck);
      }
      for (const ck in prevMap) {
        if (!(ck in nextMap)) patchKey(ck);
      }
    }
  }

  const heightTableRef = useRef(heightTable);
  heightTableRef.current = heightTable;
  const visibleItemsRef = useRef(visibleItems);
  visibleItemsRef.current = visibleItems;
  const keyToIndexRef = useRef(keyToIndex);
  keyToIndexRef.current = keyToIndex;

  const effectiveViewportHeight = viewportHeight > 0 ? viewportHeight : SUBTITLE_FALLBACK_VIEWPORT_HEIGHT;
  const committedViewportHeightRef = useRef(effectiveViewportHeight);

  const maxScrollTop = Math.max(0, heightTable.totalHeight() + SUBTITLE_LIST_PADDING * 2 - effectiveViewportHeight);

  // Derive render-time scroll position so prepends, font changes, and off-screen
  // auto-follow jumps mount the target slice immediately without a blank frame.
  let renderScrollTop = Math.min(maxScrollTop, Math.max(0, scrollTopRef.current));
  const itemsChangedThisRender = prevVisibleItemsRef.current !== visibleItems;
  const layoutChangedThisRender = prevLayoutSigRef.current !== layoutSig;
  // A shorter viewport can exclude the active row even when no text
  // reflowed. Recenter without invalidating cached row measurements.
  const needsFollowJump = follow && primaryVisibleIdx >= 0 && (
    !prevFollowRef.current || itemsChangedThisRender || layoutChangedThisRender ||
    committedViewportHeightRef.current !== effectiveViewportHeight ||
    primaryVisibleIdx < committedRangeRef.current.start || primaryVisibleIdx >= committedRangeRef.current.end
  );

  if (!follow && anchorStateRef.current && (itemsChangedThisRender || layoutChangedThisRender)) {
    const anchorIdx = keyToIndex.get(anchorStateRef.current.key);
    if (anchorIdx !== undefined) {
      renderScrollTop = Math.min(
        maxScrollTop,
        Math.max(0, SUBTITLE_LIST_PADDING + heightTable.offsetOf(anchorIdx) - anchorStateRef.current.viewportOffset),
      );
    }
  } else if (needsFollowJump) {
    renderScrollTop = centeredCueTop(heightTable, primaryVisibleIdx, effectiveViewportHeight);
  }

  const virtualRange = heightTable.computeRange(
    Math.max(0, renderScrollTop - SUBTITLE_LIST_PADDING),
    effectiveViewportHeight,
    SUBTITLE_OVERSCAN,
  );

  // Register/unregister mounted row buttons and observe async height changes
  // (e.g. webfont load or wrapping changes) without ever calling querySelectorAll.
  const onRowRef = useCallback((key: string, el: HTMLButtonElement | null) => {
    const map = rowElementsRef.current;
    const prev = map.get(key);
    if (prev && prev !== el) {
      // Keep keyboard navigation in the list when its focused cue scrolls out.
      if (document.activeElement === prev) listRef.current?.focus({ preventScroll: true });
      rowResizeObserverRef.current?.unobserve(prev);
    }
    if (el) {
      map.set(key, el);
      rowResizeObserverRef.current?.observe(el);
    } else {
      map.delete(key);
    }
  }, []);

  const cancelSmoothFollow = useCallback((container: HTMLDivElement) => {
    if (smoothTargetRef.current === null) return;
    smoothTargetRef.current = null;
    // An instant write at the current position aborts the native animation.
    const top = container.scrollTop;
    container.scrollTop = top;
  }, []);

  const centerCue = useCallback((container: HTMLDivElement, top: number, smooth: boolean) => {
    if (smooth && container.scrollTo && Math.abs(container.scrollTop - top) >= 1) {
      if (smoothTargetRef.current === top) return;
      interruptedTargetRef.current = null;
      programmaticScrollTopRef.current = null;
      smoothTargetRef.current = top;
      container.scrollTo({ top, behavior: "smooth" });
      return;
    }
    const interrupted = smoothTargetRef.current !== null || interruptedTargetRef.current !== null;
    cancelSmoothFollow(container);
    if (Math.abs(container.scrollTop - top) > 0.5) {
      const before = container.scrollTop;
      container.scrollTop = top;
      programmaticScrollTopRef.current = container.scrollTop;
      interruptedTargetRef.current = interrupted && before !== container.scrollTop ? container.scrollTop : null;
    }
    scrollTopRef.current = container.scrollTop;
  }, [cancelSmoothFollow]);

  // Observe container dimensions and mounted row resizes when the list is shown.
  const hasList = visibleItems.length > 0;
  useEffect(() => {
    const el = listRef.current;
    if (!el) return;
    const syncSize = () => {
      const nextH = el.clientHeight;
      const nextW = Math.max(0, el.clientWidth - SUBTITLE_LIST_PADDING * 2);
      setViewportHeight((prev) => (prev === nextH ? prev : nextH));
      setContentWidth((prev) => (Math.abs(prev - nextW) < 4 ? prev : nextW));
    };
    syncSize();
    if (typeof ResizeObserver === "undefined") return;
    const containerRO = new ResizeObserver(syncSize);
    containerRO.observe(el);

    const rowRO = new ResizeObserver((entries) => {
      const container = listRef.current;
      if (!container) return;
      const table = heightTableRef.current;
      const idxMap = keyToIndexRef.current;
      const anchor = anchorStateRef.current;
      const anchorIdx = anchor ? idxMap.get(anchor.key) : undefined;
      const primary = prevPrimaryIdxRef.current;
      let centerChanged = false;
      let deltaAboveAnchor = 0;
      let changed = false;

      for (const entry of entries) {
        const target = entry.target as HTMLElement;
        const key = target.dataset.cueKey;
        if (!key) continue;
        const idx = idxMap.get(key);
        if (idx === undefined) continue;
        const blockSize = entry.borderBoxSize?.[0]?.blockSize ?? 0;
        const h = blockSize > 0 ? blockSize : measureElementHeight(target);
        if (h <= 0) continue;
        if (h !== table.heightOf(idx)) {
          measuredHeightsRef.current.set(key, h);
          const delta = table.setHeight(idx, h);
          changed = true;
          if (idx <= primary) centerChanged = true;
          if (anchorIdx !== undefined && idx < anchorIdx) {
            deltaAboveAnchor += delta;
          }
        }
      }
      if (!changed) return;
      const vp = container.clientHeight || committedViewportHeightRef.current;
      if (followRef.current && centerChanged && primary >= 0 && primary < table.length) {
        centerCue(container, centeredCueTop(table, primary, vp), smoothTargetRef.current !== null);
      } else if (!followRef.current && deltaAboveAnchor !== 0 && anchor?.mode === "virtual") {
        const maxTop = Math.max(0, table.totalHeight() + SUBTITLE_LIST_PADDING * 2 - vp);
        const nextTop = Math.min(maxTop, Math.max(0, container.scrollTop + deltaAboveAnchor));
        programmaticScrollTopRef.current = nextTop;
        container.scrollTop = nextTop;
        scrollTopRef.current = nextTop;
      }
      const nextRange = table.computeRange(Math.max(0, container.scrollTop - SUBTITLE_LIST_PADDING), vp, SUBTITLE_OVERSCAN);
      const cur = committedRangeRef.current;
      if (nextRange.start !== cur.start || nextRange.end !== cur.end) {
        refreshRange((n) => n + 1);
      } else if (innerRef.current) {
        innerRef.current.style.paddingTop = `${nextRange.paddingTop}px`;
        innerRef.current.style.paddingBottom = `${nextRange.paddingBottom}px`;
      }
    });
    rowResizeObserverRef.current = rowRO;
    for (const btn of rowElementsRef.current.values()) {
      rowRO.observe(btn);
    }
    return () => {
      smoothTargetRef.current = null;
      interruptedTargetRef.current = null;
      containerRO.disconnect();
      rowRO.disconnect();
      if (rowResizeObserverRef.current === rowRO) {
        rowResizeObserverRef.current = null;
      }
    };
  }, [hasList, centerCue]);

  // Capture reading anchor in O(log N) from the height index during scrolling.
  const captureVirtualAnchor = useCallback((scrollTop: number) => {
    const items = visibleItemsRef.current;
    const table = heightTableRef.current;
    if (items.length === 0 || table.length === 0) return;
    const contentY = Math.max(0, scrollTop - SUBTITLE_LIST_PADDING);
    const idx = table.findFirstVisibleIndex(contentY);
    const item = items[idx];
    if (!item) return;
    anchorStateRef.current = {
      key: item.key,
      viewportOffset: SUBTITLE_LIST_PADDING + table.offsetOf(idx) - scrollTop,
      mode: "virtual",
    };
  }, []);

  // Capture top visible cue anchor relative to the scroll container's viewport
  // without querySelectorAll or full-list scans.
  const captureReadingAnchor = useCallback(() => {
    const container = listRef.current;
    const items = visibleItemsRef.current;
    if (!container || items.length === 0) return;
    const cur = committedRangeRef.current;
    const isUnvirtualized = cur.start === 0 && cur.end === items.length;
    if (isUnvirtualized) {
      const boxRect = container.getBoundingClientRect();
      if (boxRect.height > 0) {
        for (let i = 0; i < items.length; i++) {
          const item = items[i]!;
          const btn = rowElementsRef.current.get(item.key);
          if (!btn) continue;
          const rect = btn.getBoundingClientRect();
          if (rect.height > 0 && rect.bottom > boxRect.top) {
            anchorStateRef.current = {
              key: item.key,
              viewportOffset: rect.top - boxRect.top,
              mode: "dom",
            };
            return;
          }
        }
      }
    }
    captureVirtualAnchor(container.scrollTop);
  }, [captureVirtualAnchor]);

  const startManualReading = () => {
    if (!followRef.current) return;
    if (listRef.current) cancelSmoothFollow(listRef.current);
    interruptedTargetRef.current = null;
    programmaticScrollTopRef.current = null;
    captureReadingAnchor();
    followRef.current = false;
    setFollow(false);
  };

  useLayoutEffect(() => {
    committedViewportHeightRef.current = effectiveViewportHeight;
    const container = listRef.current;
    if (!container || visibleItems.length === 0) {
      committedRangeRef.current = { start: 0, end: 0 };
      prevVisibleItemsRef.current = visibleItems;
      prevLayoutSigRef.current = layoutSig;
      prevFollowRef.current = follow;
      prevPrimaryIdxRef.current = primaryVisibleIdx;
      return;
    }

    const itemsChanged = prevVisibleItemsRef.current !== visibleItems;
    const layoutChanged = prevLayoutSigRef.current !== layoutSig;
    const primaryChanged = primaryVisibleIdx !== prevPrimaryIdxRef.current;

    const anchor = anchorStateRef.current;
    const anchorIdx = anchor ? keyToIndex.get(anchor.key) : undefined;

    // ResizeObserver tracks rows retained across scrolls. Only newly
    // mounted rows need a synchronous read when moving the window.
    const previous = committedRangeRef.current;
    const reuseMeasurements =
      rowResizeObserverRef.current &&
      !itemsChanged &&
      !layoutChanged &&
      !primaryChanged &&
      !translationsPatchedThisRender;
    let anyHeightChanged = false;
    let centerChanged = false;
    let deltaAboveAnchor = 0;
    for (let i = virtualRange.start; i < virtualRange.end; i++) {
      if (reuseMeasurements && i >= previous.start && i < previous.end) continue;
      const item = visibleItems[i]!;
      const el = rowElementsRef.current.get(item.key);
      if (!el) continue;
      const h = measureElementHeight(el);
      if (h <= 0) continue;
      const prevH = heightTable.heightOf(i);
      if (h !== prevH) {
        measuredHeightsRef.current.set(item.key, h);
        const delta = heightTable.setHeight(i, h);
        anyHeightChanged = true;
        if (i <= primaryVisibleIdx) centerChanged = true;
        if (anchorIdx !== undefined && i < anchorIdx) {
          deltaAboveAnchor += delta;
        }
      } else if (!measuredHeightsRef.current.has(item.key)) {
        measuredHeightsRef.current.set(item.key, h);
      }
    }

    const vp = container.clientHeight > 0 ? container.clientHeight : effectiveViewportHeight;
    const nextMaxScrollTop = Math.max(0, heightTable.totalHeight() + SUBTITLE_LIST_PADDING * 2 - vp);

    // At the bottom, the browser may already have clamped scrollTop as
    // estimated rows were replaced. Applying their height delta again
    // would pull the viewport away from the last cue.
    if (!follow && atEndRef.current && !itemsChanged && !layoutChanged) {
      container.scrollTop = nextMaxScrollTop;
      scrollTopRef.current = container.scrollTop;
      captureVirtualAnchor(container.scrollTop);
    } else if (!follow && anchor && anchorIdx !== undefined) {
      const anchorEl = rowElementsRef.current.get(anchor.key);
      if (itemsChanged || layoutChanged) {
        const isUnvirtualized = virtualRange.start === 0 && virtualRange.end === visibleItems.length;
        if (anchor.mode === "dom" && isUnvirtualized && anchorEl) {
          const boxRect = container.getBoundingClientRect();
          const btnRect = anchorEl.getBoundingClientRect();
          if (boxRect.height > 0 && btnRect.height > 0) {
            const shift = btnRect.top - boxRect.top - anchor.viewportOffset;
            if (shift !== 0) {
              const nextTop = Math.max(0, container.scrollTop + shift);
              programmaticScrollTopRef.current = nextTop;
              container.scrollTop = nextTop;
              scrollTopRef.current = nextTop;
            }
          } else {
            const nextTop = Math.min(
              nextMaxScrollTop,
              Math.max(0, SUBTITLE_LIST_PADDING + heightTable.offsetOf(anchorIdx) - anchor.viewportOffset),
            );
            programmaticScrollTopRef.current = nextTop;
            container.scrollTop = nextTop;
            scrollTopRef.current = nextTop;
          }
        } else {
          const nextTop = Math.min(
            nextMaxScrollTop,
            Math.max(0, SUBTITLE_LIST_PADDING + heightTable.offsetOf(anchorIdx) - anchor.viewportOffset),
          );
          if (Math.abs(container.scrollTop - nextTop) > 0.5) {
            programmaticScrollTopRef.current = nextTop;
            container.scrollTop = nextTop;
          }
          scrollTopRef.current = container.scrollTop;
        }
      } else if (deltaAboveAnchor !== 0 && anchor.mode === "virtual") {
        const nextTop = Math.min(nextMaxScrollTop, Math.max(0, container.scrollTop + deltaAboveAnchor));
        programmaticScrollTopRef.current = nextTop;
        container.scrollTop = nextTop;
        scrollTopRef.current = nextTop;
      }
    } else if (follow && primaryVisibleIdx >= 0) {
      // Later passes can mount previously unmeasured rows above the cue.
      // Recompute the absolute target so their deltas are applied exactly once.
      if (needsFollowJump || primaryChanged || centerChanged) {
        const smooth = !needsFollowJump && (primaryChanged || smoothTargetRef.current !== null);
        centerCue(container, centeredCueTop(heightTable, primaryVisibleIdx, vp), smooth);
      }
    } else if (itemsChanged || layoutChanged) {
      if (container.scrollTop > nextMaxScrollTop) {
        programmaticScrollTopRef.current = nextMaxScrollTop;
        container.scrollTop = nextMaxScrollTop;
      }
      scrollTopRef.current = container.scrollTop;
    }

    if (itemsChanged || layoutChanged || follow) atEndRef.current = false;
    committedRangeRef.current = { start: virtualRange.start, end: virtualRange.end };
    prevVisibleItemsRef.current = visibleItems;
    prevLayoutSigRef.current = layoutSig;
    prevFollowRef.current = follow;
    prevPrimaryIdxRef.current = primaryVisibleIdx;

    // Sync window or spacer padding if measured heights changed significantly.
    if (anyHeightChanged) {
      const nextRange = heightTable.computeRange(
        Math.max(0, container.scrollTop - SUBTITLE_LIST_PADDING),
        vp,
        SUBTITLE_OVERSCAN,
      );
      if (nextRange.start !== virtualRange.start || nextRange.end !== virtualRange.end) {
        refreshRange((n) => n + 1);
      } else if (innerRef.current) {
        innerRef.current.style.paddingTop = `${nextRange.paddingTop}px`;
        innerRef.current.style.paddingBottom = `${nextRange.paddingBottom}px`;
      }
    }
  }, [
    virtualRange.start,
    virtualRange.end,
    visibleItems,
    keyToIndex,
    heightTable,
    layoutSig,
    follow,
    trimmedSearch,
    primaryVisibleIdx,
    centerCue,
    captureVirtualAnchor,
    needsFollowJump,
    effectiveViewportHeight,
    translationEntries,
  ]);

  useEffect(() => {
    if (!exportedNote) return;
    const timer = setTimeout(() => setExportedNote(false), 2500);
    return () => clearTimeout(timer);
  }, [exportedNote]);

  const jobForThis = job?.episodeId === episodeId ? job : null;
  const isJobActive = jobForThis?.status === "loading" || jobForThis?.status === "generating";
  const otherJobActive =
    job !== null &&
    job.episodeId !== "" &&
    job.episodeId !== episodeId &&
    (job.status === "loading" || job.status === "generating");
  const pct =
    jobForThis && jobForThis.totalWindows > 0
      ? Math.min(100, Math.round((jobForThis.coveredWindows / jobForThis.totalWindows) * 100))
      : null;
  const sourceLabel = subtitleSourceLabel(source);
  const canResume = source === "partial" && !complete && !isJobActive;

  const openSpeechSettings = () => {
    useRadio.getState().openSettings(true);
    requestAnimationFrame(() => {
      document.getElementById("subtitle-settings")?.scrollIntoView?.({ behavior: "smooth", block: "start" });
    });
  };

  const openTranslationSettings = () => {
    useRadio.getState().openSettings(true);
    requestAnimationFrame(() => {
      document.getElementById("translation-settings")?.scrollIntoView?.({ behavior: "smooth", block: "start" });
    });
  };

  const trJobForThis = translationJob?.episodeId === episodeId ? translationJob : null;
  const hasTranslations = Object.keys(translationEntries).length > 0;

  return (
    <div className="flex flex-auto flex-col gap-3">
      <div className="flex flex-wrap items-center gap-2 text-xs">
        {isJobActive ? (
          <button
            type="button"
            onClick={() => void usePodcast.getState().cancelTranscription(episodeId)}
            className="rounded-lg bg-red-500/12 px-2.5 py-1 font-medium text-red-600 hover:bg-red-500/20 dark:text-red-400"
          >
            {m.podcastStopSubtitles()}
          </button>
        ) : (
          <button
            type="button"
            disabled={otherJobActive}
            onClick={() => {
              const posMs = Math.round(usePlaybackTime.getState().currentTime * 1000);
              void usePodcast.getState().startTranscription(episodeId, posMs);
            }}
            className="rounded-lg bg-[var(--accent)] px-2.5 py-1 font-medium text-white hover:opacity-90 disabled:opacity-40"
          >
            {canResume ? m.podcastResumeSubtitles() : m.podcastGenerateSubtitles()}
          </button>
        )}
        {!isLocalAudio && (
          <button
            type="button"
            disabled={isJobActive}
            onClick={() => void usePodcast.getState().loadTranscript(episodeId, { preferFeed: true })}
            className="rounded-lg border border-neutral-300 px-2.5 py-1 hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800"
          >
            {m.podcastLoadSubtitles()}
          </button>
        )}
        <button
          type="button"
          disabled={isJobActive}
          onClick={() => void usePodcast.getState().importTranscriptDialog(episodeId)}
          className="rounded-lg border border-neutral-300 px-2.5 py-1 hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800"
        >
          {m.podcastImportSubtitles()}
        </button>
        {cues.length > 0 && translationMode === "off" && !hasTranslations && (
          <button
            type="button"
            onClick={async () => {
              const saved = await usePodcast.getState().exportTranscriptDialog(episodeId);
              if (saved) setExportedNote(true);
            }}
            className="rounded-lg border border-neutral-300 px-2.5 py-1 hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
          >
            {exportedNote ? m.podcastExportedSubtitles() : m.podcastExportSubtitles()}
          </button>
        )}
        {cues.length > 0 && (translationMode !== "off" || hasTranslations) && (
          <div className="flex items-center overflow-hidden rounded-lg border border-neutral-300 dark:border-neutral-700">
            <button
              type="button"
              onClick={async () => {
                const saved = await usePodcast.getState().exportTranscriptWithModeDialog(episodeId, "original");
                if (saved) setExportedNote(true);
              }}
              className="px-2 py-1 hover:bg-neutral-100 dark:hover:bg-neutral-800"
            >
              {exportedNote ? m.podcastExportedSubtitles() : m.translationExportOriginal()}
            </button>
            <button
              type="button"
              onClick={async () => {
                const saved = await usePodcast
                  .getState()
                  .exportTranscriptWithModeDialog(episodeId, "bilingual", subtitleTranslationDirection);
                if (saved) setExportedNote(true);
              }}
              className="border-l border-neutral-300 px-2 py-1 hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
            >
              {m.translationExportBilingual()}
            </button>
            <button
              type="button"
              onClick={async () => {
                const saved = await usePodcast
                  .getState()
                  .exportTranscriptWithModeDialog(episodeId, "translated", subtitleTranslationDirection);
                if (saved) setExportedNote(true);
              }}
              className="border-l border-neutral-300 px-2 py-1 hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
            >
              {m.translationExportTranslated()}
            </button>
          </div>
        )}
        {sourceLabel && cues.length > 0 && (
          <span className="rounded-md bg-neutral-200/70 px-2 py-0.5 text-[11px] text-neutral-600 dark:bg-neutral-800 dark:text-neutral-300">
            {sourceLabel}
          </span>
        )}
        {cues.length > 0 && (
          <div className="flex flex-wrap items-center gap-1.5">
            <select
              aria-label={m.translationMode()}
              value={translationMode}
              onChange={(e) => {
                const next = e.target.value;
                void useSettings.getState().update({ subtitleTranslationMode: next });
                if (next === "off") {
                  void usePodcast.getState().cancelTranslation(episodeId);
                }
              }}
              className="rounded-lg border border-neutral-300 bg-white px-2 py-1 text-[11px] dark:border-neutral-700 dark:bg-neutral-800"
            >
              <option value="off">{m.translationModeOff()}</option>
              <option value="bilingual">{m.translationModeBilingual()}</option>
              <option value="translated">{m.translationModeTranslated()}</option>
            </select>
            {translationMode !== "off" && (
              <select
                aria-label={m.translationDirection()}
                value={subtitleTranslationDirection || "auto"}
                onChange={(e) => void useSettings.getState().update({ subtitleTranslationDirection: e.target.value })}
                className="rounded-lg border border-neutral-300 bg-white px-2 py-1 text-[11px] dark:border-neutral-700 dark:bg-neutral-800"
              >
                <option value="auto">{m.translationDirAuto()}</option>
                <option value="en-zh">{m.translationDirEnZh()}</option>
                <option value="zh-en">{m.translationDirZhEn()}</option>
              </select>
            )}
            {translationMode !== "off" && trJobForThis?.status === "translating" && (
              <span className="rounded-md bg-[var(--accent)]/12 px-2 py-0.5 text-[11px] tabular-nums text-[var(--accent)]">
                {m.translationStatusTranslating(trJobForThis.translatedCount, trJobForThis.totalCount)}
              </span>
            )}
            {translationMode !== "off" && trJobForThis?.status === "model_missing" && (
              <button
                type="button"
                onClick={openTranslationSettings}
                className="rounded-md bg-amber-500/15 px-2 py-0.5 text-[11px] font-medium text-amber-700 hover:bg-amber-500/25 dark:text-amber-300"
              >
                {m.translationStatusMissingModel()}
              </button>
            )}
            {translationMode !== "off" && trJobForThis?.status === "worker_missing" && (
              <span className="rounded-md bg-amber-500/15 px-2 py-0.5 text-[11px] text-amber-700 dark:text-amber-300">
                {m.translationStatusMissingWorker()}
              </span>
            )}
          </div>
        )}
        {cues.length > 0 && (
          <div className="ml-auto flex items-center gap-1.5">
            <div className="flex items-center overflow-hidden rounded-lg border border-neutral-300 dark:border-neutral-700">
              <button
                type="button"
                aria-label={m.subtitleFontSizeDecrease()}
                title={m.subtitleFontSizeDecrease()}
                disabled={clampedFontSize <= SUBTITLE_FONT_SIZE_MIN}
                onClick={() => {
                  if (!follow) captureReadingAnchor();
                  void useSettings.getState().update({
                    subtitleFontSize: Math.max(SUBTITLE_FONT_SIZE_MIN, clampedFontSize - 2),
                  });
                }}
                className="px-2 py-1 text-[11px] hover:bg-neutral-100 disabled:opacity-40 dark:hover:bg-neutral-800"
              >
                A-
              </button>
              <button
                type="button"
                aria-label={m.subtitleFontSizeIncrease()}
                title={m.subtitleFontSizeIncrease()}
                disabled={clampedFontSize >= SUBTITLE_FONT_SIZE_MAX}
                onClick={() => {
                  if (!follow) captureReadingAnchor();
                  void useSettings.getState().update({
                    subtitleFontSize: Math.min(SUBTITLE_FONT_SIZE_MAX, clampedFontSize + 2),
                  });
                }}
                className="border-l border-neutral-300 px-2 py-1 text-[11px] hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800"
              >
                A+
              </button>
            </div>
            <button
              type="button"
              onClick={() => {
                if (follow) {
                  startManualReading();
                } else {
                  anchorStateRef.current = null;
                  followRef.current = true;
                  setFollow(true);
                }
              }}
              className={`rounded-lg px-2.5 py-1 text-[11px] ${
                follow
                  ? "bg-neutral-200/70 dark:bg-neutral-800"
                  : "bg-amber-500/15 font-medium text-amber-700 dark:text-amber-300"
              }`}
            >
              {follow ? m.podcastAutoFollow() : `${m.podcastManualScroll()} · ${m.podcastResumeFollow()}`}
            </button>
          </div>
        )}
      </div>

      {/* Live progressive transcription status banner */}
      {isJobActive && (
        <div className="rounded-xl border border-[var(--accent)]/30 bg-[var(--accent)]/8 px-3 py-2 text-xs">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="flex items-center gap-2 font-medium text-[var(--accent)]">
              <span className="h-2 w-2 animate-pulse rounded-full bg-[var(--accent)]" aria-hidden="true" />
              {jobForThis?.status === "loading"
                ? m.podcastSubtitleLoadingModel()
                : `${m.podcastSubtitleGenerating()} · ${formatTimeSec((jobForThis?.positionMs ?? 0) / 1000)}`}
            </span>
            <span className="tabular-nums text-neutral-500 dark:text-neutral-400">
              {pct !== null ? `${pct}% · ` : ""}
              {cues.length > 0 ? m.podcastSubtitleLinesCount(cues.length) : m.podcastSubtitleWaitingSpeech()}
            </span>
          </div>
          {pct !== null && (
            <div className="mt-1.5 h-1.5 w-full overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-700">
              <div
                className="h-full rounded-full bg-[var(--accent)] transition-all"
                style={{ width: `${pct}%` }}
              />
            </div>
          )}
        </div>
      )}

      {otherJobActive && job && (
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-neutral-200 bg-neutral-100/70 px-3 py-2 text-xs text-neutral-600 dark:border-neutral-800 dark:bg-neutral-900 dark:text-neutral-300">
          <span>{m.podcastSubtitleOtherRunning(job.episodeTitle || job.episodeId)}</span>
          <button
            type="button"
            onClick={() => void usePodcast.getState().cancelTranscription(job.episodeId)}
            className="text-red-600 hover:underline dark:text-red-400"
          >
            {m.cancel()}
          </button>
        </div>
      )}

      {canResume && cues.length > 0 && (
        <p className="text-xs text-neutral-500 dark:text-neutral-400">{m.podcastSubtitlePartialNotice()}</p>
      )}

      {cues.length > 0 && (
        <div className="flex items-center gap-2">
          <input
            type="search"
            value={search}
            onChange={(e) => {
              anchorStateRef.current = null;
              interruptedTargetRef.current = null;
              scrollTopRef.current = 0;
              if (listRef.current) {
                cancelSmoothFollow(listRef.current);
                programmaticScrollTopRef.current = 0;
                listRef.current.scrollTop = 0;
              }
              setSearch(e.target.value);
            }}
            placeholder={m.podcastSubtitleSearchPlaceholder()}
            aria-label={m.podcastSubtitleSearchPlaceholder()}
            className="h-8 min-w-0 flex-1 rounded-lg border border-neutral-300 bg-white px-2.5 text-xs outline-none focus:border-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-800"
          />
          {trimmedSearch && (
            <span className="shrink-0 text-[11px] tabular-nums text-neutral-500">
              {m.podcastSubtitleSearchCount(visibleItems.length)}
            </span>
          )}
        </div>
      )}

      {error && (
        <div className="flex flex-wrap items-center gap-2 rounded-lg bg-amber-500/10 px-3 py-2 text-xs text-amber-700 dark:text-amber-300">
          <span className="min-w-0 flex-1">{errorText(error)}</span>
          {isSpeechSetupError(error) && (
            <button
              type="button"
              onClick={openSpeechSettings}
              className="shrink-0 rounded-md bg-[var(--accent)] px-2 py-1 text-[11px] font-medium text-white"
            >
              {m.podcastSubtitleConfigure()}
            </button>
          )}
        </div>
      )}

      {loading && cues.length === 0 ? (
        <p className="text-xs text-neutral-500">{m.loading()}</p>
      ) : cues.length === 0 ? (
        !isJobActive && <p className="text-xs text-neutral-500">{m.podcastNoSubtitles()}</p>
      ) : visibleItems.length === 0 ? (
        <p className="text-xs text-neutral-500">{m.podcastSubtitleNoMatches()}</p>
      ) : (
        // Size containment keeps the virtual spacers out of the grid's
        // intrinsic height. Only the space below the toolbar is scrollable.
        <div
          ref={listRef}
          data-subtitle-list="true"
          tabIndex={0}
          style={{ overflowAnchor: "none" }}
          onWheel={startManualReading}
          onTouchMove={startManualReading}
          onPointerDown={(event) => {
            const box = event.currentTarget;
            if (event.target !== box) return;
            const x = event.clientX - box.getBoundingClientRect().left - box.clientLeft;
            if (x < 0 || x >= box.clientWidth) startManualReading();
          }}
          onKeyDown={(event) => {
            if (["Home", "End", "PageUp", "PageDown", "ArrowUp", "ArrowDown"].includes(event.key)) {
              startManualReading();
            }
          }}
          onScroll={() => {
            const container = listRef.current;
            if (!container) return;
            const st = container.scrollTop;
            // Chromium can apply the last compositor delta after an instant
            // resize jump. Correct it once, unless user input took over.
            const interrupted = interruptedTargetRef.current;
            interruptedTargetRef.current = null;
            const previousTop = scrollTopRef.current;
            scrollTopRef.current = st;
            const target = smoothTargetRef.current;
            const inFlight = target !== null &&
              st >= Math.min(previousTop, target) - 1 && st <= Math.max(previousTop, target) + 1;
            if (target !== null && Math.abs(st - target) < 1) smoothTargetRef.current = null;
            const isProgrammatic = inFlight || (programmaticScrollTopRef.current !== null &&
              Math.abs(st - programmaticScrollTopRef.current) < 1);
            programmaticScrollTopRef.current = null;
            const vp = container.clientHeight > 0 ? container.clientHeight : effectiveViewportHeight;
            const next = heightTable.computeRange(
              Math.max(0, st - SUBTITLE_LIST_PADDING),
              vp,
              SUBTITLE_OVERSCAN,
            );
            // Scroll events can precede ResizeObserver. A smaller viewport
            // alone must not be interpreted as a scrollbar drag.
            const resizing = vp !== effectiveViewportHeight ||
              Math.abs(Math.max(0, container.clientWidth - SUBTITLE_LIST_PADDING * 2) - contentWidth) >= 4;
            if (!resizing && interrupted !== null && followRef.current && Math.abs(st - interrupted) >= 1 &&
                primaryVisibleIdx >= next.start && primaryVisibleIdx < next.end) {
              centerCue(container, interrupted, false);
              return;
            }
            if (!resizing && !isProgrammatic && primaryVisibleIdx >= 0 &&
                (target !== null || primaryVisibleIdx < next.start || primaryVisibleIdx >= next.end)) {
              startManualReading();
            }
            if (!followRef.current && !isProgrammatic) {
              atEndRef.current = st > 0 && Math.abs(container.scrollHeight - vp - st) <= 1;
              captureVirtualAnchor(st);
            }
            const cur = committedRangeRef.current;
            if (next.start !== cur.start || next.end !== cur.end) {
              refreshRange((n) => n + 1);
            }
          }}
          className="min-h-40 flex-auto overflow-y-auto rounded-xl border border-neutral-200 bg-white p-2 [contain:size] max-sm:min-h-[55vh] dark:border-neutral-800 dark:bg-neutral-900"
        >
          <div
            ref={innerRef}
            style={{ paddingTop: virtualRange.paddingTop, paddingBottom: virtualRange.paddingBottom }}
            className="space-y-1"
          >
            {visibleItems.slice(virtualRange.start, virtualRange.end).map(({ cue, idx, key }) => {
              const display = resolveCueTranslationDisplay(
                cue.text,
                translationMode !== "off" ? translationEntries[computeCueKey(cue)] : undefined,
                translationMode,
              );
              return (
                <SubtitleCueRow
                  key={key}
                  cue={cue}
                  cueKey={key}
                  mainText={display.main}
                  subText={display.sub}
                  isActive={activeSet.has(idx) || (activeSet.size === 0 && idx === anchorIndex)}
                  textStyle={cueTextStyle}
                  onSeek={seekPodcast}
                  onRowRef={onRowRef}
                />
              );
            })}
          </div>
        </div>
      )}
    </div>
  );
});

function InfoItem({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="min-w-0">
      <dt className="mb-1 text-xs text-neutral-500 dark:text-neutral-400">{label}</dt>
      <dd className="break-words text-sm font-medium">{children}</dd>
    </div>
  );
}

function AddressRow({ label, value, homepage = false }: { label: string; value: string; homepage?: boolean }) {
  const [copied, setCopied] = useState(false);
  const [error, setError] = useState("");
  useEffect(() => {
    if (!copied) return;
    const timer = setTimeout(() => setCopied(false), 2000);
    return () => clearTimeout(timer);
  }, [copied]);

  const copy = async () => {
    setError("");
    try {
      await Service.copyText(value);
      setCopied(true);
    } catch {
      setCopied(false);
      setError("radio:copyFailed");
      notifyError("radio:copyFailed", copy);
    }
  };
  const open = async () => {
    setError("");
    try {
      await Service.openHomepage(value);
    } catch {
      setError("radio:openHomepageFailed");
      notifyError("radio:openHomepageFailed", open);
    }
  };

  return (
    <div>
      <div className="mb-1.5 flex flex-wrap items-center justify-between gap-2">
        <h4 className="text-xs font-medium text-neutral-500 dark:text-neutral-400">{label}</h4>
        {value && (
          <div className="flex gap-3 text-xs font-medium">
            {homepage && /^https?:\/\//i.test(value.trim()) && (
              <button type="button" onClick={() => void open()} className="text-[var(--accent)] hover:underline">
                {m.openHomepage()} ↗
              </button>
            )}
            <button
              type="button"
              onClick={() => void copy()}
              aria-label={`${m.copy()} · ${label}`}
              className="text-[var(--accent)] hover:underline"
            >
              {copied ? m.copied() : m.copy()}
            </button>
          </div>
        )}
      </div>
      <p className="select-text break-all rounded-lg bg-neutral-200/50 px-3 py-2.5 font-mono text-xs leading-relaxed text-neutral-600 dark:bg-neutral-800/70 dark:text-neutral-300">
        {value || m.unknown()}
      </p>
      <span role="status" className="sr-only">
        {copied ? m.copied() : ""}
      </span>
      {error && (
        <p role="alert" className="mt-1 text-xs text-red-600 dark:text-red-400">
          {errorText(error)}
        </p>
      )}
    </div>
  );
}

function CoverBig({ artwork, favicon, isPodcast = false }: { artwork?: string; favicon?: string; isPodcast?: boolean }) {
  const [failed, setFailed] = useState<string[]>([]);
  useEffect(() => setFailed([]), [artwork, favicon]);
  const src = [artwork, favicon].find((url) => url && !failed.includes(url));

  return (
    <div
      className={`flex aspect-square w-full items-center justify-center overflow-hidden rounded-3xl border border-neutral-200 bg-white shadow-lg dark:border-neutral-800 dark:bg-neutral-900 ${
        isPodcast ? "max-w-[clamp(8rem,100vh-26rem,16rem)]" : "max-w-64"
      }`}
    >
      {src ? (
        <img
          key={src}
          src={src}
          alt=""
          onError={() => setFailed((urls) => [...urls, src])}
          className={`metadata-in h-full w-full ${isPodcast ? "object-cover" : "object-contain p-5"}`}
        />
      ) : isPodcast ? (
        <PodcastIcon className="h-24 w-24 text-[var(--accent)]" />
      ) : (
        <RadioIcon className="h-24 w-24 text-[var(--accent)]" />
      )}
    </div>
  );
}

function CopyLinkAtTimeButton({
  feedUrl,
  episode,
}: {
  feedUrl: string;
  episode: import("../mygo").PodcastEpisodeDetail;
}) {
  const sec = usePlaybackTime((s) => Math.floor(Math.max(0, s.currentTime)));
  if (sec <= 0) return null;
  return (
    <button
      type="button"
      onClick={async () => {
        const uri = buildPodcastEpisodeShareLink({
          feedUrl,
          episode,
          timestampSec: sec,
        });
        if (await copyToClipboard(uri)) {
          notifyInfo(m.shareLinkCopied());
        }
      }}
      className="h-8 rounded-lg border border-neutral-300 px-2.5 text-xs tabular-nums hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
    >
      {m.shareCopyLinkAtTime(formatTimeSec(sec))}
    </button>
  );
}

function EpisodeShareButtons({
  episode,
  subscriptionUrl,
}: {
  episode: import("../mygo").PodcastEpisodeDetail;
  subscriptionUrl: string;
}) {
  const feedUrl = usePodcast((s) => s.feeds.find((f) => f.id === episode.feedId)?.url) || subscriptionUrl;
  if (!feedUrl) return null;
  const copyLink = async () => {
    const uri = buildPodcastEpisodeShareLink({
      feedUrl,
      episode,
    });
    if (await copyToClipboard(uri)) {
      notifyInfo(m.shareLinkCopied());
    }
  };
  const copyText = async () => {
    const sec = Math.floor(Math.max(0, usePlaybackTime.getState().currentTime));
    const text = buildPodcastEpisodeShareText({
      feedUrl,
      episode,
      timestampSec: sec > 0 ? sec : undefined,
    });
    if (await copyToClipboard(text)) {
      notifyInfo(m.shareTextCopied());
    }
  };

  return (
    <>
      <button
        type="button"
        onClick={() => void copyLink()}
        className="h-8 rounded-lg border border-neutral-300 px-2.5 text-xs hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
      >
        {m.shareCopyLink()}
      </button>
      <CopyLinkAtTimeButton feedUrl={feedUrl} episode={episode} />
      <button
        type="button"
        onClick={() => void copyText()}
        className="h-8 rounded-lg border border-neutral-300 px-2.5 text-xs hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
      >
        {m.shareCopyAsText()}
      </button>
    </>
  );
}

import { memo, useCallback, useEffect, useMemo, useReducer, useState, type CSSProperties } from "react";
import { useShallow } from "zustand/react/shallow";
import { useCueBoundaryScheduler } from "../hooks/useCueBoundaryTick";
import { useVirtualizedTranscript } from "../hooks/useVirtualizedTranscript";
import { hasLiveVodClock, readVodClock, useVodClockRevision } from "../hooks/useWordHighlight";
import { errorText } from "../i18n";
import { messages as m } from "../locales";
import { Service, type PodcastBookmark, type PodcastChapter, type PodcastEpisodeDetail, type PodcastTranscriptCue } from "../mygo";
import { notifyError, notifyInfo } from "../notifications";
import { useSettings } from "../settings";
import { useRadio } from "../store";
import { usePlaybackTime } from "../stores/playbackTime";
import { findSubscribedFeedId, isAnyUrlSubscribing, usePodcast } from "../stores/podcast";
import { buildPodcastEpisodeShareLink, buildPodcastEpisodeShareText, buildStationShareLink, buildStationShareText, copyToClipboard } from "../utils/shareLink";
import {
  buildStableCueKeys, clampSubtitleFontSize, computeCueKey, getSubtitleIndex, isLocalAudioId, isSpeechSetupError,
  normalizeTranslationMode, resolveCueTranslationDisplay, SUBTITLE_FONT_SIZE_MAX, SUBTITLE_FONT_SIZE_MIN, subtitleTextStyle,
} from "../utils/subtitles";
import { estimateSubtitleCueHeight } from "../utils/virtualHeightIndex";
import { canHighlightCueWords } from "../utils/wordHighlight";
import { Modal } from "./Dialogs";
import { TimedCaptionText } from "./podcast/TimedCaptionText";
import { formatPublished, formatTimeSec, SPEED_PRESETS } from "./podcast/format";
import { CloseIcon, CLS, MediaCover, openSettingsSection, PlayPauseIcon, PodcastScrubber, StopIcon, TranslationControls, useFlashFlag } from "./shared";
import { CountryFlag, EqBars, HeartIcon } from "./ui";

const EMPTY_CHAPTERS: PodcastChapter[] = [], EMPTY_BOOKMARKS: PodcastBookmark[] = [], EMPTY_CUES: PodcastTranscriptCue[] = [];
const EMPTY_TRANSLATIONS: Record<string, string> = {};
const getPanelPaddingY = () => 8;
const SOURCE_LABELS: Record<string, () => string> = { feed: m.podcastSubtitleSourceFeed, import: m.podcastSubtitleSourceImport, "local-asr": m.podcastSubtitleSourceASR, partial: m.podcastSubtitleSourcePartial };
const OUT_BTN = "h-8 rounded-lg border border-neutral-300 px-2.5 text-xs hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800";

export function NowPlayingLayer() {
  return useRadio((s) => s.nowPlayingOpen) ? <NowPlayingLayerContent /> : null;
}

function NowPlayingLayerContent() {
  const { mediaKind, station, episode, openNowPlaying } = useRadio(useShallow((s) => ({ mediaKind: s.mediaKind, station: s.station, episode: s.episode, openNowPlaying: s.openNowPlaying })));
  const isPodcast = mediaKind === "podcast" && episode !== null;
  if (!station && !isPodcast) return null;
  return (
    <Modal title={isPodcast ? m.podcastEpisodeDetails() : m.stationDetails()} onClose={() => openNowPlaying(false)} data-now-playing="true" className="np-layer relative flex h-full w-full flex-col bg-[var(--app-bg)] px-6 pt-5 text-[var(--app-text)] sm:px-8">
      <button type="button" onClick={() => openNowPlaying(false)} className="absolute right-6 top-3 rounded-full p-2 text-neutral-500 transition-colors hover:bg-neutral-200 dark:hover:bg-neutral-800" aria-label={m.closeEsc()} title={m.closeEsc()}>
        <CloseIcon className="h-5 w-5" />
      </button>
      {isPodcast ? <EpisodeDetails key={episode.id} /> : <StationDetails key={station!.stationuuid || station!.url} />}
    </Modal>
  );
}

const VolumeRow = ({ volume, setVolume }: { volume: number; setVolume: (v: number) => void }) => (
  <label className="flex w-full items-center gap-3 text-xs text-neutral-500 dark:text-neutral-400">
    <span>{m.volume()}</span>
    <input aria-label={m.volume()} type="range" min={0} max={100} value={volume} onChange={(e) => setVolume(Number(e.target.value))} className="h-1 min-w-0 flex-1 cursor-pointer accent-[var(--accent)]" />
    <span className="w-8 text-right tabular-nums">{volume}%</span>
  </label>
);

const BigPlayButton = ({ active, onClick }: { active: boolean; onClick: () => void }) => (
  <button type="button" onClick={onClick} aria-label={active ? m.pause() : m.play()} title={active ? m.pause() : m.play()} className="flex h-14 w-14 items-center justify-center rounded-full bg-[var(--accent)] text-white shadow-lg transition-transform hover:scale-105 active:scale-95">
    <PlayPauseIcon playing={active} className="h-6 w-6" />
  </button>
);

function StationDetails() {
  const { station, title, icyName, playState, playbackError, artworkUrl, volume, togglePlay, setVolume, toggleFavorite } = useRadio(
    useShallow((s) => ({
      station: s.station, title: s.title, icyName: s.icyName, playState: s.playState, playbackError: s.playbackError,
      artworkUrl: s.artworkUrl, volume: s.volume, togglePlay: s.togglePlay, setVolume: s.setVolume, toggleFavorite: s.toggleFavorite,
    })),
  );
  if (!station) return null;
  const playing = playState === "playing", active = playing || playState === "connecting", unknown = m.unknown();
  const status = { playing: m.playing(), connecting: m.connecting(), paused: m.paused(), ready: m.ready(), idle: m.notPlaying(), failed: m.failed() }[playState];
  const location = [station.country || station.countrycode, station.state].filter(Boolean).join(" · ");
  const tags = [...new Set((station.tagsList?.length ? station.tagsList : (station.tags || "").split(",")).map((t) => t.trim()).filter(Boolean))];
  const streamURL = station.url_resolved || station.url;

  return (
    <div className="np-layer-body min-h-0 flex-1 overflow-y-auto overscroll-contain pb-8 pt-3">
      <div className="mx-auto grid max-w-5xl gap-8 min-[560px]:grid-cols-[200px_minmax(0,1fr)] md:grid-cols-[250px_minmax(0,1fr)] lg:gap-12">
        <section aria-label={m.nowPlaying()} className="flex min-w-0 flex-col items-center gap-5 pt-1">
          <MediaCover sources={[active ? artworkUrl : "", station.favicon]} className="flex aspect-square w-full max-w-64 items-center justify-center overflow-hidden rounded-3xl border border-neutral-200 bg-white shadow-lg dark:border-neutral-800 dark:bg-neutral-900" imgClassName="metadata-in h-full w-full object-contain p-5" iconClassName="h-24 w-24 text-[var(--accent)]" />
          <div className="w-full text-center">
            <p role="status" className={`flex items-center justify-center gap-2 text-xs font-medium ${playState === "failed" ? "text-red-600 dark:text-red-400" : "text-neutral-500 dark:text-neutral-400"}`}>
              {playing && <EqBars />}{status}
            </p>
            <p key={title} className="metadata-in mt-2 break-words text-base font-medium leading-relaxed">
              {playState === "failed" ? errorText(playbackError) || m.failed() : active ? title || m.noTrackInfo() : m.notPlaying()}
            </p>
            {icyName && icyName !== station.name && <p className={`mt-1 break-words ${CLS.muted}`}>{icyName}</p>}
          </div>
          <div className="flex items-center justify-center gap-5">
            {station.stationuuid && (
              <button type="button" onClick={() => void toggleFavorite(station)} aria-label={station.favorite ? m.unfavorite() : m.favorite()} title={station.favorite ? m.unfavorite() : m.favorite()} className={`rounded-full p-3 hover:bg-neutral-200 dark:hover:bg-neutral-800 ${station.favorite ? "text-[var(--accent)]" : "text-neutral-500"}`}>
                <HeartIcon filled={station.favorite} />
              </button>
            )}
            <BigPlayButton active={active} onClick={togglePlay} />
            <button type="button" disabled={playState === "idle" || playState === "ready"} onClick={() => useRadio.getState().handleUICommand("stop")} aria-label={m.stop()} title={m.stop()} className="rounded-full p-3 text-neutral-500 hover:bg-neutral-200 disabled:opacity-30 dark:hover:bg-neutral-800">
              <StopIcon />
            </button>
          </div>
          <VolumeRow volume={volume} setVolume={setVolume} />
        </section>

        <section aria-label={m.stationInfo()} className="min-w-0">
          <p className={`mb-2 font-medium ${CLS.muted}`}>{!station.stationuuid ? m.temporaryStation() : station.custom ? m.custom() : m.stationInfo()}</p>
          <h3 className="break-words text-2xl font-semibold tracking-tight">{station.name}</h3>
          <dl className={`mt-6 grid grid-cols-2 gap-x-5 gap-y-5 p-5 ${CLS.cardLg}`}>
            <InfoItem label={m.region()}><CountryFlag code={station.countrycode} className="mr-1.5" />{location || unknown}</InfoItem>
            <InfoItem label={m.language()}>{station.language || unknown}</InfoItem>
            <InfoItem label={m.audioFormat()}>{[station.codec?.toUpperCase(), station.hls ? "HLS" : ""].filter(Boolean).join(" · ") || unknown}</InfoItem>
            <InfoItem label={m.bitrate()}>{station.bitrate > 0 ? `${station.bitrate} kbps` : unknown}</InfoItem>
          </dl>
          <div className="mt-6">
            <h4 className={`mb-2.5 font-medium ${CLS.muted}`}>{m.tags()}</h4>
            {tags.length ? (
              <div className="flex flex-wrap gap-1.5">
                {tags.map((tag) => <span key={tag} className="max-w-full break-words rounded-lg bg-neutral-200/70 px-2.5 py-1 text-xs text-neutral-600 dark:bg-neutral-800 dark:text-neutral-300">{tag}</span>)}
              </div>
            ) : <p className="text-sm text-neutral-500 dark:text-neutral-400">{m.noTags()}</p>}
          </div>
          <div className="mt-6 space-y-4 border-t border-neutral-200 pt-5 dark:border-neutral-800">
            {station.stationuuid && (
              <div className="flex flex-wrap items-center gap-2">
                <button type="button" onClick={async () => { if (await copyToClipboard(buildStationShareLink(station))) notifyInfo(m.shareLinkCopied()); }} className={CLS.btnSecondary}>{m.shareCopyLink()}</button>
                <button type="button" onClick={async () => { if (await copyToClipboard(buildStationShareText(station))) notifyInfo(m.shareTextCopied()); }} className={CLS.btnSecondary}>{m.shareCopyAsText()}</button>
              </div>
            )}
            <AddressRow key={`stream:${streamURL}`} label={m.streamAddress()} value={streamURL} />
            {station.url && station.url !== streamURL && <AddressRow key={`original:${station.url}`} label={m.originalStreamAddress()} value={station.url} />}
            {station.homepage && <AddressRow key={`home:${station.homepage}`} label={m.stationHomepage()} value={station.homepage} homepage />}
          </div>
        </section>
      </div>
    </div>
  );
}

function EpisodeSpeedSelect({ setPodcastRate }: { setPodcastRate: (rate: number) => void }) {
  const playbackRate = usePlaybackTime((s) => s.playbackRate);
  return (
    <select aria-label={m.podcastSpeed()} value={playbackRate} onChange={(e) => setPodcastRate(Number(e.target.value))} className="h-8 rounded-lg border border-neutral-300 bg-white px-2 text-xs tabular-nums dark:border-neutral-700 dark:bg-neutral-800">
      {SPEED_PRESETS.map((r) => <option key={r} value={r}>{r}x</option>)}
    </select>
  );
}

function EpisodeDetails() {
  const {
    episode, podcastOffline, podcastEphemeral, podcastSubscriptionUrl, podcastTransientRequest, playState, playbackError,
    volume, skipBack, skipForward, nowPlayingTab, setNowPlayingTab, openNowPlaying, togglePlay, setVolume, seekPodcast,
    skipPodcast, setPodcastRate, playPodcastEpisode, playTransientPodcastEpisode,
  } = useRadio(
    useShallow((s) => ({
      episode: s.episode, podcastOffline: s.podcastOffline, podcastEphemeral: s.podcastEphemeral,
      podcastSubscriptionUrl: s.podcastSubscriptionUrl, podcastTransientRequest: s.podcastTransientRequest,
      playState: s.playState, playbackError: s.playbackError, volume: s.volume, skipBack: s.skipBack, skipForward: s.skipForward,
      nowPlayingTab: s.nowPlayingTab, setNowPlayingTab: s.setNowPlayingTab, openNowPlaying: s.openNowPlaying, togglePlay: s.togglePlay,
      setVolume: s.setVolume, seekPodcast: s.seekPodcast, skipPodcast: s.skipPodcast, setPodcastRate: s.setPodcastRate,
      playPodcastEpisode: s.playPodcastEpisode, playTransientPodcastEpisode: s.playTransientPodcastEpisode,
    })),
  );

  const showSubscribeUrls = useMemo(() => [podcastSubscriptionUrl, podcastTransientRequest?.feedUrl, podcastTransientRequest?.subscriptionUrl].filter((u): u is string => Boolean(u)), [podcastSubscriptionUrl, podcastTransientRequest?.feedUrl, podcastTransientRequest?.subscriptionUrl]);
  const resolvedSubscribedId = usePodcast((s) => (podcastEphemeral && showSubscribeUrls.length ? findSubscribedFeedId(s, showSubscribeUrls) : ""));
  const subscribingShow = usePodcast((s) => (podcastEphemeral && showSubscribeUrls.length ? isAnyUrlSubscribing(s.subscribingUrls, showSubscribeUrls) : false));
  const tab = podcastEphemeral && (nowPlayingTab === "bookmarks" || nowPlayingTab === "subtitles") ? "notes" : nowPlayingTab;

  useEffect(() => {
    if (!podcastEphemeral || !showSubscribeUrls.length) return;
    const st = usePodcast.getState();
    if (!st.feedsLoaded && !st.feedsLoading && typeof Service.podcastListFeeds === "function") void st.loadFeeds();
  }, [podcastEphemeral, showSubscribeUrls]);

  const episodeId = episode?.id;
  useEffect(() => {
    if (episodeId === undefined) return;
    void usePodcast.getState().loadChapters(episodeId);
    if (!podcastEphemeral) void usePodcast.getState().loadBookmarks(episodeId);
  }, [episodeId, podcastEphemeral]);

  useEffect(() => {
    if (episodeId !== undefined && !podcastEphemeral && tab === "subtitles" && usePodcast.getState().transcriptEpisodeId !== episodeId) void usePodcast.getState().loadTranscript(episodeId);
  }, [episodeId, podcastEphemeral, tab]);

  if (!episode) return null;
  const isLocalAudio = isLocalAudioId(episode.id), active = playState === "playing" || playState === "connecting";
  const tabs = podcastEphemeral
    ? ([["notes", m.podcastShowNotes()], ["chapters", m.podcastChapters()]] as const)
    : ([["notes", m.podcastShowNotes()], ["chapters", m.podcastChapters()], ["bookmarks", m.podcastBookmarks()], ["subtitles", m.podcastSubtitles()]] as const);

  return (
    <div className="np-layer-body min-h-0 flex-1 overflow-y-auto overscroll-contain pb-4 pt-3">
      <div className={`mx-auto grid max-w-[88rem] gap-8 min-[640px]:grid-cols-[260px_minmax(0,1fr)] lg:gap-12 ${tab === "subtitles" ? "min-[640px]:min-h-full" : ""}`}>
        <section aria-label={m.nowPlaying()} className="flex min-w-0 flex-col items-center gap-4 pt-1">
          <MediaCover sources={[episode.feedImage]} isPodcast className="flex aspect-square w-full max-w-[clamp(8rem,100vh-26rem,16rem)] items-center justify-center overflow-hidden rounded-3xl border border-neutral-200 bg-white shadow-lg dark:border-neutral-800 dark:bg-neutral-900" imgClassName="metadata-in h-full w-full object-cover" iconClassName="h-24 w-24 text-[var(--accent)]" />
          <div className="w-full text-center">
            <p className={`truncate font-medium ${CLS.muted}`}>{episode.feedTitle}{podcastEphemeral ? ` · ${m.podcastPreviewBadge()}` : podcastOffline ? ` · ${m.podcastOffline()}` : ""}</p>
            {playState === "failed" && <p role="alert" className="mt-1 text-xs text-red-500">{errorText(playbackError) || m.failed()}</p>}
          </div>
          <PodcastScrubber variant="detail" episodeDurationMs={episode.observedDurationMs || episode.durationMs} seekPodcast={seekPodcast} />
          <div className="flex items-center justify-center gap-3">
            <button type="button" onClick={() => skipPodcast(-skipBack)} aria-label={m.podcastSkipBack(skipBack)} className={`${CLS.btnSecondary} py-1.5 tabular-nums`}>-{skipBack}s</button>
            <BigPlayButton active={active} onClick={togglePlay} />
            <button type="button" onClick={() => skipPodcast(skipForward)} aria-label={m.podcastSkipForward(skipForward)} className={`${CLS.btnSecondary} py-1.5 tabular-nums`}>+{skipForward}s</button>
          </div>
          <div className="flex w-full flex-wrap items-center justify-center gap-1.5 text-xs">
            <EpisodeSpeedSelect setPodcastRate={setPodcastRate} />
            <button type="button" onClick={() => {
              if (podcastEphemeral) {
                if (playState === "playing") seekPodcast(0);
                else if (playState === "paused") { seekPodcast(0); togglePlay(); }
                else if (podcastTransientRequest) void playTransientPodcastEpisode(podcastTransientRequest);
              } else void playPodcastEpisode(episode.id, { fromStart: true });
            }} className={OUT_BTN}>{m.podcastPlayFromStart()}</button>
            {!podcastEphemeral && !isLocalAudio && !episode.offlineAvailable && (
              <button type="button" onClick={() => void usePodcast.getState().downloadEnqueue(episode.id)} className={OUT_BTN}>{m.podcastDownload()}</button>
            )}
            {!isLocalAudio && <EpisodeShareButtons episode={episode} subscriptionUrl={podcastSubscriptionUrl} />}
            {podcastEphemeral && podcastSubscriptionUrl && (
              resolvedSubscribedId ? (
                <button type="button" onClick={() => { openNowPlaying(false); useRadio.getState().setSource("podcast-subscriptions"); void usePodcast.getState().openShow(resolvedSubscribedId); }} className="h-8 rounded-lg bg-emerald-500/15 px-2.5 text-xs font-medium text-emerald-700 hover:bg-emerald-500/25 dark:text-emerald-400">{m.podcastSubscribed()} →</button>
              ) : (
                <button type="button" disabled={subscribingShow} onClick={() => {
                  const primary = podcastTransientRequest?.feedUrl || podcastSubscriptionUrl;
                  void usePodcast.getState().subscribeShowByUrl(primary, primary !== podcastSubscriptionUrl ? podcastSubscriptionUrl : "", { title: episode.feedTitle, author: episode.feedAuthor, image: episode.feedImage });
                }} className="h-8 rounded-lg bg-[var(--accent)] px-3 text-xs font-medium text-white hover:opacity-95 disabled:opacity-50">
                  {subscribingShow ? m.podcastSubscribing() : m.podcastSubscribeShow()}
                </button>
              )
            )}
          </div>
          <VolumeRow volume={volume} setVolume={setVolume} />
        </section>

        <section className="flex min-w-0 flex-col">
          <h3 className="break-words text-xl font-semibold tracking-tight">{episode.title}</h3>
          <p className={`mt-1 break-words ${CLS.muted}`}>{[episode.feedTitle, episode.feedAuthor, formatPublished(episode.published)].filter(Boolean).join(" · ")}</p>
          <div className="mt-4 flex flex-wrap gap-1 border-b border-neutral-200 pb-2 dark:border-neutral-800">
            {tabs.map(([key, label]) => (
              <button key={key} type="button" onClick={() => { setNowPlayingTab(key); if (key === "subtitles") void usePodcast.getState().loadTranscript(episode.id); }} className={`rounded-lg px-3 py-1.5 text-xs font-medium transition-colors ${tab === key ? "bg-[var(--accent)] text-white" : "text-neutral-600 hover:bg-neutral-200/70 dark:text-neutral-300 dark:hover:bg-neutral-800"}`}>{label}</button>
            ))}
          </div>
          <div className="mt-4 flex flex-auto flex-col">
            {tab === "notes" && (
              <div className="max-w-[716px] space-y-4">
                <p className="whitespace-pre-line text-sm leading-relaxed text-neutral-700 dark:text-neutral-300">{episode.description || m.unknown()}</p>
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
  const activeIdx = usePlaybackTime((s) => {
    const len = chapters.length, curMs = s.currentTime * 1000;
    if (!len || chapters[0]!.positionMs > curMs) return -1;
    let lo = 0, hi = len - 1;
    while (lo < hi) { const mid = (lo + hi + 1) >>> 1; if (chapters[mid]!.positionMs <= curMs) lo = mid; else hi = mid - 1; }
    return lo;
  });
  if (loading) return <p className="text-xs text-neutral-500">{m.loading()}</p>;
  if (!chapters.length) return <p className="text-xs text-neutral-500">{m.podcastNoChapters()}</p>;
  return (
    <div className="space-y-1">
      {chapters.map((ch, idx) => (
        <button key={`${ch.positionMs}-${idx}`} type="button" onClick={() => seekPodcast(ch.positionMs / 1000)} className={`flex w-full items-center gap-3 rounded-lg px-3 py-2 text-left text-xs transition-colors ${idx === activeIdx ? "bg-[var(--accent)]/12 font-medium text-[var(--accent)]" : "hover:bg-neutral-200/60 dark:hover:bg-neutral-800"}`}>
          <span className="w-14 shrink-0 font-mono tabular-nums text-neutral-400">{formatTimeSec(ch.positionMs / 1000)}</span>
          <span className="min-w-0 flex-1 truncate">{ch.title || `Chapter ${idx + 1}`}</span>
        </button>
      ))}
    </div>
  );
}

function AddBookmarkSubmitButton() {
  const currentSec = usePlaybackTime((s) => Math.floor(Math.max(0, s.currentTime)));
  return <button type="submit" className="h-8 rounded-lg bg-[var(--accent)] px-3 text-xs font-medium text-white">{m.podcastAddBookmark()} ({formatTimeSec(currentSec)})</button>;
}

function BookmarksPanel({ episodeId }: { episodeId: string }) {
  const bookmarks = usePodcast((s) => (s.bookmarksEpisodeId === episodeId ? s.bookmarks : EMPTY_BOOKMARKS));
  const seekPodcast = useRadio((s) => s.seekPodcast);
  const [note, setNote] = useState("");
  const add = async (e: React.FormEvent) => {
    e.preventDefault();
    await usePodcast.getState().addBookmark(episodeId, Math.round(usePlaybackTime.getState().currentTime * 1000), note);
    setNote("");
  };
  return (
    <div className="space-y-3">
      <form onSubmit={(e) => void add(e)} className="flex gap-2">
        <input value={note} onChange={(e) => setNote(e.target.value)} placeholder={m.podcastBookmarkNote()} aria-label={m.podcastBookmarkNote()} className={`${CLS.input} min-w-0 flex-1`} />
        <AddBookmarkSubmitButton />
      </form>
      {!bookmarks.length ? <p className="text-xs text-neutral-500">{m.podcastNoBookmarks()}</p> : (
        <div className="space-y-1.5">
          {bookmarks.map((bm) => (
            <div key={bm.id} className={`flex items-center gap-2 px-3 py-2 text-xs ${CLS.card}`}>
              <button type="button" onClick={() => seekPodcast(bm.positionMs / 1000)} className="font-mono font-medium tabular-nums text-[var(--accent)] hover:underline">{formatTimeSec(bm.positionMs / 1000)}</button>
              <span className="min-w-0 flex-1 break-words">{bm.note || "—"}</span>
              <button type="button" onClick={() => void usePodcast.getState().deleteBookmark(bm.id)} aria-label={m.podcastDeleteBookmark()} title={m.podcastDeleteBookmark()} className="rounded px-1.5 py-0.5 text-neutral-400 hover:text-red-500">×</button>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}

function ListVodTimedText({ cue, playing, rate, clockRevision }: { cue: PodcastTranscriptCue; playing: boolean; rate: number; clockRevision: number }) {
  const readClock = useCallback(() => readVodClock(playing), [playing]);
  return <TimedCaptionText cue={cue} enabled rate={rate} readClock={readClock} clockRevision={clockRevision} variant="list" />;
}

const SubtitleCueRow = memo(function SubtitleCueRow({
  cue, cueKey, mainText, subText, isActive, isCurrent, isWordTimed, playing, playbackRate, clockRevision, textStyle, onSeek, rowRef,
}: {
  cue: PodcastTranscriptCue; cueKey: string; mainText: string; subText: string; isActive: boolean; isCurrent: boolean; isWordTimed: boolean;
  playing: boolean; playbackRate: number; clockRevision: number; textStyle: CSSProperties; onSeek: (sec: number) => void; rowRef: React.RefCallback<HTMLButtonElement>;
}) {
  const mainNode = isWordTimed ? <ListVodTimedText cue={cue} playing={playing} rate={playbackRate} clockRevision={clockRevision} /> : mainText;
  return (
    <button data-cue-key={cueKey} ref={rowRef} type="button" aria-current={isCurrent ? "true" : undefined} onClick={() => onSeek(cue.startMs / 1000)} className={`flex w-full items-start gap-2.5 rounded-lg px-2.5 py-1.5 text-left leading-relaxed transition-colors motion-reduce:transition-none ${isActive ? "bg-[var(--accent)]/12 font-semibold text-neutral-900 dark:text-neutral-100" : "text-neutral-600 hover:bg-neutral-100 dark:text-neutral-300 dark:hover:bg-neutral-800"}`}>
      <span className={`mt-0.5 w-12 shrink-0 font-mono text-[10px] tabular-nums ${isActive ? "text-neutral-700 dark:text-neutral-300" : "text-neutral-400"}`}>{formatTimeSec(cue.startMs / 1000)}</span>
      <span style={textStyle} className="min-w-0 flex-1 select-text break-words">
        {subText ? (
          <>
            <span style={textStyle} className="block">{mainNode}</span>
            <span data-testid="subtitle-cue-translation" style={{ fontSize: `${Math.max(11, parseInt(String(textStyle.fontSize || "14"), 10) - 1)}px` }} className={`mt-0.5 block font-normal ${isActive ? "text-neutral-700 dark:text-neutral-300" : "text-neutral-500 dark:text-neutral-400"}`}>{subText}</span>
          </>
        ) : mainNode}
      </span>
    </button>
  );
});

const SubtitlesPanel = memo(function SubtitlesPanel({ episodeId, isLocalAudio = false }: { episodeId: string; isLocalAudio?: boolean }) {
  const { cues, transcriptVersion, source, complete, loading, error, job, translationEntries, translationJob } = usePodcast(
    useShallow((s) => ({
      cues: s.transcriptEpisodeId === episodeId ? s.transcript : EMPTY_CUES,
      transcriptVersion: s.transcriptEpisodeId === episodeId ? s.transcriptVersion : 0,
      source: s.transcriptEpisodeId === episodeId ? s.transcriptSource : "",
      complete: s.transcriptEpisodeId === episodeId && s.transcriptComplete,
      loading: s.transcriptEpisodeId === episodeId && s.transcriptLoading,
      error: s.transcriptEpisodeId === episodeId ? s.transcriptError : "",
      job: s.subtitleJob,
      translationEntries: s.translationEpisodeId === episodeId ? s.translationEntries : EMPTY_TRANSLATIONS,
      translationJob: s.translationJob,
    })),
  );
  const { subtitleFontSize, subtitleFontFamily, subtitleTranslationMode, subtitleTranslationDirection, subtitleWordHighlight } = useSettings(
    useShallow((s) => ({
      subtitleFontSize: s.value.subtitleFontSize,
      subtitleFontFamily: s.value.subtitleFontFamily,
      subtitleTranslationMode: s.value.subtitleTranslationMode,
      subtitleTranslationDirection: s.value.subtitleTranslationDirection,
      subtitleWordHighlight: Boolean(s.value.subtitleWordHighlight),
    })),
  );
  const translationMode = normalizeTranslationMode(subtitleTranslationMode), clampedFontSize = clampSubtitleFontSize(subtitleFontSize);
  const cueTextStyle = useMemo(() => subtitleTextStyle(subtitleFontSize, subtitleFontFamily, "list"), [subtitleFontSize, subtitleFontFamily]);
  const seekPodcast = useRadio((s) => s.seekPodcast);
  const vodPlaying = useRadio((s) => (subtitleWordHighlight ? s.playState === "playing" : false));
  const playbackRate = usePlaybackTime((s) => (subtitleWordHighlight ? s.playbackRate : 1));
  const [boundaryTick, bumpBoundary] = useReducer((n: number) => n + 1, 0);
  const [search, setSearch] = useState(""), [exportedNote, flashExported] = useFlashFlag(2500);

  const hasCues = cues.length > 0;
  useEffect(() => {
    if (episodeId && translationMode !== "off" && hasCues) void usePodcast.getState().syncTranslation(episodeId, Math.round(usePlaybackTime.getState().currentTime * 1000));
  }, [episodeId, translationMode, subtitleTranslationDirection, transcriptVersion, hasCues]);

  const index = useMemo(() => getSubtitleIndex(cues), [cues]);
  const stableKeys = useMemo(() => buildStableCueKeys(cues), [cues]);
  const activeSig = usePlaybackTime((s) => {
    if (!cues.length) return "";
    // When word highlight is active with a live VOD clock, cue transitions are driven by
    // useCueBoundaryScheduler and discontinuities (seeks/rate/pause/buffering) by useVodClockRevision.
    // Returning a constant sentinel avoids a duplicate panel render + layout pass when 4Hz timeupdate catches up.
    if (subtitleWordHighlight && vodPlaying && hasLiveVodClock()) return "live";
    const r = index.query(s.currentTime * 1000);
    return `${r.activeIndices.join(",")}|${r.anchorIndex}`;
  });
  const vodClockRev = useVodClockRevision(subtitleWordHighlight, vodPlaying);
  const readSubtitlesVodClock = useCallback(() => readVodClock(vodPlaying), [vodPlaying]);
  const { activeIndices, activeSet, anchorIndex, primaryIdx } = useMemo(() => {
    if (!cues.length) return { activeIndices: [] as number[], activeSet: new Set<number>(), anchorIndex: -1, primaryIdx: -1 };
    if (subtitleWordHighlight) {
      const r = index.query(readSubtitlesVodClock().positionMs);
      return { activeIndices: r.activeIndices, activeSet: new Set(r.activeIndices), anchorIndex: r.anchorIndex, primaryIdx: r.activeIndices[0] ?? r.anchorIndex };
    }
    if (!activeSig) return { activeIndices: [] as number[], activeSet: new Set<number>(), anchorIndex: -1, primaryIdx: -1 };
    const [activePart, anchorPart] = activeSig.split("|"), activeList = activePart ? activePart.split(",").map(Number) : [], anchor = Number(anchorPart ?? -1);
    const safeAnchor = Number.isNaN(anchor) ? -1 : anchor;
    return { activeIndices: activeList, activeSet: new Set(activeList), anchorIndex: safeAnchor, primaryIdx: activeList[0] ?? safeAnchor };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [cues.length, subtitleWordHighlight, readSubtitlesVodClock, vodClockRev, index, activeSig, boundaryTick]);

  useCueBoundaryScheduler({
    enabled: Boolean(subtitleWordHighlight && vodPlaying && cues.length > 0),
    cues,
    index,
    activeIndices,
    anchorIndex,
    rate: playbackRate,
    readClock: readSubtitlesVodClock,
    onBoundary: bumpBoundary,
    revision: `${vodClockRev}|${boundaryTick}|${activeSig}`,
  });

  const trimmedSearch = search.trim().toLowerCase();
  const searchTranslations = trimmedSearch && translationMode !== "off" ? translationEntries : EMPTY_TRANSLATIONS;
  const visibleItems = useMemo(() => {
    if (!trimmedSearch) return cues.map((cue, idx) => ({ cue, idx, key: stableKeys[idx]! }));
    const out: { cue: PodcastTranscriptCue; idx: number; key: string }[] = [];
    for (let i = 0; i < cues.length; i++) {
      const cue = cues[i]!, tr = translationMode !== "off" ? searchTranslations[computeCueKey(cue)] : "";
      if (cue.text.toLowerCase().includes(trimmedSearch) || (tr && tr.toLowerCase().includes(trimmedSearch))) out.push({ cue, idx: i, key: stableKeys[i]! });
    }
    return out;
  }, [cues, stableKeys, trimmedSearch, translationMode, searchTranslations]);

  const primaryVisibleIdx = !trimmedSearch && primaryIdx >= 0 && primaryIdx < visibleItems.length ? primaryIdx : -1;
  const estimateRow = useCallback((cue: PodcastTranscriptCue, _bold: boolean, width: number, entries: Record<string, string> | undefined) => {
    const d = resolveCueTranslationDisplay(cue.text, translationMode !== "off" ? entries?.[computeCueKey(cue)] : undefined, translationMode);
    return estimateSubtitleCueHeight(d.main, clampedFontSize, width) + (d.sub ? estimateSubtitleCueHeight(d.sub, Math.max(11, clampedFontSize - 1), width) - 8 : 0);
  }, [translationMode, clampedFontSize]);

  const { listRef, innerRef, rowRef, range, isFollowing, pauseFollow, resumeFollow, resetScroll, listProps } = useVirtualizedTranscript({
    items: visibleItems, activeSet, focusIndex: primaryVisibleIdx, gap: 4, getPaddingY: getPanelPaddingY,
    fallbackWidth: 440, fallbackHeight: 384, widthPad: 16, quantizeWidth: true,
    layoutKey: `${clampedFontSize}|${subtitleFontFamily}`, estimateRow, translationMode, translationEntries, keyboardMode: "element",
  });

  const jobForThis = job?.episodeId === episodeId ? job : null;
  const isJobActive = jobForThis?.status === "loading" || jobForThis?.status === "generating";
  const otherJobActive = job !== null && job.episodeId !== "" && job.episodeId !== episodeId && (job.status === "loading" || job.status === "generating");
  const pct = jobForThis && jobForThis.totalWindows > 0 ? Math.min(100, Math.round((jobForThis.coveredWindows / jobForThis.totalWindows) * 100)) : null;
  const sourceLabel = SOURCE_LABELS[source]?.() ?? "", canResume = source === "partial" && !complete && !isJobActive;
  const trJobForThis = translationJob?.episodeId === episodeId ? translationJob : null;
  const hasTranslations = useMemo(() => {
    for (const _ in translationEntries) return true;
    return false;
  }, [translationEntries]);

  const exportWithMode = async (mode: "original" | "bilingual" | "translated") => {
    const saved = mode === "original" && translationMode === "off" && !hasTranslations
      ? await usePodcast.getState().exportTranscriptDialog(episodeId)
      : await usePodcast.getState().exportTranscriptWithModeDialog(episodeId, mode, mode === "original" ? undefined : subtitleTranslationDirection);
    if (saved) flashExported();
  };

  return (
    <div className="flex flex-auto flex-col gap-3">
      <div className="flex flex-wrap items-center gap-2 text-xs">
        {isJobActive ? (
          <button type="button" onClick={() => void usePodcast.getState().cancelTranscription(episodeId)} className={CLS.btnDangerSoft}>{m.podcastStopSubtitles()}</button>
        ) : (
          <button type="button" disabled={otherJobActive} onClick={() => void usePodcast.getState().startTranscription(episodeId, Math.round(usePlaybackTime.getState().currentTime * 1000))} className={CLS.btnPrimary}>{canResume ? m.podcastResumeSubtitles() : m.podcastGenerateSubtitles()}</button>
        )}
        {!isLocalAudio && <button type="button" disabled={isJobActive} onClick={() => void usePodcast.getState().loadTranscript(episodeId, { preferFeed: true })} className={CLS.btnSecondary}>{m.podcastLoadSubtitles()}</button>}
        <button type="button" disabled={isJobActive} onClick={() => void usePodcast.getState().importTranscriptDialog(episodeId)} className={CLS.btnSecondary}>{m.podcastImportSubtitles()}</button>
        {cues.length > 0 && translationMode === "off" && !hasTranslations && (
          <button type="button" onClick={() => void exportWithMode("original")} className={CLS.btnSecondary}>{exportedNote ? m.podcastExportedSubtitles() : m.podcastExportSubtitles()}</button>
        )}
        {cues.length > 0 && (translationMode !== "off" || hasTranslations) && (
          <div className="flex items-center overflow-hidden rounded-lg border border-neutral-300 dark:border-neutral-700">
            {([["original", exportedNote ? m.podcastExportedSubtitles() : m.translationExportOriginal()], ["bilingual", m.translationExportBilingual()], ["translated", m.translationExportTranslated()]] as const).map(([mode, label], idx) => (
              <button key={mode} type="button" onClick={() => void exportWithMode(mode)} className={`${idx > 0 ? "border-l border-neutral-300 dark:border-neutral-700 " : ""}px-2 py-1 hover:bg-neutral-100 dark:hover:bg-neutral-800`}>{label}</button>
            ))}
          </div>
        )}
        {sourceLabel && cues.length > 0 && <span className={CLS.badge}>{sourceLabel}</span>}
        {cues.length > 0 && (
          <div className="flex flex-wrap items-center gap-1.5">
            <TranslationControls mode={translationMode} direction={subtitleTranslationDirection} showDirection episodeId={episodeId} variant="surface" />
            {translationMode !== "off" && trJobForThis?.status === "translating" && <span className="rounded-md bg-[var(--accent)]/12 px-2 py-0.5 text-[11px] tabular-nums text-[var(--accent)]">{m.translationStatusTranslating(trJobForThis.translatedCount, trJobForThis.totalCount)}</span>}
            {translationMode !== "off" && trJobForThis?.status === "model_missing" && <button type="button" onClick={() => openSettingsSection("translation-settings")} className="rounded-md bg-amber-500/15 px-2 py-0.5 text-[11px] font-medium text-amber-700 hover:bg-amber-500/25 dark:text-amber-300">{m.translationStatusMissingModel()}</button>}
            {translationMode !== "off" && trJobForThis?.status === "worker_missing" && <span className="rounded-md bg-amber-500/15 px-2 py-0.5 text-[11px] text-amber-700 dark:text-amber-300">{m.translationStatusMissingWorker()}</span>}
          </div>
        )}
        {cues.length > 0 && (
          <div className="ml-auto flex items-center gap-1.5">
            <div className="flex items-center overflow-hidden rounded-lg border border-neutral-300 dark:border-neutral-700">
              {([[-2, m.subtitleFontSizeDecrease(), clampedFontSize <= SUBTITLE_FONT_SIZE_MIN, "A-"], [2, m.subtitleFontSizeIncrease(), clampedFontSize >= SUBTITLE_FONT_SIZE_MAX, "A+"]] as const).map(([delta, label, disabled, text], idx) => (
                <button key={text} type="button" aria-label={label} title={label} disabled={disabled} onClick={() => void useSettings.getState().update({ subtitleFontSize: Math.max(SUBTITLE_FONT_SIZE_MIN, Math.min(SUBTITLE_FONT_SIZE_MAX, clampedFontSize + delta)) })} className={`${idx > 0 ? "border-l border-neutral-300 dark:border-neutral-700 " : ""}px-2 py-1 text-[11px] hover:bg-neutral-100 disabled:opacity-40 dark:hover:bg-neutral-800`}>{text}</button>
              ))}
            </div>
            <button type="button" onClick={() => (isFollowing ? pauseFollow() : resumeFollow())} className={`inline-grid place-items-center rounded-lg px-2.5 py-1 text-[11px] ${isFollowing ? "bg-neutral-200/70 dark:bg-neutral-800" : "bg-amber-500/15 text-amber-700 dark:text-amber-300"}`}>
              <span aria-hidden={isFollowing ? undefined : true} className={`col-start-1 row-start-1 whitespace-nowrap ${isFollowing ? "" : "invisible"}`}>
                {m.podcastAutoFollow()}
              </span>
              <span aria-hidden={isFollowing ? true : undefined} className={`col-start-1 row-start-1 whitespace-nowrap font-medium ${isFollowing ? "invisible" : ""}`}>
                {`${m.podcastManualScroll()} · ${m.podcastResumeFollow()}`}
              </span>
            </button>
          </div>
        )}
      </div>

      {isJobActive && (
        <div className="rounded-xl border border-[var(--accent)]/30 bg-[var(--accent)]/8 px-3 py-2 text-xs">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="flex items-center gap-2 font-medium text-[var(--accent)]">
              <span className="h-2 w-2 animate-pulse rounded-full bg-[var(--accent)]" aria-hidden="true" />
              {jobForThis?.status === "loading" ? m.podcastSubtitleLoadingModel() : `${m.podcastSubtitleGenerating()} · ${formatTimeSec((jobForThis?.positionMs ?? 0) / 1000)}`}
            </span>
            <span className="tabular-nums text-neutral-500 dark:text-neutral-400">
              {pct !== null ? `${pct}% · ` : ""}{cues.length > 0 ? m.podcastSubtitleLinesCount(cues.length) : m.podcastSubtitleWaitingSpeech()}
            </span>
          </div>
          {pct !== null && <div className="mt-1.5 h-1.5 w-full overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-700"><div className="h-full rounded-full bg-[var(--accent)] transition-all" style={{ width: `${pct}%` }} /></div>}
        </div>
      )}

      {otherJobActive && job && (
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-neutral-200 bg-neutral-100/70 px-3 py-2 text-xs text-neutral-600 dark:border-neutral-800 dark:bg-neutral-900 dark:text-neutral-300">
          <span>{m.podcastSubtitleOtherRunning(job.episodeTitle || job.episodeId)}</span>
          <button type="button" onClick={() => void usePodcast.getState().cancelTranscription(job.episodeId)} className="text-red-600 hover:underline dark:text-red-400">{m.cancel()}</button>
        </div>
      )}

      {canResume && cues.length > 0 && <p className={CLS.muted}>{m.podcastSubtitlePartialNotice()}</p>}

      {cues.length > 0 && (
        <div className="flex items-center gap-2">
          <input type="search" value={search} onChange={(e) => { resetScroll(); setSearch(e.target.value); }} placeholder={m.podcastSubtitleSearchPlaceholder()} aria-label={m.podcastSubtitleSearchPlaceholder()} className={`${CLS.input} min-w-0 flex-1`} />
          {trimmedSearch && <span className="shrink-0 text-[11px] tabular-nums text-neutral-500">{m.podcastSubtitleSearchCount(visibleItems.length)}</span>}
        </div>
      )}

      {error && (
        <div className="flex flex-wrap items-center gap-2 rounded-lg bg-amber-500/10 px-3 py-2 text-xs text-amber-700 dark:text-amber-300">
          <span className="min-w-0 flex-1">{errorText(error)}</span>
          {isSpeechSetupError(error) && <button type="button" onClick={() => openSettingsSection("subtitle-settings")} className="shrink-0 rounded-md bg-[var(--accent)] px-2 py-1 text-[11px] font-medium text-white">{m.podcastSubtitleConfigure()}</button>}
        </div>
      )}

      {loading && !cues.length ? <p className="text-xs text-neutral-500">{m.loading()}</p>
        : !cues.length ? (!isJobActive && <p className="text-xs text-neutral-500">{m.podcastNoSubtitles()}</p>)
        : !visibleItems.length ? <p className="text-xs text-neutral-500">{m.podcastSubtitleNoMatches()}</p>
        : (
          <div ref={listRef} data-subtitle-list="true" tabIndex={0} style={{ overflowAnchor: "none" }} {...listProps} className="min-h-40 flex-auto overflow-y-auto rounded-xl border border-neutral-200 bg-white p-2 [contain:size] max-sm:min-h-[55vh] dark:border-neutral-800 dark:bg-neutral-900">
            <div ref={innerRef} style={{ paddingTop: range.paddingTop, paddingBottom: range.paddingBottom }} className="space-y-1">
              {visibleItems.slice(range.start, range.end).map(({ cue, idx, key }) => {
                const d = resolveCueTranslationDisplay(cue.text, translationMode !== "off" ? translationEntries[computeCueKey(cue)] : undefined, translationMode);
                const isActive = activeSet.has(idx) || (activeSet.size === 0 && idx === anchorIndex);
                const isWordTimed = activeIndices.length === 1 && activeIndices[0] === idx && canHighlightCueWords({
                  enabled: subtitleWordHighlight,
                  reducedMotion: false,
                  activeCount: activeIndices.length,
                  showingOriginal: translationMode !== "translated",
                  cue,
                });
                return (
                  <SubtitleCueRow
                    key={key}
                    cue={cue}
                    cueKey={key}
                    mainText={d.main}
                    subText={d.sub}
                    isActive={isActive}
                    isCurrent={idx === primaryIdx}
                    isWordTimed={isWordTimed}
                    playing={isWordTimed ? vodPlaying : false}
                    playbackRate={isWordTimed ? playbackRate : 1}
                    clockRevision={isWordTimed ? vodClockRev : 0}
                    textStyle={cueTextStyle}
                    onSeek={seekPodcast}
                    rowRef={rowRef}
                  />
                );
              })}
            </div>
          </div>
        )}
    </div>
  );
});

const InfoItem = ({ label, children }: { label: string; children: React.ReactNode }) => (
  <div className="min-w-0"><dt className={`mb-1 ${CLS.muted}`}>{label}</dt><dd className="break-words text-sm font-medium">{children}</dd></div>
);

function AddressRow({ label, value, homepage = false }: { label: string; value: string; homepage?: boolean }) {
  const [copied, flashCopied] = useFlashFlag(2000), [error, setError] = useState("");
  const copy = async () => { setError(""); try { await Service.copyText(value); flashCopied(); } catch { setError("radio:copyFailed"); notifyError("radio:copyFailed", copy); } };
  const open = async () => { setError(""); try { await Service.openHomepage(value); } catch { setError("radio:openHomepageFailed"); notifyError("radio:openHomepageFailed", open); } };
  return (
    <div>
      <div className="mb-1.5 flex flex-wrap items-center justify-between gap-2">
        <h4 className={`font-medium ${CLS.muted}`}>{label}</h4>
        {value && (
          <div className="flex gap-3 text-xs font-medium">
            {homepage && /^https?:\/\//i.test(value.trim()) && <button type="button" onClick={() => void open()} className="text-[var(--accent)] hover:underline">{m.openHomepage()} ↗</button>}
            <button type="button" onClick={() => void copy()} aria-label={`${m.copy()} · ${label}`} className="text-[var(--accent)] hover:underline">{copied ? m.copied() : m.copy()}</button>
          </div>
        )}
      </div>
      <p className="select-text break-all rounded-lg bg-neutral-200/50 px-3 py-2.5 font-mono text-xs leading-relaxed text-neutral-600 dark:bg-neutral-800/70 dark:text-neutral-300">{value || m.unknown()}</p>
      <span role="status" className="sr-only">{copied ? m.copied() : ""}</span>
      {error && <p role="alert" className="mt-1 text-xs text-red-600 dark:text-red-400">{errorText(error)}</p>}
    </div>
  );
}

function CopyLinkAtTimeButton({ feedUrl, episode }: { feedUrl: string; episode: PodcastEpisodeDetail }) {
  const sec = usePlaybackTime((s) => Math.floor(Math.max(0, s.currentTime)));
  if (sec <= 0) return null;
  return (
    <button type="button" onClick={async () => { if (await copyToClipboard(buildPodcastEpisodeShareLink({ feedUrl, episode, timestampSec: sec }))) notifyInfo(m.shareLinkCopied()); }} className={`${OUT_BTN} tabular-nums`}>
      {m.shareCopyLinkAtTime(formatTimeSec(sec))}
    </button>
  );
}

function EpisodeShareButtons({ episode, subscriptionUrl }: { episode: PodcastEpisodeDetail; subscriptionUrl: string }) {
  const feedUrl = usePodcast((s) => s.feeds.find((f) => f.id === episode.feedId)?.url) || subscriptionUrl;
  if (!feedUrl) return null;
  return (
    <>
      <button type="button" onClick={async () => { if (await copyToClipboard(buildPodcastEpisodeShareLink({ feedUrl, episode }))) notifyInfo(m.shareLinkCopied()); }} className={OUT_BTN}>{m.shareCopyLink()}</button>
      <CopyLinkAtTimeButton feedUrl={feedUrl} episode={episode} />
      <button type="button" onClick={async () => { const sec = Math.floor(Math.max(0, usePlaybackTime.getState().currentTime)); if (await copyToClipboard(buildPodcastEpisodeShareText({ feedUrl, episode, timestampSec: sec > 0 ? sec : undefined }))) notifyInfo(m.shareTextCopied()); }} className={OUT_BTN}>{m.shareCopyAsText()}</button>
    </>
  );
}

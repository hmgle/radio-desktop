import { SleepTimerStatus } from "./SleepTimerControl";
import { errorText } from "../i18n";
import { messages as m } from "../locales";
import { useEffect, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { useRadio } from "../store";
import { useSettings } from "../settings";
import { useLiveSubtitles } from "../stores/liveSubtitles";
import { usePlaybackTime } from "../stores/playbackTime";
import { usePodcast } from "../stores/podcast";
import { EqBars, HeartIcon, RadioIcon, CountryFlag } from "./ui";
import { PodcastIcon } from "./podcast/EpisodeRow";
import { formatTimeSec, resolveScrubberSeekSec, SPEED_PRESETS } from "./podcast/format";

/**
 * Cover image with a fallback chain: track artwork → station/show image →
 * generic icon. A URL that fails to load is skipped until it changes.
 */
function CoverArt(props: { artwork?: string; favicon?: string; playing: boolean; isPodcast?: boolean }) {
  const { artwork, favicon, playing, isPodcast = false } = props;
  const [failed, setFailed] = useState<Record<string, boolean>>({});
  useEffect(() => setFailed({}), [artwork, favicon]);

  const sources = [artwork, favicon].filter((u): u is string => !!u && !failed[u]);
  const src = sources[0];

  return (
    <div className="relative flex h-11 w-11 shrink-0 items-center justify-center overflow-hidden rounded-xl bg-neutral-200 text-neutral-500 dark:bg-neutral-800 dark:text-neutral-400">
      {src ? (
        <img
          key={src}
          src={src}
          alt=""
          onError={() => setFailed((f) => ({ ...f, [src]: true }))}
          className="metadata-in h-11 w-11 object-cover"
        />
      ) : isPodcast ? (
        <PodcastIcon className="h-5 w-5" />
      ) : (
        <RadioIcon className="h-5 w-5" />
      )}
      {playing && (
        <span className="absolute inset-x-0 bottom-0 flex h-3.5 items-end justify-center gap-[2px] bg-gradient-to-t from-black/60 to-transparent pb-0.5">
          <EqBars compact />
        </span>
      )}
    </div>
  );
}

function PodcastMiniScrubber() {
  const { currentTime, duration } = usePlaybackTime(
    useShallow((s) => ({ currentTime: s.currentTime, duration: s.duration })),
  );
  const seekPodcast = useRadio((s) => s.seekPodcast);
  const [dragging, setDragging] = useState<number | null>(null);
  const value = dragging ?? currentTime;
  const max = duration > 0 ? duration : Math.max(value, 1);

  return (
    <div className="flex w-full items-center gap-2 px-4 pt-1">
      <span className="w-11 text-right text-[10px] tabular-nums text-neutral-500 dark:text-neutral-400">
        {formatTimeSec(value)}
      </span>
      <input
        type="range"
        aria-label={m.podcastEpisodeDetails()}
        min={0}
        max={max}
        step={1}
        value={Math.min(max, value)}
        onChange={(e) => setDragging(Number(e.target.value))}
        onMouseUp={() => {
          if (dragging !== null) {
            seekPodcast(resolveScrubberSeekSec(dragging, duration));
            setDragging(null);
          }
        }}
        onKeyUp={() => {
          if (dragging !== null) {
            seekPodcast(resolveScrubberSeekSec(dragging, duration));
            setDragging(null);
          }
        }}
        onTouchEnd={() => {
          if (dragging !== null) {
            seekPodcast(resolveScrubberSeekSec(dragging, duration));
            setDragging(null);
          }
        }}
        className="h-1 min-w-0 flex-1 cursor-pointer appearance-none rounded-full bg-neutral-300 accent-[var(--accent)] dark:bg-neutral-700"
      />
      <span className="w-11 text-[10px] tabular-nums text-neutral-500 dark:text-neutral-400">
        {duration > 0 ? formatTimeSec(duration) : "--:--"}
      </span>
    </div>
  );
}

function PodcastSpeedButton() {
  const rate = usePlaybackTime((s) => s.playbackRate);
  const setPodcastRate = useRadio((s) => s.setPodcastRate);
  const cycleSpeed = () => {
    const idx = SPEED_PRESETS.findIndex((r) => r >= rate - 0.01);
    const next = SPEED_PRESETS[(idx + 1) % SPEED_PRESETS.length] ?? 1.0;
    setPodcastRate(next);
  };
  return (
    <button
      type="button"
      onClick={cycleSpeed}
      aria-label={m.podcastSpeed()}
      title={m.podcastSpeed()}
      className="rounded-lg border border-neutral-300 px-2 py-1 text-xs font-medium tabular-nums text-neutral-600 hover:bg-neutral-100 dark:border-neutral-700 dark:text-neutral-300 dark:hover:bg-neutral-800"
    >
      {rate}x
    </button>
  );
}

function PodcastSubtitleButton({ episodeId }: { episodeId: string }) {
  const showBar = useSettings((s) => s.value.subtitleShowBar);
  const generating = usePodcast(
    (s) => s.subtitleJob?.episodeId === episodeId && (s.subtitleJob.status === "loading" || s.subtitleJob.status === "generating"),
  );
  return (
    <button
      type="button"
      onClick={() => void useSettings.getState().update({ subtitleShowBar: !showBar })}
      aria-label={m.podcastSubtitleBarToggle()}
      aria-pressed={showBar}
      title={m.podcastSubtitleBarToggle()}
      className={`relative rounded-lg border px-2 py-1 text-xs font-semibold transition-colors ${
        showBar
          ? "border-[var(--accent)] bg-[var(--accent)]/12 text-[var(--accent)]"
          : "border-neutral-300 text-neutral-600 hover:bg-neutral-100 dark:border-neutral-700 dark:text-neutral-300 dark:hover:bg-neutral-800"
      }`}
    >
      CC
      {generating && (
        <span
          aria-hidden="true"
          className="absolute -right-0.5 -top-0.5 h-2 w-2 animate-pulse rounded-full bg-[var(--accent)]"
        />
      )}
    </button>
  );
}

function LiveRadioSubtitleButton() {
  const { liveEnabled, showBar } = useSettings(
    useShallow((s) => ({
      liveEnabled: s.value.liveSubtitleEnabled,
      showBar: s.value.subtitleShowBar,
    })),
  );
  const { liveActive, liveBusy } = useLiveSubtitles(
    useShallow((s) => ({
      liveActive: s.state.active,
      liveBusy:
        s.state.active &&
        (s.state.state === "buffering" || s.state.asrStatus === "loading" || s.state.asrStatus === "decoding"),
    })),
  );
  const active = liveEnabled && liveActive;
  const pressed = liveEnabled && (showBar || !liveActive);
  const busy = active && liveBusy;

  return (
    <button
      type="button"
      onClick={() => void useRadio.getState().toggleLiveSubtitles()}
      aria-label={m.liveSubtitleToggle()}
      aria-pressed={pressed}
      title={m.liveSubtitleToggle()}
      className={`relative rounded-lg border px-2 py-1 text-xs font-semibold transition-colors ${
        pressed
          ? "border-[var(--accent)] bg-[var(--accent)]/12 text-[var(--accent)]"
          : active
            ? "border-[var(--accent)]/50 text-[var(--accent)] hover:bg-[var(--accent)]/10"
            : "border-neutral-300 text-neutral-600 hover:bg-neutral-100 dark:border-neutral-700 dark:text-neutral-300 dark:hover:bg-neutral-800"
      }`}
    >
      CC
      {busy && (
        <span
          aria-hidden="true"
          className="absolute -right-0.5 -top-0.5 h-2 w-2 animate-pulse rounded-full bg-[var(--accent)]"
        />
      )}
    </button>
  );
}

export function PlayerBar() {
  const STATE_LABEL: Record<string, string> = {
    connecting: m.connecting(),
    ready: m.ready(),
    paused: m.paused(),
    idle: m.notPlaying(),
    failed: m.failed(),
  };
  const {
    mediaKind,
    station,
    episode,
    podcastOffline,
    podcastEphemeral,
    skipBack,
    skipForward,
    title,
    icyName,
    playState,
    playbackError,
    artworkUrl,
    volume,
    muted,
    togglePlay,
    setVolume,
    toggleMute,
    toggleFavorite,
    skipPodcast,
  } = useRadio(
    useShallow((s) => ({
      mediaKind: s.mediaKind,
      station: s.station,
      episode: s.episode,
      podcastOffline: s.podcastOffline,
      podcastEphemeral: s.podcastEphemeral,
      skipBack: s.skipBack,
      skipForward: s.skipForward,
      title: s.title,
      icyName: s.icyName,
      playState: s.playState,
      playbackError: s.playbackError,
      artworkUrl: s.artworkUrl,
      volume: s.volume,
      muted: s.muted,
      togglePlay: s.togglePlay,
      setVolume: s.setVolume,
      toggleMute: s.toggleMute,
      toggleFavorite: s.toggleFavorite,
      skipPodcast: s.skipPodcast,
    })),
  );
  const openNowPlaying = useRadio((s) => s.openNowPlaying);
  const liveBadgeToken = useLiveSubtitles((s) => {
    const st = s.state;
    if (!st.active) return "";
    const targetSec = Math.max(1, Math.round(st.targetDelayMs / 1000));
    if (st.state === "buffering") {
      return `b:${Math.round(st.bufferedMs / 1000)}:${targetSec}`;
    }
    const lagSec = Math.round(st.lagMs / 1000);
    if (lagSec > targetSec + 3) {
      return `l:${lagSec}`;
    }
    return `d:${targetSec}`;
  });

  const isPodcast = mediaKind === "podcast" && episode !== null;
  const playing = playState === "playing";
  const active = playing || playState === "connecting";
  const disabled = isPodcast ? !episode : !station;

  const liveStatusSuffix = (() => {
    if (isPodcast || !liveBadgeToken) return "";
    const parts = liveBadgeToken.split(":");
    if (parts[0] === "b") return m.liveSubtitleBuffering(parts[1]!, parts[2]!);
    if (parts[0] === "l") return m.liveSubtitleBehindBadge(parts[1]!);
    return m.liveSubtitleDelayBadge(parts[1]!);
  })();

  const headline = isPodcast ? episode.title : station?.name || m.noStation();
  const baseRadioSubtitle =
    (playState === "failed" ? errorText(playbackError) : "") ||
    (playing || playState === "connecting"
      ? title || (icyName && station && icyName !== station.name ? icyName : "") || ""
      : STATE_LABEL[playState] || "");
  const radioSubtitle = [baseRadioSubtitle, liveStatusSuffix].filter(Boolean).join(" · ") || "—";
  const podcastSubtitle =
    playState === "failed"
      ? errorText(playbackError) || m.failed()
      : [
          episode?.feedTitle,
          podcastEphemeral ? m.podcastPreviewBadge() : podcastOffline ? m.podcastOffline() : "",
        ]
          .filter(Boolean)
          .join(" · ") || "—";
  const subtitle = isPodcast ? podcastSubtitle : radioSubtitle;

  return (
    <footer className="flex shrink-0 flex-col border-t border-neutral-200 bg-white/80 backdrop-blur dark:border-neutral-800 dark:bg-neutral-900/70">
      {isPodcast && <PodcastMiniScrubber />}

      <div className="flex h-16 items-center gap-3 px-4">
        {/* Identity: click for full Now Playing / Episode Details layer */}
        <button
          type="button"
          onClick={() => openNowPlaying(true)}
          disabled={disabled}
          title={isPodcast ? m.podcastEpisodeDetails() : m.viewArtwork()}
          className="flex min-w-0 flex-1 cursor-pointer items-center gap-3 rounded-xl px-1 py-1 text-left transition-colors hover:bg-neutral-200/40 disabled:cursor-default disabled:hover:bg-transparent dark:hover:bg-neutral-800/40"
        >
          <CoverArt
            artwork={isPodcast ? episode.feedImage : playing || playState === "connecting" ? artworkUrl : ""}
            favicon={isPodcast ? "" : station?.favicon}
            playing={playing}
            isPodcast={isPodcast}
          />
          <div className="min-w-0 flex-1">
            <div className="flex items-center gap-2">
              {playing && <EqBars className="shrink-0" />}
              <p title={headline} className="truncate text-sm font-medium">
                {headline}
                {!isPodcast && station?.countrycode && (
                  <span className="ml-1.5 text-[11px] font-normal text-neutral-400">
                    <CountryFlag code={station.countrycode} className="mr-1" />
                    {station.country || station.countrycode}
                  </span>
                )}
              </p>
            </div>
            <div className="mt-0.5 overflow-hidden">
              <p
                key={subtitle}
                className={`${!isPodcast && title && playing ? "metadata-in" : ""} truncate text-xs text-neutral-500 dark:text-neutral-400 ${
                  playState === "failed" ? "text-red-500" : ""
                }`}
                title={subtitle}
              >
                {subtitle}
              </p>
            </div>
          </div>
        </button>

        <SleepTimerStatus />

        {/* Controls */}
        <div className="flex shrink-0 items-center gap-1.5">
          {!isPodcast && station?.stationuuid && (
            <button
              type="button"
              onClick={() => void toggleFavorite(station)}
              aria-label={station.favorite ? m.unfavorite() : m.favorite()}
              aria-pressed={station.favorite}
              className={`rounded-full p-2 transition-colors ${
                station.favorite
                  ? "text-[var(--accent)]"
                  : "text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-200"
              }`}
              title={station.favorite ? m.unfavorite() : m.favorite()}
            >
              <HeartIcon filled={station.favorite} />
            </button>
          )}

          {isPodcast && (
            <button
              type="button"
              onClick={() => skipPodcast(-skipBack)}
              aria-label={m.podcastSkipBack(skipBack)}
              title={m.podcastSkipBack(skipBack)}
              className="rounded-lg px-2 py-1.5 text-xs font-medium tabular-nums text-neutral-600 hover:bg-neutral-200/70 dark:text-neutral-300 dark:hover:bg-neutral-800"
            >
              -{skipBack}s
            </button>
          )}

          <button
            type="button"
            onClick={togglePlay}
            disabled={disabled}
            aria-label={active ? m.pause() : m.play()}
            className="flex h-10 w-10 items-center justify-center rounded-full bg-[var(--accent)] text-white shadow transition-transform hover:scale-105 active:scale-95 disabled:opacity-30"
            title={active ? m.pause() : m.play()}
          >
            {active ? (
              <svg aria-hidden="true" viewBox="0 0 24 24" fill="currentColor" className="h-4.5 w-4.5">
                <rect x="6" y="5" width="4" height="14" rx="1" />
                <rect x="14" y="5" width="4" height="14" rx="1" />
              </svg>
            ) : (
              <svg aria-hidden="true" viewBox="0 0 24 24" fill="currentColor" className="ml-0.5 h-4.5 w-4.5">
                <path d="M8 5.5v13a.6.6 0 0 0 .92.5l10.2-6.5a.6.6 0 0 0 0-1L8.92 5A.6.6 0 0 0 8 5.5z" />
              </svg>
            )}
          </button>

          {isPodcast && (
            <>
              <button
                type="button"
                onClick={() => skipPodcast(skipForward)}
                aria-label={m.podcastSkipForward(skipForward)}
                title={m.podcastSkipForward(skipForward)}
                className="rounded-lg px-2 py-1.5 text-xs font-medium tabular-nums text-neutral-600 hover:bg-neutral-200/70 dark:text-neutral-300 dark:hover:bg-neutral-800"
              >
                +{skipForward}s
              </button>
              <PodcastSpeedButton />
              {!podcastEphemeral && <PodcastSubtitleButton episodeId={episode.id} />}
            </>
          )}

          {!isPodcast && station && <LiveRadioSubtitleButton />}

          <button
            type="button"
            onClick={() => useRadio.getState().handleUICommand("stop")}
            disabled={disabled || playState === "idle" || playState === "ready"}
            aria-label={m.stop()}
            title={m.stop()}
            className="rounded-full p-2 text-neutral-500 hover:bg-neutral-200 disabled:opacity-30 dark:hover:bg-neutral-800"
          >
            <svg aria-hidden="true" viewBox="0 0 24 24" fill="currentColor" className="h-4 w-4">
              <rect x="6" y="6" width="12" height="12" rx="2" />
            </svg>
          </button>

          {/* Volume + Mute toggle */}
          <div className="flex items-center gap-1.5 pl-1">
            <button
              type="button"
              onClick={toggleMute}
              aria-label={muted || volume === 0 ? m.unmute() : m.mute()}
              title={muted || volume === 0 ? m.unmute() : m.mute()}
              className="rounded-lg p-1 text-neutral-400 hover:bg-neutral-200/60 hover:text-neutral-600 dark:hover:bg-neutral-800 dark:hover:text-neutral-200"
            >
              <svg aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" className="h-4 w-4">
                <path d="M4 9.5v5h3.2L12 18.7V5.3L7.2 9.5H4z" fill="currentColor" stroke="none" />
                {muted || volume === 0 ? (
                  <path d="m15.5 9.5 5 5m0-5-5 5" strokeLinecap="round" />
                ) : (
                  <path d="M15.5 8.8a4.8 4.8 0 0 1 0 6.4M18 6.5a8 8 0 0 1 0 11" strokeLinecap="round" />
                )}
              </svg>
            </button>
            <input
              aria-label={m.volume()}
              type="range"
              min={0}
              max={100}
              value={muted ? 0 : volume}
              onChange={(e) => setVolume(Number(e.target.value))}
              className="h-1 w-24 cursor-pointer appearance-none rounded-full bg-neutral-300 accent-[var(--accent)] dark:bg-neutral-700"
            />
          </div>
        </div>
      </div>
    </footer>
  );
}

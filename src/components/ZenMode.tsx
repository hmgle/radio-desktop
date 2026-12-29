import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { EMPTY_CAPTION_CUES } from "../hooks/useCaptionModel";
import { readVodClock, useVodClockRevision } from "../hooks/useWordHighlight";
import { errorText } from "../i18n";
import { messages as m } from "../locales";
import { Service } from "../mygo";
import { useSettings } from "../settings";
import { useRadio } from "../store";
import { readLiveClock, useLiveSubtitles } from "../stores/liveSubtitles";
import { usePlaybackTime } from "../stores/playbackTime";
import { usePodcast } from "../stores/podcast";
import {
  getSubtitleIndex,
  normalizeSubtitleFontFamily,
  normalizeTranslationMode,
  SUBTITLE_FONT_STACKS,
} from "../utils/subtitles";
import { nextSortedCueBoundaryDelayMs } from "../utils/wordHighlight";
import { ZenTranscript } from "./ZenTranscript";
import { formatTimeSec, resolveScrubberSeekSec } from "./podcast/format";

const CHROME_IDLE_MS = 3000;

/**
 * Isolates high-frequency playback time updates to the scrubber bar so
 * ZenMode and its transcript rows only re-render on actual cue transitions.
 */
function ZenScrubber({
  episodeDurationMs,
  seekPodcast,
}: {
  episodeDurationMs?: number;
  seekPodcast: (seconds: number) => void;
}) {
  const { currentTime, duration } = usePlaybackTime(
    useShallow((s) => ({ currentTime: s.currentTime, duration: s.duration })),
  );
  const [dragging, setDragging] = useState<number | null>(null);
  const maxDur = duration > 0 ? duration : Math.max(currentTime, (episodeDurationMs || 0) / 1000, 1);
  const shown = dragging !== null ? dragging : Math.min(maxDur, currentTime);

  const pointer = useRef<number | null>(null);
  const cancelDrag = () => {
    pointer.current = null;
    setDragging(null);
  };

  return (
    <div className="flex items-center gap-3 text-xs tabular-nums text-white/70">
      <span>{formatTimeSec(shown)}</span>
      <input
        type="range"
        aria-label={m.podcastEpisodeDetails()}
        min={0}
        max={maxDur}
        step={1}
        value={shown}
        onPointerDown={(e) => {
          if (e.button !== 0) return;
          pointer.current = e.pointerId;
          e.currentTarget.setPointerCapture?.(e.pointerId);
        }}
        onChange={(e) => {
          const value = e.currentTarget.valueAsNumber;
          if (pointer.current === null) seekPodcast(resolveScrubberSeekSec(value, duration));
          else setDragging(value);
        }}
        onPointerUp={(e) => {
          if (pointer.current !== e.pointerId) return;
          if (dragging !== null) seekPodcast(resolveScrubberSeekSec(dragging, duration));
          cancelDrag();
        }}
        onPointerCancel={cancelDrag}
        onLostPointerCapture={cancelDrag}
        onBlur={cancelDrag}
        className="h-1.5 flex-1 cursor-pointer accent-[var(--accent)]"
      />
      <span>{duration > 0 ? formatTimeSec(duration) : "--:--"}</span>
    </div>
  );
}

export function ZenMode() {
  const zenOpen = useRadio((s) => s.zenOpen);
  if (!zenOpen) return null;
  return <ZenModeContent />;
}

function ZenModeContent() {
  const {
    openZen,
    mediaKind,
    station,
    title: radioTitle,
    artworkUrl: radioArtworkUrl,
    episode,
    podcastEphemeral,
    playState,
    skipBack,
    skipForward,
    togglePlay,
    seekPodcast,
    skipPodcast,
  } = useRadio(
    useShallow((s) => ({
      openZen: s.openZen,
      mediaKind: s.mediaKind,
      station: s.station,
      title: s.title,
      artworkUrl: s.artworkUrl,
      episode: s.episode,
      podcastEphemeral: s.podcastEphemeral,
      playState: s.playState,
      skipBack: s.skipBack,
      skipForward: s.skipForward,
      togglePlay: s.togglePlay,
      seekPodcast: s.seekPodcast,
      skipPodcast: s.skipPodcast,
    })),
  );

  const { liveState, liveTimelineEpoch, liveCues, liveTranslations, jumpToLive } = useLiveSubtitles(
    useShallow((s) => ({
      liveState: s.state,
      liveTimelineEpoch: s.timelineEpoch,
      liveCues: s.cues,
      liveTranslations: s.translations,
      jumpToLive: s.jumpToLive,
    })),
  );

  const { zenFontScale, zenKeepAwake, fontFamily, subtitleTranslationMode, subtitleTranslationDirection, subtitleWordHighlight } = useSettings(
    useShallow((s) => ({
      zenFontScale: s.value.zenFontScale,
      zenKeepAwake: s.value.zenKeepAwake,
      fontFamily: s.value.subtitleFontFamily,
      subtitleTranslationMode: s.value.subtitleTranslationMode,
      subtitleTranslationDirection: s.value.subtitleTranslationDirection,
      subtitleWordHighlight: Boolean(s.value.subtitleWordHighlight),
    })),
  );
  const playbackRate = usePlaybackTime((s) => s.playbackRate);
  const [boundaryTick, setBoundaryTick] = useState(0);

  const translationMode = normalizeTranslationMode(subtitleTranslationMode);
  const isLiveRadioZen = Boolean(mediaKind === "radio" && station && liveState.active);
  const zenVisible = Boolean((episode && mediaKind === "podcast") || isLiveRadioZen);
  const episodeId = !isLiveRadioZen && zenVisible && episode && !podcastEphemeral ? episode.id : "";

  const { cues: podCues, transcriptVersion, loading: podLoading, error: podError, job, translationEntries: podTranslations } = usePodcast(
    useShallow((s) => ({
      cues: s.transcriptEpisodeId === episodeId ? s.transcript : EMPTY_CAPTION_CUES,
      transcriptVersion: s.transcriptEpisodeId === episodeId ? s.transcriptVersion : 0,
      loading: s.transcriptEpisodeId === episodeId && s.transcriptLoading,
      error: s.transcriptEpisodeId === episodeId ? s.transcriptError : "",
      job: s.subtitleJob,
      translationEntries: s.translationEpisodeId === episodeId ? s.translationEntries : undefined,
    })),
  );

  const cues = isLiveRadioZen ? liveCues : podCues;
  const loading = isLiveRadioZen ? liveState.state === "connecting" || liveState.state === "buffering" : podLoading;
  const error = isLiveRadioZen ? liveState.asrError || "" : podError;
  const translationEntries = isLiveRadioZen ? liveTranslations : podTranslations;

  useEffect(() => {
    if (!episodeId) return;
    const state = usePodcast.getState();
    if (state.transcriptEpisodeId !== episodeId) {
      void state.loadTranscript(episodeId);
    }
  }, [episodeId]);

  const hasCues = cues.length > 0;
  useEffect(() => {
    if (!zenVisible || !episodeId || translationMode === "off" || !hasCues) return;
    const posMs = Math.round(usePlaybackTime.getState().currentTime * 1000);
    void usePodcast.getState().syncTranslation(episodeId, posMs);
  }, [zenVisible, episodeId, translationMode, subtitleTranslationDirection, transcriptVersion, hasCues]);

  const index = useMemo(() => getSubtitleIndex(cues), [cues]);
  // Subscribe only to a primitive cue-transition key so per-second timeupdate
  // ticks inside the same cue never trigger ZenMode re-renders.
  const cueKey = usePlaybackTime((s) => {
    if (!zenVisible || cues.length === 0) return "";
    const { activeIndices, anchorIndex } = index.query(s.currentTime * 1000);
    return `${activeIndices.join(",")}:${anchorIndex}`;
  });

  const vodPlaying = Boolean(zenVisible && !isLiveRadioZen && playState === "playing");
  const vodClockRev = useVodClockRevision(Boolean(zenVisible && !isLiveRadioZen), vodPlaying);
  const liveClockRev = `${liveTimelineEpoch}:${liveState.revision}`;

  const { activeIndices, anchorIndex } = useMemo(() => {
    if (!zenVisible || cues.length === 0) return { activeIndices: [] as number[], anchorIndex: -1 };
    if (subtitleWordHighlight) {
      const posMs = isLiveRadioZen ? readLiveClock().positionMs : readVodClock(vodPlaying).positionMs;
      return index.query(posMs);
    }
    if (!cueKey) return { activeIndices: [] as number[], anchorIndex: -1 };
    const [activePart, anchorPart] = cueKey.split(":");
    const active = activePart ? activePart.split(",").map(Number) : [];
    const anchor = Number(anchorPart ?? -1);
    return { activeIndices: active, anchorIndex: Number.isNaN(anchor) ? -1 : anchor };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [zenVisible, cues.length, isLiveRadioZen, subtitleWordHighlight, vodPlaying, vodClockRev, liveClockRev, index, cueKey, boundaryTick]);

  // Schedule a single timer for exact VOD or live cue boundaries when word
  // highlighting is active, stopping cleanly when paused, buffering, or stalled.
  useEffect(() => {
    if (!zenVisible || !subtitleWordHighlight || cues.length === 0) return;
    const isPlayingNow = isLiveRadioZen ? liveState.state === "playing" : vodPlaying;
    if (!isPlayingNow) return;
    const nowReading = isLiveRadioZen ? readLiveClock() : readVodClock(vodPlaying);
    const nowLookup = index.query(nowReading.positionMs);
    if (
      nowLookup.anchorIndex !== anchorIndex ||
      nowLookup.activeIndices.length !== activeIndices.length ||
      nowLookup.activeIndices.some((v, idx) => v !== activeIndices[idx])
    ) {
      const id = window.setTimeout(() => setBoundaryTick((n) => n + 1), 0);
      return () => window.clearTimeout(id);
    }
    const rate = isLiveRadioZen ? 1 : playbackRate;
    const delay = nextSortedCueBoundaryDelayMs(
      cues,
      activeIndices,
      nowReading.positionMs,
      rate,
      nowReading.advancing,
    );
    if (delay === null) return;
    const id = window.setTimeout(() => setBoundaryTick((n) => n + 1), delay);
    return () => window.clearTimeout(id);
  }, [
    zenVisible,
    isLiveRadioZen,
    liveState.state,
    vodPlaying,
    subtitleWordHighlight,
    cues,
    index,
    activeIndices,
    anchorIndex,
    playbackRate,
    vodClockRev,
    liveClockRev,
    boundaryTick,
    cueKey,
  ]);

  const jobForThis = job?.episodeId === episodeId ? job : null;
  const isLoadingModel = isLiveRadioZen ? liveState.asrStatus === "loading" : jobForThis?.status === "loading";
  const isGenerating = isLiveRadioZen
    ? liveState.asrStatus === "listening" || liveState.asrStatus === "decoding"
    : jobForThis?.status === "generating";
  const progressPct =
    !isLiveRadioZen && jobForThis && jobForThis.totalWindows > 0
      ? Math.min(100, Math.round((jobForThis.coveredWindows / jobForThis.totalWindows) * 100))
      : undefined;

  const [showTimestamps, setShowTimestamps] = useState(true);
  const [chromeVisible, setChromeVisible] = useState(true);
  const [isFullScreen, setIsFullScreen] = useState(false);

  const idleTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const enteredFullScreenRef = useRef(false);

  const bumpChrome = useCallback(() => {
    setChromeVisible(true);
    if (idleTimerRef.current) clearTimeout(idleTimerRef.current);
    idleTimerRef.current = setTimeout(() => setChromeVisible(false), CHROME_IDLE_MS);
  }, []);

  // Keep display awake only while Zen Mode is visible, opted-in, and actively playing.
  useEffect(() => {
    const active = Boolean(zenVisible && (episodeId || isLiveRadioZen) && zenKeepAwake && playState === "playing");
    void Service.setZenKeepAwake?.(active)?.catch(() => {});
    return () => {
      if (active) void Service.setZenKeepAwake?.(false)?.catch(() => {});
    };
  }, [zenVisible, episodeId, isLiveRadioZen, zenKeepAwake, playState]);

  // Sync full-screen status when Zen opens; exit Zen-entered full screen when Zen closes or switches away.
  useEffect(() => {
    if (!zenVisible) {
      setChromeVisible(true);
      if (enteredFullScreenRef.current) {
        enteredFullScreenRef.current = false;
        setIsFullScreen(false);
        void Service.setFullScreen?.(false)?.catch(() => {});
      }
      return;
    }
    bumpChrome();
    void Service.isFullScreen?.()
      .then((fs) => setIsFullScreen(Boolean(fs)))
      .catch(() => {});
    return () => {
      if (idleTimerRef.current) clearTimeout(idleTimerRef.current);
    };
  }, [zenVisible, bumpChrome]);

  // Ensure Zen-entered full screen is also cleaned up on component unmount.
  useEffect(() => {
    return () => {
      if (enteredFullScreenRef.current) {
        enteredFullScreenRef.current = false;
        void Service.setFullScreen?.(false)?.catch(() => {});
      }
    };
  }, []);

  const toggleFullScreen = useCallback(() => {
    const next = !isFullScreen;
    setIsFullScreen(next);
    enteredFullScreenRef.current = next;
    void Service.setFullScreen?.(next)?.catch(() => {});
    bumpChrome();
  }, [isFullScreen, bumpChrome]);

  const leaveZen = useCallback(() => {
    if (isFullScreen) {
      setIsFullScreen(false);
      enteredFullScreenRef.current = false;
      void Service.setFullScreen?.(false)?.catch(() => {});
      bumpChrome();
      return;
    }
    void Service.setZenKeepAwake?.(false)?.catch(() => {});
    openZen(false);
  }, [isFullScreen, openZen, bumpChrome]);

  // Keyboard navigation active ONLY while Zen Mode is actually visible for a podcast.
  useEffect(() => {
    if (!zenVisible) return;
    const onKey = (e: KeyboardEvent) => {
      bumpChrome();
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        leaveZen();
        return;
      }
      const target = e.target as HTMLElement | null;
      if (target?.closest?.("input, textarea, select")) return;

      if (e.code === "Space" && !target?.closest?.("button")) {
        e.preventDefault();
        e.stopPropagation();
        togglePlay();
      } else if (!isLiveRadioZen && e.key === "ArrowLeft") {
        e.preventDefault();
        skipPodcast(-skipBack);
      } else if (!isLiveRadioZen && e.key === "ArrowRight") {
        e.preventDefault();
        skipPodcast(skipForward);
      } else if (e.key.toLowerCase() === "f" && !e.metaKey && !e.ctrlKey && !e.altKey) {
        e.preventDefault();
        toggleFullScreen();
      }
    };
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  }, [zenVisible, isLiveRadioZen, leaveZen, togglePlay, skipPodcast, skipBack, skipForward, toggleFullScreen, bumpChrome]);

  const noopSeek = useCallback(() => {}, []);

  if (!zenVisible || (!episode && !isLiveRadioZen)) return null;

  const zenTitle = isLiveRadioZen ? station?.name || liveState.stationName : episode!.title;
  const zenSubtitle = isLiveRadioZen ? radioTitle || station?.country || "" : episode!.feedTitle;
  const zenBackdrop = isLiveRadioZen ? radioArtworkUrl || station?.favicon || "" : episode!.feedImage;
  const zenKey = isLiveRadioZen ? `live:${liveState.sessionId}` : episode!.id;
  const liveTargetSec = Math.max(1, Math.round(liveState.targetDelayMs / 1000));
  const liveLagSec = Math.round(liveState.lagMs / 1000);
  const liveBehind = isLiveRadioZen && liveLagSec > liveTargetSec + 3;

  const basePx = Math.round(28 * (zenFontScale / 100));
  const fontStack = SUBTITLE_FONT_STACKS[normalizeSubtitleFontFamily(fontFamily)];

  return (
    <div
      role="dialog"
      aria-modal="true"
      aria-label={m.zenMode()}
      data-testid="zen-mode"
      onMouseMove={bumpChrome}
      onDoubleClick={(e) => {
        if ((e.target as HTMLElement).closest("button, input")) return;
        toggleFullScreen();
      }}
      className="fixed inset-0 z-50 flex flex-col overflow-hidden bg-neutral-950 text-white select-none"
    >
      {/* Blurred artwork backdrop (hidden when prefers-reduced-motion is set) */}
      {zenBackdrop && (
        <div
          aria-hidden="true"
          className="pointer-events-none absolute inset-0 scale-110 bg-cover bg-center opacity-25 blur-3xl motion-reduce:hidden"
          style={{ backgroundImage: `url(${zenBackdrop})` }}
        />
      )}
      <div
        aria-hidden="true"
        className="pointer-events-none absolute inset-0 bg-gradient-to-b from-black/75 via-black/55 to-black/85"
      />

      {/* Top auto-hiding header */}
      <header
        className={`relative z-10 flex items-center justify-between gap-4 px-6 py-4 transition-opacity duration-300 motion-reduce:transition-none ${
          chromeVisible ? "opacity-100" : "pointer-events-none opacity-0"
        }`}
      >
        <div className="min-w-0">
          <h2 className="truncate text-base font-semibold">{zenTitle}</h2>
          <p className="truncate text-xs text-neutral-300">{zenSubtitle}</p>
        </div>
        <div className="flex shrink-0 flex-wrap items-center gap-2 text-xs">
          {(episodeId || isLiveRadioZen) && (
            <>
              <select
                aria-label={m.translationMode()}
                value={translationMode}
                onChange={(e) => {
                  const next = e.target.value;
                  void useSettings.getState().update({ subtitleTranslationMode: next });
                  if (next === "off" && episodeId) {
                    void usePodcast.getState().cancelTranslation(episodeId);
                  }
                }}
                className="rounded-lg bg-white/10 px-2 py-1 text-white outline-none hover:bg-white/20"
              >
                <option value="off" className="bg-neutral-900 text-white">{m.translationModeOff()}</option>
                <option value="bilingual" className="bg-neutral-900 text-white">{m.translationModeBilingual()}</option>
                <option value="translated" className="bg-neutral-900 text-white">{m.translationModeTranslated()}</option>
              </select>
              {translationMode !== "off" && (
                <select
                  aria-label={m.translationDirection()}
                  value={subtitleTranslationDirection || "auto"}
                  onChange={(e) => void useSettings.getState().update({ subtitleTranslationDirection: e.target.value })}
                  className="rounded-lg bg-white/10 px-2 py-1 text-white outline-none hover:bg-white/20"
                >
                  <option value="auto" className="bg-neutral-900 text-white">{m.translationDirAuto()}</option>
                  <option value="en-zh" className="bg-neutral-900 text-white">{m.translationDirEnZh()}</option>
                  <option value="zh-en" className="bg-neutral-900 text-white">{m.translationDirZhEn()}</option>
                </select>
              )}
            </>
          )}
          <button
            type="button"
            onClick={() => void useSettings.getState().update({ zenFontScale: Math.max(75, zenFontScale - 15) })}
            className="rounded-lg bg-white/10 px-2 py-1 hover:bg-white/20"
            aria-label="Decrease Zen font size"
          >
            A−
          </button>
          <button
            type="button"
            onClick={() => void useSettings.getState().update({ zenFontScale: Math.min(200, zenFontScale + 15) })}
            className="rounded-lg bg-white/10 px-2 py-1 hover:bg-white/20"
            aria-label="Increase Zen font size"
          >
            A+
          </button>
          <button
            type="button"
            aria-pressed={showTimestamps}
            onClick={() => setShowTimestamps((v) => !v)}
            className={`rounded-lg px-2.5 py-1 ${showTimestamps ? "bg-white/25" : "bg-white/10 hover:bg-white/20"}`}
          >
            {m.zenShowTimestamps()}
          </button>
          <button
            type="button"
            aria-pressed={zenKeepAwake}
            onClick={() => void useSettings.getState().update({ zenKeepAwake: !zenKeepAwake })}
            className={`rounded-lg px-2.5 py-1 ${zenKeepAwake ? "bg-[var(--accent)] text-white" : "bg-white/10 hover:bg-white/20"}`}
          >
            {m.zenKeepAwake()}
          </button>
          <button
            type="button"
            onClick={toggleFullScreen}
            className="rounded-lg bg-white/10 px-2.5 py-1 hover:bg-white/20"
          >
            {isFullScreen ? m.zenExitFullScreen() : m.zenFullScreen()}
          </button>
          <button
            type="button"
            onClick={leaveZen}
            aria-label={m.zenExit()}
            className="rounded-lg bg-white/10 px-2.5 py-1 hover:bg-white/20"
          >
            {m.zenExit()}
          </button>
        </div>
      </header>

      {cues.length > 0 ? (
        <ZenTranscript
          key={zenKey}
          cues={cues}
          activeIndices={activeIndices}
          anchorIndex={anchorIndex}
          showTimestamps={showTimestamps}
          basePx={basePx}
          fontStack={fontStack}
          seekPodcast={isLiveRadioZen ? noopSeek : seekPodcast}
          translationMode={translationMode}
          translationEntries={translationEntries}
          wordHighlight={Boolean(subtitleWordHighlight)}
          playing={isLiveRadioZen ? liveState.state === "playing" : vodPlaying}
          playbackRate={isLiveRadioZen ? 1 : playbackRate}
          readClock={isLiveRadioZen ? readLiveClock : undefined}
          clockRevision={isLiveRadioZen ? liveClockRev : vodClockRev}
        />
      ) : (
        <div className="relative z-10 flex-1 overflow-y-auto px-6 py-[24vh] sm:px-14" style={{ fontFamily: fontStack }}>
          <div className="mx-auto max-w-3xl">
            <div className="flex flex-col items-center justify-center gap-3 py-16 text-center text-white/75">
              <p className="text-lg">
                {isLoadingModel
                  ? m.podcastSubtitleLoadingModel()
                  : isLiveRadioZen
                    ? error
                      ? errorText(error)
                      : m.liveSubtitleListening()
                    : isGenerating
                      ? `${m.podcastSubtitleGenerating()}${progressPct !== undefined ? ` · ${progressPct}%` : ""}`
                      : loading
                        ? m.loading()
                        : error
                          ? errorText(error)
                          : m.podcastSubtitleMissing()}
              </p>
              {!isLiveRadioZen && !isLoadingModel && !isGenerating && !loading && !podcastEphemeral && episode && (
                <button
                  type="button"
                  onClick={() =>
                    void usePodcast
                      .getState()
                      .startTranscription(episode.id, Math.round(usePlaybackTime.getState().currentTime * 1000))
                  }
                  className="rounded-xl bg-[var(--accent)] px-4 py-2 text-sm font-medium text-white hover:opacity-90"
                >
                  {m.podcastGenerateSubtitles()}
                </button>
              )}
            </div>
          </div>
        </div>
      )}

      {/* Bottom auto-hiding transport & scrubber */}
      <footer
        className={`relative z-10 mx-auto w-full max-w-2xl px-6 pb-6 pt-2 transition-opacity duration-300 motion-reduce:transition-none ${
          chromeVisible ? "opacity-100" : "pointer-events-none opacity-0"
        }`}
      >
        {isLiveRadioZen ? (
          <div className="mt-3 flex items-center justify-center gap-4">
            <span className="rounded-full bg-white/10 px-3 py-1 text-xs tabular-nums text-white/80">
              {liveBehind
                ? m.liveSubtitleBehindBadge(String(liveLagSec))
                : m.liveSubtitleDelayBadge(String(liveTargetSec))}
            </span>
            <button
              type="button"
              onClick={togglePlay}
              aria-label={playState === "playing" ? m.pause() : m.play()}
              className="rounded-full bg-[var(--accent)] px-5 py-2 text-sm font-medium text-white hover:opacity-90"
            >
              {playState === "playing" ? m.pause() : m.play()}
            </button>
            {liveBehind && (
              <button
                type="button"
                onClick={() => void jumpToLive()}
                className="rounded-full bg-white/15 px-3 py-1.5 text-xs font-medium text-white hover:bg-white/25"
              >
                {m.liveSubtitleJumpToLive()}
              </button>
            )}
          </div>
        ) : (
          <>
            <ZenScrubber key={episode!.id} episodeDurationMs={episode!.durationMs} seekPodcast={seekPodcast} />
            <div className="mt-3 flex items-center justify-center gap-4">
              <button
                type="button"
                onClick={() => skipPodcast(-skipBack)}
                className="rounded-full bg-white/10 px-3 py-1.5 text-xs tabular-nums hover:bg-white/20"
              >
                -{skipBack}s
              </button>
              <button
                type="button"
                onClick={togglePlay}
                aria-label={playState === "playing" ? m.pause() : m.play()}
                className="rounded-full bg-[var(--accent)] px-5 py-2 text-sm font-medium text-white hover:opacity-90"
              >
                {playState === "playing" ? m.pause() : m.play()}
              </button>
              <button
                type="button"
                onClick={() => skipPodcast(skipForward)}
                className="rounded-full bg-white/10 px-3 py-1.5 text-xs tabular-nums hover:bg-white/20"
              >
                +{skipForward}s
              </button>
            </div>
          </>
        )}
      </footer>
    </div>
  );
}

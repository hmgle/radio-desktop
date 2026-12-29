import { useCallback, useEffect, useMemo, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { deriveCaptionSnapshot, useCaptionModel } from "../../hooks/useCaptionModel";
import { readVodClock, useVodClockRevision } from "../../hooks/useWordHighlight";
import { errorText } from "../../i18n";
import { messages as m } from "../../locales";
import type { PodcastTranscriptCue } from "../../mygo";
import { useSettings } from "../../settings";
import { useRadio } from "../../store";
import { readLiveClock, useLiveSubtitles } from "../../stores/liveSubtitles";
import { usePlaybackTime } from "../../stores/playbackTime";
import { usePodcast } from "../../stores/podcast";
import { getSubtitleIndex, isSpeechSetupError, normalizeTranslationMode, subtitleTextStyle } from "../../utils/subtitles";
import { canHighlightCueWords, nextSortedCueBoundaryDelayMs } from "../../utils/wordHighlight";
import { CaptionLines } from "./CaptionLines";
import { TimedCaptionText } from "./TimedCaptionText";
import { formatTimeSec } from "./format";

function VodBarTimedCaption({
  cue,
  enabled,
  playing,
  rate,
  clockRevision,
  containerEl,
  layoutKey,
}: {
  cue: PodcastTranscriptCue;
  enabled: boolean;
  playing: boolean;
  rate: number;
  clockRevision: number;
  containerEl: HTMLParagraphElement | null;
  layoutKey: string;
}) {
  const readClock = useCallback(() => readVodClock(playing), [playing]);
  return (
    <TimedCaptionText
      cue={cue}
      enabled={enabled}
      rate={rate}
      readClock={readClock}
      clockRevision={clockRevision}
      variant="bar"
      containerEl={containerEl}
      layoutKey={layoutKey}
    />
  );
}

function openSubtitleSettings() {
  useRadio.getState().openSettings(true);
  requestAnimationFrame(() => {
    document.getElementById("subtitle-settings")?.scrollIntoView?.({ behavior: "smooth", block: "start" });
  });
}

function LiveRadioSubtitleBar() {
  const { showBar, fontSize, fontFamily, translationModeRaw, wordHighlight } = useSettings(
    useShallow((s) => ({
      showBar: s.value.subtitleShowBar,
      fontSize: s.value.subtitleFontSize,
      fontFamily: s.value.subtitleFontFamily,
      translationModeRaw: s.value.subtitleTranslationMode,
      wordHighlight: Boolean(s.value.subtitleWordHighlight),
    })),
  );
  const { openZen, exitLiveSubtitles } = useRadio(
    useShallow((s) => ({ openZen: s.openZen, exitLiveSubtitles: s.exitLiveSubtitles })),
  );
  const { state, timelineEpoch, cues, translations, overflowNoticeAt, jumpToLive, dismissOverflowNotice } = useLiveSubtitles(
    useShallow((s) => ({
      state: s.state,
      timelineEpoch: s.timelineEpoch,
      cues: s.cues,
      translations: s.translations,
      overflowNoticeAt: s.overflowNoticeAt,
      jumpToLive: s.jumpToLive,
      dismissOverflowNotice: s.dismissOverflowNotice,
    })),
  );
  const [liveCaptionEl, setLiveCaptionEl] = useState<HTMLParagraphElement | null>(null);
  const [liveBoundaryTick, setLiveBoundaryTick] = useState(0);

  const captionStyle = useMemo(
    () => subtitleTextStyle(fontSize, fontFamily, "bar"),
    [fontSize, fontFamily],
  );
  const translationMode = normalizeTranslationMode(translationModeRaw);
  const index = useMemo(() => getSubtitleIndex(cues), [cues]);
  const livePosMs = wordHighlight && showBar && state.active ? readLiveClock().positionMs : state.positionMs;
  const snap = useMemo(
    () =>
      deriveCaptionSnapshot(cues, livePosMs, {
        episodeId: state.active ? `live:${state.sessionId}` : "",
        loading: state.state === "connecting" || state.state === "buffering",
        error: state.asrError || "",
        job: null,
        index,
        translationMode,
        translationEntries: translations,
      }),
    [cues, livePosMs, state.active, state.sessionId, state.state, state.asrError, index, translationMode, translations],
  );

  // Schedule exact live cue boundaries using the bounded live clock when word highlighting is enabled.
  useEffect(() => {
    if (!showBar || !state.active || !wordHighlight || state.state !== "playing" || cues.length === 0) return;
    const nowReading = readLiveClock();
    const nowLookup = index.query(nowReading.positionMs);
    if (
      nowLookup.anchorIndex !== snap.anchorIndex ||
      nowLookup.activeIndices.length !== snap.activeIndices.length ||
      nowLookup.activeIndices.some((v, idx) => v !== snap.activeIndices[idx])
    ) {
      const id = window.setTimeout(() => setLiveBoundaryTick((n) => n + 1), 0);
      return () => window.clearTimeout(id);
    }
    const delay = nextSortedCueBoundaryDelayMs(
      cues,
      snap.activeIndices,
      nowReading.positionMs,
      1,
      nowReading.advancing,
    );
    if (delay === null) return;
    const id = window.setTimeout(() => setLiveBoundaryTick((n) => n + 1), delay);
    return () => window.clearTimeout(id);
  }, [showBar, state.active, state.state, state.revision, timelineEpoch, wordHighlight, cues, index, snap.activeIndices, snap.anchorIndex, liveBoundaryTick]);

  if (!showBar || !state.active) return null;

  const targetSec = Math.max(1, Math.round(state.targetDelayMs / 1000));
  const bufSec = Math.min(targetSec, Math.round(state.bufferedMs / 1000));
  const lagSec = Math.round(state.lagMs / 1000);
  const isBuffering = state.state === "connecting" || state.state === "buffering";
  const isBehind = !isBuffering && lagSec > targetSec + 3;
  const showOverflow = overflowNoticeAt > 0;
  const asrFailed = state.asrStatus === "failed";
  const asrLoading = state.asrStatus === "loading";

  return (
    <section
      aria-label={m.liveSubtitleGroup()}
      data-testid="live-subtitle-bar"
      className="flex shrink-0 items-center gap-3 border-t border-neutral-200 bg-neutral-100/90 px-4 py-2 backdrop-blur dark:border-neutral-800 dark:bg-neutral-950/85"
    >
      {/* Left live delay / buffering / behind-live badge */}
      <div className="flex shrink-0 items-center gap-2">
        <div
          className={`flex items-center gap-1.5 rounded-full px-2.5 py-1 text-[11px] font-medium tabular-nums ${
            isBehind
              ? "bg-amber-500/15 text-amber-700 dark:text-amber-300"
              : "bg-[var(--accent)]/12 text-[var(--accent)]"
          }`}
        >
          <span
            className={`h-1.5 w-1.5 rounded-full ${isBehind ? "bg-amber-500" : "animate-pulse bg-[var(--accent)]"}`}
            aria-hidden="true"
          />
          <span>
            {isBuffering
              ? m.liveSubtitleBuffering(String(bufSec), String(targetSec))
              : isBehind
                ? m.liveSubtitleBehindBadge(String(lagSec))
                : m.liveSubtitleDelayBadge(String(targetSec))}
          </span>
        </div>
        {isBehind && (
          <button
            type="button"
            onClick={() => void jumpToLive()}
            className="rounded-lg bg-[var(--accent)] px-2 py-1 text-[11px] font-medium text-white hover:opacity-90"
          >
            {m.liveSubtitleJumpToLive()}
          </button>
        )}
        {showOverflow && (
          <button
            type="button"
            onClick={dismissOverflowNotice}
            className="rounded-lg bg-amber-500/15 px-2 py-1 text-[11px] text-amber-700 hover:bg-amber-500/25 dark:text-amber-300"
          >
            {m.liveSubtitleOverflowNotice()}
          </button>
        )}
      </div>

      {/* Center: live caption or status */}
      <div className="min-w-0 flex-1">
        {asrFailed ? (
          <div className="flex flex-wrap items-center justify-center gap-2 text-xs">
            <span className="text-amber-700 dark:text-amber-300">
              {errorText(state.asrError || "radio:subtitleModel")}
            </span>
            <button
              type="button"
              onClick={openSubtitleSettings}
              className="rounded-lg bg-[var(--accent)] px-2.5 py-1 text-xs font-medium text-white hover:opacity-90"
            >
              {m.podcastSubtitleConfigure()}
            </button>
          </div>
        ) : cues.length > 0 ? (
          <CaptionLines
            primaryText={snap.primaryText}
            primaryRef={setLiveCaptionEl}
            primaryNode={
              canHighlightCueWords({
                enabled: wordHighlight,
                reducedMotion: false,
                activeCount: snap.activeIndices.length,
                showingOriginal: snap.showingOriginal,
                cue: snap.activeCue,
              }) && snap.activeCue ? (
                <TimedCaptionText
                  cue={snap.activeCue}
                  enabled={wordHighlight}
                  rate={1}
                  readClock={readLiveClock}
                  clockRevision={`${timelineEpoch}:${state.revision}`}
                  variant="bar"
                  containerEl={liveCaptionEl}
                  layoutKey={`${fontSize}:${fontFamily}`}
                />
              ) : undefined
            }
            primarySubText={snap.primarySubText}
            isActiveCue={snap.isActiveCue}
            isGenerating={state.asrStatus === "decoding" || state.asrStatus === "listening"}
            isLoadingModel={asrLoading}
            style={captionStyle}
          />
        ) : (
          <p className="text-center text-xs text-neutral-500 dark:text-neutral-400">
            {asrLoading
              ? m.podcastSubtitleLoadingModel()
              : isBuffering
                ? m.liveSubtitleBuffering(String(bufSec), String(targetSec))
                : m.liveSubtitleListening()}
          </p>
        )}
      </div>

      {/* Right quick controls */}
      <div className="flex shrink-0 items-center gap-1">
        <select
          aria-label={m.translationMode()}
          value={translationMode}
          onChange={(e) => void useSettings.getState().update({ subtitleTranslationMode: e.target.value })}
          className="rounded-lg border border-neutral-300 bg-white px-1.5 py-1 text-xs text-neutral-700 dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-200"
        >
          <option value="off">{m.translationModeOff()}</option>
          <option value="bilingual">{m.translationModeBilingual()}</option>
          <option value="translated">{m.translationModeTranslated()}</option>
        </select>
        <button
          type="button"
          onClick={() => {
            const cur = useSettings.getState().value.captionOverlayEnabled;
            void useSettings.getState().update({ captionOverlayEnabled: !cur });
          }}
          className="rounded-lg px-2 py-1 text-xs font-medium text-neutral-600 hover:bg-neutral-200/70 dark:text-neutral-300 dark:hover:bg-neutral-800"
        >
          {m.desktopCaptions()}
        </button>
        <button
          type="button"
          onClick={() => openZen(true)}
          className="rounded-lg px-2 py-1 text-xs font-medium text-neutral-600 hover:bg-neutral-200/70 dark:text-neutral-300 dark:hover:bg-neutral-800"
        >
          {m.zenMode()}
        </button>
        <button
          type="button"
          onClick={() => void exitLiveSubtitles()}
          className="rounded-lg px-2 py-1 text-xs font-medium text-neutral-500 hover:bg-neutral-200/70 hover:text-neutral-800 dark:text-neutral-400 dark:hover:bg-neutral-800 dark:hover:text-neutral-200"
        >
          {m.liveSubtitleExitDelay()}
        </button>
        <button
          type="button"
          onClick={() => void useSettings.getState().update({ subtitleShowBar: false })}
          aria-label={m.podcastCloseSubtitleBar()}
          title={m.podcastCloseSubtitleBar()}
          className="rounded-lg p-1 text-neutral-400 hover:bg-neutral-200/70 hover:text-neutral-700 dark:hover:bg-neutral-800 dark:hover:text-neutral-200"
        >
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" className="h-3.5 w-3.5" aria-hidden="true">
            <path d="M6 6l12 12M18 6L6 18" strokeLinecap="round" />
          </svg>
        </button>
      </div>
    </section>
  );
}

export function PodcastSubtitleBar() {
  const showBar = useSettings((s) => s.value.subtitleShowBar);
  const { mediaKind, episodeId } = useRadio(
    useShallow((s) => ({
      mediaKind: s.mediaKind,
      episodeId: s.mediaKind === "podcast" && s.episode && !s.podcastEphemeral ? s.episode.id : "",
    })),
  );
  const liveActive = useLiveSubtitles((s) => s.state.active);

  if (!showBar) return null;
  if (mediaKind === "radio" && liveActive) {
    return <LiveRadioSubtitleBar />;
  }
  if (!episodeId) return null;
  return <VodPodcastSubtitleBar episodeId={episodeId} />;
}

function VodPodcastSubtitleBar({ episodeId }: { episodeId: string }) {
  const { fontSize, fontFamily } = useSettings(
    useShallow((s) => ({
      fontSize: s.value.subtitleFontSize,
      fontFamily: s.value.subtitleFontFamily,
    })),
  );
  const captionStyle = useMemo(
    () => subtitleTextStyle(fontSize, fontFamily, "bar"),
    [fontSize, fontFamily],
  );
  const { playState, openNowPlaying, openZen } = useRadio(
    useShallow((s) => ({
      playState: s.playState,
      openNowPlaying: s.openNowPlaying,
      openZen: s.openZen,
    })),
  );

  const [primaryCaptionEl, setPrimaryCaptionEl] = useState<HTMLParagraphElement | null>(null);
  const vodPlaying = playState === "playing";
  const vodClockRev = useVodClockRevision(true, vodPlaying);
  const readBarVodClock = useCallback(() => readVodClock(vodPlaying), [vodPlaying]);
  const {
    cues,
    loading,
    error,
    job: jobForThis,
    activeIndices,
    activeCue,
    showingOriginal,
    primaryText,
    primarySubText,
    isActiveCue,
    isLoadingModel,
    isGenerating,
    jobActive,
    progressPct,
    translationMode,
    translationJob,
    wordHighlight,
    playing,
    playbackRate,
  } = useCaptionModel(episodeId, {
    autoLoad: true,
    playing: vodPlaying,
    readClock: readBarVodClock,
    clockRevision: vodClockRev,
  });

  const pct = progressPct ?? null;

  const handleGenerate = () => {
    const posMs = Math.round(usePlaybackTime.getState().currentTime * 1000);
    void usePodcast.getState().startTranscription(episodeId, posMs);
  };

  const handleClose = () => {
    void useSettings.getState().update({ subtitleShowBar: false });
  };

  return (
    <section
      aria-label={m.podcastSubtitles()}
      data-testid="podcast-subtitle-bar"
      className="flex shrink-0 items-center gap-3 border-t border-neutral-200 bg-neutral-100/90 px-4 py-2 backdrop-blur dark:border-neutral-800 dark:bg-neutral-950/85"
    >
      {/* Left live generation status pill */}
      {jobActive && (
        <div className="flex shrink-0 items-center gap-2 rounded-full bg-[var(--accent)]/12 px-2.5 py-1 text-[11px] font-medium text-[var(--accent)]">
          <span className="h-1.5 w-1.5 animate-pulse rounded-full bg-[var(--accent)]" aria-hidden="true" />
          <span className="tabular-nums">
            {isLoadingModel
              ? m.podcastSubtitleLoadingModel()
              : `${m.podcastSubtitleGenerating()} · ${formatTimeSec((jobForThis?.positionMs ?? 0) / 1000)}${pct !== null ? ` · ${pct}%` : ""}`}
          </span>
          <button
            type="button"
            onClick={() => void usePodcast.getState().cancelTranscription(episodeId)}
            className="rounded px-1 text-[10px] underline hover:opacity-80"
          >
            {m.cancel()}
          </button>
        </div>
      )}

      {/* Center: live caption or empty-state quick actions */}
      <div className="min-w-0 flex-1">
        {cues.length > 0 || jobActive ? (
          <CaptionLines
            primaryText={primaryText}
            primaryRef={setPrimaryCaptionEl}
            primaryNode={
              canHighlightCueWords({
                enabled: wordHighlight,
                reducedMotion: false,
                activeCount: activeIndices.length,
                showingOriginal,
                cue: activeCue,
              }) && activeCue ? (
                <VodBarTimedCaption
                  cue={activeCue}
                  enabled={wordHighlight}
                  playing={playing}
                  rate={playbackRate}
                  clockRevision={vodClockRev}
                  containerEl={primaryCaptionEl}
                  layoutKey={`${fontSize}:${fontFamily}`}
                />
              ) : undefined
            }
            primarySubText={primarySubText}
            isActiveCue={isActiveCue}
            isGenerating={isGenerating}
            isLoadingModel={isLoadingModel}
            style={captionStyle}
          />
        ) : loading ? (
          <p className="text-center text-xs text-neutral-500">{m.loading()}</p>
        ) : (
          <div className="flex flex-wrap items-center justify-center gap-2 text-xs">
            <span className="text-neutral-500 dark:text-neutral-400">
              {error ? errorText(error) : m.podcastSubtitleMissing()}
            </span>
            {error && isSpeechSetupError(error) ? (
              <button
                type="button"
                onClick={openSubtitleSettings}
                className="rounded-lg bg-[var(--accent)] px-2.5 py-1 text-xs font-medium text-white hover:opacity-90"
              >
                {m.podcastSubtitleConfigure()}
              </button>
            ) : (
              <button
                type="button"
                onClick={handleGenerate}
                className="rounded-lg bg-[var(--accent)] px-2.5 py-1 text-xs font-medium text-white hover:opacity-90"
              >
                {m.podcastGenerateSubtitles()}
              </button>
            )}
            <button
              type="button"
              disabled={jobActive}
              onClick={() => void usePodcast.getState().importTranscriptDialog(episodeId)}
              className="rounded-lg border border-neutral-300 px-2 py-1 text-xs text-neutral-700 hover:bg-neutral-200/70 disabled:opacity-40 dark:border-neutral-700 dark:text-neutral-200 dark:hover:bg-neutral-800"
            >
              {m.podcastImportSubtitles()}
            </button>
          </div>
        )}
      </div>

      {/* Right quick controls */}
      <div className="flex shrink-0 items-center gap-1">
        {cues.length > 0 && (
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
            className="rounded-lg border border-neutral-300 bg-white px-1.5 py-1 text-xs text-neutral-700 dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-200"
          >
            <option value="off">{m.translationModeOff()}</option>
            <option value="bilingual">{m.translationModeBilingual()}</option>
            <option value="translated">{m.translationModeTranslated()}</option>
          </select>
        )}
        {translationMode !== "off" && translationJob?.status === "model_missing" && (
          <button
            type="button"
            onClick={openSubtitleSettings}
            className="rounded-lg bg-amber-500/15 px-2 py-1 text-[11px] font-medium text-amber-700 hover:bg-amber-500/25 dark:text-amber-300"
          >
            {m.translationStatusMissingModel()}
          </button>
        )}
        <button
          type="button"
          onClick={() => {
            const cur = useSettings.getState().value.captionOverlayEnabled;
            void useSettings.getState().update({ captionOverlayEnabled: !cur });
          }}
          className="rounded-lg px-2 py-1 text-xs font-medium text-neutral-600 hover:bg-neutral-200/70 dark:text-neutral-300 dark:hover:bg-neutral-800"
        >
          {m.desktopCaptions()}
        </button>
        <button
          type="button"
          onClick={() => openZen(true)}
          className="rounded-lg px-2 py-1 text-xs font-medium text-neutral-600 hover:bg-neutral-200/70 dark:text-neutral-300 dark:hover:bg-neutral-800"
        >
          {m.zenMode()}
        </button>
        <button
          type="button"
          onClick={() => openNowPlaying(true, "subtitles")}
          className="rounded-lg px-2 py-1 text-xs font-medium text-neutral-600 hover:bg-neutral-200/70 dark:text-neutral-300 dark:hover:bg-neutral-800"
        >
          {m.podcastOpenFullSubtitles()}
        </button>
        <button
          type="button"
          onClick={handleClose}
          aria-label={m.podcastCloseSubtitleBar()}
          title={m.podcastCloseSubtitleBar()}
          className="rounded-lg p-1 text-neutral-400 hover:bg-neutral-200/70 hover:text-neutral-700 dark:hover:bg-neutral-800 dark:hover:text-neutral-200"
        >
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" className="h-3.5 w-3.5" aria-hidden="true">
            <path d="M6 6l12 12M18 6L6 18" strokeLinecap="round" />
          </svg>
        </button>
      </div>
    </section>
  );
}

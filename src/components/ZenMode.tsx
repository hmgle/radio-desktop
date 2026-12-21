import { memo, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { EMPTY_CAPTION_CUES } from "../hooks/useCaptionModel";
import { errorText } from "../i18n";
import { messages as m } from "../locales";
import { Service, type PodcastTranscriptCue } from "../mygo";
import { useSettings } from "../settings";
import { useRadio } from "../store";
import { usePlaybackTime } from "../stores/playbackTime";
import { usePodcast } from "../stores/podcast";
import { buildStableCueKeys, getSubtitleIndex, normalizeSubtitleFontFamily, SUBTITLE_FONT_STACKS } from "../utils/subtitles";
import { formatTimeSec } from "./podcast/format";

const CHROME_IDLE_MS = 3000;

interface ZenCueRowProps {
  cue: PodcastTranscriptCue;
  isCurrent: boolean;
  isFocus: boolean;
  showTimestamps: boolean;
  fontSizePx: number;
  onSelect: (startMs: number) => void;
  focusRef: React.RefObject<HTMLButtonElement | null>;
}

const ZenCueRow = memo(function ZenCueRow({
  cue,
  isCurrent,
  isFocus,
  showTimestamps,
  fontSizePx,
  onSelect,
  focusRef,
}: ZenCueRowProps) {
  return (
    <button
      ref={isFocus ? focusRef : undefined}
      type="button"
      aria-current={isCurrent ? "true" : undefined}
      aria-live={isCurrent ? "polite" : undefined}
      onClick={() => onSelect(cue.startMs)}
      style={{ fontSize: `${fontSizePx}px` }}
      className={`block w-full rounded-2xl px-4 py-2 text-left leading-snug transition-colors duration-200 motion-reduce:transition-none ${
        isCurrent
          ? "bg-white/10 font-semibold text-white"
          : "text-white/45 hover:bg-white/5 hover:text-white/80"
      }`}
    >
      {showTimestamps && (
        <span className="mr-3 inline-block align-middle font-mono text-xs tabular-nums text-white/45">
          {formatTimeSec(cue.startMs / 1000)}
        </span>
      )}
      <span className="align-middle">{cue.text}</span>
    </button>
  );
});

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
          if (pointer.current === null) seekPodcast(value);
          else setDragging(value);
        }}
        onPointerUp={(e) => {
          if (pointer.current !== e.pointerId) return;
          if (dragging !== null) seekPodcast(dragging);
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
  const {
    zenOpen,
    openZen,
    mediaKind,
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
      zenOpen: s.zenOpen,
      openZen: s.openZen,
      mediaKind: s.mediaKind,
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

  const { zenFontScale, zenKeepAwake, fontFamily } = useSettings(
    useShallow((s) => ({
      zenFontScale: s.value.zenFontScale,
      zenKeepAwake: s.value.zenKeepAwake,
      fontFamily: s.value.subtitleFontFamily,
    })),
  );

  const zenVisible = Boolean(zenOpen && episode && mediaKind === "podcast");
  const episodeId = zenVisible && episode && !podcastEphemeral ? episode.id : "";

  const { cues, loading, error, job } = usePodcast(
    useShallow((s) => ({
      cues: s.transcriptEpisodeId === episodeId ? s.transcript : EMPTY_CAPTION_CUES,
      loading: s.transcriptEpisodeId === episodeId && s.transcriptLoading,
      error: s.transcriptEpisodeId === episodeId ? s.transcriptError : "",
      job: s.subtitleJob,
    })),
  );

  useEffect(() => {
    if (!episodeId) return;
    const state = usePodcast.getState();
    if (state.transcriptEpisodeId !== episodeId) {
      void state.loadTranscript(episodeId);
    }
  }, [episodeId]);

  const stableKeys = useMemo(() => buildStableCueKeys(cues), [cues]);
  const index = useMemo(() => getSubtitleIndex(cues), [cues]);
  // Subscribe only to a primitive cue-transition key so per-second timeupdate
  // ticks inside the same cue never trigger ZenMode re-renders.
  const cueKey = usePlaybackTime((s) => {
    if (!zenVisible || cues.length === 0) return "";
    const { activeIndices, anchorIndex } = index.query(s.currentTime * 1000);
    return `${activeIndices.join(",")}:${anchorIndex}`;
  });

  const { activeIndices, anchorIndex } = useMemo(() => {
    if (!cueKey) return { activeIndices: [] as number[], anchorIndex: -1 };
    const [activePart, anchorPart] = cueKey.split(":");
    const active = activePart ? activePart.split(",").map(Number) : [];
    const anchor = Number(anchorPart ?? -1);
    return { activeIndices: active, anchorIndex: Number.isNaN(anchor) ? -1 : anchor };
  }, [cueKey]);

  const jobForThis = job?.episodeId === episodeId ? job : null;
  const isLoadingModel = jobForThis?.status === "loading";
  const isGenerating = jobForThis?.status === "generating";
  const progressPct =
    jobForThis && jobForThis.totalWindows > 0
      ? Math.min(100, Math.round((jobForThis.coveredWindows / jobForThis.totalWindows) * 100))
      : undefined;

  const [autoFollow, setAutoFollow] = useState(true);
  const [showTimestamps, setShowTimestamps] = useState(true);
  const [chromeVisible, setChromeVisible] = useState(true);
  const [isFullScreen, setIsFullScreen] = useState(false);

  const listRef = useRef<HTMLDivElement>(null);
  const activeRowRef = useRef<HTMLButtonElement>(null);
  const idleTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const enteredFullScreenRef = useRef(false);

  const activeSet = useMemo(() => new Set(activeIndices), [activeIndices]);
  const focusIdx = activeIndices.length > 0 ? activeIndices[0]! : anchorIndex;

  const bumpChrome = useCallback(() => {
    setChromeVisible(true);
    if (idleTimerRef.current) clearTimeout(idleTimerRef.current);
    idleTimerRef.current = setTimeout(() => setChromeVisible(false), CHROME_IDLE_MS);
  }, []);

  // Keep display awake only while Zen Mode is visible, opted-in, and actively playing.
  useEffect(() => {
    const active = Boolean(zenVisible && episodeId && zenKeepAwake && playState === "playing");
    void Service.setZenKeepAwake?.(active)?.catch(() => {});
    return () => {
      if (active) void Service.setZenKeepAwake?.(false)?.catch(() => {});
    };
  }, [zenVisible, episodeId, zenKeepAwake, playState]);

  // Sync full-screen status when Zen opens; exit Zen-entered full screen when Zen closes or switches away.
  useEffect(() => {
    if (!zenVisible) {
      setAutoFollow(true);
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

  // Smooth auto-follow active cue into visual center.
  useEffect(() => {
    if (!zenVisible || !autoFollow || focusIdx < 0) return;
    const row = activeRowRef.current;
    if (row && typeof row.scrollIntoView === "function") {
      const reduced =
        typeof window !== "undefined" &&
        typeof window.matchMedia === "function" &&
        window.matchMedia("(prefers-reduced-motion: reduce)").matches;
      const list = listRef.current!;
      const box = row.getBoundingClientRect();
      const distance = box.top + box.height / 2 - list.getBoundingClientRect().top - list.clientHeight / 2;
      const smooth = !reduced && Math.abs(distance) < list.clientHeight;
      row.scrollIntoView({ block: "center", behavior: smooth ? "smooth" : "instant" });
    }
  }, [zenVisible, autoFollow, focusIdx, showTimestamps, zenFontScale, fontFamily]);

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
      } else if (e.key === "ArrowLeft") {
        e.preventDefault();
        skipPodcast(-skipBack);
      } else if (e.key === "ArrowRight") {
        e.preventDefault();
        skipPodcast(skipForward);
      } else if (["ArrowUp", "ArrowDown", "PageUp", "PageDown", "Home", "End"].includes(e.key)) {
        const list = listRef.current;
        if (!list || !cues.length) return;
        e.preventDefault();
        setAutoFollow(false);
        if (!list.contains(document.activeElement)) list.focus({ preventScroll: true });
        const step = e.key.startsWith("Page") ? list.clientHeight * 0.9 : 40;
        if (e.key === "Home") list.scrollTop = 0;
        else if (e.key === "End") list.scrollTop = list.scrollHeight;
        else list.scrollTop += e.key.endsWith("Up") ? -step : step;
      } else if (e.key.toLowerCase() === "f" && !e.metaKey && !e.ctrlKey && !e.altKey) {
        e.preventDefault();
        toggleFullScreen();
      }
    };
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  }, [zenVisible, cues.length, leaveZen, togglePlay, skipPodcast, skipBack, skipForward, toggleFullScreen, bumpChrome]);

  const handleSelectCue = useCallback(
    (startMs: number) => {
      seekPodcast(startMs / 1000);
      setAutoFollow(true);
    },
    [seekPodcast],
  );

  if (!zenVisible || !episode) return null;

  const basePx = Math.round(28 * (zenFontScale / 100));
  const inactivePx = Math.max(15, Math.round(basePx * 0.68));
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
      {episode.feedImage && (
        <div
          aria-hidden="true"
          className="pointer-events-none absolute inset-0 scale-110 bg-cover bg-center opacity-25 blur-3xl motion-reduce:hidden"
          style={{ backgroundImage: `url(${episode.feedImage})` }}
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
          <h2 className="truncate text-base font-semibold">{episode.title}</h2>
          <p className="truncate text-xs text-neutral-300">{episode.feedTitle}</p>
        </div>
        <div className="flex shrink-0 items-center gap-2 text-xs">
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

      {/* Main scrolling transcript */}
      <div
        ref={listRef}
        tabIndex={0}
        onPointerDown={(event) => {
          const list = event.currentTarget;
          if (event.target !== list) return;
          const x = event.clientX - list.getBoundingClientRect().left - list.clientLeft;
          if (x < 0 || x >= list.clientWidth) setAutoFollow(false);
        }}
        onWheel={() => setAutoFollow(false)}
        onTouchMove={() => setAutoFollow(false)}
        className="relative z-10 flex-1 overflow-y-auto px-6 py-[24vh] sm:px-14"
        style={{ fontFamily: fontStack }}
      >
        <div className="mx-auto max-w-3xl space-y-4">
          {cues.length > 0 ? (
            cues.map((cue, idx) => {
              const isCurrent = activeSet.has(idx) || (activeIndices.length === 0 && idx === anchorIndex);
              return (
                <ZenCueRow
                  key={stableKeys[idx]}
                  cue={cue}
                  isCurrent={isCurrent}
                  isFocus={idx === focusIdx}
                  showTimestamps={showTimestamps}
                  fontSizePx={isCurrent ? basePx : inactivePx}
                  onSelect={handleSelectCue}
                  focusRef={activeRowRef}
                />
              );
            })
          ) : (
            <div className="flex flex-col items-center justify-center gap-3 py-16 text-center text-white/75">
              <p className="text-lg">
                {isLoadingModel
                  ? m.podcastSubtitleLoadingModel()
                  : isGenerating
                    ? `${m.podcastSubtitleGenerating()}${progressPct !== undefined ? ` · ${progressPct}%` : ""}`
                    : loading
                      ? m.loading()
                      : error
                        ? errorText(error)
                        : m.podcastSubtitleMissing()}
              </p>
              {!isLoadingModel && !isGenerating && !loading && !podcastEphemeral && (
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
          )}
        </div>
      </div>

      {/* Back to current pill */}
      {!autoFollow && cues.length > 0 && (
        <div className="pointer-events-none relative z-20 flex justify-center pb-2">
          <button
            type="button"
            onClick={() => {
              listRef.current?.focus({ preventScroll: true });
              setAutoFollow(true);
            }}
            className="pointer-events-auto rounded-full bg-[var(--accent)] px-4 py-1.5 text-xs font-medium text-white shadow-lg"
          >
            {m.zenBackToCurrent()}
          </button>
        </div>
      )}

      {/* Bottom auto-hiding transport & scrubber */}
      <footer
        className={`relative z-10 mx-auto w-full max-w-2xl px-6 pb-6 pt-2 transition-opacity duration-300 motion-reduce:transition-none ${
          chromeVisible ? "opacity-100" : "pointer-events-none opacity-0"
        }`}
      >
        <ZenScrubber key={episode.id} episodeDurationMs={episode.durationMs} seekPodcast={seekPodcast} />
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
      </footer>
    </div>
  );
}

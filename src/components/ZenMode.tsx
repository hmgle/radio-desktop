import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { useCaptionModel } from "../hooks/useCaptionModel";
import { errorText } from "../i18n";
import { messages as m } from "../locales";
import { Service } from "../mygo";
import { useSettings } from "../settings";
import { useRadio } from "../store";
import { usePlaybackTime } from "../stores/playbackTime";
import { usePodcast } from "../stores/podcast";
import { normalizeSubtitleFontFamily, SUBTITLE_FONT_STACKS } from "../utils/subtitles";
import { formatTimeSec } from "./podcast/format";

const CHROME_IDLE_MS = 3000;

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

  const episodeId = zenOpen && mediaKind === "podcast" && episode && !podcastEphemeral ? episode.id : "";
  const { cues, activeIndices, anchorIndex, loading, error, isLoadingModel, isGenerating, progressPct } = useCaptionModel(
    episodeId,
    { autoLoad: Boolean(episodeId) },
  );

  const { currentTime, duration } = usePlaybackTime(
    useShallow((s) => ({ currentTime: s.currentTime, duration: s.duration })),
  );

  const [autoFollow, setAutoFollow] = useState(true);
  const [showTimestamps, setShowTimestamps] = useState(true);
  const [chromeVisible, setChromeVisible] = useState(true);
  const [isFullScreen, setIsFullScreen] = useState(false);

  const listRef = useRef<HTMLDivElement>(null);
  const activeRowRef = useRef<HTMLButtonElement>(null);
  const idleTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  const activeSet = useMemo(() => new Set(activeIndices), [activeIndices]);
  const focusIdx = activeIndices.length > 0 ? activeIndices[0]! : anchorIndex;

  const bumpChrome = useCallback(() => {
    setChromeVisible(true);
    if (idleTimerRef.current) clearTimeout(idleTimerRef.current);
    idleTimerRef.current = setTimeout(() => setChromeVisible(false), CHROME_IDLE_MS);
  }, []);

  // Keep display awake only while Zen Mode is open, opted-in, and actively playing.
  useEffect(() => {
    const active = Boolean(zenOpen && episodeId && zenKeepAwake && playState === "playing");
    void Service.setZenKeepAwake?.(active)?.catch(() => {});
    return () => {
      if (active) void Service.setZenKeepAwake?.(false)?.catch(() => {});
    };
  }, [zenOpen, episodeId, zenKeepAwake, playState]);

  // Sync full-screen status when Zen opens; exit full screen cleanly on close.
  useEffect(() => {
    if (!zenOpen) {
      setAutoFollow(true);
      setChromeVisible(true);
      return;
    }
    bumpChrome();
    void Service.isFullScreen?.()
      .then((fs) => setIsFullScreen(Boolean(fs)))
      .catch(() => {});
    return () => {
      if (idleTimerRef.current) clearTimeout(idleTimerRef.current);
    };
  }, [zenOpen, bumpChrome]);

  const toggleFullScreen = useCallback(() => {
    const next = !isFullScreen;
    setIsFullScreen(next);
    void Service.setFullScreen?.(next).catch(() => {});
    bumpChrome();
  }, [isFullScreen, bumpChrome]);

  const leaveZen = useCallback(() => {
    if (isFullScreen) {
      setIsFullScreen(false);
      void Service.setFullScreen?.(false).catch(() => {});
      bumpChrome();
      return;
    }
    void Service.setZenKeepAwake?.(false)?.catch(() => {});
    openZen(false);
  }, [isFullScreen, openZen, bumpChrome]);

  // Smooth auto-follow active cue into visual center.
  useEffect(() => {
    if (!zenOpen || !autoFollow || focusIdx < 0) return;
    const row = activeRowRef.current;
    if (row && typeof row.scrollIntoView === "function") {
      const reduced =
        typeof window !== "undefined" &&
        typeof window.matchMedia === "function" &&
        window.matchMedia("(prefers-reduced-motion: reduce)").matches;
      row.scrollIntoView({ block: "center", behavior: reduced ? "auto" : "smooth" });
    }
  }, [zenOpen, autoFollow, focusIdx]);

  // Keyboard navigation inside Zen Mode.
  useEffect(() => {
    if (!zenOpen) return;
    const onKey = (e: KeyboardEvent) => {
      bumpChrome();
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        leaveZen();
        return;
      }
      const target = e.target as HTMLElement | null;
      if (target?.closest?.('input, textarea, select')) return;

      if (e.code === "Space") {
        e.preventDefault();
        e.stopPropagation();
        togglePlay();
      } else if (e.key === "ArrowLeft") {
        e.preventDefault();
        skipPodcast(-skipBack);
      } else if (e.key === "ArrowRight") {
        e.preventDefault();
        skipPodcast(skipForward);
      } else if (e.key === "ArrowUp" || e.key === "ArrowDown") {
        setAutoFollow(false);
      } else if (e.key.toLowerCase() === "f" && !e.metaKey && !e.ctrlKey && !e.altKey) {
        e.preventDefault();
        toggleFullScreen();
      }
    };
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  }, [zenOpen, leaveZen, togglePlay, skipPodcast, skipBack, skipForward, toggleFullScreen, bumpChrome]);

  if (!zenOpen || !episode || mediaKind !== "podcast") return null;

  const basePx = Math.round(28 * (zenFontScale / 100));
  const inactivePx = Math.max(15, Math.round(basePx * 0.68));
  const fontStack = SUBTITLE_FONT_STACKS[normalizeSubtitleFontFamily(fontFamily)];
  const maxDur = duration > 0 ? duration : Math.max(currentTime, (episode.durationMs || 0) / 1000, 1);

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
        onWheel={() => setAutoFollow(false)}
        onTouchMove={() => setAutoFollow(false)}
        className="relative z-10 flex-1 overflow-y-auto px-6 py-[24vh] sm:px-14"
        style={{ fontFamily: fontStack }}
      >
        <div className="mx-auto flex max-w-3xl flex-col gap-4">
          {cues.length > 0 ? (
            cues.map((cue, idx) => {
              const isCurrent = activeSet.has(idx) || (activeIndices.length === 0 && idx === anchorIndex);
              return (
                <button
                  key={`${cue.startMs}-${idx}`}
                  ref={idx === focusIdx ? activeRowRef : undefined}
                  type="button"
                  aria-current={isCurrent ? "true" : undefined}
                  aria-live={isCurrent ? "polite" : undefined}
                  onClick={() => {
                    seekPodcast(cue.startMs / 1000);
                    setAutoFollow(true);
                  }}
                  style={{ fontSize: `${isCurrent ? basePx : inactivePx}px` }}
                  className={`w-full rounded-2xl px-4 py-2 text-left leading-snug transition-all duration-200 motion-reduce:transition-none ${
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
                  onClick={() => void usePodcast.getState().startTranscription(episode.id, Math.round(currentTime * 1000))}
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
            onClick={() => setAutoFollow(true)}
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
        <div className="flex items-center gap-3 text-xs tabular-nums text-white/70">
          <span>{formatTimeSec(currentTime)}</span>
          <input
            type="range"
            aria-label={m.podcastEpisodeDetails()}
            min={0}
            max={maxDur}
            step={1}
            value={Math.min(maxDur, currentTime)}
            onChange={(e) => seekPodcast(Number(e.target.value))}
            className="h-1.5 flex-1 cursor-pointer accent-[var(--accent)]"
          />
          <span>{duration > 0 ? formatTimeSec(duration) : "--:--"}</span>
        </div>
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

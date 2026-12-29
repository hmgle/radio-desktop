import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { TimedCaptionText } from "../components/podcast/TimedCaptionText";
import type { CaptionFrame, OverlayStateEvent, Settings } from "../mygo";
import { useLocale } from "../utils/localeHook";
import { getSubtitleIndex, normalizeSubtitleFontFamily, SUBTITLE_FONT_STACKS } from "../utils/subtitleCore";
import { subscribeWithSnapshot } from "../utils/subscribeWithSnapshot";
import { canHighlightCueWords } from "../utils/wordHighlight";
import { nextCueBoundaryDelayMs, readOverlayClock, resolveOverlayCue } from "./clock";
import { computeOverlayFitPlan, shrinkOverlayFitPlan, type OverlayFitPlan } from "./fitLayout";
import { overlayEvents, OverlayService } from "./runtime";
import { overlayMessages as m } from "./strings";

interface TimedFrame {
  frame: CaptionFrame;
  receivedAt: number;
}

const EMPTY_FRAME: CaptionFrame = {
  publisherId: 0,
  seq: 0,
  episodeId: "",
  title: "",
  status: "idle",
  clock: { positionMs: 0, rate: 1, playing: false },
  cues: [],
};

export function OverlayApp() {
  useLocale();

  const [timed, setTimed] = useState<TimedFrame>(() => ({ frame: EMPTY_FRAME, receivedAt: performance.now() }));
  const [overlayState, setOverlayState] = useState<OverlayStateEvent>({ open: true, locked: false });
  const [settings, setSettings] = useState<Partial<Settings>>({
    captionOverlayFontSize: 28,
    captionOverlayOpacity: 90,
    captionOverlayBackground: "translucent",
    captionOverlayLines: "currentNext",
    subtitleFontFamily: "system",
    subtitleWordHighlight: false,
  });
  const [hovered, setHovered] = useState(false);
  const [tick, setTick] = useState(0);
  const [viewport, setViewport] = useState(() => ({
    width: typeof window !== "undefined" ? window.innerWidth || 768 : 768,
    height: typeof window !== "undefined" ? window.innerHeight || 112 : 112,
  }));

  const plateRef = useRef<HTMLDivElement>(null);
  const captionBoxRef = useRef<HTMLDivElement>(null);
  const [primaryParaEl, setPrimaryParaEl] = useState<HTMLParagraphElement | null>(null);
  const unlockBtnRef = useRef<HTMLButtonElement>(null);

  // Subscribe exclusively to captionFrame, overlayState, and settingsChanged.
  useEffect(() => {
    const applyFrame = (frame: CaptionFrame) => {
      const now = performance.now();
      setTimed((prev) => {
        if (
          frame.seq === 0 ||
          frame.publisherId < prev.frame.publisherId ||
          (frame.publisherId === prev.frame.publisherId && frame.seq <= prev.frame.seq)
        ) return prev;
        // Preserve the prior clock anchor when a non-clock update (such as a late
        // translation or live stall) arrives with the exact same playing position,
        // preventing word-level highlight rewinds.
        const frameAdvancing = frame.clock.advancing ?? frame.clock.playing;
        const prevAdvancing = prev.frame.clock.advancing ?? prev.frame.clock.playing;
        const samePlayingClock =
          frame.episodeId === prev.frame.episodeId &&
          frameAdvancing &&
          prevAdvancing &&
          frame.clock.rate === prev.frame.clock.rate &&
          frame.clock.positionMs === prev.frame.clock.positionMs;
        return { frame, receivedAt: samePlayingClock ? prev.receivedAt : now };
      });
    };
    const offFrame = overlayEvents.captionFrame.on(applyFrame);
    const offState = subscribeWithSnapshot(overlayEvents.overlayState, OverlayService.getCaptionOverlayState, setOverlayState);
    const offSettings = subscribeWithSnapshot(overlayEvents.settingsChanged, OverlayService.getSettings, setSettings);
    void OverlayService.getCaptionOverlayFrame().then(applyFrame).catch(() => {});
    return () => {
      offFrame();
      offState();
      offSettings();
    };
  }, []);

  const cues = timed.frame.cues ?? EMPTY_FRAME.cues;
  const isLive = timed.frame.episodeId.startsWith("live:");
  const index = useMemo(() => getSubtitleIndex(cues), [cues]);
  const readOverlayClockNow = useCallback(
    () => readOverlayClock(timed.frame.clock, timed.receivedAt, performance.now(), isLive),
    [timed, isLive],
  );
  const posMs = useMemo(
    () => readOverlayClockNow().positionMs,
    // Re-evaluate only on new frame or scheduled cue-boundary tick.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [readOverlayClockNow, tick],
  );
  const rendered = useMemo(
    () => resolveOverlayCue(cues, index, posMs, timed.frame.translationMode, timed.frame.translatedCues),
    [cues, index, posMs, timed.frame.translationMode, timed.frame.translatedCues],
  );

  // Schedule a single timer at the exact next cue boundary while actively advancing
  // (zero rAF, zero idle work, and stops cleanly if extrapolation budget expires).
  useEffect(() => {
    const nowReading = readOverlayClockNow();
    const nowLookup = index.query(nowReading.positionMs);
    const renderedLookup = index.query(posMs);
    if (
      nowLookup.anchorIndex !== renderedLookup.anchorIndex ||
      nowLookup.activeIndices.length !== renderedLookup.activeIndices.length ||
      nowLookup.activeIndices.some((v, idx) => v !== renderedLookup.activeIndices[idx])
    ) {
      const id = window.setTimeout(() => setTick((n) => n + 1), 0);
      return () => window.clearTimeout(id);
    }
    const delay = nextCueBoundaryDelayMs(cues, nowReading.positionMs, timed.frame.clock.rate, nowReading.advancing);
    if (delay === null) return;
    const id = window.setTimeout(() => setTick((n) => n + 1), delay);
    return () => window.clearTimeout(id);
  }, [cues, index, posMs, timed.frame.clock.rate, readOverlayClockNow, tick]);

  // Report unlock-handle bounding rect to Go whenever locked state or window size changes.
  useEffect(() => {
    if (!overlayState.locked) return;
    const report = () => {
      const el = unlockBtnRef.current;
      if (!el) return;
      const r = el.getBoundingClientRect();
      void OverlayService.setCaptionOverlayInputRegion({
        x: Math.max(0, Math.floor(r.left)),
        y: Math.max(0, Math.floor(r.top)),
        width: Math.max(1, Math.ceil(r.width)),
        height: Math.max(1, Math.ceil(r.height)),
      }).catch(() => {});
    };
    report();
    window.addEventListener("resize", report);
    return () => window.removeEventListener("resize", report);
  }, [overlayState.locked]);

  const fontSize = settings.captionOverlayFontSize ?? 28;
  const opacity = (settings.captionOverlayOpacity ?? 90) / 100;
  const background = settings.captionOverlayBackground ?? "translucent";
  const lineMode = settings.captionOverlayLines ?? "currentNext";
  const wordHighlight = Boolean(settings.subtitleWordHighlight);
  const fontStack = SUBTITLE_FONT_STACKS[normalizeSubtitleFontFamily(settings.subtitleFontFamily ?? "system")];

  // Track real overlay content viewport size on resize (works on GTK/WebKitGTK, macOS, Windows).
  useEffect(() => {
    const syncViewport = () => {
      const el = plateRef.current;
      const width = el?.clientWidth || window.innerWidth || 768;
      const height = el?.clientHeight || window.innerHeight || 112;
      setViewport((prev) => (prev.width === width && prev.height === height ? prev : { width, height }));
    };
    syncViewport();
    window.addEventListener("resize", syncViewport);
    let ro: ResizeObserver | null = null;
    if (typeof ResizeObserver !== "undefined" && plateRef.current) {
      ro = new ResizeObserver(syncViewport);
      ro.observe(plateRef.current);
    }
    return () => {
      window.removeEventListener("resize", syncViewport);
      ro?.disconnect();
    };
  }, []);

  const secondaryText =
    lineMode === "prevCurrent"
      ? rendered.secondaryPrevText
      : lineMode === "currentNext"
        ? rendered.secondaryNextText
        : "";
  const bilingual = Boolean(rendered.primarySubText);

  const basePlan = useMemo(
    () =>
      computeOverlayFitPlan({
        viewportWidth: viewport.width,
        viewportHeight: viewport.height,
        baseFontSize: fontSize,
        primaryText: rendered.primaryText,
        primarySubText: rendered.primarySubText,
        secondaryText,
      }),
    [viewport.width, viewport.height, fontSize, rendered.primaryText, rendered.primarySubText, secondaryText],
  );
  const [fitOverride, setFitOverride] = useState<{ base: OverlayFitPlan; plan: OverlayFitPlan } | null>(null);
  const fitPlan = fitOverride && fitOverride.base === basePlan ? fitOverride.plan : basePlan;

  // Verify real browser layout before paint so no <p> line box ever clips outside [0, innerHeight].
  useLayoutEffect(() => {
    const plate = plateRef.current;
    const box = captionBoxRef.current;
    if (!plate || !box || !rendered.primaryText) return;
    const plateRect = plate.getBoundingClientRect();
    if (plateRect.height <= 0) return;

    const availH = Math.max(16, plateRect.height - fitPlan.padY * 2);
    const paragraphs = Array.from(box.querySelectorAll("p"));
    const overflowed =
      box.scrollHeight > availH + 0.5 ||
      paragraphs.some((p) => {
        const r = p.getBoundingClientRect();
        return r.height > 0 && (r.top < plateRect.top - 0.5 || r.bottom > plateRect.bottom + 0.5);
      });
    if (!overflowed) return;

    const smaller = shrinkOverlayFitPlan(fitPlan, bilingual);
    if (smaller) {
      setFitOverride({ base: basePlan, plan: smaller });
    }
  }, [basePlan, fitPlan, bilingual, rendered.primaryText]);

  const plateStyle =
    background === "solid"
      ? { backgroundColor: `rgba(15, 17, 21, ${Math.max(0.85, opacity)})` }
      : background === "translucent"
        ? { backgroundColor: `rgba(15, 17, 21, ${Math.min(0.78, opacity * 0.72)})` }
        : { backgroundColor: hovered && !overlayState.locked ? "rgba(15, 17, 21, 0.55)" : "transparent" };

  const statusText = (() => {
    const st = timed.frame.status;
    if (st === "loadingModel") return m.podcastSubtitleLoadingModel();
    if (st === "generating") {
      return `${m.podcastSubtitleGenerating()}${timed.frame.progressPct !== undefined ? ` · ${timed.frame.progressPct}%` : ""}`;
    }
    if (st === "noSubtitles") return m.podcastSubtitleMissing();
    if (st === "waiting") return m.podcastSubtitleWaitingSpeech();
    if (!timed.frame.clock.playing && timed.frame.episodeId) return m.desktopCaptionsPaused();
    return "";
  })();

  const cmd = (name: string, arg = 0) => void OverlayService.captionOverlayCommand(name, arg).catch(() => {});
  const adjustFont = (delta: number) => {
    const next = Math.max(16, Math.min(64, fontSize + delta));
    void OverlayService.updateSettings({ captionOverlayFontSize: next }).catch(() => {});
  };
  const adjustOpacity = (nextPct: number) => {
    void OverlayService.updateSettings({ captionOverlayOpacity: Math.max(20, Math.min(100, nextPct)) }).catch(() => {});
  };

  return (
    <div
      ref={plateRef}
      onMouseEnter={() => setHovered(true)}
      onMouseLeave={() => setHovered(false)}
      style={{ ...plateStyle, opacity, paddingTop: `${fitPlan.padY}px`, paddingBottom: `${fitPlan.padY}px` }}
      className={`relative flex h-full w-full flex-col justify-center overflow-hidden rounded-2xl px-4 text-white transition-colors ${
        overlayState.locked ? "" : "overlay-drag"
      }`}
    >
      {/* Compact hover toolbar (only interactive when unlocked) */}
      {!overlayState.locked && hovered && (
        <div className="overlay-no-drag absolute inset-x-3 top-1.5 z-10 flex items-center justify-between gap-2 rounded-xl bg-black/75 px-2.5 py-1 text-[11px] backdrop-blur">
          <span className="min-w-0 truncate text-white/75">{timed.frame.title || m.desktopCaptions()}</span>
          <div className="flex shrink-0 items-center gap-1">
            <button
              type="button"
              onClick={() => cmd("previous")}
              className="rounded px-1.5 py-0.5 hover:bg-white/15"
              title={m.podcastSkipBack(15)}
            >
              −15s
            </button>
            <button
              type="button"
              onClick={() => cmd("toggle")}
              className="rounded px-1.5 py-0.5 font-medium hover:bg-white/15"
            >
              {timed.frame.clock.playing ? m.pause() : m.play()}
            </button>
            <button
              type="button"
              onClick={() => cmd("next")}
              className="rounded px-1.5 py-0.5 hover:bg-white/15"
              title={m.podcastSkipForward(15)}
            >
              +15s
            </button>
            {rendered.prevCueStartMs !== null && (
              <button
                type="button"
                onClick={() => cmd("seek", rendered.prevCueStartMs!)}
                className="rounded px-1.5 py-0.5 hover:bg-white/15"
                title={m.desktopCaptionsPrevCue()}
              >
                ‹
              </button>
            )}
            {rendered.nextCueStartMs !== null && (
              <button
                type="button"
                onClick={() => cmd("seek", rendered.nextCueStartMs!)}
                className="rounded px-1.5 py-0.5 hover:bg-white/15"
                title={m.desktopCaptionsNextCue()}
              >
                ›
              </button>
            )}
            <button type="button" onClick={() => adjustFont(-2)} className="rounded px-1 py-0.5 hover:bg-white/15">
              A−
            </button>
            <button type="button" onClick={() => adjustFont(2)} className="rounded px-1 py-0.5 hover:bg-white/15">
              A+
            </button>
            <input
              type="range"
              aria-label={m.desktopCaptionsOpacity()}
              min={20}
              max={100}
              value={settings.captionOverlayOpacity ?? 90}
              onChange={(e) => adjustOpacity(Number(e.target.value))}
              className="w-12 accent-sky-400"
            />
            <button
              type="button"
              onClick={() => cmd("lock")}
              title={m.desktopCaptionsLock()}
              className="rounded px-1.5 py-0.5 hover:bg-white/15"
            >
              🔒
            </button>
            <button
              type="button"
              onClick={() => cmd("openMain")}
              title={m.desktopCaptionsOpenMain()}
              className="rounded px-1.5 py-0.5 hover:bg-white/15"
            >
              ⤢
            </button>
            <button
              type="button"
              onClick={() => cmd("close")}
              title={m.desktopCaptionsHide()}
              className="rounded px-1.5 py-0.5 hover:bg-white/15"
            >
              ✕
            </button>
          </div>
        </div>
      )}

      {/* Locked mode unlock handle (sole interactive input region) */}
      {overlayState.locked && (
        <button
          ref={unlockBtnRef}
          type="button"
          onClick={() => cmd("unlock")}
          title={m.desktopCaptionsUnlock()}
          aria-label={m.desktopCaptionsUnlock()}
          className="overlay-no-drag absolute right-2 top-1.5 z-10 rounded-full bg-black/55 px-2 py-0.5 text-[10px] text-white/75 hover:bg-black/80 hover:text-white"
        >
          🔓
        </button>
      )}

      {/* Caption lines */}
      <div
        ref={captionBoxRef}
        className="overlay-caption-stroke flex w-full min-w-0 flex-col items-center justify-center overflow-hidden text-center"
        style={{ fontFamily: fontStack, gap: `${fitPlan.gapPx}px` }}
      >
        {rendered.primaryText ? (
          <>
            {fitPlan.showSecondary && lineMode === "prevCurrent" && rendered.secondaryPrevText && (
              <p
                data-overlay-role="secondary"
                style={{ fontSize: `${fitPlan.secondaryFontPx}px`, lineHeight: fitPlan.lineHeight }}
                className="line-clamp-1 w-full overflow-hidden text-white/60"
              >
                {rendered.secondaryPrevText}
              </p>
            )}
            <p
              ref={setPrimaryParaEl}
              data-overlay-role="primary"
              style={{ fontSize: `${fitPlan.primaryFontPx}px`, lineHeight: fitPlan.lineHeight }}
              className={`${fitPlan.primaryLines === 1 ? "line-clamp-1" : "line-clamp-2"} w-full overflow-hidden font-semibold ${rendered.isActive ? "text-white" : "text-white/80"}`}
            >
              {canHighlightCueWords({
                enabled: wordHighlight,
                reducedMotion: false,
                activeCount: rendered.activeCue ? 1 : 0,
                showingOriginal: rendered.showingOriginal,
                cue: rendered.activeCue,
              }) && rendered.activeCue ? (
                <TimedCaptionText
                  cue={rendered.activeCue}
                  enabled={wordHighlight}
                  rate={timed.frame.clock.rate}
                  readClock={readOverlayClockNow}
                  clockRevision={`${timed.frame.publisherId}:${timed.frame.seq}:${tick}`}
                  variant="overlay"
                  containerEl={primaryParaEl}
                  layoutKey={`${fitPlan.primaryFontPx}:${fitPlan.primaryLines}:${viewport.width}:${viewport.height}`}
                />
              ) : (
                rendered.primaryText
              )}
            </p>
            {rendered.primarySubText && (
              <p
                data-overlay-role="translation"
                style={{ fontSize: `${fitPlan.subFontPx}px`, lineHeight: fitPlan.lineHeight }}
                className={`${fitPlan.subLines === 1 ? "line-clamp-1" : "line-clamp-2"} w-full overflow-hidden text-white/90`}
              >
                {rendered.primarySubText}
              </p>
            )}
            {fitPlan.showSecondary && lineMode === "currentNext" && rendered.secondaryNextText && (
              <p
                data-overlay-role="secondary"
                style={{ fontSize: `${fitPlan.secondaryFontPx}px`, lineHeight: fitPlan.lineHeight }}
                className="line-clamp-1 w-full overflow-hidden text-white/60"
              >
                {rendered.secondaryNextText}
              </p>
            )}
          </>
        ) : statusText ? (
          <p className="text-sm font-medium text-white/75">{statusText}</p>
        ) : null}
      </div>
    </div>
  );
}

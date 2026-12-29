import { useCallback, useEffect, useLayoutEffect, useMemo, useReducer, useRef, useState } from "react";
import { TimedCaptionText } from "../components/podcast/TimedCaptionText";
import { useCueBoundaryScheduler } from "../hooks/useCueBoundaryTick";
import type { CaptionFrame, OverlayStateEvent, Settings } from "../mygo";
import { useLocale } from "../utils/localeHook";
import { getSubtitleIndex, normalizeSubtitleFontFamily, SUBTITLE_FONT_STACKS } from "../utils/subtitleCore";
import { subscribeWithSnapshot } from "../utils/subscribeWithSnapshot";
import { canHighlightCueWords } from "../utils/wordHighlight";
import { nextCueBoundaryDelayMs, readOverlayClock, resolveOverlayCue } from "./clock";
import { computeOverlayFitPlan, shrinkOverlayFitPlan, type OverlayFitPlan } from "./fitLayout";
import { overlayEvents, OverlayService } from "./runtime";
import { overlayMessages as m } from "./strings";

const EMPTY_FRAME: CaptionFrame = { publisherId: 0, seq: 0, episodeId: "", title: "", status: "idle", clock: { positionMs: 0, rate: 1, playing: false }, cues: [] };

export function OverlayApp() {
  useLocale();
  const [timed, setTimed] = useState(() => ({ frame: EMPTY_FRAME, receivedAt: performance.now() }));
  const [overlayState, setOverlayState] = useState<OverlayStateEvent>({ open: true, locked: false });
  const [settings, setSettings] = useState<Partial<Settings>>({
    captionOverlayFontSize: 28, captionOverlayOpacity: 90, captionOverlayBackground: "translucent",
    captionOverlayLines: "currentNext", subtitleFontFamily: "system", subtitleWordHighlight: false,
  });
  const [hovered, setHovered] = useState(false);
  const [tick, bumpTick] = useReducer((n: number) => n + 1, 0);
  const [viewport, setViewport] = useState(() => ({ width: typeof window !== "undefined" ? window.innerWidth || 768 : 768, height: typeof window !== "undefined" ? window.innerHeight || 112 : 112 }));
  const plateRef = useRef<HTMLDivElement>(null), captionBoxRef = useRef<HTMLDivElement>(null), unlockBtnRef = useRef<HTMLButtonElement>(null);
  const [primaryParaEl, setPrimaryParaEl] = useState<HTMLParagraphElement | null>(null);

  useEffect(() => {
    const applyFrame = (frame: CaptionFrame) => {
      const now = performance.now();
      setTimed((prev) => {
        if (frame.seq === 0 || frame.publisherId < prev.frame.publisherId || (frame.publisherId === prev.frame.publisherId && frame.seq <= prev.frame.seq)) return prev;
        const sameClock = frame.episodeId === prev.frame.episodeId && (frame.clock.advancing ?? frame.clock.playing) && (prev.frame.clock.advancing ?? prev.frame.clock.playing) && frame.clock.rate === prev.frame.clock.rate && frame.clock.positionMs === prev.frame.clock.positionMs;
        return { frame, receivedAt: sameClock ? prev.receivedAt : now };
      });
    };
    const offs = [
      overlayEvents.captionFrame.on(applyFrame),
      subscribeWithSnapshot(overlayEvents.overlayState, OverlayService.getCaptionOverlayState, setOverlayState),
      subscribeWithSnapshot(overlayEvents.settingsChanged, OverlayService.getSettings, setSettings),
    ];
    void OverlayService.getCaptionOverlayFrame().then(applyFrame).catch(() => {});
    return () => offs.forEach((off) => off());
  }, []);

  const cues = timed.frame.cues ?? EMPTY_FRAME.cues;
  const isLive = timed.frame.episodeId.startsWith("live:");
  const index = useMemo(() => getSubtitleIndex(cues), [cues]);
  const readOverlayClockNow = useCallback(() => readOverlayClock(timed.frame.clock, timed.receivedAt, performance.now(), isLive), [timed, isLive]);
  // eslint-disable-next-line react-hooks/exhaustive-deps
  const posMs = useMemo(() => readOverlayClockNow().positionMs, [readOverlayClockNow, tick]);
  const rendered = useMemo(() => resolveOverlayCue(cues, index, posMs, timed.frame.translationMode, timed.frame.translatedCues), [cues, index, posMs, timed.frame.translationMode, timed.frame.translatedCues]);
  const renderedLookup = useMemo(() => index.query(posMs), [index, posMs]);
  const computeOverlayDelay = useCallback((nowPosMs: number, advancing: boolean) => nextCueBoundaryDelayMs(cues, nowPosMs, timed.frame.clock.rate, advancing), [cues, timed.frame.clock.rate]);

  useCueBoundaryScheduler({
    enabled: true, cues, index, activeIndices: renderedLookup.activeIndices, anchorIndex: renderedLookup.anchorIndex,
    rate: timed.frame.clock.rate, readClock: readOverlayClockNow, onBoundary: bumpTick, revision: `${posMs}|${tick}`, computeDelay: computeOverlayDelay,
  });

  useEffect(() => {
    if (!overlayState.locked) return;
    const report = () => {
      const r = unlockBtnRef.current?.getBoundingClientRect();
      if (r) void OverlayService.setCaptionOverlayInputRegion({ x: Math.max(0, Math.floor(r.left)), y: Math.max(0, Math.floor(r.top)), width: Math.max(1, Math.ceil(r.width)), height: Math.max(1, Math.ceil(r.height)) }).catch(() => {});
    };
    report();
    window.addEventListener("resize", report);
    return () => window.removeEventListener("resize", report);
  }, [overlayState.locked]);

  const fontSize = settings.captionOverlayFontSize ?? 28, opacity = (settings.captionOverlayOpacity ?? 90) / 100;
  const background = settings.captionOverlayBackground ?? "translucent", lineMode = settings.captionOverlayLines ?? "currentNext";
  const wordHighlight = Boolean(settings.subtitleWordHighlight);
  const fontStack = SUBTITLE_FONT_STACKS[normalizeSubtitleFontFamily(settings.subtitleFontFamily ?? "system")];

  useEffect(() => {
    const syncViewport = () => {
      const el = plateRef.current, width = el?.clientWidth || window.innerWidth || 768, height = el?.clientHeight || window.innerHeight || 112;
      setViewport((p) => (p.width === width && p.height === height ? p : { width, height }));
    };
    syncViewport();
    window.addEventListener("resize", syncViewport);
    const ro = typeof ResizeObserver !== "undefined" && plateRef.current ? new ResizeObserver(syncViewport) : null;
    if (ro && plateRef.current) ro.observe(plateRef.current);
    return () => { window.removeEventListener("resize", syncViewport); ro?.disconnect(); };
  }, []);

  const secondaryText = lineMode === "prevCurrent" ? rendered.secondaryPrevText : lineMode === "currentNext" ? rendered.secondaryNextText : "";
  const bilingual = Boolean(rendered.primarySubText);
  const basePlan = useMemo(() => computeOverlayFitPlan({ viewportWidth: viewport.width, viewportHeight: viewport.height, baseFontSize: fontSize, primaryText: rendered.primaryText, primarySubText: rendered.primarySubText, secondaryText }), [viewport.width, viewport.height, fontSize, rendered.primaryText, rendered.primarySubText, secondaryText]);
  const [fitOverride, setFitOverride] = useState<{ base: OverlayFitPlan; plan: OverlayFitPlan } | null>(null);
  const fitPlan = fitOverride?.base === basePlan ? fitOverride.plan : basePlan;

  useLayoutEffect(() => {
    const plate = plateRef.current, box = captionBoxRef.current;
    if (!plate || !box || !rendered.primaryText) return;
    const plateRect = plate.getBoundingClientRect();
    if (plateRect.height <= 0) return;
    const availH = Math.max(16, plateRect.height - fitPlan.padY * 2);
    const overflowed = box.scrollHeight > availH + 0.5 || Array.from(box.querySelectorAll("p")).some((p) => { const r = p.getBoundingClientRect(); return r.height > 0 && (r.top < plateRect.top - 0.5 || r.bottom > plateRect.bottom + 0.5); });
    const smaller = overflowed ? shrinkOverlayFitPlan(fitPlan, bilingual) : null;
    if (smaller) setFitOverride({ base: basePlan, plan: smaller });
  }, [basePlan, fitPlan, bilingual, rendered.primaryText]);

  const plateStyle = background === "solid"
    ? { backgroundColor: `rgba(15, 17, 21, ${Math.max(0.85, opacity)})` }
    : background === "translucent"
      ? { backgroundColor: `rgba(15, 17, 21, ${Math.min(0.78, opacity * 0.72)})` }
      : { backgroundColor: hovered && !overlayState.locked ? "rgba(15, 17, 21, 0.55)" : "transparent" };

  const st = timed.frame.status;
  const statusText = st === "loadingModel" ? m.podcastSubtitleLoadingModel()
    : st === "generating" ? `${m.podcastSubtitleGenerating()}${timed.frame.progressPct !== undefined ? ` · ${timed.frame.progressPct}%` : ""}`
    : st === "noSubtitles" ? m.podcastSubtitleMissing()
    : st === "waiting" ? m.podcastSubtitleWaitingSpeech()
    : !timed.frame.clock.playing && timed.frame.episodeId ? m.desktopCaptionsPaused() : "";

  const cmd = (name: string, arg = 0) => void OverlayService.captionOverlayCommand(name, arg).catch(() => {});
  const adjustFont = (delta: number) => void OverlayService.updateSettings({ captionOverlayFontSize: Math.max(16, Math.min(64, fontSize + delta)) }).catch(() => {});
  const adjustOpacity = (nextPct: number) => void OverlayService.updateSettings({ captionOverlayOpacity: Math.max(20, Math.min(100, nextPct)) }).catch(() => {});
  const btn = "rounded px-1.5 py-0.5 hover:bg-white/15";

  return (
    <div ref={plateRef} onMouseEnter={() => setHovered(true)} onMouseLeave={() => setHovered(false)} style={{ ...plateStyle, opacity, paddingTop: `${fitPlan.padY}px`, paddingBottom: `${fitPlan.padY}px` }} className={`relative flex h-full w-full flex-col justify-center overflow-hidden rounded-2xl px-4 text-white transition-colors ${overlayState.locked ? "" : "overlay-drag"}`}>
      {!overlayState.locked && hovered && (
        <div className="overlay-no-drag absolute inset-x-3 top-1.5 z-10 flex items-center justify-between gap-2 rounded-xl bg-black/75 px-2.5 py-1 text-[11px] backdrop-blur">
          <span className="min-w-0 truncate text-white/75">{timed.frame.title || m.desktopCaptions()}</span>
          <div className="flex shrink-0 items-center gap-1">
            <button type="button" onClick={() => cmd("previous")} className={btn} title={m.podcastSkipBack(15)}>−15s</button>
            <button type="button" onClick={() => cmd("toggle")} className={`${btn} font-medium`}>{timed.frame.clock.playing ? m.pause() : m.play()}</button>
            <button type="button" onClick={() => cmd("next")} className={btn} title={m.podcastSkipForward(15)}>+15s</button>
            {rendered.prevCueStartMs !== null && <button type="button" onClick={() => cmd("seek", rendered.prevCueStartMs!)} className={btn} title={m.desktopCaptionsPrevCue()}>‹</button>}
            {rendered.nextCueStartMs !== null && <button type="button" onClick={() => cmd("seek", rendered.nextCueStartMs!)} className={btn} title={m.desktopCaptionsNextCue()}>›</button>}
            <button type="button" onClick={() => adjustFont(-2)} className="rounded px-1 py-0.5 hover:bg-white/15">A−</button>
            <button type="button" onClick={() => adjustFont(2)} className="rounded px-1 py-0.5 hover:bg-white/15">A+</button>
            <input type="range" aria-label={m.desktopCaptionsOpacity()} min={20} max={100} value={settings.captionOverlayOpacity ?? 90} onChange={(e) => adjustOpacity(Number(e.target.value))} className="w-12 accent-sky-400" />
            <button type="button" onClick={() => cmd("lock")} title={m.desktopCaptionsLock()} className={btn}>🔒</button>
            <button type="button" onClick={() => cmd("openMain")} title={m.desktopCaptionsOpenMain()} className={btn}>⤢</button>
            <button type="button" onClick={() => cmd("close")} title={m.desktopCaptionsHide()} className={btn}>✕</button>
          </div>
        </div>
      )}
      {overlayState.locked && (
        <button ref={unlockBtnRef} type="button" onClick={() => cmd("unlock")} title={m.desktopCaptionsUnlock()} aria-label={m.desktopCaptionsUnlock()} className="overlay-no-drag absolute right-2 top-1.5 z-10 rounded-full bg-black/55 px-2 py-0.5 text-[10px] text-white/75 hover:bg-black/80 hover:text-white">🔓</button>
      )}
      <div ref={captionBoxRef} className="overlay-caption-stroke flex w-full min-w-0 flex-col items-center justify-center overflow-hidden text-center" style={{ fontFamily: fontStack, gap: `${fitPlan.gapPx}px` }}>
        {rendered.primaryText ? (
          <>
            {fitPlan.showSecondary && lineMode === "prevCurrent" && rendered.secondaryPrevText && (
              <p data-overlay-role="secondary" style={{ fontSize: `${fitPlan.secondaryFontPx}px`, lineHeight: fitPlan.lineHeight }} className="line-clamp-1 w-full overflow-hidden text-white/60">{rendered.secondaryPrevText}</p>
            )}
            <p ref={setPrimaryParaEl} data-overlay-role="primary" style={{ fontSize: `${fitPlan.primaryFontPx}px`, lineHeight: fitPlan.lineHeight }} className={`${fitPlan.primaryLines === 1 ? "line-clamp-1" : "line-clamp-2"} w-full overflow-hidden font-semibold ${rendered.isActive ? "text-white" : "text-white/80"}`}>
              {canHighlightCueWords({ enabled: wordHighlight, reducedMotion: false, activeCount: rendered.activeCue ? 1 : 0, showingOriginal: rendered.showingOriginal, cue: rendered.activeCue }) && rendered.activeCue ? (
                <TimedCaptionText cue={rendered.activeCue} enabled={wordHighlight} rate={timed.frame.clock.rate} readClock={readOverlayClockNow} clockRevision={`${timed.frame.publisherId}:${timed.frame.seq}:${tick}`} variant="overlay" containerEl={primaryParaEl} layoutKey={`${fitPlan.primaryFontPx}:${fitPlan.primaryLines}:${viewport.width}:${viewport.height}`} />
              ) : rendered.primaryText}
            </p>
            {rendered.primarySubText && (
              <p data-overlay-role="translation" style={{ fontSize: `${fitPlan.subFontPx}px`, lineHeight: fitPlan.lineHeight }} className={`${fitPlan.subLines === 1 ? "line-clamp-1" : "line-clamp-2"} w-full overflow-hidden text-white/90`}>{rendered.primarySubText}</p>
            )}
            {fitPlan.showSecondary && lineMode === "currentNext" && rendered.secondaryNextText && (
              <p data-overlay-role="secondary" style={{ fontSize: `${fitPlan.secondaryFontPx}px`, lineHeight: fitPlan.lineHeight }} className="line-clamp-1 w-full overflow-hidden text-white/60">{rendered.secondaryNextText}</p>
            )}
          </>
        ) : statusText ? <p className="text-sm font-medium text-white/75">{statusText}</p> : null}
      </div>
    </div>
  );
}

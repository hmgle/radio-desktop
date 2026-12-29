import { useEffect, useRef, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { errorText } from "../i18n";
import { messages as m } from "../locales";
import { Service } from "../mygo";
import { useSettings } from "../settings";
import { useRadio } from "../store";
import { usePodcast } from "../stores/podcast";
import { clampSubtitleFontSize, normalizeSubtitleFontFamily, SUBTITLE_FONT_SIZE_MAX, SUBTITLE_FONT_SIZE_MIN, subtitleTextStyle } from "../utils/subtitles";
import { formatBytes } from "./podcast/format";
import { SettingInputForm, SettingsGroup, SettingsRow, SettingsSelectRow, settingsControl } from "./SettingsPage";
import { CLS } from "./shared";

const modelDescription = (id: string) =>
  id === "sensevoice-small-int8" ? m.subtitleModelDefault() : id === "qwen3-asr-0.6b-int8" ? m.subtitleModelQwen3() : id;

function diagnosticDetail(raw?: string): string {
  const trimmed = raw?.trim() ?? "";
  if (!trimmed) return "";
  const match = /^radio:\w+:\s*([\s\S]+)$/.exec(trimmed);
  return match?.[1] ? match[1].trim() : errorText(trimmed);
}

function StatusBadge({ ok, neutral, label, title }: { ok: boolean; neutral?: boolean; label: string; title?: string }) {
  const tone = ok ? "bg-emerald-500/15 text-emerald-700 dark:text-emerald-400" : neutral ? "bg-neutral-200/80 text-neutral-600 dark:bg-neutral-700/80 dark:text-neutral-300" : "bg-amber-500/15 text-amber-700 dark:text-amber-400";
  return (
    <span title={title || undefined} className={`inline-flex shrink-0 items-center gap-1 rounded-full px-2 py-0.5 text-[11px] font-medium ${tone}`}>
      <span aria-hidden="true">{ok ? "✓" : neutral ? "·" : "!"}</span>{label}
    </span>
  );
}

function ModelPackCard({
  id, sizeLabel, description, license, licenseUrl, present, active, verified, verifying, installing, installDisabled, actionBusy,
  useDisabled, onUse, onInstall, onCancel, onVerify, onRemove, progressLabel, progressPct,
}: {
  id: string; sizeLabel: string; description: string; license: string; licenseUrl?: string; present: boolean; active?: boolean;
  verified: boolean; verifying: boolean; installing: boolean; installDisabled: boolean; actionBusy: boolean; useDisabled?: boolean;
  onUse?: () => void; onInstall: () => void; onCancel: () => void; onVerify: () => void; onRemove: () => void;
  progressLabel?: string; progressPct?: number | null;
}) {
  return (
    <div className={`rounded-xl border px-3 py-2.5 text-xs ${active ? "border-[var(--accent)]/60 bg-[var(--accent)]/5" : "border-neutral-200 dark:border-neutral-800"}`}>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="min-w-44 flex-1">
          <div className="flex flex-wrap items-center gap-2">
            <span className="font-mono text-xs font-semibold">{id}</span>
            <span className="tabular-nums text-neutral-500">{sizeLabel}</span>
            {active && <span className="rounded-full bg-[var(--accent)]/15 px-2 py-0.5 text-[10px] font-medium text-[var(--accent)]">{m.subtitleModelActive()}</span>}
            <StatusBadge ok={present} label={present ? m.subtitleModelInstalled() : m.subtitleModelNotInstalled()} />
          </div>
          <p className="mt-1 text-neutral-500 dark:text-neutral-400">{description}</p>
          <div className="mt-1 flex items-center gap-2 text-[11px] text-neutral-400">
            <span>{m.subtitleLicense()}: {license}</span>
            {licenseUrl && <button type="button" onClick={() => void Service.openHomepage(licenseUrl).catch(() => {})} className="text-[var(--accent)] hover:underline">↗</button>}
            {present && verified && <span className="text-emerald-600 dark:text-emerald-400">{m.subtitleModelVerified()}</span>}
          </div>
        </div>
        <div className="flex shrink-0 flex-wrap items-center gap-1.5">
          {onUse && !active && <button type="button" disabled={useDisabled} onClick={onUse} className={CLS.btnSecondary}>{m.subtitleModelUse()}</button>}
          {installing ? (
            <button type="button" onClick={onCancel} className={CLS.btnSecondary}>{m.cancel()}</button>
          ) : !present ? (
            <button type="button" disabled={installDisabled} onClick={onInstall} className="rounded-lg bg-[var(--accent)] px-2.5 py-1 text-xs font-medium text-white disabled:opacity-40">{m.subtitleModelInstall()}</button>
          ) : (
            <>
              <button type="button" disabled={actionBusy || verifying} onClick={onVerify} className={CLS.btnSecondary}>{m.subtitleModelVerify()}</button>
              <button type="button" disabled={actionBusy} onClick={onRemove} className="rounded-lg border border-neutral-300 px-2.5 py-1 text-xs text-red-600 hover:bg-red-50 disabled:opacity-40 dark:border-neutral-700 dark:text-red-400 dark:hover:bg-red-950/40">{m.subtitleModelRemove()}</button>
            </>
          )}
        </div>
      </div>
      {installing && progressLabel && (
        <div className="mt-2">
          <div className="flex items-center justify-between text-[11px] text-neutral-500">
            <span>{progressLabel}</span>
            {progressPct != null && <span className="tabular-nums">{progressPct}%</span>}
          </div>
          {progressPct != null && (
            <div className="mt-1 h-1.5 w-full overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-700">
              <div className="h-full rounded-full bg-[var(--accent)] transition-all" style={{ width: `${progressPct}%` }} />
            </div>
          )}
        </div>
      )}
    </div>
  );
}

export function SubtitleSettings() {
  const value = useSettings(
    useShallow((s) => ({
      subtitleModel: s.value.subtitleModel, subtitleFfmpegPath: s.value.subtitleFfmpegPath, translationModelMirror: s.value.translationModelMirror,
      liveSubtitleModel: s.value.liveSubtitleModel, subtitleFontSize: s.value.subtitleFontSize, subtitleFontFamily: s.value.subtitleFontFamily,
      subtitleWordHighlight: s.value.subtitleWordHighlight, subtitleLanguage: s.value.subtitleLanguage, subtitleThreads: s.value.subtitleThreads,
      subtitleMaxSegmentSecs: s.value.subtitleMaxSegmentSecs, subtitleVADProfile: s.value.subtitleVADProfile, subtitleModelMirror: s.value.subtitleModelMirror,
      captionOverlayOpacity: s.value.captionOverlayOpacity, captionOverlayBackground: s.value.captionOverlayBackground,
      captionOverlayFontSize: s.value.captionOverlayFontSize, captionOverlayLines: s.value.captionOverlayLines,
      captionOverlayEnabled: s.value.captionOverlayEnabled, captionOverlayLocked: s.value.captionOverlayLocked, zenKeepAwake: s.value.zenKeepAwake,
      captionOverlayToggleShortcut: s.value.captionOverlayToggleShortcut, captionOverlayLockShortcut: s.value.captionOverlayLockShortcut,
      subtitleTranslationMode: s.value.subtitleTranslationMode, subtitleTranslationDirection: s.value.subtitleTranslationDirection,
      liveSubtitleEnabled: s.value.liveSubtitleEnabled, liveSubtitleDelaySecs: s.value.liveSubtitleDelaySecs, liveSubtitlePauseBufferSecs: s.value.liveSubtitlePauseBufferSecs,
    })),
  );
  const update = (patch: Parameters<ReturnType<typeof useSettings.getState>["update"]>[0]) => useSettings.getState().update(patch);
  const { doctor, doctorLoading, models, task, subtitleJob, translateDoctor, translateDoctorLoading, translateModels, translateTask } = usePodcast(
    useShallow((s) => ({
      doctor: s.speechDoctor, doctorLoading: s.speechDoctorLoading, models: s.speechModels, task: s.speechTask, subtitleJob: s.subtitleJob,
      translateDoctor: s.translateDoctor, translateDoctorLoading: s.translateDoctorLoading, translateModels: s.translateModels, translateTask: s.translateTask,
    })),
  );

  const [verifiedId, setVerifiedId] = useState(""), [verifyingId, setVerifyingId] = useState("");
  const [verifiedTrId, setVerifiedTrId] = useState(""), [verifyingTrId, setVerifyingTrId] = useState("");
  const advancedRef = useRef<HTMLDetailsElement>(null), ffmpegInputRef = useRef<HTMLInputElement>(null);

  useEffect(() => { void usePodcast.getState().refreshSpeechStatus(); }, [value.subtitleModel, value.subtitleFfmpegPath]);
  useEffect(() => { void usePodcast.getState().refreshTranslateStatus(); }, [value.translationModelMirror]);

  const taskRunning = Boolean(task?.running);
  useEffect(() => { if (taskRunning || !models.some((it) => it.id === verifiedId && it.present)) setVerifiedId(""); }, [models, taskRunning, verifiedId]);

  const transcribing = subtitleJob?.status === "loading" || subtitleJob?.status === "generating";
  const busy = taskRunning || transcribing;
  const platformSupported = doctor ? doctor.platformSupported : true;
  const isQwen3 = value.subtitleModel === "qwen3-asr-0.6b-int8";
  const vadProfileActive = value.subtitleModel === "sensevoice-small-int8" || (value.liveSubtitleModel || value.subtitleModel) === "sensevoice-small-int8";
  const selectedModel = models.find((it) => it.id === value.subtitleModel);
  const ffmpegCheckFailed = Boolean(doctor && doctor.platformSupported && !doctor.ffmpegOk);
  const ffmpegErrorDetail = doctor && !doctor.ffmpegOk ? diagnosticDetail(doctor.ffmpegDetail) : "";
  const runtimeBusy = Boolean(doctor && !doctor.runtimeOk && /^radio:subtitleBusy\b/.test(doctor.runtimeDetail ?? ""));
  const runtimeUnchecked = Boolean(doctor && !doctor.runtimeOk && (doctor.runtimeUnchecked || runtimeBusy));
  const runtimeInlineDetail = runtimeUnchecked ? diagnosticDetail(doctor?.runtimeDetail) : "";
  const needsPrepare = Boolean(doctor && doctor.platformSupported && !runtimeUnchecked && (!doctor.runtimeOk || !doctor.modelOk));
  const showPrepareButton = Boolean(needsPrepare && !doctor?.modelOk);
  const showSeparateRuntimeNotice = Boolean(doctor && doctor.platformSupported && !doctor.runtimeOk && !runtimeUnchecked && !taskRunning && doctor.modelOk);
  const runtimeSizeLabel = doctor?.runtimeBytes ? formatBytes(doctor.runtimeBytes) : "~10 MB";
  const prepareBytes = showPrepareButton && selectedModel ? (doctor && !doctor.runtimeOk ? doctor.runtimeBytes || 0 : 0) + selectedModel.bytes : 0;
  const prepareSizeLabel = prepareBytes > 0 ? formatBytes(prepareBytes) : "";
  const prepareTargetHint = showPrepareButton && prepareSizeLabel ? m.subtitlePrepareTargetHint(value.subtitleModel, prepareSizeLabel) : "";
  const runtimeReady = Boolean(doctor?.runtimeOk);
  const progressPct = taskRunning && task?.totalBytes && task.totalBytes > 0 ? Math.min(100, Math.round(((task.doneBytes ?? 0) / task.totalBytes) * 100)) : null;

  const taskStageLabel = !task ? ""
    : task.stage === "extracting" ? m.subtitleExtractingRuntime()
    : task.stage === "verify" || task.stage === "verifying" ? m.subtitleVerifying()
    : task.file ? m.subtitleDownloadingFile(task.file)
    : task.kind === "prepare" ? m.subtitlePreparing()
    : task.kind === "setup" ? m.subtitleSettingUp()
    : task.kind === "model-install" ? m.loading() : "";

  const retryFailedTask = () => {
    if (!task) return;
    const p = usePodcast.getState();
    if (task.kind === "prepare") void p.prepareSpeech(task.modelId || value.subtitleModel);
    else if (task.kind === "setup") void p.setupSpeechRuntime();
    else if (task.kind === "model-install") void p.installSpeechModel(task.modelId || value.subtitleModel);
  };

  const clampedFont = clampSubtitleFontSize(value.subtitleFontSize);
  const accentBtn = "rounded-lg bg-[var(--accent)] px-3 py-2 text-sm font-medium text-white disabled:opacity-40";

  return (
    <div id="subtitle-settings">
      <SettingsGroup title={m.subtitleGroup()}>
        <div className="px-4 py-3">
          <div className="space-y-2.5">
            <div>
              <div className="text-sm font-medium">{m.subtitleEnvTitle()}</div>
              <p className="mt-1 text-xs leading-relaxed text-neutral-500 dark:text-neutral-400">{m.subtitleEnvHint()}</p>
            </div>
            <div className="flex flex-wrap items-center gap-2">
              {taskRunning && (task?.kind === "setup" || task?.kind === "prepare") ? (
                <button type="button" onClick={() => usePodcast.getState().cancelSpeechTask()} className={settingsControl}>{m.cancel()}</button>
              ) : (
                <>
                  {showPrepareButton && (
                    <button type="button" disabled={busy || runtimeBusy || !platformSupported} title={prepareTargetHint || value.subtitleModel} onClick={() => void usePodcast.getState().prepareSpeech(value.subtitleModel)} className={accentBtn}>
                      {prepareSizeLabel ? m.subtitlePrepareAllWithSize(prepareSizeLabel) : m.subtitlePrepareAll()}
                    </button>
                  )}
                  <button type="button" disabled={busy || runtimeBusy || !platformSupported || runtimeReady} onClick={() => !runtimeReady && void usePodcast.getState().setupSpeechRuntime()} className={runtimeReady || showPrepareButton ? settingsControl : accentBtn}>
                    {runtimeReady ? m.subtitleReady() : m.subtitleSetupRuntime()}
                  </button>
                </>
              )}
              <button type="button" disabled={doctorLoading} onClick={() => void usePodcast.getState().refreshSpeechStatus()} className={settingsControl}>{m.subtitleRecheck()}</button>
            </div>
          </div>

          {doctor && (
            <div className="mt-3 grid grid-cols-1 gap-x-4 gap-y-2.5 rounded-lg bg-neutral-100/80 p-3 text-xs sm:grid-cols-2 dark:bg-neutral-800/60">
              <div className="flex min-w-0 items-center justify-between gap-2">
                <span className="truncate text-neutral-500 dark:text-neutral-400">{m.subtitlePlatformStatus()}</span>
                <StatusBadge ok={doctor.platformSupported} label={doctor.platform} />
              </div>
              <div className="min-w-0">
                <div className="flex min-w-0 items-center justify-between gap-2">
                  <span className="truncate text-neutral-500 dark:text-neutral-400">sherpa-onnx 2.0.1{!doctor.runtimeOk && doctor.runtimeBytes ? ` (${runtimeSizeLabel})` : ""}</span>
                  <StatusBadge ok={doctor.runtimeOk} label={doctor.runtimeOk ? m.subtitleReady() : runtimeBusy ? m.subtitleRuntimeBusy() : runtimeUnchecked ? m.subtitleRuntimeUnchecked() : m.subtitleNotReady()} title={doctor.runtimeOk ? doctor.runtimeDetail : diagnosticDetail(doctor.runtimeDetail)} />
                </div>
                {runtimeInlineDetail && <p className="mt-1 break-all text-[11px] leading-snug text-neutral-600 dark:text-neutral-300">{runtimeInlineDetail}</p>}
              </div>
              <div className="flex min-w-0 items-center justify-between gap-2">
                <span className="truncate text-neutral-500 dark:text-neutral-400">{m.subtitleAudioDecoder()}</span>
                <StatusBadge ok label={m.subtitleBuiltinDecoderReady()} title="MP3 / M4A / WAV / OGG / FLAC" />
              </div>
              <div className="min-w-0">
                <div className="flex min-w-0 items-center justify-between gap-2">
                  <span className="truncate text-neutral-500 dark:text-neutral-400">FFmpeg</span>
                  <StatusBadge ok={doctor.ffmpegOk} neutral={!doctor.ffmpegOk} label={doctor.ffmpegOk ? m.subtitleFfmpegOptionalReady() : m.subtitleFfmpegOptionalMissing()} title={doctor.ffmpegOk ? doctor.ffmpegDetail : ffmpegErrorDetail} />
                </div>
                {ffmpegErrorDetail && <p className="mt-1 break-all font-mono text-[11px] leading-snug text-neutral-600 dark:text-neutral-400">{ffmpegErrorDetail}</p>}
              </div>
              {!doctor.platformSupported && <p className="col-span-full text-amber-700 dark:text-amber-400">{m.subtitlePlatformUnsupported()}</p>}
              {ffmpegCheckFailed && (
                <div className="col-span-full flex flex-wrap items-center justify-between gap-2 border-t border-neutral-200/80 pt-2 text-neutral-700 dark:border-neutral-700/80 dark:text-neutral-300">
                  <p className="min-w-44 flex-1 leading-relaxed">{m.subtitleMissingToolsHint()}</p>
                  <button type="button" onClick={() => { if (advancedRef.current) { advancedRef.current.open = true; advancedRef.current.scrollIntoView?.({ behavior: "smooth", block: "nearest" }); } ffmpegInputRef.current?.focus(); }} className="shrink-0 rounded-md border border-neutral-300 px-2.5 py-1 text-xs font-medium text-neutral-700 hover:bg-neutral-200/70 dark:border-neutral-600 dark:text-neutral-200 dark:hover:bg-neutral-700">{m.subtitleConfigurePaths()}</button>
                </div>
              )}
              {showSeparateRuntimeNotice && <p className="col-span-full border-t border-neutral-200/80 pt-2 leading-relaxed text-neutral-700 dark:border-neutral-700/80 dark:text-neutral-300">{m.subtitleRuntimeSeparateHint(runtimeSizeLabel)}</p>}
              {!taskRunning && prepareTargetHint && <p className="col-span-full border-t border-neutral-200/80 pt-2 leading-relaxed text-neutral-700 dark:border-neutral-700/80 dark:text-neutral-300">{prepareTargetHint}</p>}
            </div>
          )}

          {taskRunning && (
            <div className="mt-3 rounded-lg border border-neutral-200 bg-neutral-50 p-3 text-xs dark:border-neutral-700 dark:bg-neutral-800/50">
              <div className="flex items-center justify-between gap-2">
                <span className="font-medium">{taskStageLabel}</span>
                <div className="flex items-center gap-2">
                  {task?.totalBytes ? <span className="tabular-nums text-neutral-500">{formatBytes(task.doneBytes)} / {formatBytes(task.totalBytes)}{progressPct !== null ? ` (${progressPct}%)` : ""}</span> : null}
                  <button type="button" onClick={() => usePodcast.getState().cancelSpeechTask()} className="rounded border border-neutral-300 px-2 py-0.5 text-[11px] hover:bg-neutral-200 dark:border-neutral-600 dark:hover:bg-neutral-700">{m.cancel()}</button>
                </div>
              </div>
              {progressPct !== null && <div className="mt-2 h-1.5 w-full overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-700"><div className="h-full rounded-full bg-[var(--accent)] transition-all" style={{ width: `${progressPct}%` }} /></div>}
            </div>
          )}

          {!taskRunning && task?.stage === "failed" && task.error && (
            <div role="alert" className="mt-2 flex flex-wrap items-center justify-between gap-2 text-xs text-red-600 dark:text-red-400">
              <span className="min-w-44 flex-1">{errorText(task.error)}</span>
              {task.kind && <button type="button" disabled={busy || !platformSupported} onClick={retryFailedTask} className="shrink-0 rounded-md border border-red-400/50 px-2.5 py-0.5 text-xs font-medium text-red-700 hover:bg-red-50 disabled:opacity-40 dark:border-red-500/40 dark:text-red-300 dark:hover:bg-red-950/40">{m.subtitleRetry()}</button>}
            </div>
          )}
        </div>

        <div className="px-4 py-3">
          <div className="text-sm font-medium">{m.subtitleModelsTitle()}</div>
          <p className="mt-1 text-xs leading-relaxed text-neutral-500 dark:text-neutral-400">{m.subtitleModelsHint()}</p>
          <div className="mt-3 space-y-2">
            {models.map((model) => (
              <ModelPackCard
                key={model.id} id={model.id} sizeLabel={formatBytes(model.bytes)} description={modelDescription(model.id)}
                license={model.license} licenseUrl={model.licenseUrl} present={model.present} active={value.subtitleModel === model.id}
                verified={verifiedId === model.id} verifying={verifyingId === model.id}
                installing={taskRunning && (task?.kind === "model-install" || task?.kind === "prepare") && task.modelId === model.id}
                installDisabled={busy || !platformSupported} actionBusy={busy} useDisabled={transcribing}
                onUse={() => void update({ subtitleModel: model.id })}
                onInstall={() => void usePodcast.getState().installSpeechModel(model.id)}
                onCancel={() => usePodcast.getState().cancelSpeechTask()}
                onVerify={async () => { setVerifyingId(model.id); setVerifiedId(""); const ok = await usePodcast.getState().verifySpeechModel(model.id); setVerifyingId(""); if (ok) setVerifiedId(model.id); }}
                onRemove={() => { setVerifiedId(""); void usePodcast.getState().removeSpeechModel(model.id); }}
              />
            ))}
          </div>
        </div>

        <SettingsRow label={m.subtitleFontSize()} hint={m.subtitleFontSizeHint()}>
          <div className="flex items-center gap-2">
            <button type="button" aria-label={m.subtitleFontSizeDecrease()} disabled={clampedFont <= SUBTITLE_FONT_SIZE_MIN} onClick={() => void update({ subtitleFontSize: Math.max(SUBTITLE_FONT_SIZE_MIN, clampedFont - 1) })} className={`${settingsControl} px-2 py-1 text-xs`}>A-</button>
            <input type="range" aria-label={m.subtitleFontSize()} min={SUBTITLE_FONT_SIZE_MIN} max={SUBTITLE_FONT_SIZE_MAX} step={1} value={clampedFont} onChange={(e) => void update({ subtitleFontSize: Number(e.target.value) })} className="h-1.5 w-24 cursor-pointer accent-[var(--accent)]" />
            <button type="button" aria-label={m.subtitleFontSizeIncrease()} disabled={clampedFont >= SUBTITLE_FONT_SIZE_MAX} onClick={() => void update({ subtitleFontSize: Math.min(SUBTITLE_FONT_SIZE_MAX, clampedFont + 1) })} className={`${settingsControl} px-2 py-1 text-xs`}>A+</button>
            <span className="w-10 text-right text-xs font-medium tabular-nums text-neutral-600 dark:text-neutral-300">{clampedFont}px</span>
          </div>
        </SettingsRow>

        <SettingsSelectRow label={m.subtitleFontFamily()} hint={m.subtitleFontFamilyHint()} value={normalizeSubtitleFontFamily(value.subtitleFontFamily)} onChange={(v) => void update({ subtitleFontFamily: v })} options={[{ value: "system", label: m.subtitleFontSystem() }, { value: "serif", label: m.subtitleFontSerif() }, { value: "mono", label: m.subtitleFontMono() }]} />

        <div className="px-4 py-3">
          <div className="text-[11px] font-medium text-neutral-500 dark:text-neutral-400">{m.subtitleFontPreviewLabel()}</div>
          <div className="mt-1.5 rounded-lg border border-neutral-200 bg-neutral-100/80 px-3 py-2.5 text-center dark:border-neutral-800 dark:bg-neutral-950/70">
            <p data-testid="subtitle-style-preview" style={subtitleTextStyle(value.subtitleFontSize, value.subtitleFontFamily, "bar")} className="font-medium leading-snug text-neutral-900 dark:text-neutral-100">{m.subtitleFontPreviewSample()}</p>
          </div>
        </div>

        <SettingsRow label={m.subtitleWordHighlight()} hint={m.subtitleWordHighlightHint()}>
          <input type="checkbox" aria-label={m.subtitleWordHighlight()} checked={Boolean(value.subtitleWordHighlight)} onChange={(e) => void update({ subtitleWordHighlight: e.target.checked })} className="h-4 w-4 cursor-pointer accent-[var(--accent)]" />
        </SettingsRow>

        <SettingsSelectRow label={m.subtitleLanguage()} hint={m.subtitleLanguageHint()} disabled={isQwen3} value={isQwen3 ? "auto" : value.subtitleLanguage} onChange={(v) => void update({ subtitleLanguage: v })} options={[{ value: "auto", label: m.subtitleLangAuto() }, { value: "zh", label: m.subtitleLangZh() }, { value: "yue", label: m.subtitleLangYue() }, { value: "en", label: m.subtitleLangEn() }, { value: "ja", label: m.subtitleLangJa() }, { value: "ko", label: m.subtitleLangKo() }]} />

        <SettingsRow label={m.subtitleThreads()} hint={m.subtitleThreadsHint()}>
          <SettingInputForm name="subtitleThreads" type="number" required min={0} max={32} step={1} ariaLabel={m.subtitleThreads()} defaultValue={value.subtitleThreads} onSubmitValue={(v) => update({ subtitleThreads: Number(v) })} />
        </SettingsRow>

        <SettingsRow label={m.subtitleMaxSegmentSecs()} hint={m.subtitleMaxSegmentSecsHint()}>
          <SettingInputForm name="subtitleMaxSegmentSecs" type="number" required min={2} max={8} step={1} ariaLabel={m.subtitleMaxSegmentSecs()} defaultValue={value.subtitleMaxSegmentSecs} onSubmitValue={(v) => update({ subtitleMaxSegmentSecs: Number(v) })} />
        </SettingsRow>

        <SettingsSelectRow label={m.subtitleVADProfile()} hint={m.subtitleVADProfileHint()} disabled={!vadProfileActive} value={vadProfileActive ? value.subtitleVADProfile : "standard"} onChange={(v) => void update({ subtitleVADProfile: v })} options={[{ value: "high-recall", label: m.subtitleVADProfileHighRecall() }, { value: "standard", label: m.subtitleVADProfileStandard() }]} />

        <details ref={advancedRef} className="px-4 py-3 text-sm">
          <summary className="cursor-pointer select-none font-medium text-neutral-600 dark:text-neutral-300">{m.subtitleAdvanced()}</summary>
          <div className="mt-3 space-y-4">
            <div>
              <div className="text-xs font-medium">{m.subtitleModelMirror()}</div>
              <p className={`mt-0.5 ${CLS.muted}`}>{m.subtitleModelMirrorHint()}</p>
              <SettingInputForm name="subtitleModelMirror" type="url" placeholder="https://mirror.example.com/radio-models/" ariaLabel={m.subtitleModelMirror()} defaultValue={value.subtitleModelMirror} formClassName="mt-2 flex gap-2" inputClassName="min-w-0 flex-1" onSubmitValue={(v) => update({ subtitleModelMirror: v.trim() })} />
            </div>
            <div className="space-y-2">
              <p className="text-xs leading-relaxed text-neutral-500 dark:text-neutral-400">{m.subtitleToolPathsHint()}</p>
              <div className="text-xs font-medium">{m.subtitleFfmpegPath()}</div>
              <SettingInputForm name="subtitleFfmpegPath" ariaLabel={m.subtitleFfmpegPath()} defaultValue={value.subtitleFfmpegPath} formClassName="flex gap-2" inputClassName="min-w-0 flex-1" inputRef={ffmpegInputRef} onSubmitValue={(v) => update({ subtitleFfmpegPath: v.trim() || "ffmpeg" })} />
              {doctor?.ffmpegOk && doctor.ffmpegDetail && <p className="break-all font-mono text-[11px] text-neutral-500 dark:text-neutral-400">{m.subtitleDetectedTool(doctor.ffmpegDetail)}</p>}
            </div>
          </div>
        </details>

        <div className="space-y-3 px-4 py-3">
          <div>
            <div className="text-sm font-medium">{m.desktopCaptionsSettingsTitle()}</div>
            <p className="mt-0.5 text-xs leading-relaxed text-neutral-500 dark:text-neutral-400">{m.desktopCaptionsSettingsHint()}</p>
          </div>
          <div className="flex flex-col items-center justify-center rounded-xl px-4 py-3 text-center text-white" style={{ opacity: (value.captionOverlayOpacity ?? 90) / 100, backgroundColor: value.captionOverlayBackground === "solid" ? "rgb(15, 17, 21)" : value.captionOverlayBackground === "none" ? "rgba(15, 17, 21, 0.25)" : "rgba(15, 17, 21, 0.72)" }}>
            <p style={{ fontSize: `${Math.min(36, value.captionOverlayFontSize ?? 28)}px` }} className="line-clamp-1 font-semibold leading-snug">{m.desktopCaptions()}</p>
            {value.captionOverlayLines !== "current" && <p className="mt-0.5 line-clamp-1 text-xs text-white/65">{m.zenMode()}</p>}
          </div>
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            {([[m.desktopCaptionsShow(), Boolean(value.captionOverlayEnabled), "captionOverlayEnabled"], [m.desktopCaptionsLock(), Boolean(value.captionOverlayLocked), "captionOverlayLocked"]] as const).map(([label, checked, key]) => (
              <label key={key} className="flex items-center justify-between gap-2 text-xs">
                <span>{label}</span>
                <input type="checkbox" checked={checked} onChange={(e) => void update({ [key]: e.target.checked })} className="h-4 w-4 accent-[var(--accent)]" />
              </label>
            ))}
            <label className="flex items-center justify-between gap-2 text-xs">
              <span>{m.desktopCaptionsFontSize()} ({value.captionOverlayFontSize ?? 28}px)</span>
              <input type="range" min={16} max={64} value={value.captionOverlayFontSize ?? 28} onChange={(e) => void update({ captionOverlayFontSize: Number(e.target.value) })} className="w-28 accent-[var(--accent)]" />
            </label>
            <label className="flex items-center justify-between gap-2 text-xs">
              <span>{m.desktopCaptionsOpacity()} ({value.captionOverlayOpacity ?? 90}%)</span>
              <input type="range" min={20} max={100} value={value.captionOverlayOpacity ?? 90} onChange={(e) => void update({ captionOverlayOpacity: Number(e.target.value) })} className="w-28 accent-[var(--accent)]" />
            </label>
            <label className="flex items-center justify-between gap-2 text-xs">
              <span>{m.desktopCaptionsBackground()}</span>
              <select value={value.captionOverlayBackground ?? "translucent"} onChange={(e) => void update({ captionOverlayBackground: e.target.value })} className={settingsControl}>
                <option value="none">{m.desktopCaptionsBackgroundNone()}</option>
                <option value="translucent">{m.desktopCaptionsBackgroundTranslucent()}</option>
                <option value="solid">{m.desktopCaptionsBackgroundSolid()}</option>
              </select>
            </label>
            <label className="flex items-center justify-between gap-2 text-xs">
              <span>{m.desktopCaptionsLines()}</span>
              <select value={value.captionOverlayLines ?? "currentNext"} onChange={(e) => void update({ captionOverlayLines: e.target.value })} className={settingsControl}>
                <option value="current">{m.desktopCaptionsLinesCurrent()}</option>
                <option value="currentNext">{m.desktopCaptionsLinesCurrentNext()}</option>
                <option value="prevCurrent">{m.desktopCaptionsLinesPrevCurrent()}</option>
              </select>
            </label>
            <label className="flex items-center justify-between gap-2 text-xs">
              <span>{m.zenKeepAwake()}</span>
              <input type="checkbox" checked={Boolean(value.zenKeepAwake)} onChange={(e) => void update({ zenKeepAwake: e.target.checked })} className="h-4 w-4 accent-[var(--accent)]" />
            </label>
          </div>
          <form className="grid grid-cols-1 gap-2 sm:grid-cols-2" onSubmit={(e) => {
            e.preventDefault();
            const els = e.currentTarget.elements;
            void update({ captionOverlayToggleShortcut: (els.namedItem("overlayToggleShortcut") as HTMLInputElement).value.trim(), captionOverlayLockShortcut: (els.namedItem("overlayLockShortcut") as HTMLInputElement).value.trim() });
          }}>
            <label className="block text-xs">
              <span className="font-medium">{m.desktopCaptionsToggleShortcut()}</span>
              <input key={`ot-${value.captionOverlayToggleShortcut}`} name="overlayToggleShortcut" type="text" defaultValue={value.captionOverlayToggleShortcut} placeholder={m.desktopCaptionsShortcutPlaceholder()} className={`${settingsControl} mt-1 w-full`} />
            </label>
            <label className="block text-xs">
              <span className="font-medium">{m.desktopCaptionsLockShortcut()}</span>
              <div className="mt-1 flex gap-2">
                <input key={`ol-${value.captionOverlayLockShortcut}`} name="overlayLockShortcut" type="text" defaultValue={value.captionOverlayLockShortcut} placeholder={m.desktopCaptionsShortcutPlaceholder()} className={`${settingsControl} min-w-0 flex-1`} />
                <button type="submit" className={settingsControl}>{m.apply()}</button>
              </div>
            </label>
          </form>
        </div>

        <div id="translation-settings" className="space-y-3 px-4 py-3">
          <div className="flex flex-wrap items-start justify-between gap-2">
            <div>
              <div className="text-sm font-medium">{m.translationSectionTitle()}</div>
              <p className="mt-0.5 text-xs leading-relaxed text-neutral-500 dark:text-neutral-400">{m.translationSectionHint()}</p>
            </div>
            <button type="button" disabled={translateDoctorLoading} onClick={() => void usePodcast.getState().refreshTranslateStatus()} className={settingsControl}>{m.refresh()}</button>
          </div>
          {translateDoctor && (
            <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg bg-neutral-100/80 px-3 py-2 text-xs dark:bg-neutral-800/60">
              <span className="text-neutral-500 dark:text-neutral-400">{m.translationWorkerStatus()}</span>
              <StatusBadge ok={translateDoctor.workerOk} label={translateDoctor.workerOk ? `${m.subtitleReady()} (${translateDoctor.workerBackend || "scalar"})` : m.translationStatusMissingWorker()} title={translateDoctor.workerDetail} />
            </div>
          )}
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <label className="flex items-center justify-between gap-2 text-xs">
              <span>{m.translationMode()}</span>
              <select aria-label={m.translationMode()} value={value.subtitleTranslationMode || "off"} onChange={(e) => void update({ subtitleTranslationMode: e.target.value })} className={settingsControl}>
                <option value="off">{m.translationModeOff()}</option>
                <option value="bilingual">{m.translationModeBilingual()}</option>
                <option value="translated">{m.translationModeTranslated()}</option>
              </select>
            </label>
            <label className="flex items-center justify-between gap-2 text-xs">
              <span>{m.translationDirection()}</span>
              <select aria-label={m.translationDirection()} value={value.subtitleTranslationDirection || "auto"} onChange={(e) => void update({ subtitleTranslationDirection: e.target.value })} className={settingsControl}>
                <option value="auto">{m.translationDirAuto()}</option>
                <option value="en-zh">{m.translationDirEnZh()}</option>
                <option value="zh-en">{m.translationDirZhEn()}</option>
              </select>
            </label>
          </div>
          <div>
            <div className="text-xs font-medium">{m.translationModelsTitle()}</div>
            <p className={`mt-0.5 ${CLS.muted}`}>{m.translationModelsHint()}</p>
            <div className="mt-2 space-y-2">
              {translateModels.map((pack) => {
                const trBusy = Boolean(translateTask?.running), installing = trBusy && translateTask?.packId === pack.id;
                const trPct = installing && translateTask?.totalBytes ? Math.min(100, Math.round(((translateTask.doneBytes ?? 0) / translateTask.totalBytes) * 100)) : null;
                return (
                  <ModelPackCard
                    key={pack.id} id={pack.id} sizeLabel={`${formatBytes(pack.downloadBytes)} → ${formatBytes(pack.installedBytes)}`}
                    description={pack.id === "en-zh" ? m.translationPackEnZh() : pack.id === "zh-en" ? m.translationPackZhEn() : pack.id}
                    license={pack.license} licenseUrl={pack.licenseUrl} present={pack.present}
                    verified={verifiedTrId === pack.id} verifying={verifyingTrId === pack.id}
                    installing={installing} installDisabled={trBusy} actionBusy={trBusy}
                    onInstall={() => void usePodcast.getState().installTranslateModel(pack.id)}
                    onCancel={() => usePodcast.getState().cancelTranslateTask()}
                    onVerify={async () => { setVerifyingTrId(pack.id); setVerifiedTrId(""); const ok = await usePodcast.getState().verifyTranslateModel(pack.id); setVerifyingTrId(""); if (ok) setVerifiedTrId(pack.id); }}
                    onRemove={() => { setVerifiedTrId(""); void usePodcast.getState().removeTranslateModel(pack.id); }}
                    progressLabel={installing ? (translateTask?.file ? m.subtitleDownloadingFile(translateTask.file) : translateTask?.stage === "verify" ? m.subtitleVerifying() : m.loading()) : undefined}
                    progressPct={trPct}
                  />
                );
              })}
            </div>
            {!translateTask?.running && translateTask?.stage === "failed" && translateTask.error && <p role="alert" className="mt-2 text-xs text-red-600 dark:text-red-400">{errorText(translateTask.error)}</p>}
          </div>
          <div>
            <div className="text-xs font-medium">{m.translationModelMirror()}</div>
            <p className={`mt-0.5 ${CLS.muted}`}>{m.translationModelMirrorHint()}</p>
            <SettingInputForm name="translationModelMirror" type="url" placeholder="https://hf-mirror.com/XXNEO/firefox-translations-models-v2/resolve/cefc51395452c9040c64ac25a9f0e31a2a8719ed/" ariaLabel={m.translationModelMirror()} defaultValue={value.translationModelMirror} formClassName="mt-1.5 flex gap-2" inputClassName="min-w-0 flex-1" onSubmitValue={(v) => update({ translationModelMirror: v.trim() })} />
          </div>
        </div>
      </SettingsGroup>

      <SettingsGroup title={m.liveSubtitleGroup()}>
        <SettingsRow label={m.liveSubtitleEnable()} hint={m.liveSubtitleEnableHint()}>
          <input type="checkbox" aria-label={m.liveSubtitleEnable()} checked={value.liveSubtitleEnabled} onChange={(e) => void useRadio.getState().setLiveSubtitleEnabled(e.target.checked)} className="h-4 w-4 accent-[var(--accent)]" />
        </SettingsRow>
        <SettingsSelectRow label={m.liveSubtitleDelay()} hint={m.liveSubtitleDelayHint()} value={value.liveSubtitleDelaySecs} onChange={(v) => void update({ liveSubtitleDelaySecs: Number(v) })} options={[4, 6, 8, 10, 12, 15, 20].map((s) => ({ value: s, label: m.liveSubtitleSeconds(String(s)) }))} />
        <SettingsSelectRow label={m.liveSubtitlePauseBuffer()} hint={m.liveSubtitlePauseBufferHint()} value={value.liveSubtitlePauseBufferSecs} onChange={(v) => void update({ liveSubtitlePauseBufferSecs: Number(v) })} options={[15, 30, 60, 90, 120].map((s) => ({ value: s, label: m.liveSubtitleSeconds(String(s)) }))} />
        <SettingsSelectRow label={m.liveSubtitleModel()} value={value.liveSubtitleModel} onChange={(v) => void update({ liveSubtitleModel: v })} options={[{ value: "", label: m.liveSubtitleModelFollow() }, ...models.map((it) => ({ value: it.id, label: modelDescription(it.id) }))]} />
        {(value.liveSubtitleModel === "qwen3-asr-0.6b-int8" || (!value.liveSubtitleModel && isQwen3)) && (
          <div className="px-4 pb-3"><p className="rounded-lg bg-amber-500/12 px-3 py-2 text-xs text-amber-800 dark:text-amber-300">{m.liveSubtitleSlowModelWarn()}</p></div>
        )}
      </SettingsGroup>
    </div>
  );
}

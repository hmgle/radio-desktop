import { useEffect, useRef, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { messages as m } from "../locales";
import { useSettings } from "../settings";
import { usePodcast } from "../stores/podcast";
import { formatBytes } from "./podcast/format";
import { SettingInputForm, SettingsGroup, SettingsRow, settingsControl } from "./SettingsPage";
import { ConfirmModal, cleanupFeedback } from "./shared";

const LIMIT_PRESETS_MB = [0, 512, 1024, 2048, 5120, 10240, 20480] as const;
const formatLimitPreset = (mb: number) => (mb === 0 ? m.storageLimitUnlimited() : mb >= 1024 && mb % 1024 === 0 ? `${mb / 1024} GB` : `${mb} MB`);

export function StorageSettings() {
  const value = useSettings(useShallow((s) => ({ podcastMaxStorageMB: s.value.podcastMaxStorageMB, podcastDownloadDir: s.value.podcastDownloadDir })));
  const { summary, loading, cleanupBusy } = usePodcast(useShallow((s) => ({ summary: s.storageSummary, loading: s.storageLoading, cleanupBusy: s.storageCleanupBusy })));

  const isPreset = (LIMIT_PRESETS_MB as readonly number[]).includes(value.podcastMaxStorageMB);
  const [customMode, setCustomMode] = useState(!isPreset), [confirmAction, setConfirmAction] = useState<null | "transcripts" | "all">(null), [notice, setNotice] = useState("");
  const mountedRef = useRef(false);

  useEffect(() => { if (!isPreset) setCustomMode(true); }, [isPreset]);
  useEffect(() => { const force = mountedRef.current; mountedRef.current = true; void usePodcast.getState().loadStorageSummary(force ? { force: true } : undefined); }, [value.podcastMaxStorageMB, value.podcastDownloadDir]);

  const audioBytes = summary?.audioBytes ?? 0;
  const speechBytes = (summary?.speechModelsBytes ?? 0) + (summary?.speechRuntimeBytes ?? 0) + (summary?.speechTempBytes ?? 0);
  const transcriptBytes = summary?.transcriptCacheBytes ?? 0;
  const translationModelsBytes = (summary?.translationModelsBytes ?? 0) + (summary?.translationTempBytes ?? 0);
  const translationCacheBytes = summary?.translationCacheBytes ?? 0;
  const totalBytes = summary?.totalBytes ?? 0;
  const limitBytes = value.podcastMaxStorageMB > 0 ? value.podcastMaxStorageMB * 1024 * 1024 : 0;

  const pctOfTotal = (b: number) => (totalBytes > 0 && b > 0 ? Math.max(2, (b / totalBytes) * 100) : 0);
  const quotaRatio = limitBytes > 0 ? audioBytes / limitBytes : 0, quotaPct = limitBytes > 0 ? Math.min(100, Math.round(quotaRatio * 100)) : 0;
  const quotaExceeded = limitBytes > 0 && audioBytes > limitBytes, quotaHigh = limitBytes > 0 && quotaRatio >= 0.85 && !quotaExceeded;
  const busy = cleanupBusy !== "";
  const playedCount = summary?.playedAudioCount ?? 0, playedBytes = summary?.playedAudioBytes ?? 0;
  const partialCount = summary?.partialReclaimCount ?? 0, partialBytes = summary?.partialReclaimBytes ?? 0;
  const transcriptCount = summary?.transcriptCacheCount ?? 0, transcriptReclaimCount = summary?.transcriptReclaimCount ?? transcriptCount, transcriptReclaimBytes = summary?.transcriptReclaimBytes ?? transcriptBytes;
  const trCacheCount = summary?.translationCacheCount ?? 0, trCacheReclaimCount = summary?.translationReclaimCount ?? trCacheCount, trCacheReclaimBytes = summary?.translationReclaimBytes ?? translationCacheBytes;
  const hasAnyAudio = (summary?.audioCompletedCount ?? 0) > 0 || partialCount > 0;

  const runCleanup = async (rule: string) => { setNotice(""); const res = await usePodcast.getState().cleanupStorage(rule); if (res) setNotice(cleanupFeedback(res)); };
  const applyLimitMB = (mb: number) => useSettings.getState().update({ podcastMaxStorageMB: mb });

  const breakdown = [
    { key: "audio", color: "bg-sky-500", label: m.storageOfflineAudio(), bytes: audioBytes, meta: summary ? `${summary.audioPartialBytes > 0 ? m.storageOfflineAudioPartialMeta(summary.audioCompletedCount, formatBytes(summary.audioPartialBytes)) : m.storageOfflineAudioMeta(summary.audioCompletedCount)}${playedCount > 0 ? ` · ${m.storagePlayedReclaimable(playedCount, formatBytes(playedBytes))}` : ""}` : "" },
    { key: "speech", color: "bg-violet-500", label: m.storageSpeechModels(), bytes: speechBytes, meta: summary ? m.storageSpeechModelsMeta(summary.speechModelsInstalled, formatBytes(summary.speechRuntimeBytes)) : "", jumpTarget: "subtitle-settings" },
    { key: "transcripts", color: "bg-amber-500", label: m.storageTranscriptCache(), bytes: transcriptBytes, meta: summary ? m.storageTranscriptCacheMeta(transcriptCount) : "" },
    { key: "tr-models", color: "bg-emerald-500", label: m.storageTranslationModels(), bytes: translationModelsBytes, meta: summary ? m.storageTranslationModelsMeta(summary.translationModelsInstalled ?? 0) : "", jumpTarget: "translation-settings" },
    { key: "tr-cache", color: "bg-teal-400", label: m.storageTranslationCache(), bytes: translationCacheBytes, meta: summary ? m.storageTranslationCacheMeta(trCacheCount, formatBytes(trCacheReclaimBytes)) : "" },
  ];

  return (
    <div id="storage-settings">
      <SettingsGroup title={m.storageGroup()}>
        <div className="px-4 py-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <div className="text-sm font-medium">{m.storageOverviewTitle()}</div>
              <p className="mt-0.5 text-xs tabular-nums text-neutral-500 dark:text-neutral-400">{summary ? m.storageTotalUsed(formatBytes(totalBytes), formatBytes(summary.availableBytes)) : m.loading()}</p>
            </div>
            <button type="button" disabled={loading || busy} onClick={() => void usePodcast.getState().loadStorageSummary({ force: true })} className={settingsControl}>{m.refresh()}</button>
          </div>
          <div aria-hidden="true" className="mt-3 flex h-2.5 w-full overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-800">
            {breakdown.map((r) => { const pct = pctOfTotal(r.bytes); return pct > 0 ? <div key={r.key} className={`h-full transition-all ${r.color}`} style={{ width: `${pct}%` }} /> : null; })}
          </div>
          <div className="mt-3 space-y-2 rounded-lg bg-neutral-100/80 p-3 text-xs dark:bg-neutral-800/60">
            {breakdown.map((r) => (
              <div key={r.key} className="flex items-start justify-between gap-3">
                <div className="min-w-0 flex-1">
                  <div className="flex items-center gap-2 font-medium text-neutral-800 dark:text-neutral-200"><span className={`h-2.5 w-2.5 shrink-0 rounded-full ${r.color}`} aria-hidden="true" /><span>{r.label}</span></div>
                  {r.meta && (
                    <div className="mt-0.5 flex flex-wrap items-center gap-2 pl-4.5 text-[11px] text-neutral-500 dark:text-neutral-400">
                      <span>{r.meta}</span>
                      {r.jumpTarget && <button type="button" onClick={() => document.getElementById(r.jumpTarget!)?.scrollIntoView?.({ behavior: "smooth", block: "start" })} className="font-medium text-[var(--accent)] hover:underline">{m.storageManageModels()}</button>}
                    </div>
                  )}
                </div>
                <span className="shrink-0 font-medium tabular-nums">{formatBytes(r.bytes)}</span>
              </div>
            ))}
          </div>
          {limitBytes > 0 && (
            <div className="mt-3 space-y-1.5">
              <div className="flex items-center justify-between text-xs">
                <span className="text-neutral-600 dark:text-neutral-300">{m.storageLimitUsage(formatBytes(audioBytes), formatBytes(limitBytes))}</span>
                <span className={`tabular-nums font-medium ${quotaExceeded ? "text-red-600 dark:text-red-400" : quotaHigh ? "text-amber-600 dark:text-amber-400" : "text-neutral-500 dark:text-neutral-400"}`}>{Math.round(quotaRatio * 100)}%</span>
              </div>
              <div className="h-1.5 w-full overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-800">
                <div className={`h-full rounded-full transition-all ${quotaExceeded ? "bg-red-500" : quotaHigh ? "bg-amber-500" : "bg-sky-500"}`} style={{ width: `${quotaPct}%` }} />
              </div>
              {quotaExceeded && <p role="alert" className="text-xs text-red-600 dark:text-red-400">{m.storageLimitExceededBanner(formatBytes(limitBytes))}</p>}
            </div>
          )}
        </div>

        <SettingsRow label={m.storageLimit()} hint={m.storageLimitHint()}>
          <div className="flex flex-wrap items-center gap-2">
            <select aria-label={m.storageLimit()} className={settingsControl} value={customMode ? "custom" : String(value.podcastMaxStorageMB)} onChange={(e) => { if (e.target.value === "custom") return setCustomMode(true); setCustomMode(false); void applyLimitMB(Number(e.target.value)); }}>
              {LIMIT_PRESETS_MB.map((mb) => <option key={mb} value={String(mb)}>{formatLimitPreset(mb)}</option>)}
              <option value="custom">{m.storageLimitCustom()}</option>
            </select>
            {customMode && (
              <SettingInputForm name="podcastMaxStorageMB" type="number" required min={64} max={1048576} step={1} ariaLabel={m.storageLimitCustom()} defaultValue={value.podcastMaxStorageMB > 0 ? value.podcastMaxStorageMB : 1024} formClassName="flex items-center gap-2" inputClassName="w-28" onSubmitValue={async (v) => { const mb = Number(v); await applyLimitMB(mb); if (!useSettings.getState().error && (LIMIT_PRESETS_MB as readonly number[]).includes(mb)) setCustomMode(false); }} />
            )}
          </div>
        </SettingsRow>

        <div className="px-4 py-3">
          <div className="text-sm font-medium">{m.storageCleanupTitle()}</div>
          <p className="mt-1 text-xs leading-relaxed text-neutral-500 dark:text-neutral-400">{m.storageCleanupHint()}</p>
          <div className="mt-3 flex flex-wrap items-center gap-2">
            <button type="button" disabled={busy || playedCount === 0} onClick={() => void runCleanup("played")} className="rounded-lg bg-[var(--accent)] px-3 py-2 text-xs font-medium text-white hover:opacity-90 disabled:opacity-40">{m.storageCleanPlayed()}{playedCount > 0 ? ` (${playedCount} · ${formatBytes(playedBytes)})` : ""}</button>
            {partialCount > 0 && <button type="button" disabled={busy} onClick={() => void runCleanup("stale_partials")} className={settingsControl}>{m.storageCleanPartials()} ({partialCount} · {formatBytes(partialBytes)})</button>}
            <button type="button" disabled={busy || transcriptReclaimCount === 0} onClick={() => setConfirmAction("transcripts")} className={settingsControl}>{m.storageCleanTranscripts()}{transcriptReclaimCount > 0 ? ` (${transcriptReclaimCount} · ${formatBytes(transcriptReclaimBytes)})` : ""}</button>
            <button type="button" disabled={busy || trCacheReclaimCount === 0} onClick={() => void runCleanup("translation_cache")} className={settingsControl}>{m.storageClearTranslationCache()}{trCacheReclaimCount > 0 ? ` (${trCacheReclaimCount} · ${formatBytes(trCacheReclaimBytes)})` : ""}</button>
            <button type="button" disabled={busy || !hasAnyAudio} onClick={() => setConfirmAction("all")} className="rounded-lg border border-red-300 px-3 py-2 text-xs font-medium text-red-600 hover:bg-red-50 disabled:opacity-40 dark:border-red-900 dark:text-red-400 dark:hover:bg-red-950/40">{m.storageCleanAllAudio()}</button>
          </div>
          <p aria-live="polite" className="mt-2 min-h-4 text-xs text-neutral-600 dark:text-neutral-300">{notice}</p>
        </div>
      </SettingsGroup>

      {confirmAction && (
        <ConfirmModal
          title={confirmAction === "transcripts" ? m.storageCleanTranscripts() : m.storageCleanAllAudio()}
          message={confirmAction === "transcripts" ? m.storageConfirmCleanTranscripts() : m.storageConfirmCleanAllAudio()}
          confirmLabel={confirmAction === "transcripts" ? m.storageCleanTranscripts() : m.storageCleanAllAudio()}
          busy={busy} onClose={() => setConfirmAction(null)}
          onConfirm={async () => { const rule = confirmAction === "transcripts" ? "transcript_cache" : "all_downloads"; setConfirmAction(null); await runCleanup(rule); }}
        />
      )}
    </div>
  );
}

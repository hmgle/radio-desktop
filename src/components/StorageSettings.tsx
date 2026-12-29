import { useEffect, useRef, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { messages as m } from "../locales";
import type { StorageCleanupResult } from "../mygo";
import { useSettings } from "../settings";
import { usePodcast } from "../stores/podcast";
import { Modal } from "./Dialogs";
import { formatBytes } from "./podcast/format";
import { SettingsGroup, SettingsRow, settingsControl } from "./SettingsPage";

const LIMIT_PRESETS_MB = [0, 512, 1024, 2048, 5120, 10240, 20480] as const;

function formatLimitPreset(mb: number): string {
  if (mb === 0) return m.storageLimitUnlimited();
  if (mb >= 1024 && mb % 1024 === 0) return `${mb / 1024} GB`;
  return `${mb} MB`;
}

function cleanupFeedback(res: StorageCleanupResult): string {
  if (res.removedCount === 0 && res.freedBytes === 0) {
    return m.storageCleanupNothing();
  }
  if (res.skippedActive > 0) {
    return m.storageCleanupDoneWithSkipped(res.removedCount, formatBytes(res.freedBytes), res.skippedActive);
  }
  return m.storageCleanupDone(res.removedCount, formatBytes(res.freedBytes));
}

export function StorageSettings() {
  const value = useSettings(
    useShallow((s) => ({
      podcastMaxStorageMB: s.value.podcastMaxStorageMB,
      podcastDownloadDir: s.value.podcastDownloadDir,
    })),
  );
  const update = (patch: Parameters<ReturnType<typeof useSettings.getState>["update"]>[0]) =>
    useSettings.getState().update(patch);
  const { summary, loading, cleanupBusy } = usePodcast(
    useShallow((s) => ({
      summary: s.storageSummary,
      loading: s.storageLoading,
      cleanupBusy: s.storageCleanupBusy,
    })),
  );

  const isPreset = (LIMIT_PRESETS_MB as readonly number[]).includes(value.podcastMaxStorageMB);
  const [customMode, setCustomMode] = useState(!isPreset);
  const [customReset, setCustomReset] = useState(0);
  const [confirmClearAll, setConfirmClearAll] = useState(false);
  const [confirmClearTranscripts, setConfirmClearTranscripts] = useState(false);
  const [notice, setNotice] = useState("");
  const mountedRef = useRef(false);

  useEffect(() => {
    if (!isPreset) setCustomMode(true);
  }, [isPreset]);

  useEffect(() => {
    const force = mountedRef.current;
    mountedRef.current = true;
    void usePodcast.getState().loadStorageSummary(force ? { force: true } : undefined);
  }, [value.podcastMaxStorageMB, value.podcastDownloadDir]);

  const audioBytes = summary?.audioBytes ?? 0;
  const speechBytes =
    (summary?.speechModelsBytes ?? 0) + (summary?.speechRuntimeBytes ?? 0) + (summary?.speechTempBytes ?? 0);
  const transcriptBytes = summary?.transcriptCacheBytes ?? 0;
  const translationModelsBytes = (summary?.translationModelsBytes ?? 0) + (summary?.translationTempBytes ?? 0);
  const translationCacheBytes = summary?.translationCacheBytes ?? 0;
  const totalBytes = summary?.totalBytes ?? 0;
  const limitBytes = value.podcastMaxStorageMB > 0 ? value.podcastMaxStorageMB * 1024 * 1024 : 0;

  const pctOfTotal = (bytes: number) => (totalBytes > 0 && bytes > 0 ? Math.max(2, (bytes / totalBytes) * 100) : 0);
  const audioPct = pctOfTotal(audioBytes);
  const speechPct = pctOfTotal(speechBytes);
  const transcriptPct = pctOfTotal(transcriptBytes);
  const translationModelsPct = pctOfTotal(translationModelsBytes);
  const translationCachePct = pctOfTotal(translationCacheBytes);

  const quotaRatio = limitBytes > 0 ? audioBytes / limitBytes : 0;
  const quotaPct = limitBytes > 0 ? Math.min(100, Math.round(quotaRatio * 100)) : 0;
  const quotaExceeded = limitBytes > 0 && audioBytes > limitBytes;
  const quotaHigh = limitBytes > 0 && quotaRatio >= 0.85 && !quotaExceeded;

  const busy = cleanupBusy !== "";
  const playedCount = summary?.playedAudioCount ?? 0;
  const playedBytes = summary?.playedAudioBytes ?? 0;
  const partialCount = summary?.partialReclaimCount ?? 0;
  const partialBytes = summary?.partialReclaimBytes ?? 0;
  const transcriptCount = summary?.transcriptCacheCount ?? 0;
  const transcriptReclaimCount = summary?.transcriptReclaimCount ?? transcriptCount;
  const transcriptReclaimBytes = summary?.transcriptReclaimBytes ?? transcriptBytes;
  const translationModelsCount = summary?.translationModelsInstalled ?? 0;
  const translationCacheCount = summary?.translationCacheCount ?? 0;
  const translationCacheReclaimCount = summary?.translationReclaimCount ?? translationCacheCount;
  const translationCacheReclaimBytes = summary?.translationReclaimBytes ?? translationCacheBytes;
  const hasAnyAudio = (summary?.audioCompletedCount ?? 0) > 0 || partialCount > 0;

  const runCleanup = async (rule: string) => {
    setNotice("");
    const res = await usePodcast.getState().cleanupStorage(rule);
    if (res) {
      setNotice(cleanupFeedback(res));
    }
  };

  const applyLimitMB = async (mb: number) => {
    await update({ podcastMaxStorageMB: mb });
  };

  const jumpToModels = () => {
    document.getElementById("subtitle-settings")?.scrollIntoView?.({ behavior: "smooth", block: "start" });
  };

  return (
    <div id="storage-settings">
      <SettingsGroup title={m.storageGroup()}>
        {/* Visual Disk Usage Breakdown */}
        <div className="px-4 py-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <div className="text-sm font-medium">{m.storageOverviewTitle()}</div>
              <p className="mt-0.5 text-xs tabular-nums text-neutral-500 dark:text-neutral-400">
                {summary
                  ? m.storageTotalUsed(formatBytes(totalBytes), formatBytes(summary.availableBytes))
                  : m.loading()}
              </p>
            </div>
            <button
              type="button"
              disabled={loading || busy}
              onClick={() => void usePodcast.getState().loadStorageSummary({ force: true })}
              className={settingsControl}
            >
              {m.refresh()}
            </button>
          </div>

          {/* Stacked Bar */}
          <div
            aria-hidden="true"
            className="mt-3 flex h-2.5 w-full overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-800"
          >
            {audioPct > 0 && <div className="h-full bg-sky-500 transition-all" style={{ width: `${audioPct}%` }} />}
            {speechPct > 0 && <div className="h-full bg-violet-500 transition-all" style={{ width: `${speechPct}%` }} />}
            {transcriptPct > 0 && (
              <div className="h-full bg-amber-500 transition-all" style={{ width: `${transcriptPct}%` }} />
            )}
            {translationModelsPct > 0 && (
              <div className="h-full bg-emerald-500 transition-all" style={{ width: `${translationModelsPct}%` }} />
            )}
            {translationCachePct > 0 && (
              <div className="h-full bg-teal-400 transition-all" style={{ width: `${translationCachePct}%` }} />
            )}
          </div>

          {/* Itemized Breakdown */}
          <div className="mt-3 space-y-2 rounded-lg bg-neutral-100/80 p-3 text-xs dark:bg-neutral-800/60">
            <div className="flex items-start justify-between gap-3">
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-2 font-medium text-neutral-800 dark:text-neutral-200">
                  <span className="h-2.5 w-2.5 shrink-0 rounded-full bg-sky-500" aria-hidden="true" />
                  <span>{m.storageOfflineAudio()}</span>
                </div>
                {summary && (
                  <p className="mt-0.5 pl-4.5 text-[11px] text-neutral-500 dark:text-neutral-400">
                    {summary.audioPartialBytes > 0
                      ? m.storageOfflineAudioPartialMeta(summary.audioCompletedCount, formatBytes(summary.audioPartialBytes))
                      : m.storageOfflineAudioMeta(summary.audioCompletedCount)}
                    {playedCount > 0 ? ` · ${m.storagePlayedReclaimable(playedCount, formatBytes(playedBytes))}` : ""}
                  </p>
                )}
              </div>
              <span className="shrink-0 font-medium tabular-nums">{formatBytes(audioBytes)}</span>
            </div>

            <div className="flex items-start justify-between gap-3">
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-2 font-medium text-neutral-800 dark:text-neutral-200">
                  <span className="h-2.5 w-2.5 shrink-0 rounded-full bg-violet-500" aria-hidden="true" />
                  <span>{m.storageSpeechModels()}</span>
                </div>
                {summary && (
                  <div className="mt-0.5 flex flex-wrap items-center gap-2 pl-4.5 text-[11px] text-neutral-500 dark:text-neutral-400">
                    <span>
                      {m.storageSpeechModelsMeta(summary.speechModelsInstalled, formatBytes(summary.speechRuntimeBytes))}
                    </span>
                    <button
                      type="button"
                      onClick={jumpToModels}
                      className="font-medium text-[var(--accent)] hover:underline"
                    >
                      {m.storageManageModels()}
                    </button>
                  </div>
                )}
              </div>
              <span className="shrink-0 font-medium tabular-nums">{formatBytes(speechBytes)}</span>
            </div>

            <div className="flex items-start justify-between gap-3">
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-2 font-medium text-neutral-800 dark:text-neutral-200">
                  <span className="h-2.5 w-2.5 shrink-0 rounded-full bg-amber-500" aria-hidden="true" />
                  <span>{m.storageTranscriptCache()}</span>
                </div>
                {summary && (
                  <p className="mt-0.5 pl-4.5 text-[11px] text-neutral-500 dark:text-neutral-400">
                    {m.storageTranscriptCacheMeta(transcriptCount)}
                  </p>
                )}
              </div>
              <span className="shrink-0 font-medium tabular-nums">{formatBytes(transcriptBytes)}</span>
            </div>

            <div className="flex items-start justify-between gap-3">
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-2 font-medium text-neutral-800 dark:text-neutral-200">
                  <span className="h-2.5 w-2.5 shrink-0 rounded-full bg-emerald-500" aria-hidden="true" />
                  <span>{m.storageTranslationModels()}</span>
                </div>
                {summary && (
                  <div className="mt-0.5 flex flex-wrap items-center gap-2 pl-4.5 text-[11px] text-neutral-500 dark:text-neutral-400">
                    <span>{m.storageTranslationModelsMeta(translationModelsCount)}</span>
                    <button
                      type="button"
                      onClick={() =>
                        document
                          .getElementById("translation-settings")
                          ?.scrollIntoView?.({ behavior: "smooth", block: "start" })
                      }
                      className="font-medium text-[var(--accent)] hover:underline"
                    >
                      {m.storageManageModels()}
                    </button>
                  </div>
                )}
              </div>
              <span className="shrink-0 font-medium tabular-nums">{formatBytes(translationModelsBytes)}</span>
            </div>

            <div className="flex items-start justify-between gap-3">
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-2 font-medium text-neutral-800 dark:text-neutral-200">
                  <span className="h-2.5 w-2.5 shrink-0 rounded-full bg-teal-400" aria-hidden="true" />
                  <span>{m.storageTranslationCache()}</span>
                </div>
                {summary && (
                  <p className="mt-0.5 pl-4.5 text-[11px] text-neutral-500 dark:text-neutral-400">
                    {m.storageTranslationCacheMeta(translationCacheCount, formatBytes(translationCacheReclaimBytes))}
                  </p>
                )}
              </div>
              <span className="shrink-0 font-medium tabular-nums">{formatBytes(translationCacheBytes)}</span>
            </div>
          </div>

          {/* Quota Progress Bar when Limit is Enabled */}
          {limitBytes > 0 && (
            <div className="mt-3 space-y-1.5">
              <div className="flex items-center justify-between text-xs">
                <span className="text-neutral-600 dark:text-neutral-300">
                  {m.storageLimitUsage(formatBytes(audioBytes), formatBytes(limitBytes))}
                </span>
                <span
                  className={`tabular-nums font-medium ${
                    quotaExceeded
                      ? "text-red-600 dark:text-red-400"
                      : quotaHigh
                        ? "text-amber-600 dark:text-amber-400"
                        : "text-neutral-500 dark:text-neutral-400"
                  }`}
                >
                  {Math.round(quotaRatio * 100)}%
                </span>
              </div>
              <div className="h-1.5 w-full overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-800">
                <div
                  className={`h-full rounded-full transition-all ${
                    quotaExceeded ? "bg-red-500" : quotaHigh ? "bg-amber-500" : "bg-sky-500"
                  }`}
                  style={{ width: `${quotaPct}%` }}
                />
              </div>
              {quotaExceeded && (
                <p role="alert" className="text-xs text-red-600 dark:text-red-400">
                  {m.storageLimitExceededBanner(formatBytes(limitBytes))}
                </p>
              )}
            </div>
          )}
        </div>

        {/* Offline Audio Storage Cap */}
        <SettingsRow label={m.storageLimit()} hint={m.storageLimitHint()}>
          <div className="flex flex-wrap items-center gap-2">
            <select
              aria-label={m.storageLimit()}
              className={settingsControl}
              value={customMode ? "custom" : String(value.podcastMaxStorageMB)}
              onChange={(e) => {
                if (e.target.value === "custom") {
                  setCustomMode(true);
                  return;
                }
                setCustomMode(false);
                void applyLimitMB(Number(e.target.value));
              }}
            >
              {LIMIT_PRESETS_MB.map((mb) => (
                <option key={mb} value={String(mb)}>
                  {formatLimitPreset(mb)}
                </option>
              ))}
              <option value="custom">{m.storageLimitCustom()}</option>
            </select>

            {customMode && (
              <form
                className="flex items-center gap-2"
                onSubmit={async (e) => {
                  e.preventDefault();
                  const input = e.currentTarget.elements.namedItem("podcastMaxStorageMB") as HTMLInputElement;
                  if (!input.reportValidity()) return;
                  const mb = Number(input.value);
                  await applyLimitMB(mb);
                  if (useSettings.getState().error) {
                    setCustomReset((n) => n + 1);
                  } else if ((LIMIT_PRESETS_MB as readonly number[]).includes(mb)) {
                    setCustomMode(false);
                  }
                }}
              >
                <input
                  key={`${value.podcastMaxStorageMB}-${customReset}`}
                  name="podcastMaxStorageMB"
                  type="number"
                  required
                  min={64}
                  max={1048576}
                  step={1}
                  aria-label={m.storageLimitCustom()}
                  defaultValue={value.podcastMaxStorageMB > 0 ? value.podcastMaxStorageMB : 1024}
                  className={`${settingsControl} w-28`}
                />
                <button type="submit" className={settingsControl}>
                  {m.apply()}
                </button>
              </form>
            )}
          </div>
        </SettingsRow>

        {/* Rule-Based One-Click Cleanup */}
        <div className="px-4 py-3">
          <div className="text-sm font-medium">{m.storageCleanupTitle()}</div>
          <p className="mt-1 text-xs leading-relaxed text-neutral-500 dark:text-neutral-400">
            {m.storageCleanupHint()}
          </p>
          <div className="mt-3 flex flex-wrap items-center gap-2">
            <button
              type="button"
              disabled={busy || playedCount === 0}
              onClick={() => void runCleanup("played")}
              className="rounded-lg bg-[var(--accent)] px-3 py-2 text-xs font-medium text-white hover:opacity-90 disabled:opacity-40"
            >
              {m.storageCleanPlayed()}
              {playedCount > 0 ? ` (${playedCount} · ${formatBytes(playedBytes)})` : ""}
            </button>

            {partialCount > 0 && (
              <button
                type="button"
                disabled={busy}
                onClick={() => void runCleanup("stale_partials")}
                className={settingsControl}
              >
                {m.storageCleanPartials()} ({partialCount} · {formatBytes(partialBytes)})
              </button>
            )}

            <button
              type="button"
              disabled={busy || transcriptReclaimCount === 0}
              onClick={() => setConfirmClearTranscripts(true)}
              className={settingsControl}
            >
              {m.storageCleanTranscripts()}
              {transcriptReclaimCount > 0
                ? ` (${transcriptReclaimCount} · ${formatBytes(transcriptReclaimBytes)})`
                : ""}
            </button>

            <button
              type="button"
              disabled={busy || translationCacheReclaimCount === 0}
              onClick={() => void runCleanup("translation_cache")}
              className={settingsControl}
            >
              {m.storageClearTranslationCache()}
              {translationCacheReclaimCount > 0
                ? ` (${translationCacheReclaimCount} · ${formatBytes(translationCacheReclaimBytes)})`
                : ""}
            </button>

            <button
              type="button"
              disabled={busy || !hasAnyAudio}
              onClick={() => setConfirmClearAll(true)}
              className="rounded-lg border border-red-300 px-3 py-2 text-xs font-medium text-red-600 hover:bg-red-50 disabled:opacity-40 dark:border-red-900 dark:text-red-400 dark:hover:bg-red-950/40"
            >
              {m.storageCleanAllAudio()}
            </button>
          </div>
          <p aria-live="polite" className="mt-2 min-h-4 text-xs text-neutral-600 dark:text-neutral-300">
            {notice}
          </p>
        </div>
      </SettingsGroup>

      {confirmClearTranscripts && (
        <Modal
          title={m.storageCleanTranscripts()}
          onClose={() => {
            if (!busy) setConfirmClearTranscripts(false);
          }}
        >
          <p className="text-sm leading-relaxed text-neutral-600 dark:text-neutral-300">
            {m.storageConfirmCleanTranscripts()}
          </p>
          <div className="mt-4 flex justify-end gap-2">
            <button
              type="button"
              disabled={busy}
              onClick={() => setConfirmClearTranscripts(false)}
              className="rounded-lg px-3 py-2 text-sm hover:bg-neutral-100 disabled:opacity-50 dark:hover:bg-neutral-800"
            >
              {m.cancel()}
            </button>
            <button
              type="button"
              disabled={busy}
              onClick={async () => {
                setConfirmClearTranscripts(false);
                await runCleanup("transcript_cache");
              }}
              className="rounded-lg bg-red-600 px-3 py-2 text-sm text-white disabled:opacity-50"
            >
              {m.storageCleanTranscripts()}
            </button>
          </div>
        </Modal>
      )}

      {confirmClearAll && (
        <Modal
          title={m.storageCleanAllAudio()}
          onClose={() => {
            if (!busy) setConfirmClearAll(false);
          }}
        >
          <p className="text-sm leading-relaxed text-neutral-600 dark:text-neutral-300">
            {m.storageConfirmCleanAllAudio()}
          </p>
          <div className="mt-4 flex justify-end gap-2">
            <button
              type="button"
              disabled={busy}
              onClick={() => setConfirmClearAll(false)}
              className="rounded-lg px-3 py-2 text-sm hover:bg-neutral-100 disabled:opacity-50 dark:hover:bg-neutral-800"
            >
              {m.cancel()}
            </button>
            <button
              type="button"
              disabled={busy}
              onClick={async () => {
                setConfirmClearAll(false);
                await runCleanup("all_downloads");
              }}
              className="rounded-lg bg-red-600 px-3 py-2 text-sm text-white disabled:opacity-50"
            >
              {m.storageCleanAllAudio()}
            </button>
          </div>
        </Modal>
      )}
    </div>
  );
}

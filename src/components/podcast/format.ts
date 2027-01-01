export const SPEED_PRESETS = [0.5, 0.75, 1.0, 1.25, 1.5, 1.75, 2.0, 2.5, 3.0];

export const REGION_PRESETS = [
  { code: "", labelEn: "Auto", labelZh: "跟随语言" },
  { code: "CN", labelEn: "China (CN)", labelZh: "中国大陆 (CN)" },
  { code: "US", labelEn: "United States (US)", labelZh: "美国 (US)" },
  { code: "GB", labelEn: "United Kingdom (GB)", labelZh: "英国 (GB)" },
  { code: "JP", labelEn: "Japan (JP)", labelZh: "日本 (JP)" },
  { code: "TW", labelEn: "Taiwan (TW)", labelZh: "中国台湾 (TW)" },
  { code: "HK", labelEn: "Hong Kong (HK)", labelZh: "中国香港 (HK)" },
  { code: "DE", labelEn: "Germany (DE)", labelZh: "德国 (DE)" },
  { code: "FR", labelEn: "France (FR)", labelZh: "法国 (FR)" },
  { code: "CA", labelEn: "Canada (CA)", labelZh: "加拿大 (CA)" },
  { code: "AU", labelEn: "Australia (AU)", labelZh: "澳大利亚 (AU)" },
];

export function formatTimeSec(sec: number): string {
  if (!Number.isFinite(sec) || sec <= 0) return "0:00";
  const total = Math.floor(sec);
  const h = Math.floor(total / 3600);
  const m = Math.floor((total % 3600) / 60);
  const s = total % 60;
  if (h > 0) {
    return `${h}:${String(m).padStart(2, "0")}:${String(s).padStart(2, "0")}`;
  }
  return `${m}:${String(s).padStart(2, "0")}`;
}

export function formatDurationMs(ms?: number): string {
  if (!ms || ms <= 0) return "";
  return formatTimeSec(ms / 1000);
}

/**
 * Clamps a continuous scrubber value to [0, duration] and snaps values within
 * floating-point tolerance of the right edge to the exact fractional duration
 * so dragging to the end always reaches true EOF.
 */
export function resolveScrubberSeekSec(value: number, duration: number): number {
  if (!Number.isFinite(value) || value <= 0) return 0;
  if (Number.isFinite(duration) && duration > 0 && (value >= duration || duration - value <= 1e-3)) {
    return duration;
  }
  return value;
}

export function formatBytes(bytes?: number): string {
  if (!bytes || bytes <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let value = bytes;
  let idx = 0;
  while (value >= 1024 && idx < units.length - 1) {
    value /= 1024;
    idx++;
  }
  return `${value >= 10 || idx === 0 ? value.toFixed(0) : value.toFixed(1)} ${units[idx]}`;
}

export function formatPublished(iso?: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  return d.toLocaleDateString(undefined, { year: "numeric", month: "short", day: "numeric" });
}

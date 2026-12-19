import { Service, type PodcastEpisode, type PodcastEpisodeDetail, type PodcastFeed, type Station } from "../mygo";
import { formatTimeSec } from "../components/podcast/format";

export const DEEP_LINK_SCHEME = "radiodesktop";

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

function isCustomStation(station: Pick<Station, "stationuuid" | "custom">): boolean {
  return Boolean(station.custom) || !UUID_RE.test((station.stationuuid ?? "").trim());
}

/**
 * Builds a radiodesktop:// URI for a directory or custom radio station.
 * Never shares local custom-* UUIDs; custom stations use station/custom?name=&url=.
 */
export function buildStationShareLink(station: Pick<Station, "stationuuid" | "name" | "url" | "url_resolved" | "homepage" | "custom">): string {
  if (!isCustomStation(station)) {
    return `${DEEP_LINK_SCHEME}://station/${station.stationuuid.trim().toLowerCase()}`;
  }
  const streamUrl = (station.url || station.url_resolved || "").trim();
  const params = new URLSearchParams();
  if (station.name.trim()) params.set("name", station.name.trim());
  if (streamUrl) params.set("url", streamUrl);
  if (station.homepage?.trim()) params.set("homepage", station.homepage.trim());
  return `${DEEP_LINK_SCHEME}://station/custom?${params.toString()}`;
}

export function buildStationShareText(station: Pick<Station, "stationuuid" | "name" | "url" | "url_resolved" | "homepage" | "custom">): string {
  const link = buildStationShareLink(station);
  const lines = [station.name.trim() || "Radio Station", link];
  if (station.homepage?.trim()) lines.push(station.homepage.trim());
  return lines.join("\n");
}

/**
 * Builds a radiodesktop:// URI for a podcast show, carrying optional Apple fallback.
 */
export function buildPodcastShowShareLink(feedUrl: string, fallbackUrl?: string): string {
  const params = new URLSearchParams();
  if (feedUrl.trim()) params.set("feed", feedUrl.trim());
  if (fallbackUrl?.trim() && fallbackUrl.trim() !== feedUrl.trim()) {
    params.set("fallback", fallbackUrl.trim());
  }
  return `${DEEP_LINK_SCHEME}://podcast/show?${params.toString()}`;
}

export function buildPodcastShowShareText(feed: Pick<PodcastFeed, "title" | "url" | "website">, fallbackUrl?: string): string {
  const link = buildPodcastShowShareLink(feed.url, fallbackUrl);
  const lines = [feed.title.trim() || "Podcast", link];
  if (feed.website?.trim()) lines.push(feed.website.trim());
  return lines.join("\n");
}

export interface EpisodeShareInput {
  feedUrl: string;
  fallbackUrl?: string;
  episode: Pick<PodcastEpisode, "title" | "guid" | "url" | "website"> & Partial<Pick<PodcastEpisodeDetail, "feedTitle">>;
  timestampSec?: number;
}

/**
 * Builds a radiodesktop:// URI for a podcast episode. Emits `guid` when
 * present and falls back to `enclosure` only when `guid` is absent, keeping
 * URLs unambiguous and short. Emits integer seconds for `t`.
 */
export function buildPodcastEpisodeShareLink({ feedUrl, fallbackUrl, episode, timestampSec }: EpisodeShareInput): string {
  const params = new URLSearchParams();
  if (feedUrl.trim()) params.set("feed", feedUrl.trim());
  if (fallbackUrl?.trim() && fallbackUrl.trim() !== feedUrl.trim()) {
    params.set("fallback", fallbackUrl.trim());
  }
  const guid = (episode.guid ?? "").trim();
  if (guid) {
    params.set("guid", guid);
  } else if (episode.url?.trim()) {
    params.set("enclosure", episode.url.trim());
  }
  if (timestampSec !== undefined && Number.isFinite(timestampSec) && timestampSec > 0) {
    params.set("t", String(Math.floor(timestampSec)));
  }
  return `${DEEP_LINK_SCHEME}://podcast/episode?${params.toString()}`;
}

export function buildPodcastEpisodeShareText(input: EpisodeShareInput): string {
  const link = buildPodcastEpisodeShareLink(input);
  const titleParts = [input.episode.title.trim() || "Episode"];
  if (input.episode.feedTitle?.trim()) titleParts.push(input.episode.feedTitle.trim());
  let headline = titleParts.join(" — ");
  if (input.timestampSec !== undefined && Number.isFinite(input.timestampSec) && input.timestampSec > 0) {
    headline += ` @ ${formatTimeSec(Math.floor(input.timestampSec))}`;
  }
  const lines = [headline, link];
  if (input.episode.website?.trim()) lines.push(input.episode.website.trim());
  return lines.join("\n");
}

export async function copyToClipboard(text: string): Promise<boolean> {
  try {
    if (typeof Service?.copyText === "function") {
      await Service.copyText(text);
      return true;
    }
  } catch {
    // Fall back to Web Clipboard API below.
  }
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    return false;
  }
}

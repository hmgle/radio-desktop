// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { Service, type PodcastEpisodeDetail, type Station } from "../mygo";
import { player } from "../player";
import { defaultSettings, useSettings } from "../settings";
import { useRadio } from "../store";
import { usePodcast } from "../stores/podcast";
import { usePlaybackTime } from "../stores/playbackTime";
import { useNotifications } from "../notifications";
import { computeCueKey } from "../utils/subtitles";
import { NowPlayingLayer } from "./NowPlayingLayer";

vi.mock("../player", () => ({ player: {} }));
vi.mock("../mygo", () => ({
  Service: {
    copyText: vi.fn(),
    openHomepage: vi.fn(),
    podcastChapters: vi.fn().mockResolvedValue([]),
    podcastListBookmarks: vi.fn().mockResolvedValue([]),
    podcastLoadTranscriptDetailed: vi.fn(),
    podcastLoadFeedTranscript: vi.fn(),
    podcastSubscribeWithSeed: vi.fn(),
    podcastUnsubscribe: vi.fn().mockResolvedValue(undefined),
    podcastListFeeds: vi.fn().mockResolvedValue([]),
    podcastLibrary: vi.fn().mockResolvedValue({ items: [], total: 0, offset: 0, hasMore: false }),
    updateSettings: vi.fn(),
  },
  events: {},
}));

const station: Station = {
  stationuuid: "radio-1", name: "Test Radio", url: "https://radio.example/original",
  url_resolved: "https://cdn.example/live.mp3", homepage: "https://radio.example/",
  favicon: "https://radio.example/logo.png", country: "China", countrycode: "CN",
  state: "Shanghai", language: "Chinese", languagecodes: "zh", tags: "",
  tagsList: ["jazz", "soul", "news", "culture", "talk", "music", "local", "jazz"],
  codec: "mp3", bitrate: 128, hls: 0, votes: 0, clickcount: 0, custom: false, favorite: false, inactive: false,
};

beforeEach(() => {
  useNotifications.setState({ notice: null });
  vi.clearAllMocks();
  vi.mocked(Service.copyText).mockResolvedValue(undefined);
  vi.mocked(Service.openHomepage).mockResolvedValue(undefined);
  useRadio.setState({ mediaKind: "radio", episode: null, nowPlayingOpen: true, nowPlayingTab: "notes", station: { ...station }, playState: "playing",
    title: "Artist — Song", icyName: "", artworkUrl: "", volume: 80, playbackError: "",
    togglePlay: vi.fn(), toggleFavorite: vi.fn(), setVolume: vi.fn(), handleUICommand: vi.fn() });
});
afterEach(cleanup);

it("shows all station details and tags, with resolved and original stream addresses", () => {
  render(<NowPlayingLayer />);
  expect(screen.getByRole("dialog", { name: "Station details" })).toBeTruthy();
  for (const text of ["Test Radio", "Artist — Song", "China · Shanghai", "Chinese", "MP3", "128 kbps", "local", station.url, station.url_resolved, station.homepage]) {
    expect(screen.getByText(text)).toBeTruthy();
  }
  expect(screen.getAllByText("jazz")).toHaveLength(1);
});

it("copies the selected address and opens the homepage through the desktop service", async () => {
  render(<NowPlayingLayer />);
  fireEvent.click(screen.getByRole("button", { name: "Copy · Stream address" }));
  await waitFor(() => expect(Service.copyText).toHaveBeenCalledWith(station.url_resolved));
  expect((await screen.findAllByText("Copied")).length).toBeGreaterThan(0);
  fireEvent.click(screen.getByRole("button", { name: /Open homepage/ }));
  await waitFor(() => expect(Service.openHomepage).toHaveBeenCalledWith(station.homepage));
});

it("shows action failures and clears copied state when the station changes", async () => {
  vi.mocked(Service.copyText).mockRejectedValueOnce(new Error("unavailable"));
  vi.mocked(Service.openHomepage).mockRejectedValueOnce(new Error("unavailable"));
  render(<NowPlayingLayer />);
  fireEvent.click(screen.getByRole("button", { name: "Copy · Stream address" }));
  expect((await screen.findByRole("alert")).textContent).toContain("Could not copy");
  fireEvent.click(screen.getByRole("button", { name: /Open homepage/ }));
  await waitFor(() => expect(screen.getAllByRole("alert")).toHaveLength(2));
  fireEvent.click(screen.getByRole("button", { name: "Copy · Stream address" }));
  await screen.findAllByText("Copied");
  act(() => useRadio.setState({ station: { ...station, stationuuid: "radio-2" } }));
  expect(screen.queryAllByText("Copied")).toHaveLength(0);
  expect(screen.queryAllByRole("alert")).toHaveLength(0);
});

it("handles URL previews and missing metadata without duplicate address rows or zero bitrate", () => {
  useRadio.setState({ station: { ...station, stationuuid: "", url_resolved: "", homepage: "", country: "", countrycode: "", state: "", language: "", codec: "", bitrate: 0, tagsList: [], tags: "" }, title: "", playState: "connecting" });
  render(<NowPlayingLayer />);
  expect(screen.getByText("URL preview")).toBeTruthy();
  expect(screen.getByText("Connecting…")).toBeTruthy();
  expect(screen.getByText("No track information provided")).toBeTruthy();
  expect(screen.getByText("No tags provided")).toBeTruthy();
  expect(screen.queryByText("0 kbps")).toBeNull();
  expect(screen.queryByRole("button", { name: "Favorite" })).toBeNull();
  expect(screen.getAllByRole("button", { name: /^Copy/ })).toHaveLength(1);
});

it("falls back from artwork to the station logo, then to the radio symbol", () => {
  useRadio.setState({ artworkUrl: "https://art.example/cover.png" });
  const { container } = render(<NowPlayingLayer />);
  const cover = () => container.querySelector('img[src^="https://"]')!;
  expect(cover().getAttribute("src")).toBe("https://art.example/cover.png");
  fireEvent.error(cover());
  expect(cover().getAttribute("src")).toBe(station.favicon);
  fireEvent.error(cover());
  expect(cover()).toBeNull();
});

it("keeps focus inside the details and restores the player trigger on Escape", () => {
  const trigger = document.createElement("button");
  document.body.append(trigger);
  trigger.focus();
  render(<NowPlayingLayer />);
  const close = screen.getByRole("button", { name: "Close (Esc)" });
  expect(document.activeElement).toBe(close);
  fireEvent.keyDown(close, { key: "Tab", shiftKey: true });
  expect(document.activeElement).toBe(screen.getByRole("button", { name: "Copy · Station homepage" }));
  fireEvent.keyDown(document.activeElement!, { key: "Tab" });
  expect(document.activeElement).toBe(close);
  fireEvent.keyDown(close, { key: "Escape" });
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(document.activeElement).toBe(trigger);
  trigger.remove();
});

it("shows playback failures and keeps the controls usable", () => {
  useRadio.setState({ playState: "failed", playbackError: "radio:errorNetwork" });
  render(<NowPlayingLayer />);
  expect(screen.getByText(/Cannot connect to the audio source/)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Play" }));
  expect(useRadio.getState().togglePlay).toHaveBeenCalledOnce();
  fireEvent.change(screen.getByRole("slider", { name: "Volume" }), { target: { value: "42" } });
  expect(useRadio.getState().setVolume).toHaveBeenCalledWith(42);
  fireEvent.click(screen.getByRole("button", { name: "Stop playback" }));
  expect(useRadio.getState().handleUICommand).toHaveBeenCalledWith("stop");
  expect(screen.getByRole("dialog")).toBeTruthy();
});

it("disables subtitle import while active transcription runs and loads new episode even if old episode is loading", async () => {
  const ep1: PodcastEpisodeDetail = {
    id: "ep-1", feedId: "f-1", title: "Episode One", description: "", url: "https://example.test/1.mp3",
    positionMs: 0, completed: false, sourceOrder: 0, feedTitle: "Show", feedAuthor: "Host", feedImage: "",
    saved: false, queued: false, inInbox: false, offlineAvailable: false,
  };
  const ep2: PodcastEpisodeDetail = { ...ep1, id: "ep-2", title: "Episode Two", url: "https://example.test/2.mp3" };

  let resolveEp1!: (v: unknown) => void;
  const pendingEp1 = new Promise((r) => { resolveEp1 = r; });
  vi.mocked(Service.podcastLoadTranscriptDetailed)
    .mockReturnValueOnce(pendingEp1 as ReturnType<typeof Service.podcastLoadTranscriptDetailed>)
    .mockResolvedValueOnce({
      episodeId: "ep-2",
      cues: [{ startMs: 0, endMs: 2000, text: "Episode Two cue" }],
      source: "feed",
      complete: true,
      job: { revision: 0, episodeId: "", episodeTitle: "", status: "idle", positionMs: 0, coveredWindows: 0, totalWindows: 0, cueCount: 0 },
    });

  usePodcast.setState({
    transcriptEpisodeId: "",
    transcript: [],
    transcriptSource: "",
    transcriptComplete: false,
    transcriptLoading: false,
    transcriptError: "",
    subtitleJob: {
      revision: 1,
      episodeId: "ep-1",
      episodeTitle: "Episode One",
      status: "generating",
      positionMs: 15000,
      coveredWindows: 1,
      totalWindows: 4,
      cueCount: 0,
    },
  });
  useRadio.setState({ mediaKind: "podcast", station: null, episode: ep1, nowPlayingOpen: true, nowPlayingTab: "subtitles" });

  render(<NowPlayingLayer />);
  await waitFor(() => expect(Service.podcastLoadTranscriptDetailed).toHaveBeenCalledWith("ep-1"));
  expect((screen.getByRole("button", { name: "Import VTT / SRT…" }) as HTMLButtonElement).disabled).toBe(true);
  expect(usePodcast.getState().transcriptLoading).toBe(true);

  // Switch to ep-2 while ep-1's transcript request is still pending.
  act(() => useRadio.setState({ episode: ep2 }));
  await waitFor(() => expect(Service.podcastLoadTranscriptDetailed).toHaveBeenCalledWith("ep-2"));
  expect(await screen.findByText("Episode Two cue")).toBeTruthy();
  expect((screen.getByRole("button", { name: "Import VTT / SRT…" }) as HTMLButtonElement).disabled).toBe(false);

  // Resolving stale ep-1 after switching must not overwrite ep-2.
  resolveEp1({
    episodeId: "ep-1",
    cues: [{ startMs: 0, endMs: 2000, text: "Stale Ep 1 cue" }],
    source: "feed",
    complete: true,
    job: { revision: 0, episodeId: "", episodeTitle: "", status: "idle", positionMs: 0, coveredWindows: 0, totalWindows: 0, cueCount: 0 },
  });
  await new Promise((r) => setTimeout(r, 10));
  expect(screen.getByText("Episode Two cue")).toBeTruthy();
});

it("preserves manual reading anchor when backfilling earlier cues and shows in-progress count", () => {
  const cues = Array.from({ length: 100 }, (_, i) => ({
    startMs: (i + 1) * 1000,
    endMs: (i + 2) * 1000,
    text: `line ${i}`,
  }));
  const ep: PodcastEpisodeDetail = {
    id: "ep-anchor", feedId: "f-1", title: "Anchor Ep", description: "", url: "https://example.test/a.mp3",
    positionMs: 0, completed: false, sourceOrder: 0, feedTitle: "Show", feedAuthor: "Host", feedImage: "",
    saved: false, queued: false, inInbox: false, offlineAvailable: false,
  };
  usePodcast.setState({
    transcriptEpisodeId: ep.id,
    transcript: cues,
    transcriptSource: "partial",
    transcriptComplete: false,
    transcriptLoading: false,
    transcriptError: "",
    subtitleJob: {
      revision: 1,
      episodeId: ep.id,
      episodeTitle: ep.title,
      status: "generating",
      positionMs: 15000,
      coveredWindows: 1,
      totalWindows: 4,
      cueCount: cues.length,
    },
    loadChapters: vi.fn(),
    loadBookmarks: vi.fn(),
  });
  useRadio.setState({ mediaKind: "podcast", station: null, episode: ep, nowPlayingOpen: true, nowPlayingTab: "subtitles" });

  render(<NowPlayingLayer />);

  // Generating banner must show line count, not "Subtitles ready".
  expect(screen.queryByText(/Subtitles ready/)).toBeNull();
  expect(screen.getByText(/100 lines/)).toBeTruthy();

  const button = screen.getByText("line 20").closest("button")!;
  const box = button.closest("[data-subtitle-list]") as HTMLDivElement;
  const origOffsetHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");

  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get() {
      return (this as HTMLElement).hasAttribute("data-cue-key") ? 30 : 384;
    },
  });
  Object.defineProperty(box, "clientHeight", { configurable: true, get: () => 300 });

  try {
    fireEvent.wheel(box);
    box.scrollTop = 605;
    fireEvent.scroll(box);
    const scrollBeforePrepend = box.scrollTop;

    act(() => {
      usePodcast.setState({
        transcript: [{ startMs: 0, endMs: 1000, text: "line before" }, ...cues],
      });
    });

    // Prepending one earlier cue shifts scrollTop forward by one row stride
    // (row height + 4px gap) so the anchored reading line stays pinned.
    expect(box.scrollTop).toBeGreaterThan(scrollBeforePrepend + 30);
    expect(box.scrollTop).toBeLessThanOrEqual(scrollBeforePrepend + 45);
  } finally {
    if (origOffsetHeight) Object.defineProperty(HTMLElement.prototype, "offsetHeight", origOffsetHeight);
    else delete (HTMLElement.prototype as unknown as Record<string, unknown>).offsetHeight;
    delete (box as unknown as Record<string, unknown>).clientHeight;
  }
});

it("avoids re-rendering 2000 subtitle rows on playback ticks within the same cue", () => {
  const cues = Array.from({ length: 2000 }, (_, i) => ({
    startMs: (i + 1) * 1000,
    endMs: (i + 2) * 1000,
    text: `line ${i}`,
  }));
  const ep: PodcastEpisodeDetail = {
    id: "ep-perf", feedId: "f-1", title: "Long Ep", description: "", url: "https://example.test/long.mp3",
    positionMs: 0, completed: false, sourceOrder: 0, feedTitle: "Show", feedAuthor: "Host", feedImage: "",
    saved: false, queued: false, inInbox: false, offlineAvailable: false,
  };
  usePlaybackTime.setState({ currentTime: 1, duration: 2500 });
  usePodcast.setState({
    transcriptEpisodeId: ep.id,
    transcript: cues,
    transcriptSource: "local-asr",
    transcriptComplete: true,
    transcriptLoading: false,
    transcriptError: "",
    subtitleJob: null,
    loadChapters: vi.fn(),
    loadBookmarks: vi.fn(),
  });
  useRadio.setState({ mediaKind: "podcast", station: null, episode: ep, nowPlayingOpen: true, nowPlayingTab: "subtitles" });

  render(<NowPlayingLayer />);
  const line0 = screen.getByText("line 0").closest("button")!;
  expect(line0.className).toContain("font-semibold");

  const start = performance.now();
  for (const currentTime of [1.1, 1.25, 1.5, 1.75, 1.9]) {
    act(() => { usePlaybackTime.setState({ currentTime }); });
  }
  const elapsedMs = performance.now() - start;

  // Same-cue ticks should not rebuild the 2000-row list (previously ~250ms+ in jsdom).
  expect(elapsedMs).toBeLessThan(80);
  expect(screen.getByText("line 0").closest("button")!.className).toContain("font-semibold");

  // Advancing into cue 1 updates the active row.
  act(() => { usePlaybackTime.setState({ currentTime: 2.1 }); });
  expect(screen.getByText("line 1").closest("button")!.className).toContain("font-semibold");
});

it("hides download/bookmarks/subtitles for ephemeral episodes and allows subscribing without stopping playback", async () => {
  const ep = {
    id: "ephemeral:abc",
    feedId: "",
    title: "Audition Episode",
    description: "Preview show notes",
    url: "https://example.test/audition.mp3",
    positionMs: 0,
    durationMs: 600_000,
    completed: false,
    sourceOrder: 0,
    feedTitle: "Audition Show",
    feedAuthor: "Host",
    feedImage: "",
    saved: false,
    queued: false,
    inInbox: false,
    offlineAvailable: false,
  };
  const subscribedFeed = {
    id: "feed-new",
    url: "https://example.test/feed.xml",
    title: "Audition Show",
    author: "Host",
    description: "",
    image: "",
    website: "",
    subscribed: true,
    failures: 0,
    revision: 1,
    unplayedCount: 1,
    episodeCount: 1,
    aliasUrls: ["https://example.test/feed.xml"],
  };
  vi.mocked(Service.podcastSubscribeWithSeed).mockResolvedValueOnce(subscribedFeed);
  vi.mocked(Service.podcastListFeeds).mockResolvedValue([subscribedFeed]);
  const loadBookmarks = vi.fn();
  const loadChapters = vi.fn();
  const seekPodcast = vi.fn();
  usePodcast.setState({
    feeds: [],
    feedsLoaded: true,
    subscribedByUrlKey: {},
    subscribingUrls: {},
    loadChapters,
    loadBookmarks,
  });
  useRadio.setState({
    mediaKind: "podcast",
    station: null,
    episode: ep,
    playState: "playing",
    podcastEphemeral: true,
    podcastSubscriptionUrl: "https://example.test/feed.xml",
    podcastTransientRequest: {
      title: ep.title,
      feedTitle: ep.feedTitle,
      url: ep.url,
      feedUrl: "https://example.test/feed.xml",
      subscriptionUrl: "https://example.test/feed.xml",
    },
    nowPlayingOpen: true,
    nowPlayingTab: "subtitles",
    seekPodcast,
  });

  render(<NowPlayingLayer />);

  // Falls back to Show Notes, hides Bookmarks/Subtitles tabs and Download button.
  expect(screen.getByText("Preview show notes")).toBeTruthy();
  expect(screen.getByRole("button", { name: "Chapters" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Bookmarks" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Subtitles" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Download" })).toBeNull();
  expect(loadChapters).toHaveBeenCalledWith("ephemeral:abc");
  expect(loadBookmarks).not.toHaveBeenCalled();

  // Play from start seeks to 0 while playing instead of calling podcastPlayEpisode.
  fireEvent.click(screen.getByRole("button", { name: "Play from start" }));
  expect(seekPodcast).toHaveBeenCalledWith(0);

  // Continuous scrubber (step="any") reaches the exact fractional duration without integer clamping.
  act(() => {
    usePlaybackTime.setState({ currentTime: 585, duration: 600.4, playbackRate: 1 });
  });
  const slider = screen.getByRole("slider", { name: "Episode details" }) as HTMLInputElement;
  expect(slider.step).toBe("any");
  fireEvent.pointerDown(slider, { pointerId: 1, button: 0 });
  fireEvent.change(slider, { target: { value: "600.4" } });
  expect(slider.value).toBe("600.4");
  fireEvent.pointerUp(slider, { pointerId: 1 });
  expect(seekPodcast).toHaveBeenLastCalledWith(600.4);

  // Escape during keyboard preview cancels the preview (and ignores repeats until keyUp)
  // without closing the NowPlaying modal.
  seekPodcast.mockClear();
  fireEvent.keyDown(slider, { key: "ArrowRight" });
  expect(slider.value).toBe("586");
  fireEvent.keyDown(slider, { key: "Escape" });
  expect(slider.value).toBe("585");
  expect(screen.getByRole("dialog")).toBeTruthy();
  fireEvent.keyDown(slider, { key: "ArrowRight" });
  fireEvent.keyUp(slider, { key: "ArrowRight" });
  expect(seekPodcast).not.toHaveBeenCalled();

  // Clicking "Subscribe to show" subscribes without stopping playback.
  fireEvent.click(screen.getByRole("button", { name: "Subscribe to show" }));
  await waitFor(() => {
    expect(Service.podcastSubscribeWithSeed).toHaveBeenCalledWith(expect.objectContaining({
      url: "https://example.test/feed.xml",
      title: ep.feedTitle,
      author: ep.feedAuthor,
    }));
    expect(screen.getByRole("button", { name: /Subscribed/i })).toBeTruthy();
  });
  expect(useRadio.getState().playState).toBe("playing");
});

it("does not leak show A subscribe result onto show B and syncs Apple/RSS aliases and unsubscribe across reopens", async () => {
  const epA = {
    id: "ephemeral:show-a",
    feedId: "",
    title: "Show A Episode",
    description: "Notes A",
    url: "https://media.example.test/a.m4a",
    positionMs: 0,
    durationMs: 300_000,
    completed: false,
    sourceOrder: 0,
    feedTitle: "Show A",
    feedAuthor: "Host A",
    feedImage: "",
    saved: false,
    queued: false,
    inInbox: false,
    offlineAvailable: false,
  };
  const epB = {
    ...epA,
    id: "ephemeral:show-b",
    title: "Show B Episode",
    feedTitle: "Show B",
    url: "https://media.example.test/b.m4a",
  };
  const searchAppleA = "https://podcasts.apple.com/cn/podcast/show-a/id1559695855?uo=4";
  const canonicalAppleA = "https://podcasts.apple.com/cn/podcast/id1559695855";
  const redirectedRssA = "https://new-cdn.example.test/show-a.xml";
  const subFeedA = {
    id: "feed-a",
    url: redirectedRssA,
    title: "Show A",
    author: "Host A",
    description: "",
    image: "",
    website: "",
    subscribed: true,
    failures: 0,
    revision: 1,
    unplayedCount: 1,
    episodeCount: 1,
    aliasUrls: [canonicalAppleA, "https://feed.xyzfm.space/show-a"],
  };

  let resolveSubA!: (feed: typeof subFeedA) => void;
  vi.mocked(Service.podcastSubscribeWithSeed).mockReturnValueOnce(new Promise((r) => { resolveSubA = r; }));
  vi.mocked(Service.podcastListFeeds).mockResolvedValue([subFeedA]);

  usePodcast.setState({
    feeds: [],
    feedsLoaded: true,
    subscribedByUrlKey: {},
    subscribingUrls: {},
    loadChapters: vi.fn(),
    loadBookmarks: vi.fn(),
  });
  useRadio.setState({
    mediaKind: "podcast",
    station: null,
    episode: epA,
    playState: "playing",
    podcastEphemeral: true,
    podcastSubscriptionUrl: searchAppleA,
    podcastTransientRequest: {
      title: epA.title,
      feedTitle: epA.feedTitle,
      url: epA.url,
      feedUrl: "https://feed.xyzfm.space/show-a",
      subscriptionUrl: searchAppleA,
    },
    nowPlayingOpen: true,
    nowPlayingTab: "notes",
  });

  const { unmount } = render(<NowPlayingLayer />);

  // Start subscribing show A, then switch to show B before show A resolves.
  fireEvent.click(screen.getByRole("button", { name: "Subscribe to show" }));
  expect(screen.getByRole("button", { name: "Subscribing…" })).toBeTruthy();

  act(() => {
    useRadio.setState({
      episode: epB,
      podcastSubscriptionUrl: "https://example.test/show-b.xml",
      podcastTransientRequest: {
        title: epB.title,
        feedTitle: epB.feedTitle,
        url: epB.url,
        feedUrl: "https://example.test/show-b.xml",
        subscriptionUrl: "https://example.test/show-b.xml",
      },
    });
  });
  expect(screen.getByRole("button", { name: "Subscribe to show" })).toBeTruthy();

  // Show A finishes subscribing -> show B MUST stay unsubscribed!
  await act(async () => {
    resolveSubA(subFeedA);
    await Promise.resolve();
  });
  await waitFor(() => expect(usePodcast.getState().feeds).toHaveLength(1));
  expect(screen.getByRole("button", { name: "Subscribe to show" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: /Subscribed/i })).toBeNull();

  // Reopen NowPlayingLayer on show A with a different normalized Apple/RSS URL (loaded from feeds + aliases).
  unmount();
  usePodcast.setState({ feeds: [subFeedA], subscribedByUrlKey: {} });
  useRadio.setState({
    episode: epA,
    podcastSubscriptionUrl: searchAppleA,
    podcastTransientRequest: {
      title: epA.title,
      feedTitle: epA.feedTitle,
      url: epA.url,
      feedUrl: "https://feed.xyzfm.space/show-a",
      subscriptionUrl: searchAppleA,
    },
    nowPlayingOpen: true,
  });
  render(<NowPlayingLayer />);
  expect(screen.getByRole("button", { name: /Subscribed/i })).toBeTruthy();

  // Unsubscribing show A syncs NowPlayingLayer back to "Subscribe to show".
  vi.mocked(Service.podcastListFeeds).mockResolvedValueOnce([]);
  await act(async () => {
    await usePodcast.getState().unsubscribeFeed("feed-a");
  });
  await waitFor(() => {
    expect(screen.getByRole("button", { name: "Subscribe to show" })).toBeTruthy();
  });
});

it("scales subtitle list font size monotonically from default 14px and preserves follow and manual reading anchors", async () => {
  const ep: PodcastEpisodeDetail = {
    id: "ep-sub-style",
    feedId: "feed-1",
    title: "Typography Episode",
    description: "Notes",
    url: "https://example.test/ep.mp3",
    positionMs: 12_000,
    durationMs: 600_000,
    completed: false,
    sourceOrder: 0,
    feedTitle: "Show",
    feedAuthor: "Host",
    feedImage: "",
    saved: false,
    queued: false,
    inInbox: false,
    offlineAvailable: false,
  };
  const cues = [
    { startMs: 0, endMs: 5000, text: "First caption line" },
    { startMs: 5000, endMs: 10000, text: "Second caption line" },
    { startMs: 10000, endMs: 15000, text: "Third active caption line" },
  ];

  vi.mocked(Service.updateSettings).mockImplementation(async (patch) => ({
    ...useSettings.getState().value,
    ...patch,
  }));
  useSettings.setState({ value: { ...defaultSettings, subtitleFontSize: 14, subtitleFontFamily: "system" }, ready: true });
  usePlaybackTime.setState({ currentTime: 12, duration: 600, bufferedEnd: 60, playbackRate: 1, seeking: false });
  usePodcast.setState({
    transcriptEpisodeId: ep.id,
    transcript: cues,
    transcriptSource: "local-asr",
    transcriptComplete: true,
    transcriptLoading: false,
    transcriptError: "",
    subtitleJob: null,
    loadChapters: vi.fn(),
    loadBookmarks: vi.fn(),
  });
  useRadio.setState({
    mediaKind: "podcast",
    station: null,
    episode: ep,
    playState: "playing",
    podcastEphemeral: false,
    nowPlayingOpen: true,
    nowPlayingTab: "subtitles",
    seekPodcast: vi.fn(),
  });

  render(<NowPlayingLayer />);

  const activeText = screen.getByText("Third active caption line");
  const activeBtn = activeText.closest("button") as HTMLButtonElement;
  const listContainer = activeBtn.closest("[data-subtitle-list]") as HTMLDivElement;
  Object.defineProperty(listContainer, "clientHeight", { value: 50 });

  // 1. Default 14px renders as 14px; clicking A- visibly shrinks to 12px and disables A-.
  expect(activeText.style.fontSize).toBe("14px");
  const decBtn = screen.getByRole("button", { name: "Decrease subtitle font size" }) as HTMLButtonElement;
  const incBtn = screen.getByRole("button", { name: "Increase subtitle font size" }) as HTMLButtonElement;
  expect(decBtn.disabled).toBe(false);

  fireEvent.click(decBtn);
  await waitFor(() => expect(screen.getByText("Third active caption line").style.fontSize).toBe("12px"));
  expect(decBtn.disabled).toBe(true);

  // 2. In auto-follow mode, clicking A+ re-centers the active cue after style reflow.
  const smallerTop = listContainer.scrollTop;
  fireEvent.click(incBtn);
  await waitFor(() => expect(screen.getByText("Third active caption line").style.fontSize).toBe("14px"));
  expect(listContainer.scrollTop).toBeGreaterThan(smallerTop);

  // 3. In manual scroll mode, resizing font preserves the anchored cue's viewport offset.
  const secondText = screen.getByText("Second caption line");
  const secondBtn = secondText.closest("button") as HTMLButtonElement;
  listContainer.getBoundingClientRect = () => ({ top: 100, bottom: 300, left: 0, right: 400, width: 400, height: 200, x: 0, y: 100, toJSON: () => ({}) });
  const firstBtn = screen.getByText("First caption line").closest("button") as HTMLButtonElement;
  firstBtn.getBoundingClientRect = () => ({ top: 50, bottom: 90, left: 0, right: 400, width: 400, height: 40, x: 0, y: 50, toJSON: () => ({}) });
  // Simulate line-wrapping reflow pushing secondBtn down by 45px once its fontSize becomes 16px.
  secondBtn.getBoundingClientRect = () => {
    const shift = secondText.style.fontSize === "16px" ? 45 : 0;
    return { top: 110 + shift, bottom: 150 + shift, left: 0, right: 400, width: 400, height: 40, x: 0, y: 110 + shift, toJSON: () => ({}) };
  };
  listContainer.scrollTop = 200;

  // Toggle follow off via toolbar button (captures secondBtn at viewportTop = 10).
  fireEvent.click(screen.getByRole("button", { name: "Follow playback" }));
  fireEvent.click(incBtn);
  await waitFor(() => expect(screen.getByText("Second caption line").style.fontSize).toBe("16px"));
  expect(listContainer.scrollTop).toBe(245);
});

function renderResizingTranscript() {
  const episode = { id: "resize", title: "Resize", feedTitle: "Show", durationMs: 2500000 } as PodcastEpisodeDetail;
  useRadio.setState({
    mediaKind: "podcast", episode, podcastEphemeral: false, nowPlayingOpen: true, nowPlayingTab: "subtitles",
  });
  useSettings.setState({ value: { ...defaultSettings, subtitleFontSize: 14 }, ready: true });
  usePlaybackTime.setState({ currentTime: 530, duration: 2500 });
  usePodcast.setState({
    transcriptEpisodeId: episode.id, transcriptLoading: false, transcriptError: "", subtitleJob: null,
    loadChapters: vi.fn(), loadBookmarks: vi.fn(),
    transcript: Array.from({ length: 2500 }, (_, i) => ({
      startMs: i * 1000, endMs: i * 1000 + 999, text: "It is still a difficult time. ".repeat(5) + i,
    })),
  });

  const size = { width: 1098, height: 1181 };
  let resize: () => void;
  let measure: (rows: HTMLElement[]) => void;
  const heights = new Map<HTMLElement, number>();
  vi.stubGlobal("ResizeObserver", class {
    constructor(private callback: ResizeObserverCallback) {}
    observe(el: Element) {
      if (el.hasAttribute("data-subtitle-list")) {
        resize = () => this.callback([], this);
      } else {
        measure = (rows) => this.callback(rows.map(target => ({
          target, borderBoxSize: [{ blockSize: target.offsetHeight, inlineSize: size.width }],
          contentRect: target.getBoundingClientRect(), contentBoxSize: [], devicePixelContentBoxSize: [],
        })), this);
      }
    }
    disconnect() {}
    unobserve() {}
  });
  vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockImplementation(function (this: HTMLElement) {
    return heights.get(this) ?? (size.width < 900 ? 58 : 35);
  });
  const { container } = render(<NowPlayingLayer />);
  const list = container.querySelector<HTMLDivElement>("[data-subtitle-list]")!;
  const outer = list.closest<HTMLElement>(".np-layer-body")!;
  Object.defineProperties(list, {
    clientWidth: { get: () => size.width },
    clientHeight: { get: () => size.height },
  });
  list.scrollTo = vi.fn();
  const notify = () => act(() => resize());
  notify();
  const active = () => list.querySelector<HTMLButtonElement>("button.font-semibold")!;
  const expectCentered = () => {
    const row = active();
    const inner = row.parentElement!;
    let top = 8 + parseFloat(inner.style.paddingTop);
    for (const el of inner.children) {
      if (el === row) break;
      top += (el as HTMLElement).offsetHeight + 4;
    }
    expect(list.scrollTop).toBe(Math.round(top + (row.offsetHeight - size.height) / 2));
  };
  return { list, outer, active, size, notify, heights, expectCentered,
    measure: (...rows: HTMLElement[]) => act(() => measure(rows)) };
}

it("centers after extra rows mount during width reflow and asynchronous cue resizing", ({ onTestFinished }) => {
  onTestFinished(() => { vi.unstubAllGlobals(); vi.restoreAllMocks(); });
  const { size, notify, measure, heights, active, expectCentered, list } = renderResizingTranscript();
  expectCentered();
  size.width = 700;
  notify();
  expectCentered();
  size.width = 1098;
  size.height = 1400;
  notify();
  expectCentered();
  const before = list.scrollTop;
  const above = active().previousElementSibling as HTMLElement;
  heights.set(above, 55);
  heights.set(active(), 45);
  measure(above, active());
  expect(list.scrollTop).toBeCloseTo(before + 25);
  expectCentered();
});

it("keeps follow inside the list when a smooth scroll frame precedes the resize notification", ({ onTestFinished }) => {
  onTestFinished(() => { vi.unstubAllGlobals(); vi.restoreAllMocks(); });
  const { outer, list, size, notify, expectCentered } = renderResizingTranscript();
  outer.scrollTop = 23;
  const scrollAncestor = vi.fn(() => { outer.scrollTop = 999; });
  for (const row of list.querySelectorAll("button")) row.scrollIntoView = scrollAncestor;
  size.height = 1800;
  notify();
  act(() => usePlaybackTime.setState({ currentTime: 531 }));
  expect(list.scrollTo).toHaveBeenCalledWith(expect.objectContaining({ behavior: "smooth" }));
  size.height = 180;
  list.scrollTop += 3;
  fireEvent.scroll(list);
  notify();
  expectCentered();
  // A final animation delta can arrive after the instant resize jump.
  list.scrollTop += 35;
  fireEvent.scroll(list);
  expectCentered();
  expect(outer.scrollTop).toBe(23);
  expect(screen.getByRole("button", { name: "Follow playback" })).toBeTruthy();
  fireEvent.touchMove(list);
  expect(screen.getByRole("button", { name: /Manual reading/ })).toBeTruthy();
});

it("lets scrollbar input interrupt smooth follow before the next frame", ({ onTestFinished }) => {
  onTestFinished(() => { vi.unstubAllGlobals(); vi.restoreAllMocks(); });
  const { list, size } = renderResizingTranscript();
  act(() => usePlaybackTime.setState({ currentTime: 531 }));
  expect(list.scrollTo).toHaveBeenCalled();
  fireEvent.pointerDown(list, { clientX: size.width + 3 });
  expect(screen.getByRole("button", { name: /Manual reading/ })).toBeTruthy();
});

it("resumes follow instantaneously with integer targets, survives ±1px settle frames, and overlaps both button labels in one grid cell", ({ onTestFinished }) => {
  onTestFinished(() => { vi.unstubAllGlobals(); vi.restoreAllMocks(); });
  const { list, expectCentered } = renderResizingTranscript();
  const scrollToMock = list.scrollTo as ReturnType<typeof vi.fn>;
  scrollToMock.mockClear();

  // Button overlays both labels in the same grid cell with aria-hidden & invisible toggling.
  const followBtn = screen.getByRole("button", { name: "Follow playback" });
  expect(followBtn.className).toContain("inline-grid");
  const spans = followBtn.querySelectorAll("span");
  expect(spans).toHaveLength(2);
  for (const span of spans) {
    expect(span.className).toContain("col-start-1");
    expect(span.className).toContain("row-start-1");
  }
  expect(spans[0]!.getAttribute("aria-hidden")).toBeNull();
  expect(spans[0]!.className).not.toContain("invisible");
  expect(spans[1]!.getAttribute("aria-hidden")).toBe("true");
  expect(spans[1]!.className).toContain("invisible");

  // 1. In-place pause and single-click resume stays in auto-follow without smooth scroll.
  fireEvent.click(followBtn);
  expect(screen.getByRole("button", { name: /Manual reading/ })).toBeTruthy();
  expect(spans[0]!.getAttribute("aria-hidden")).toBe("true");
  expect(spans[0]!.className).toContain("invisible");
  expect(spans[1]!.getAttribute("aria-hidden")).toBeNull();
  expect(spans[1]!.className).not.toContain("invisible");
  fireEvent.click(screen.getByRole("button", { name: /Manual reading/ }));
  expect(screen.getByRole("button", { name: "Follow playback" })).toBeTruthy();
  expect(scrollToMock).not.toHaveBeenCalled();
  expect(Number.isInteger(list.scrollTop)).toBe(true);
  expectCentered();

  // 2. Cue advancing while paused resumes via instant jump (no smooth animation),
  //    then subsequent cue advances resume smooth scrolling with integer targets.
  fireEvent.click(screen.getByRole("button", { name: "Follow playback" }));
  act(() => usePlaybackTime.setState({ currentTime: 531 }));
  scrollToMock.mockClear();
  fireEvent.click(screen.getByRole("button", { name: /Manual reading/ }));
  expect(screen.getByRole("button", { name: "Follow playback" })).toBeTruthy();
  expect(scrollToMock).not.toHaveBeenCalled();
  expect(Number.isInteger(list.scrollTop)).toBe(true);
  expectCentered();

  act(() => usePlaybackTime.setState({ currentTime: 532 }));
  expect(scrollToMock).toHaveBeenCalledTimes(1);
  const smoothCall = scrollToMock.mock.calls[0]![0] as { top: number; behavior: string };
  expect(smoothCall.behavior).toBe("smooth");
  expect(Number.isInteger(smoothCall.top)).toBe(true);

  // 3. Pause during an in-flight smooth follow, then resume -> cancels old smooth & jumps instantly.
  scrollToMock.mockClear();
  fireEvent.click(screen.getByRole("button", { name: "Follow playback" }));
  expect(screen.getByRole("button", { name: /Manual reading/ })).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: /Manual reading/ }));
  expect(screen.getByRole("button", { name: "Follow playback" })).toBeTruthy();
  expect(scrollToMock).not.toHaveBeenCalled();
  expectCentered();

  // 4. WebKit-style ±1px settle frames around target keep auto-follow;
  //    consecutive same-direction native steps (including subpixel <0.5px increments) accumulating > 1px exit into manual reading.
  const settled = list.scrollTop;
  list.scrollTop = settled + 1;
  fireEvent.scroll(list);
  expect(screen.getByRole("button", { name: "Follow playback" })).toBeTruthy();
  list.scrollTop = settled - 1;
  fireEvent.scroll(list);
  expect(screen.getByRole("button", { name: "Follow playback" })).toBeTruthy();

  for (const delta of [0.25, 0.5, 0.75, 1.0]) {
    list.scrollTop = settled + delta;
    fireEvent.scroll(list);
    expect(screen.getByRole("button", { name: "Follow playback" })).toBeTruthy();
  }
  list.scrollTop = settled + 1.25;
  fireEvent.scroll(list);
  expect(screen.getByRole("button", { name: /Manual reading/ })).toBeTruthy();
});

it("protects interrupted smooth follow across receipts, cross-frame stale deltas, and same-position writes, while honoring user input and expiry", ({ onTestFinished }) => {
  onTestFinished(() => { vi.unstubAllGlobals(); vi.restoreAllMocks(); });
  let nextRafId = 1;
  const pendingRafs = new Map<number, FrameRequestCallback>();
  vi.spyOn(window, "requestAnimationFrame").mockImplementation((cb) => {
    const id = nextRafId++;
    pendingRafs.set(id, cb);
    return id;
  });
  vi.spyOn(window, "cancelAnimationFrame").mockImplementation((id) => {
    pendingRafs.delete(id);
  });
  const flushRaf = () => {
    const batch = Array.from(pendingRafs.entries());
    pendingRafs.clear();
    for (const [, cb] of batch) cb(performance.now());
  };

  const { list, size, notify, expectCentered } = renderResizingTranscript();
  const scrollToMock = list.scrollTo as ReturnType<typeof vi.fn>;

  // Start smooth follow to cue 531, then interrupt via resize.
  act(() => usePlaybackTime.setState({ currentTime: 531 }));
  expect(scrollToMock).toHaveBeenCalledWith(expect.objectContaining({ behavior: "smooth" }));
  size.height = 300;
  notify();
  expectCentered();
  const targetAfterResize = list.scrollTop;

  // Same-position receipt must NOT consume protection; stale frames arriving across rAF boundaries
  // re-arm the 2-stable-frame window until two consecutive quiet frames elapse.
  fireEvent.scroll(list);
  act(() => flushRaf());
  list.scrollTop = targetAfterResize + 20;
  fireEvent.scroll(list);
  expect(list.scrollTop).toBe(targetAfterResize);
  expectCentered();

  act(() => flushRaf());
  list.scrollTop = targetAfterResize + 35;
  fireEvent.scroll(list);
  expect(list.scrollTop).toBe(targetAfterResize);
  expectCentered();
  expect(screen.getByRole("button", { name: "Follow playback" })).toBeTruthy();

  // After two consecutive quiet rAFs expire, protection ends and an unexplained scroll exits auto-follow.
  act(() => { flushRaf(); flushRaf(); });
  list.scrollTop = targetAfterResize + 20;
  fireEvent.scroll(list);
  expect(screen.getByRole("button", { name: /Manual reading/ })).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: /Manual reading/ }));
  expect(screen.getByRole("button", { name: "Follow playback" })).toBeTruthy();

  // Interruption where before === list.scrollTop still arms protection (e.g. target unchanged/restored).
  scrollToMock.mockClear();
  const beforePos = list.scrollTop;
  act(() => usePlaybackTime.setState({ currentTime: 532 }));
  expect(scrollToMock).toHaveBeenCalledWith(expect.objectContaining({ behavior: "smooth" }));
  // Force a height tweak that maps cue 532's rounded target back to beforePos while list.scrollTop === beforePos.
  size.height = 300 + (beforePos - list.scrollTop) * 2 + 78;
  notify();
  const interruptedPos = list.scrollTop;
  expect(interruptedPos).toBe(beforePos);
  list.scrollTop = interruptedPos + 15;
  fireEvent.scroll(list);
  expect(list.scrollTop).toBe(interruptedPos);
  expect(screen.getByRole("button", { name: "Follow playback" })).toBeTruthy();

  // Large native scrollbar drag (no pointerdown, outside active cue's virtual range) exits follow immediately.
  list.scrollTop = 100;
  fireEvent.scroll(list);
  expect(screen.getByRole("button", { name: /Manual reading/ })).toBeTruthy();

  // Explicit user input (wheel / keyDown / scrollbar pointerDown) revokes protection immediately.
  fireEvent.click(screen.getByRole("button", { name: /Manual reading/ }));
  act(() => usePlaybackTime.setState({ currentTime: 533 }));
  size.height = 420;
  notify();
  fireEvent.wheel(list);
  expect(screen.getByRole("button", { name: /Manual reading/ })).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: /Manual reading/ }));
  act(() => usePlaybackTime.setState({ currentTime: 534 }));
  size.height = 360;
  notify();
  fireEvent.keyDown(list, { key: "ArrowDown" });
  expect(screen.getByRole("button", { name: /Manual reading/ })).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: /Manual reading/ }));
  act(() => usePlaybackTime.setState({ currentTime: 535 }));
  size.height = 400;
  notify();
  fireEvent.pointerDown(list, { clientX: size.width + 3 });
  expect(screen.getByRole("button", { name: /Manual reading/ })).toBeTruthy();
});

it("handles unvirtualized short lists, exact 0.5px targets, and boundary clamping on resume", ({ onTestFinished }) => {
  onTestFinished(() => { vi.unstubAllGlobals(); vi.restoreAllMocks(); });
  const ep: PodcastEpisodeDetail = {
    id: "ep-short-resume", feedId: "f-1", title: "Short Ep", description: "", url: "https://example.test/s.mp3",
    positionMs: 0, durationMs: 30_000, completed: false, sourceOrder: 0, feedTitle: "Show", feedAuthor: "Host",
    feedImage: "", saved: false, queued: false, inInbox: false, offlineAvailable: false,
  };
  const cues = Array.from({ length: 8 }, (_, i) => ({
    startMs: i * 2000, endMs: (i + 1) * 2000, text: `Short line ${i}`,
  }));
  useSettings.setState({ value: { ...defaultSettings, subtitleFontSize: 14 }, ready: true });
  usePlaybackTime.setState({ currentTime: 6.5, duration: 30 });
  usePodcast.setState({
    transcriptEpisodeId: ep.id, transcript: cues, transcriptSource: "local-asr", transcriptComplete: true,
    transcriptLoading: false, transcriptError: "", subtitleJob: null, loadChapters: vi.fn(), loadBookmarks: vi.fn(),
  });
  useRadio.setState({
    mediaKind: "podcast", station: null, episode: ep, playState: "playing",
    podcastEphemeral: false, nowPlayingOpen: true, nowPlayingTab: "subtitles", seekPodcast: vi.fn(),
  });

  // Odd integer row height (35), gap 4, padding 8, even viewport 120:
  // idx 4 -> 8 + 4*39 + (35 - 120)/2 = 121.5 -> rounds to 122
  // idx 5 -> 8 + 5*39 + (35 - 120)/2 = 160.5 -> rounds to 161
  // maxTop -> (8*35 + 7*4) + 16 - 120 = 204
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
    if (this.hasAttribute("data-subtitle-list")) {
      return { top: 0, bottom: 120, left: 0, right: 400, width: 400, height: 120, x: 0, y: 0, toJSON: () => ({}) };
    }
    if (this.hasAttribute("data-cue-key")) {
      return { top: 10, bottom: 45, left: 0, right: 400, width: 400, height: 35, x: 0, y: 10, toJSON: () => ({}) };
    }
    return { top: 0, bottom: 0, left: 0, right: 0, width: 0, height: 0, x: 0, y: 0, toJSON: () => ({}) };
  });

  const { container } = render(<NowPlayingLayer />);
  const list = container.querySelector<HTMLDivElement>("[data-subtitle-list]")!;
  Object.defineProperty(list, "clientHeight", { configurable: true, get: () => 120 });
  Object.defineProperty(list, "clientWidth", { configurable: true, get: () => 400 });
  const scrollToMock = vi.fn();
  list.scrollTo = scrollToMock;
  // Sync viewport dimensions so resizing is false before testing scroll tolerance.
  act(() => window.dispatchEvent(new Event("resize")));

  // Pause on short unvirtualized list (enters domOffset branch), advance cue to idx 4 (121.5 -> 122), then resume -> instant jump.
  fireEvent.click(screen.getByRole("button", { name: "Follow playback" }));
  expect(screen.getByRole("button", { name: /Manual reading/ })).toBeTruthy();
  act(() => usePlaybackTime.setState({ currentTime: 8.5 }));
  scrollToMock.mockClear();
  fireEvent.click(screen.getByRole("button", { name: /Manual reading/ }));
  expect(screen.getByRole("button", { name: "Follow playback" })).toBeTruthy();
  expect(scrollToMock).not.toHaveBeenCalled();
  expect(list.scrollTop).toBe(122);

  // Subsequent cue change to idx 5 (160.5 -> 161) smooth-scrolls to integer 161, absorbs +1px, and exits on +2px.
  act(() => usePlaybackTime.setState({ currentTime: 10.5 }));
  expect(scrollToMock).toHaveBeenCalledTimes(1);
  const { top } = scrollToMock.mock.calls[0]![0] as { top: number };
  expect(top).toBe(161);
  list.scrollTop = top;
  fireEvent.scroll(list);
  list.scrollTop = top + 1;
  fireEvent.scroll(list);
  expect(screen.getByRole("button", { name: "Follow playback" })).toBeTruthy();
  list.scrollTop = top + 2;
  fireEvent.scroll(list);
  expect(screen.getByRole("button", { name: /Manual reading/ })).toBeTruthy();

  // Resume, then verify start/end clamping and search with no focus.
  fireEvent.click(screen.getByRole("button", { name: /Manual reading/ }));
  expect(screen.getByRole("button", { name: "Follow playback" })).toBeTruthy();
  act(() => usePlaybackTime.setState({ currentTime: 0.2 }));
  expect(list.scrollTop).toBe(0);
  expect(screen.getByRole("button", { name: "Follow playback" })).toBeTruthy();
  act(() => usePlaybackTime.setState({ currentTime: 15.5 }));
  expect(list.scrollTop).toBe(204);
  expect(screen.getByRole("button", { name: "Follow playback" })).toBeTruthy();
  fireEvent.change(screen.getByRole("searchbox"), { target: { value: "Short line 2" } });
  expect(list.scrollTop).toBe(0);
  expect(screen.getByRole("button", { name: "Follow playback" })).toBeTruthy();
});

it("virtualizes long variable-height subtitle lists without querySelectorAll on manual scroll and preserves jump, search, prepend, and font reflow", async () => {
  const totalCues = 2500;
  const cues = Array.from({ length: totalCues }, (_, i) => ({
    startMs: (i + 1) * 1000,
    endMs: (i + 2) * 1000,
    text:
      i % 5 === 0
        ? `Cue ${i}: ${"Long wrapped transcript segment ".repeat(4).trim()}`
        : `Cue ${i}: short caption`,
  }));
  const ep: PodcastEpisodeDetail = {
    id: "ep-virt-long",
    feedId: "feed-1",
    title: "Long Virtualized Episode",
    description: "",
    url: "https://example.test/virt.mp3",
    positionMs: 1000,
    durationMs: 3_000_000,
    completed: false,
    sourceOrder: 0,
    feedTitle: "Show",
    feedAuthor: "Host",
    feedImage: "",
    saved: false,
    queued: false,
    inInbox: false,
    offlineAvailable: false,
  };
  const seekPodcast = vi.fn();
  vi.mocked(Service.updateSettings).mockImplementation(async (patch) => ({
    ...useSettings.getState().value,
    ...patch,
  }));
  useSettings.setState({ value: { ...defaultSettings, subtitleFontSize: 14, subtitleFontFamily: "system" }, ready: true });
  usePlaybackTime.setState({ currentTime: 1, duration: 3000 });
  usePodcast.setState({
    transcriptEpisodeId: ep.id,
    transcript: cues,
    transcriptSource: "local-asr",
    transcriptComplete: true,
    transcriptLoading: false,
    transcriptError: "",
    subtitleJob: null,
    loadChapters: vi.fn(),
    loadBookmarks: vi.fn(),
  });
  useRadio.setState({
    mediaKind: "podcast",
    station: null,
    episode: ep,
    playState: "playing",
    podcastEphemeral: false,
    nowPlayingOpen: true,
    nowPlayingTab: "subtitles",
    seekPodcast,
  });

  // Simulate dynamic variable heights based on text length and current font size.
  const origOffsetHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
  const origClientHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get() {
      const el = this as HTMLElement;
      if (el.hasAttribute("data-cue-key")) {
        const textSpan = el.querySelector("span:last-child") as HTMLElement | null;
        const fs = Number.parseInt(textSpan?.style.fontSize || "14", 10) || 14;
        const len = textSpan?.textContent?.length ?? 20;
        return len > 80 ? Math.round(fs * 5) : Math.round(fs * 2.5);
      }
      return 384;
    },
  });
  let listHeight = 384;
  let notifyListResize: () => void;
  vi.stubGlobal("ResizeObserver", class {
    constructor(private callback: ResizeObserverCallback) {}
    observe(el: Element) {
      if (el.hasAttribute("data-subtitle-list")) {
        notifyListResize = () => this.callback([], this);
      }
    }
    unobserve() {}
    disconnect() {}
  });
  Object.defineProperty(HTMLElement.prototype, "clientHeight", {
    configurable: true,
    get() {
      const el = this as HTMLElement;
      return el.hasAttribute("data-subtitle-list") ? listHeight : 0;
    },
  });

  try {
    render(<NowPlayingLayer />);
    const list = document.querySelector("[data-subtitle-list]") as HTMLDivElement;
    expect(list).toBeTruthy();

    // 1. Virtualization: only a bounded window of cue rows is mounted out of 2500.
    const mountedCount = () => list.querySelectorAll("button[data-cue-key]").length;
    expect(mountedCount()).toBeGreaterThan(0);
    expect(mountedCount()).toBeLessThan(60);
    expect(screen.getByText(/Cue 0:/)).toBeTruthy();
    expect(screen.queryByText(/Cue 1800:/)).toBeNull();

    // 2. Auto-follow long jump: scrubbing to t=1801s jumps straight to Cue 1800 and mounts it active.
    act(() => {
      usePlaybackTime.setState({ currentTime: 1801 });
    });
    const cue1800Btn = screen.getByText(/Cue 1800:/).closest("button") as HTMLButtonElement;
    expect(cue1800Btn.className).toContain("font-semibold");
    expect(screen.queryByText(/Cue 0:/)).toBeNull();
    expect(mountedCount()).toBeLessThan(60);
    expect(list.scrollTop).toBeGreaterThan(50_000);

    // Height-only resizing must keep a stationary cue centered, even when
    // shrinking would otherwise unmount it beyond the overscan window.
    const resizeList = (height: number) => {
      listHeight = height;
      act(() => notifyListResize());
    };
    const expectCentered = () => {
      const active = screen.getByText(/Cue 1800:/).closest("button")!;
      const inner = active.parentElement!;
      let top = 8 + parseFloat(inner.style.paddingTop);
      for (const row of inner.children) {
        if (row === active) break;
        top += (row as HTMLElement).offsetHeight + 4;
      }
      expect(top + active.offsetHeight / 2 - list.scrollTop).toBeCloseTo(listHeight / 2);
    };
    const rowsAt384 = mountedCount();
    resizeList(1800);
    expectCentered();
    expect(mountedCount()).toBeGreaterThan(rowsAt384);
    resizeList(240);
    expectCentered();
    resizeList(384);

    // Clicking a virtualized row seeks to its exact start time.
    fireEvent.click(cue1800Btn);
    expect(seekPodcast).toHaveBeenCalledWith(1801);

    // A scrollbar drag has no preceding wheel event.
    list.scrollTop = 500;
    fireEvent.scroll(list);
    expect(screen.queryByText(/Cue 1800:/)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /Manual reading/ }));

    // Simulate the native End key scroll. The actual height of the last
    // rows differs from their estimate, so the bottom moves on mount.
    const focusedCue = screen.getByText(/Cue 1800:/).closest("button")!;
    focusedCue.focus();
    fireEvent.keyDown(focusedCue, { key: "End" });
    expect(screen.getByRole("button", { name: /Manual reading/ })).toBeTruthy();
    Object.defineProperty(list, "scrollHeight", {
      configurable: true,
      get() {
        const inner = list.firstElementChild as HTMLElement;
        const rows = Array.from(inner.children) as HTMLElement[];
        return 16 + parseFloat(inner.style.paddingTop) + parseFloat(inner.style.paddingBottom)
          + rows.reduce((sum, row) => sum + row.offsetHeight, 0) + 4 * (rows.length - 1);
      },
    });
    list.scrollTop = list.scrollHeight - list.clientHeight;
    fireEvent.scroll(list);
    expect(screen.getByText(/Cue 2499:/)).toBeTruthy();
    expect(list.scrollTop).toBeCloseTo(list.scrollHeight - list.clientHeight);
    expect(document.activeElement).toBe(list);
    fireEvent.click(screen.getByRole("button", { name: /Manual reading/ }));

    // 3. Manual scroll must NOT call querySelectorAll on the list container.
    const qsaSpy = vi.spyOn(list, "querySelectorAll");
    fireEvent.wheel(list);
    list.scrollTop = 20_000;
    fireEvent.scroll(list);
    list.scrollTop = 20_120;
    fireEvent.scroll(list);
    list.scrollTop = 20_480;
    fireEvent.scroll(list);
    expect(qsaSpy).not.toHaveBeenCalled();
    qsaSpy.mockRestore();
    resizeList(760);
    expect(list.scrollTop).toBe(20_480);
    resizeList(384);

    // Mounted rows are now around the 20_480px offset, still bounded.
    expect(mountedCount()).toBeLessThan(60);
    expect(screen.queryByText(/Cue 1800:/)).toBeNull();

    // 4. Progressive prepend while manually scrolled deep shifts scrollTop and preserves mounted anchor.
    const firstMountedBefore = list.querySelector("button[data-cue-key]") as HTMLButtonElement;
    expect(firstMountedBefore).toBeTruthy();
    const scrollBeforePrepend = list.scrollTop;
    const prepended = Array.from({ length: 40 }, (_, i) => ({
      startMs: i * 10,
      endMs: i * 10 + 5,
      text: `Backfilled intro ${i}`,
    }));
    act(() => {
      usePodcast.setState({ transcript: [...prepended, ...cues] });
    });
    expect(list.scrollTop).toBeGreaterThan(scrollBeforePrepend + 1000);
    expect(mountedCount()).toBeLessThan(60);

    // 5. Font size change in manual mode preserves scrolled anchor region (scrollTop grows as text wraps taller).
    const scrollBeforeFontGrow = list.scrollTop;
    const incBtn = screen.getByRole("button", { name: "Increase subtitle font size" });
    fireEvent.click(incBtn);
    await waitFor(() => {
      const sample = list.querySelector("button[data-cue-key] span:last-child") as HTMLElement | null;
      expect(sample?.style.fontSize).toBe("16px");
    });
    expect(list.scrollTop).toBeGreaterThan(scrollBeforeFontGrow);

    // 6. Font family change in manual mode keeps the list anchored & bounded.
    act(() => {
      useSettings.setState({
        value: { ...useSettings.getState().value, subtitleFontFamily: "serif" },
      });
    });
    expect(mountedCount()).toBeLessThan(60);
    expect(list.scrollTop).toBeGreaterThan(scrollBeforeFontGrow);

    // 7. Resuming auto-follow jumps back to the active cue (Cue 1800, now shifted to index 1840).
    fireEvent.click(screen.getByRole("button", { name: /Manual reading/ }));
    expect(screen.getByText(/Cue 1800:/).closest("button")!.className).toContain("font-semibold");
    expect(mountedCount()).toBeLessThan(60);

    // 8. Search on long list resets scroll, filters accurately, and clearing restores auto-follow to Cue 1800.
    const searchInput = screen.getByRole("searchbox");
    fireEvent.change(searchInput, { target: { value: "Cue 2499:" } });
    expect(screen.getByText(/Cue 2499:/)).toBeTruthy();
    expect(list.scrollTop).toBe(0);
    expect(mountedCount()).toBe(1);

    fireEvent.change(searchInput, { target: { value: "" } });
    expect(screen.getByText(/Cue 1800:/).closest("button")!.className).toContain("font-semibold");
    expect(mountedCount()).toBeLessThan(60);
  } finally {
    vi.unstubAllGlobals();
    if (origOffsetHeight) Object.defineProperty(HTMLElement.prototype, "offsetHeight", origOffsetHeight);
    else delete (HTMLElement.prototype as unknown as Record<string, unknown>).offsetHeight;
    if (origClientHeight) Object.defineProperty(HTMLElement.prototype, "clientHeight", origClientHeight);
    else delete (HTMLElement.prototype as unknown as Record<string, unknown>).clientHeight;
  }
});

it("highlights words on the active cue in Episode Details subtitles and falls back cleanly for silence, overlaps, translated-only, and disabled states", () => {
  const ep: PodcastEpisodeDetail = {
    id: "ep-word-hl",
    feedId: "feed-1",
    title: "Word Highlight Episode",
    description: "",
    url: "https://example.test/word-hl.mp3",
    positionMs: 1500,
    durationMs: 60_000,
    completed: false,
    sourceOrder: 0,
    feedTitle: "Show",
    feedAuthor: "Host",
    feedImage: "",
    saved: false,
    queued: false,
    inInbox: false,
    offlineAvailable: false,
  };
  const cue0 = { startMs: 0, endMs: 3000, text: "Hello world", words: [0, 5, 1000, 11] };
  const cue1 = { startMs: 6000, endMs: 9000, text: "Second line", words: [0, 6, 1000, 11] };
  const cue2 = { startMs: 8000, endMs: 10000, text: "Overlap line", words: [0, 7, 1000, 12] };
  const cue3 = { startMs: 11000, endMs: 14000, text: "Plain cue without words" };

  useSettings.setState({
    value: { ...defaultSettings, subtitleWordHighlight: true, subtitleTranslationMode: "off" },
    ready: true,
  });
  usePlaybackTime.setState({ currentTime: 1.5, duration: 60, bufferedEnd: 60, playbackRate: 1, seeking: false, buffering: false });
  usePodcast.setState({
    transcriptEpisodeId: ep.id,
    transcript: [cue0, cue1, cue2, cue3],
    transcriptSource: "local-asr",
    transcriptComplete: true,
    transcriptLoading: false,
    transcriptError: "",
    subtitleJob: null,
    translationEpisodeId: ep.id,
    translationEntries: { [computeCueKey(cue0)]: "你好世界" },
    translationJob: null,
    loadChapters: vi.fn(),
    loadBookmarks: vi.fn(),
    syncTranslation: vi.fn().mockResolvedValue(undefined),
  });
  useRadio.setState({
    mediaKind: "podcast",
    station: null,
    episode: ep,
    playState: "playing",
    podcastEphemeral: false,
    nowPlayingOpen: true,
    nowPlayingTab: "subtitles",
    seekPodcast: vi.fn(),
  });

  const { container } = render(<NowPlayingLayer />);
  const wordStates = () =>
    Array.from(container.querySelectorAll("[data-word-state]")).map((el) => [
      el.textContent,
      el.getAttribute("data-word-state"),
    ]);

  // 1. Active single cue renders cumulative word states and high-contrast active timestamp.
  expect(wordStates()).toEqual([
    ["Hello", "read"],
    [" world", "active"],
  ]);
  const activeTimestamp = container.querySelector('button[data-cue-key][aria-current="true"] span') as HTMLElement;
  expect(activeTimestamp.className).toContain("text-neutral-700");
  expect(activeTimestamp.className).toContain("dark:text-neutral-300");

  // 2. Bilingual mode keeps word highlight on original text and renders translation below.
  act(() => {
    useSettings.setState({
      value: { ...useSettings.getState().value, subtitleTranslationMode: "bilingual" },
    });
  });
  expect(wordStates()).toEqual([
    ["Hello", "read"],
    [" world", "active"],
  ]);
  expect(screen.getByTestId("subtitle-cue-translation").textContent).toBe("你好世界");

  // 3. Translated-only mode falls back to full-line translated text.
  act(() => {
    useSettings.setState({
      value: { ...useSettings.getState().value, subtitleTranslationMode: "translated" },
    });
  });
  expect(wordStates()).toEqual([]);
  expect(screen.getByText("你好世界")).toBeTruthy();

  // Restore original mode.
  act(() => {
    useSettings.setState({
      value: { ...useSettings.getState().value, subtitleTranslationMode: "off" },
    });
  });
  expect(wordStates().length).toBe(2);

  // 4. Silence gap between cue0 and cue1 falls back to whole-line anchor display.
  act(() => {
    usePlaybackTime.setState({ currentTime: 4.5 });
  });
  expect(wordStates()).toEqual([]);
  expect(screen.getByText("Hello world").closest("button")!.className).toContain("font-semibold");

  // 5. Overlapping cues (cue1 + cue2 at 8.5s) fall back to whole-line highlight and expose a single aria-current.
  act(() => {
    usePlaybackTime.setState({ currentTime: 8.5 });
  });
  expect(wordStates()).toEqual([]);
  const activeButtons = Array.from(container.querySelectorAll("button[data-cue-key].font-semibold"));
  expect(activeButtons).toHaveLength(2);
  const currentButtons = Array.from(container.querySelectorAll('button[data-cue-key][aria-current="true"]'));
  expect(currentButtons).toHaveLength(1);
  expect(currentButtons[0]!.textContent).toContain("Second line");

  // 6. Cue without word timings falls back cleanly.
  act(() => {
    usePlaybackTime.setState({ currentTime: 12.0 });
  });
  expect(wordStates()).toEqual([]);

  // 7. Toggling subtitleWordHighlight off restores whole-line highlight immediately.
  act(() => {
    usePlaybackTime.setState({ currentTime: 1.5 });
  });
  expect(wordStates().length).toBe(2);
  act(() => {
    useSettings.setState({
      value: { ...useSettings.getState().value, subtitleWordHighlight: false },
    });
  });
  expect(wordStates()).toEqual([]);
  expect(screen.getByText("Hello world")).toBeTruthy();
});

it("advances word and cue boundaries from the live VOD clock in Episode Details without waiting for timeupdate", () => {
  vi.useFakeTimers();
  let liveSec = 0.2;
  const mockPlayer = player as { liveVodTimeSec?: () => number | null };
  mockPlayer.liveVodTimeSec = () => liveSec;

  try {
    const ep: PodcastEpisodeDetail = {
      id: "ep-word-live",
      feedId: "feed-1",
      title: "Live Clock Episode",
      description: "",
      url: "https://example.test/live.mp3",
      positionMs: 200,
      durationMs: 30_000,
      completed: false,
      sourceOrder: 0,
      feedTitle: "Show",
      feedAuthor: "Host",
      feedImage: "",
      saved: false,
      queued: false,
      inInbox: false,
      offlineAvailable: false,
    };
    useSettings.setState({
      value: { ...defaultSettings, subtitleWordHighlight: true, subtitleTranslationMode: "off" },
      ready: true,
    });
    usePlaybackTime.setState({ currentTime: 0.2, duration: 30, bufferedEnd: 30, playbackRate: 1, seeking: false, buffering: false });
    usePodcast.setState({
      transcriptEpisodeId: ep.id,
      transcript: [
        { startMs: 0, endMs: 2000, text: "First two", words: [0, 5, 1000, 9] },
        { startMs: 2000, endMs: 4000, text: "Next line", words: [0, 4, 1000, 9] },
      ],
      transcriptSource: "local-asr",
      transcriptComplete: true,
      transcriptLoading: false,
      transcriptError: "",
      subtitleJob: null,
      loadChapters: vi.fn(),
      loadBookmarks: vi.fn(),
    });
    useRadio.setState({
      mediaKind: "podcast",
      station: null,
      episode: ep,
      playState: "playing",
      podcastEphemeral: false,
      nowPlayingOpen: true,
      nowPlayingTab: "subtitles",
      seekPodcast: vi.fn(),
    });

    const { container } = render(<NowPlayingLayer />);
    const wordStates = () =>
      Array.from(container.querySelectorAll("[data-word-state]")).map((el) => [
        el.textContent,
        el.getAttribute("data-word-state"),
      ]);

    expect(wordStates()).toEqual([
      ["First", "active"],
      [" two", "unread"],
    ]);

    // Advance live audio past word boundary (1.0s) without updating usePlaybackTime.
    liveSec = 1.1;
    act(() => {
      vi.advanceTimersByTime(850);
    });
    expect(wordStates()).toEqual([
      ["First", "read"],
      [" two", "active"],
    ]);

    // Advance live audio across cue boundary (2.0s; scheduled at 1804ms from 0.2s) without updating usePlaybackTime.
    liveSec = 2.05;
    act(() => {
      vi.advanceTimersByTime(960);
    });
    expect(wordStates()).toEqual([
      ["Next", "active"],
      [" line", "unread"],
    ]);

    // Subsequent 4Hz timeupdate catching up to cue 1 must not trigger a duplicate panel render / layout pass.
    const measureSpy = vi.spyOn(HTMLElement.prototype, "getBoundingClientRect");
    act(() => {
      usePlaybackTime.setState({ currentTime: 2.05 });
    });
    expect(measureSpy).not.toHaveBeenCalled();
    measureSpy.mockRestore();

    // Playback rate 2.0x halves the remaining word boundary delay (from 2.05s to 3.0s = 950ms media -> ~477ms wall).
    act(() => {
      usePlaybackTime.setState({ playbackRate: 2 });
    });
    liveSec = 3.05;
    act(() => {
      vi.advanceTimersByTime(500);
    });
    expect(wordStates()).toEqual([
      ["Next", "read"],
      [" line", "active"],
    ]);

    // Pausing stops timers completely, while scrubbing while paused still updates word states immediately.
    act(() => {
      useRadio.setState({ playState: "paused" });
    });
    expect(vi.getTimerCount()).toBe(0);
    liveSec = 2.2;
    act(() => {
      usePlaybackTime.setState({ currentTime: 2.2 });
    });
    expect(wordStates()).toEqual([
      ["Next", "active"],
      [" line", "unread"],
    ]);
    expect(vi.getTimerCount()).toBe(0);

    // Sustained seeking/buffering with a small (<350ms) cross-cue drag still updates cue immediately with 0 timers.
    liveSec = 1.9;
    act(() => {
      useRadio.setState({ playState: "playing" });
      usePlaybackTime.setState({ currentTime: 1.9, playbackRate: 1, seeking: true, buffering: false });
    });
    expect(wordStates()).toEqual([
      ["First", "read"],
      [" two", "active"],
    ]);
    expect(vi.getTimerCount()).toBe(0);
    liveSec = 2.1;
    act(() => {
      usePlaybackTime.setState({ currentTime: 2.1, seeking: true, buffering: false });
    });
    expect(wordStates()).toEqual([
      ["Next", "active"],
      [" line", "unread"],
    ]);
    expect(vi.getTimerCount()).toBe(0);

    // Same for sustained buffering crossing back across a cue boundary by 200ms.
    act(() => {
      usePlaybackTime.setState({ currentTime: 2.1, seeking: false, buffering: true });
    });
    liveSec = 1.9;
    act(() => {
      usePlaybackTime.setState({ currentTime: 1.9, seeking: false, buffering: true });
    });
    expect(wordStates()).toEqual([
      ["First", "read"],
      [" two", "active"],
    ]);
    expect(vi.getTimerCount()).toBe(0);

    // Recovering live VOD clock availability mid-cue (null -> number) restarts the word timer immediately.
    mockPlayer.liveVodTimeSec = () => null;
    act(() => {
      usePlaybackTime.setState({ currentTime: 0.2, seeking: false, buffering: false });
    });
    expect(wordStates()).toEqual([
      ["First", "active"],
      [" two", "unread"],
    ]);
    expect(vi.getTimerCount()).toBe(0);
    // Advance wall time by 400ms to match the 0.2s -> 0.6s media progression so jumped stays false
    // and this regression test genuinely exercises the liveAudioChanged revision path.
    act(() => {
      vi.advanceTimersByTime(400);
    });
    liveSec = 0.6;
    mockPlayer.liveVodTimeSec = () => liveSec;
    act(() => {
      usePlaybackTime.setState({ currentTime: 0.6 });
    });
    expect(vi.getTimerCount()).toBeGreaterThan(0);
    liveSec = 1.05;
    act(() => {
      vi.advanceTimersByTime(450);
    });
    expect(wordStates()).toEqual([
      ["First", "read"],
      [" two", "active"],
    ]);

    // Closing NowPlayingLayer cleans up all active timers.
    act(() => {
      useRadio.setState({ nowPlayingOpen: false });
    });
    expect(vi.getTimerCount()).toBe(0);
  } finally {
    delete mockPlayer.liveVodTimeSec;
    vi.useRealTimers();
  }
});

it("avoids re-rendering SubtitlesPanel on playState changes when word highlight is disabled", () => {
  const ep: PodcastEpisodeDetail = {
    id: "ep-word-off-perf",
    feedId: "feed-1",
    title: "Off Perf Episode",
    description: "",
    url: "https://example.test/off-perf.mp3",
    positionMs: 500,
    durationMs: 30_000,
    completed: false,
    sourceOrder: 0,
    feedTitle: "Show",
    feedAuthor: "Host",
    feedImage: "",
    saved: false,
    queued: false,
    inInbox: false,
    offlineAvailable: false,
  };
  useSettings.setState({
    value: { ...defaultSettings, subtitleWordHighlight: false, subtitleTranslationMode: "off" },
    ready: true,
  });
  usePlaybackTime.setState({ currentTime: 0.5, duration: 30, bufferedEnd: 30, playbackRate: 1, seeking: false, buffering: false });
  usePodcast.setState({
    transcriptEpisodeId: ep.id,
    transcript: [
      { startMs: 0, endMs: 2000, text: "Alpha beta", words: [0, 5, 1000, 10] },
      { startMs: 2000, endMs: 4000, text: "Gamma delta", words: [0, 5, 1000, 11] },
    ],
    transcriptSource: "local-asr",
    transcriptComplete: true,
    transcriptLoading: false,
    transcriptError: "",
    subtitleJob: null,
    loadChapters: vi.fn(),
    loadBookmarks: vi.fn(),
  });
  useRadio.setState({
    mediaKind: "podcast",
    station: null,
    episode: ep,
    playState: "playing",
    podcastEphemeral: false,
    nowPlayingOpen: true,
    nowPlayingTab: "subtitles",
    seekPodcast: vi.fn(),
  });

  render(<NowPlayingLayer />);
  const measureSpy = vi.spyOn(HTMLElement.prototype, "getBoundingClientRect");
  act(() => {
    useRadio.setState({ playState: "paused" });
  });
  act(() => {
    useRadio.setState({ playState: "playing" });
  });
  expect(measureSpy).not.toHaveBeenCalled();
  measureSpy.mockRestore();
});

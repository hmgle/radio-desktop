// @vitest-environment jsdom
import { StrictMode } from "react";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type {
  PodcastBookmark,
  PodcastChapter,
  PodcastEpisodeDetail,
  PodcastFeed,
  PodcastTranscriptCue,
} from "../../mygo";

const serviceMock = vi.hoisted(() => ({
  nextCaptionPublisher: vi.fn().mockResolvedValue(1),
  getCaptionOverlayState: vi.fn().mockResolvedValue({ open: false, locked: false }),
  podcastListFeeds: vi.fn().mockResolvedValue([]),
  podcastRefresh: vi.fn().mockResolvedValue([]),
  podcastLibrary: vi.fn().mockResolvedValue({ items: [], total: 0, offset: 0, hasMore: false }),
  podcastListQueue: vi.fn().mockResolvedValue([]),
  podcastQueueMove: vi.fn().mockResolvedValue(undefined),
  podcastQueueRemove: vi.fn().mockResolvedValue(undefined),
  podcastQueueClear: vi.fn().mockResolvedValue(undefined),
  podcastListDownloads: vi.fn().mockResolvedValue([]),
  podcastDownloadStats: vi.fn().mockResolvedValue({
    downloads: 1,
    completed: 1,
    bytes: 1024 * 1024,
    availableBytes: 1024 * 1024 * 1024,
    directory: "/tmp/podcasts",
  }),
  podcastDownloadCancel: vi.fn().mockResolvedValue(undefined),
  podcastDownloadRemove: vi.fn().mockResolvedValue(undefined),
  podcastCategories: vi.fn().mockResolvedValue([
    { id: "1318", slug: "technology", labelEn: "Technology", labelZh: "科技" },
  ]),
  podcastCharts: vi.fn().mockResolvedValue({ items: [], country: "us", random: false }),
  podcastSearch: vi.fn().mockResolvedValue([]),
  podcastSearchGrouped: vi.fn().mockResolvedValue({
    query: "",
    country: "US",
    topResults: [],
    shows: [],
    channels: [],
    episodes: [],
  }),
  podcastChannelShows: vi.fn().mockResolvedValue([]),
  podcastBrowseShow: vi.fn(),
  podcastPlayTransient: vi.fn(),
  podcastPreview: vi.fn(),
  podcastSubscribe: vi.fn(),
  podcastMarkEpisodes: vi.fn().mockResolvedValue(1),
  podcastDismissInbox: vi.fn().mockResolvedValue(undefined),
  podcastChapters: vi.fn().mockResolvedValue([]),
  podcastListBookmarks: vi.fn().mockResolvedValue([]),
  podcastAddBookmark: vi.fn(),
  podcastDeleteBookmark: vi.fn().mockResolvedValue(undefined),
  podcastLoadTranscript: vi.fn().mockResolvedValue([]),
  podcastImportTranscriptDialog: vi.fn().mockResolvedValue([]),
  podcastImportOPMLDialog: vi.fn().mockResolvedValue({ total: 0, imported: 0, failed: 0, cancelled: true, results: [] }),
  podcastExportOPMLDialog: vi.fn().mockResolvedValue(0),
  setSleepTimer: vi.fn().mockResolvedValue({ deadline: Date.now() + 900_000, mode: "timer", generation: 1, expired: false }),
  setSleepTimerEnd: vi.fn().mockResolvedValue({ deadline: 0, mode: "end", generation: 2, expired: false }),
  setLastSource: vi.fn().mockResolvedValue(undefined),
}));

vi.mock("mygo-runtime", () => ({
  currentWindow: { setTitle: vi.fn().mockResolvedValue(undefined) },
  isMyGo: () => false,
  onLocaleChange: () => () => {},
}));

vi.mock("../../mygo", () => ({
  Service: serviceMock,
  events: {
    overlayState: { on: vi.fn(() => () => {}) },
    sleepTimerChanged: { on: vi.fn(() => () => {}) },
    podcastBookmarksChanged: { on: vi.fn(() => () => {}) },
    podcastChanged: { on: vi.fn(() => () => {}) },
    podcastDownloadProgress: { on: vi.fn(() => () => {}) },
  },
}));

vi.mock("../../player", () => ({
  player: {
    stop: vi.fn(),
    playVod: vi.fn(),
    seek: vi.fn(),
    skipBy: vi.fn(),
    setPlaybackRate: vi.fn(),
    setMuted: vi.fn(),
    setVolume: vi.fn(),
    getCurrentTimeSec: vi.fn(() => 42),
    getDurationSec: vi.fn(() => 600),
    isMuted: vi.fn(() => false),
  },
}));

import { useRadio } from "../../store";
import { usePodcast } from "../../stores/podcast";
import { usePlaybackTime } from "../../stores/playbackTime";
import { PodcastView } from "./PodcastView";
import { PodcastBrowseShowDetail } from "./PodcastBrowseShowDetail";
import { PodcastSubscriptions } from "./PodcastSubscriptions";
import { PodcastShowDetail } from "./PodcastShowDetail";
import { AddPodcastDialog, PodcastPreviewDialog } from "./PodcastDialogs";
import { PlayerBar } from "../PlayerBar";
import { NowPlayingLayer } from "../NowPlayingLayer";
import { SleepTimerControl } from "../SleepTimerControl";
import App from "../../App";

const sampleFeed: PodcastFeed = {
  id: "feed-1",
  url: "https://example.org/rss.xml",
  title: "Go Time",
  author: "Changelog",
  description: "Weekly Go podcast",
  image: "",
  website: "https://gotime.fm",
  subscribed: true,
  failures: 0,
  revision: 1,
  unplayedCount: 1,
  episodeCount: 2,
};

const sampleEpisode: PodcastEpisodeDetail = {
  id: "ep-1",
  feedId: "feed-1",
  guid: "guid-1",
  title: "Episode 1: Pure Go Audio",
  published: "2026-01-15T10:00:00Z",
  description: "Full show notes paragraph.",
  website: "https://example.org/ep1",
  url: "https://example.org/ep1.mp3",
  mime: "audio/mpeg",
  bytes: 123456,
  durationMs: 600_000,
  positionMs: 120_000,
  completed: false,
  sourceOrder: 0,
  feedTitle: "Go Time",
  feedAuthor: "Changelog",
  feedImage: "",
  saved: false,
  queued: false,
  inInbox: true,
  offlineAvailable: false,
};

beforeEach(() => {
  vi.clearAllMocks();
  useRadio.setState({
    source: "podcast-subscriptions",
    mediaKind: "radio",
    station: null,
    episode: null,
    podcastEphemeral: false,
    podcastSubscriptionUrl: "",
    podcastTransientRequest: null,
    playState: "idle",
    nowPlayingOpen: false,
    muted: false,
    skipBack: 15,
    skipForward: 30,
    sleepTimer: { deadline: 0, mode: "", generation: 0, expired: false },
    playPodcastEpisode: vi.fn().mockResolvedValue(undefined),
    togglePlay: vi.fn(),
    seekPodcast: vi.fn(),
    skipPodcast: vi.fn(),
    setPodcastRate: vi.fn(),
    toggleMute: vi.fn(),
    setSleepTimerEnd: vi.fn().mockResolvedValue(undefined),
  });
  usePodcast.setState({
    feeds: [sampleFeed],
    feedsLoading: false,
    selectedFeedId: null,
    showEpisodes: [],
    showTotal: 0,
    libraryView: "inbox",
    libraryItems: [],
    libraryTotal: 0,
    queue: [],
    downloads: [],
    downloadStats: null,
    categories: [{ id: "1318", slug: "technology", labelEn: "Technology", labelZh: "科技" }],
    discoverItems: [],
    discoverSearch: null,
    discoverViewSeq: 0,
    discoverChartVisibleCount: 24,
    discoverChartScrollTop: 0,
    discoverChartScrollViewSeq: -1,
    discoverChartAnchorId: "",
    discoverChartAnchorWidth: 0,
    discoverChartFocusAnchor: false,
    discoverChartHideSubscribed: false,
    discoverMode: "charts",
    discoverLoading: false,
    discoverError: "",
    discoverQuery: "",
    discoverCategory: "",
    activeChannel: null,
    activeChannelShows: [],
    activeChannelLoading: false,
    activeChannelError: "",
    browseShowUrl: "",
    browseShowData: null,
    browseShowLoading: false,
    browseShowLoadingAll: false,
    browseShowError: "",
    browseShowSubscribing: false,
    subscribingUrls: {},
    previewOpen: false,
    previewLoading: false,
    previewError: "",
    previewData: null,
    showSettingsFeedId: null,
    showSettings: null,
    chaptersEpisodeId: "",
    chapters: [],
    bookmarksEpisodeId: "",
    bookmarks: [],
    transcriptEpisodeId: "",
    transcript: [],
    transcriptError: "",
  });
  usePlaybackTime.setState({ currentTime: 120, duration: 600, bufferedEnd: 300, playbackRate: 1.5, seeking: false });
});

afterEach(() => {
  cleanup();
});

describe("PodcastView and podcast dialogs", () => {
  it("renders subscriptions and opens show detail on click", async () => {
    serviceMock.podcastListFeeds.mockResolvedValue([sampleFeed]);
    serviceMock.podcastLibrary.mockResolvedValue({
      items: [sampleEpisode],
      total: 1,
      offset: 0,
      hasMore: false,
      feedTitle: sampleFeed.title,
    });
    render(<PodcastView />);
    expect(screen.getByText("Go Time")).toBeTruthy();
    fireEvent.click(screen.getByText("Go Time"));
    await waitFor(() => {
      expect(screen.getByText("Episode 1: Pure Go Audio")).toBeTruthy();
    });
  });

  it("opens preview modal from AddPodcastDialog", async () => {
    serviceMock.podcastListFeeds.mockResolvedValue([sampleFeed]);
    serviceMock.podcastPreview.mockResolvedValue({
      feed: sampleFeed,
      episodes: [sampleEpisode],
      subscriptionUrl: sampleFeed.url,
      candidateUrls: [],
    });
    const onClose = vi.fn();
    render(
      <>
        <PodcastView />
        <AddPodcastDialog onClose={onClose} />
        <PodcastPreviewDialog />
      </>,
    );
    fireEvent.change(screen.getByPlaceholderText("https://example.org/feed.xml"), {
      target: { value: "https://example.org/rss.xml" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Preview" }));
    expect(onClose).toHaveBeenCalledOnce();
    await waitFor(() => {
      expect(screen.getByText("Weekly Go podcast")).toBeTruthy();
      expect(screen.getByText("1 episode")).toBeTruthy();
    });
  });

  it("shows plural and truncated episode count labels in preview dialog", async () => {
    const multipleEpisodes = Array.from({ length: 3 }, (_, idx) => ({
      ...sampleEpisode,
      id: `ep-m-${idx + 1}`,
      guid: `guid-m-${idx + 1}`,
      title: `Multi Episode ${idx + 1}`,
    }));
    usePodcast.setState({
      previewOpen: true,
      previewLoading: false,
      previewError: "",
      previewData: {
        feed: sampleFeed,
        episodes: multipleEpisodes,
        episodesTruncated: false,
        subscriptionUrl: sampleFeed.url,
      },
    });
    const { rerender } = render(<PodcastPreviewDialog />);
    expect(screen.getByText("3 episodes")).toBeTruthy();

    const eightEpisodes = Array.from({ length: 8 }, (_, idx) => ({
      ...sampleEpisode,
      id: `ep-${idx + 1}`,
      guid: `guid-${idx + 1}`,
      title: `Episode ${idx + 1}`,
    }));
    usePodcast.setState({
      previewOpen: true,
      previewLoading: false,
      previewError: "",
      previewData: {
        feed: sampleFeed,
        episodes: eightEpisodes,
        episodesTruncated: true,
        subscriptionUrl: sampleFeed.url,
      },
    });
    rerender(<PodcastPreviewDialog />);
    expect(screen.getByText("8+ episodes")).toBeTruthy();
    expect(screen.getByText("Episode 1")).toBeTruthy();
    expect(screen.getByText("Episode 8")).toBeTruthy();
  });

  it("renders queue items and supports clearing the queue", async () => {
    const q: PodcastEpisodeDetail[] = [
      { ...sampleEpisode, queued: true },
      { ...sampleEpisode, id: "ep-2", title: "Episode 2", queued: true },
    ];
    serviceMock.podcastListQueue.mockResolvedValue(q);
    useRadio.setState({ source: "podcast-queue" });
    usePodcast.setState({ queue: q });
    render(<PodcastView />);
    await waitFor(() => {
      expect(screen.getByText("Episode 1: Pure Go Audio")).toBeTruthy();
      expect(screen.getByText("Episode 2")).toBeTruthy();
    });
    fireEvent.click(screen.getByRole("button", { name: "Clear queue" }));
    fireEvent.click(screen.getByRole("button", { name: "Clear" }));
    await waitFor(() => expect(serviceMock.podcastQueueClear).toHaveBeenCalledOnce());
  });

  it("renders offline downloads list and confirms removing completed download", async () => {
    const dl: PodcastEpisodeDetail = {
      ...sampleEpisode,
      downloadState: "complete",
      downloadBytes: 1024 * 1024,
      downloadTotalBytes: 1024 * 1024,
      offlineAvailable: true,
    };
    serviceMock.podcastListDownloads.mockResolvedValue([dl]);
    useRadio.setState({ source: "podcast-downloads" });
    usePodcast.setState({ downloads: [dl] });
    render(<PodcastView />);
    await waitFor(() => {
      expect(screen.getByText("Episode 1: Pure Go Audio")).toBeTruthy();
    });
    fireEvent.click(screen.getByRole("button", { name: "Remove audio" }));
    expect(screen.getByText(/Delete the downloaded audio file/i)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Remove audio" }));
    await waitFor(() => expect(serviceMock.podcastDownloadRemove).toHaveBeenCalledWith("ep-1"));
  });
});

describe("Podcast PlayerBar, NowPlayingLayer and SleepTimer", () => {
  it("renders podcast transport controls in PlayerBar and dispatches skip/speed/mute", () => {
    useRadio.setState({
      mediaKind: "podcast",
      episode: sampleEpisode,
      playState: "playing",
      muted: false,
    });
    render(<PlayerBar />);
    expect(screen.getByText("Episode 1: Pure Go Audio")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Back 15s" }));
    expect(useRadio.getState().skipPodcast).toHaveBeenCalledWith(-15);
    fireEvent.click(screen.getByRole("button", { name: "Forward 30s" }));
    expect(useRadio.getState().skipPodcast).toHaveBeenCalledWith(30);
    fireEvent.click(screen.getByRole("button", { name: "Playback speed" }));
    expect(useRadio.getState().setPodcastRate).toHaveBeenCalledWith(1.75);
    fireEvent.click(screen.getByRole("button", { name: "Mute" }));
    expect(useRadio.getState().toggleMute).toHaveBeenCalledOnce();
  });

  it("renders EpisodeDetails with chapters, bookmarks and synced subtitles in NowPlayingLayer", async () => {
    const chapters: PodcastChapter[] = [
      { positionMs: 0, title: "Intro" },
      { positionMs: 100_000, title: "Main Topic" },
    ];
    const bookmarks: PodcastBookmark[] = [
      { id: "bm-1", episodeId: "ep-1", positionMs: 90_000, note: "Great quote" },
    ];
    const transcript: PodcastTranscriptCue[] = [
      { startMs: 0, endMs: 60_000, text: "Welcome to Go Time." },
      { startMs: 100_000, endMs: 150_000, text: "Pure Go podcasts work offline." },
    ];
    serviceMock.podcastChapters.mockResolvedValue(chapters);
    serviceMock.podcastListBookmarks.mockResolvedValue(bookmarks);
    serviceMock.podcastLoadTranscript.mockResolvedValue(transcript);

    useRadio.setState({
      mediaKind: "podcast",
      episode: sampleEpisode,
      playState: "playing",
      nowPlayingOpen: true,
    });

    render(<NowPlayingLayer />);
    const dialog = screen.getByRole("dialog");
    expect(dialog.getAttribute("data-now-playing")).toBe("true");
    expect(screen.getByText("Full show notes paragraph.")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /Chapters/i }));
    await waitFor(() => expect(screen.getByText("Main Topic")).toBeTruthy());
    fireEvent.click(screen.getByText("Main Topic"));
    expect(useRadio.getState().seekPodcast).toHaveBeenCalledWith(100);

    fireEvent.click(screen.getByRole("button", { name: /Bookmarks/i }));
    await waitFor(() => expect(screen.getByText("Great quote")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: /Subtitles/i }));
    await waitFor(() => expect(screen.getByText("Pure Go podcasts work offline.")).toBeTruthy());
    fireEvent.click(screen.getByText("Welcome to Go Time."));
    expect(useRadio.getState().seekPodcast).toHaveBeenCalledWith(0);
  });

  it("shows End of episode sleep timer option only for active podcast playback, not armed/ready", () => {
    useRadio.setState({ mediaKind: "podcast", episode: sampleEpisode, playState: "ready", sessionId: 0 });
    const { rerender } = render(<SleepTimerControl />);
    expect(screen.queryByRole("option", { name: "End of episode" })).toBeNull();

    useRadio.setState({ mediaKind: "podcast", episode: sampleEpisode, playState: "playing", sessionId: 1 });
    rerender(<SleepTimerControl />);
    const select = screen.getByRole("combobox", { name: "Sleep timer" });
    fireEvent.change(select, { target: { value: "end" } });
    expect(useRadio.getState().setSleepTimerEnd).toHaveBeenCalledOnce();
  });

  it("shows PodcastPreviewDialog when adding a podcast from Radio view and focuses visible search on Ctrl+F", async () => {
    serviceMock.podcastPreview.mockResolvedValue({
      feed: sampleFeed,
      episodes: [sampleEpisode],
      subscriptionUrl: sampleFeed.url,
      candidateUrls: [],
    });
    serviceMock.podcastListFeeds.mockResolvedValue([sampleFeed]);

    useRadio.setState({
      source: "all",
      init: vi.fn().mockResolvedValue(undefined),
      dialog: "add-podcast",
      settingsOpen: false,
      nowPlayingOpen: false,
    });
    render(<App />);
    const input = screen.getByPlaceholderText("https://example.org/feed.xml");
    fireEvent.change(input, { target: { value: sampleFeed.url } });
    fireEvent.click(screen.getByRole("button", { name: "Preview" }));
    await waitFor(() => {
      expect(usePodcast.getState().previewOpen).toBe(true);
      expect(screen.getByText("Weekly Go podcast")).toBeTruthy();
    });

    // Close preview, switch to podcast subscriptions, press Ctrl+F -> focuses visible podcast search input (not hidden FilterBar).
    usePodcast.getState().closePreview();
    useRadio.setState({ source: "podcast-subscriptions" });
    await waitFor(() => expect(screen.getByPlaceholderText("Filter subscriptions…")).toBeTruthy());
    fireEvent.keyDown(document, { key: "f", ctrlKey: true });
    await waitFor(() => {
      expect(document.activeElement).toBe(screen.getByPlaceholderText("Filter subscriptions…"));
    });
  });

  it("handles stale bookmark writes during episode switch without infinite re-render or reverting episode", async () => {
    useRadio.setState({ mediaKind: "podcast", episode: sampleEpisode, playState: "playing", nowPlayingOpen: true });
    render(<NowPlayingLayer />);
    await act(async () => {});

    let resolveAdd!: (bm: PodcastBookmark) => void;
    serviceMock.podcastAddBookmark.mockImplementationOnce(() => new Promise((r) => { resolveAdd = r; }));
    const task = usePodcast.getState().addBookmark(sampleEpisode.id, 123_000, "old ep note");

    await act(async () => {
      useRadio.setState({ episode: { ...sampleEpisode, id: "ep-2", title: "Episode 2" } });
    });
    fireEvent.click(screen.getByRole("button", { name: /Bookmarks/i }));
    await act(async () => {
      resolveAdd({ id: "bm-old", episodeId: sampleEpisode.id, positionMs: 123_000, note: "old ep note" });
      await task;
    });
    expect(usePodcast.getState().bookmarksEpisodeId).toBe("ep-2");
  });

  it("renders categorized Discover search sections with wheel/arrow horizontal scrolling and channel drilldown", async () => {
    const shows = Array.from({ length: 5 }, (_, i) => ({
      collectionId: String(100 + i),
      collectionName: `Tech Show ${i + 1}`,
      artistId: "777",
      artistName: "Tech Network",
      feedUrl: `https://example.test/show-${i + 1}.xml`,
      primaryGenreName: "Technology",
    }));
    const channel = {
      id: "id:777",
      artistId: "777",
      name: "Tech Network",
      showCount: 5,
      shows,
    };
    const episodes = [
      {
        trackId: "ep-901",
        trackName: "Deep Dive into Distributed Audio",
        collectionId: "100",
        collectionName: "Tech Show 1",
        feedUrl: "https://example.test/show-1.xml",
        description: "Exploring modern podcast streaming pipelines.",
        published: "2026-12-10T10:00:00Z",
        durationMs: 1_800_000,
      },
    ];
    serviceMock.podcastSearchGrouped.mockResolvedValue({
      query: "Tech",
      country: "US",
      topResults: [
        { kind: "show", show: shows[0] },
        { kind: "channel", channel },
        { kind: "episode", episode: episodes[0] },
      ],
      shows,
      channels: [channel],
      episodes,
    });
    serviceMock.podcastChannelShows.mockResolvedValue([
      ...shows,
      {
        collectionId: "200",
        collectionName: "Extra Network Show",
        artistId: "777",
        artistName: "Tech Network",
        feedUrl: "https://example.test/extra.xml",
      },
    ]);

    useRadio.setState({ source: "podcast-discover" });
    render(<PodcastView />);

    const searchInput = screen.getByPlaceholderText("Search Apple Podcasts…");
    fireEvent.change(searchInput, { target: { value: "Tech" } });
    fireEvent.submit(searchInput.closest("form")!);

    await waitFor(() => {
      expect(screen.getByRole("heading", { name: "Top Results" })).toBeTruthy();
      expect(screen.getByRole("heading", { name: "Shows" })).toBeTruthy();
      expect(screen.getByRole("heading", { name: "Channels" })).toBeTruthy();
      expect(screen.getByRole("heading", { name: "Episodes" })).toBeTruthy();
    });

    // Verify section ordering: Top Results -> Shows -> Channels -> Episodes.
    const headings = screen.getAllByRole("heading", { level: 2 }).map((el) => el.textContent);
    expect(headings).toEqual(["Top Results", "Shows", "Channels", "Episodes"]);
    expect(screen.getByText("Exploring modern podcast streaming pipelines.")).toBeTruthy();

    // Simulate horizontal overflow on the Shows shelf to verify wheel scrolling & indicator arrows.
    const showsSection = screen.getByRole("region", { name: "Shows" });
    const scroller = showsSection.querySelector('[data-shelf-scroller="true"]') as HTMLDivElement;
    expect(scroller).toBeTruthy();
    Object.defineProperty(scroller, "clientWidth", { value: 400, configurable: true });
    Object.defineProperty(scroller, "scrollWidth", { value: 1200, configurable: true });
    scroller.scrollLeft = 0;
    fireEvent(window, new Event("resize"));

    // Right indicator arrow appears; left does not at scrollLeft = 0.
    const rightBtn = await screen.findByRole("button", { name: "Shows: Scroll right" });
    expect(screen.queryByRole("button", { name: "Shows: Scroll left" })).toBeNull();

    // Clicking right arrow advances scrollLeft and reveals left arrow.
    fireEvent.click(rightBtn);
    expect(scroller.scrollLeft).toBeGreaterThan(0);
    expect(screen.getByRole("button", { name: "Shows: Scroll left" })).toBeTruthy();

    // Vertical mouse wheel scrolls horizontally while inside bounds and cancels vertical default.
    const beforeWheel = scroller.scrollLeft;
    const wheelDown = new WheelEvent("wheel", { deltaY: 120, cancelable: true });
    scroller.dispatchEvent(wheelDown);
    expect(wheelDown.defaultPrevented).toBe(true);
    expect(scroller.scrollLeft).toBe(beforeWheel + 120);

    // At the left boundary, upward wheel is NOT prevented so vertical page scrolling continues.
    scroller.scrollLeft = 0;
    const wheelUpAtStart = new WheelEvent("wheel", { deltaY: -120, cancelable: true });
    scroller.dispatchEvent(wheelUpAtStart);
    expect(wheelUpAtStart.defaultPrevented).toBe(false);

    // Clicking "See all" expands Shows into a full grid, then "Collapse" restores the shelf.
    fireEvent.click(screen.getByRole("button", { name: "See all" }));
    expect(showsSection.querySelector('[data-shelf-scroller="true"]')).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Collapse" }));
    expect(showsSection.querySelector('[data-shelf-scroller="true"]')).toBeTruthy();

    // Clicking "View channel" drills down into the publisher's full show list and supports going back.
    const viewButtons = screen.getAllByRole("button", { name: /View channel/i });
    fireEvent.click(viewButtons[0]!);
    await waitFor(() => {
      expect(serviceMock.podcastChannelShows).toHaveBeenCalledWith("777", "US", 50);
      expect(screen.getByText("Extra Network Show")).toBeTruthy();
    });
    fireEvent.click(screen.getByRole("button", { name: /Back to results/i }));
    await waitFor(() => {
      expect(screen.getByRole("heading", { name: "Top Results" })).toBeTruthy();
    });
  });

  it("resets Discover scroll position on view/channel transitions, surfaces partial channel lookup errors, and avoids error + empty-state collision", async () => {
    const showA = {
      collectionId: "101",
      collectionName: "NPR News Now",
      artistId: "125443881",
      artistName: "NPR",
      feedUrl: "https://feeds.npr.org/500005/podcast.xml",
    };
    const channel = {
      id: "id:125443881",
      artistId: "125443881",
      name: "NPR",
      showCount: 1,
      shows: [showA],
    };
    serviceMock.podcastSearchGrouped
      .mockResolvedValueOnce({
        query: "NPR",
        country: "US",
        topResults: [{ kind: "show", show: showA }],
        shows: [showA],
        channels: [channel],
        episodes: [],
      })
      .mockRejectedValueOnce(new Error("radio:podcastRateLimited"));
    serviceMock.podcastChannelShows.mockRejectedValueOnce(new Error("radio:podcastRateLimited"));

    useRadio.setState({ source: "podcast-discover" });
    render(<PodcastView />);

    const searchInput = screen.getByPlaceholderText("Search Apple Podcasts…");
    fireEvent.change(searchInput, { target: { value: "NPR" } });
    fireEvent.submit(searchInput.closest("form")!);

    await waitFor(() => expect(screen.getByRole("heading", { name: "Channels" })).toBeTruthy());

    // Deep-scroll the shared Discover container, then enter channel -> scroll resets to 0 and partial error is visible.
    const scroller = document.querySelector('[data-discover-scroller="true"]') as HTMLDivElement;
    expect(scroller).toBeTruthy();
    scroller.scrollTop = 520;
    fireEvent.click(screen.getByRole("button", { name: /View channel/i }));

    await waitFor(() => {
      expect(screen.getByText(/Could not load the full channel catalog/i)).toBeTruthy();
      expect(screen.getByText("1 show")).toBeTruthy();
      expect(screen.getByText("NPR News Now")).toBeTruthy();
      expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
    });
    expect(scroller.scrollTop).toBe(0);

    // Scroll again inside channel, then go back -> scroll resets to 0.
    scroller.scrollTop = 340;
    fireEvent.click(screen.getByRole("button", { name: /Back to results/i }));
    await waitFor(() => expect(screen.getByRole("heading", { name: "Top Results" })).toBeTruthy());
    expect(scroller.scrollTop).toBe(0);

    // Subscribe while scrolled down -> must NOT reset scrollTop.
    scroller.scrollTop = 260;
    serviceMock.podcastSubscribe.mockResolvedValueOnce({ ...sampleFeed, id: "feed-npr", url: showA.feedUrl });
    serviceMock.podcastListFeeds.mockResolvedValueOnce([{ ...sampleFeed, id: "feed-npr", url: showA.feedUrl }]);
    await act(async () => {
      await usePodcast.getState().confirmSubscribe(showA.feedUrl);
    });
    expect(scroller.scrollTop).toBe(260);

    // New search fails -> resets scroll, clears stale NPR results, shows error alert ONLY (no "No matching..." text).
    fireEvent.change(searchInput, { target: { value: "Broken Query" } });
    fireEvent.submit(searchInput.closest("form")!);
    await waitFor(() => {
      expect(screen.getByRole("alert")).toBeTruthy();
    });
    expect(scroller.scrollTop).toBe(0);
    expect(screen.queryByText("NPR News Now")).toBeNull();
    expect(screen.queryByText(/No matching shows, channels, or episodes found/i)).toBeNull();
  });

  it("does not cancel or duplicate an in-flight Surprise Me request when switching tabs under StrictMode", async () => {
    let resolveRandom!: (v: { items: { collectionId: string; collectionName: string; artistName: string }[]; country: string; random: boolean }) => void;
    serviceMock.podcastCharts.mockImplementationOnce(
      () => new Promise((r) => { resolveRandom = r; }),
    );

    useRadio.setState({ source: "podcast-discover" });
    usePodcast.setState({
      discoverMode: "charts",
      discoverItems: [{ collectionId: "1", collectionName: "Existing Chart", artistName: "Host" }],
      discoverLoading: false,
    });

    render(
      <StrictMode>
        <PodcastView />
      </StrictMode>,
    );

    fireEvent.click(screen.getByRole("button", { name: "Surprise me" }));
    expect(serviceMock.podcastCharts).toHaveBeenCalledTimes(1);
    expect(serviceMock.podcastCharts).toHaveBeenLastCalledWith("", "", 200, true);

    // Switch away to Subscriptions and back to Discover while Surprise Me is still loading.
    act(() => {
      useRadio.getState().setSource("podcast-subscriptions");
    });
    act(() => {
      useRadio.getState().setSource("podcast-discover");
    });

    expect(serviceMock.podcastCharts).toHaveBeenCalledTimes(1);

    await act(async () => {
      resolveRandom({
        country: "US",
        random: true,
        items: [{ collectionId: "42", collectionName: "Surprise Pick", artistName: "Lucky Host" }],
      });
    });

    await waitFor(() => expect(screen.getByText("Surprise Pick")).toBeTruthy());
    expect(serviceMock.podcastCharts).toHaveBeenCalledTimes(1);
    expect(usePodcast.getState().discoverMode).toBe("random");
  });

  it("plays search episodes directly and browses/plays unsubscribed shows inline in Discover", async () => {
    const show = {
      collectionId: "501",
      collectionName: "Unfollowed Pod",
      artistName: "Indie Host",
      feedUrl: "https://example.test/unfollowed.xml",
      collectionViewUrl: "https://podcasts.apple.com/cn/podcast/unfollowed/id501?uo=4",
    };
    const ep = {
      trackId: "9001",
      trackName: "Direct Play Search Episode",
      collectionId: "501",
      collectionName: "Unfollowed Pod",
      feedUrl: "https://example.test/unfollowed.xml",
      collectionViewUrl: "https://podcasts.apple.com/cn/podcast/unfollowed/id501?uo=4",
      episodeUrl: "https://cdn.example.test/direct.mp3",
      description: "Play straight from search.",
      published: "2026-12-11T10:00:00Z",
      durationMs: 1_200_000,
    };
    serviceMock.podcastSearchGrouped.mockResolvedValueOnce({
      query: "Unfollowed",
      country: "US",
      topResults: [{ kind: "episode", episode: ep }],
      shows: [show],
      channels: [],
      episodes: [ep],
    });
    serviceMock.podcastPlayTransient.mockResolvedValue({
      sessionId: 42,
      episode: {
        ...sampleEpisode,
        id: "ephemeral:1234",
        feedId: "",
        title: ep.trackName,
        feedTitle: ep.collectionName,
        url: ep.episodeUrl,
      },
      showSettings: {
        speed: 0,
        sort: "",
        skipBack: 15,
        skipForward: 15,
        skipIntro: 0,
        skipOutro: 0,
        completionSeconds: 0,
        autoDownload: false,
        autoCleanup: false,
      },
      playUrl: ep.episodeUrl,
      offline: false,
      ephemeral: true,
      subscriptionUrl: ep.feedUrl,
      startMs: 0,
      rate: 1,
      skipBack: 15,
      skipForward: 15,
    });
    serviceMock.podcastBrowseShow
      .mockResolvedValueOnce({
        feed: { ...sampleFeed, id: "", subscribed: false, url: show.feedUrl, title: show.collectionName, author: show.artistName },
        episodes: [
          {
            ...sampleEpisode,
            id: "",
            guid: "u-1",
            title: "Show Detail Episode 1",
            description: "First episode show notes",
            url: "https://cdn.example.test/u1.mp3",
          },
        ],
        episodesTruncated: true,
        subscriptionUrl: show.feedUrl,
      })
      .mockResolvedValueOnce({
        feed: { ...sampleFeed, id: "", subscribed: false, url: show.feedUrl, title: show.collectionName, author: show.artistName },
        episodes: [
          {
            ...sampleEpisode,
            id: "",
            guid: "u-1",
            title: "Show Detail Episode 1",
            description: "First episode show notes",
            url: "https://cdn.example.test/u1.mp3",
          },
          {
            ...sampleEpisode,
            id: "",
            guid: "u-2",
            title: "Show Detail Episode 2",
            description: "Older episode show notes",
            url: "https://cdn.example.test/u2.mp3",
          },
        ],
        episodesTruncated: false,
        subscriptionUrl: show.feedUrl,
      });

    useRadio.setState({ source: "podcast-discover" });
    usePodcast.setState({ browseShowUrl: "", browseShowData: null });
    render(<PodcastView />);

    const searchInput = screen.getByPlaceholderText("Search Apple Podcasts…");
    fireEvent.change(searchInput, { target: { value: "Unfollowed" } });
    fireEvent.submit(searchInput.closest("form")!);

    await waitFor(() => expect(screen.getAllByText("Direct Play Search Episode").length).toBeGreaterThan(0));

    // Direct play from Discover search result calls podcastPlayTransient.
    const playButtons = screen.getAllByRole("button", { name: "Play" });
    fireEvent.click(playButtons[0]!);
    await waitFor(() => {
      expect(serviceMock.podcastPlayTransient).toHaveBeenCalledWith(
        expect.objectContaining({
          title: "Direct Play Search Episode",
          url: "https://cdn.example.test/direct.mp3",
          feedUrl: show.feedUrl,
        }),
      );
    });

    // Clicking "View show" opens inline PodcastBrowseShowDetail without modal, passing Apple fallback URL.
    const viewButtons = screen.getAllByRole("button", { name: "View show" });
    fireEvent.click(viewButtons[0]!);
    await waitFor(() => {
      expect(serviceMock.podcastBrowseShow).toHaveBeenCalledWith(
        show.feedUrl,
        show.collectionViewUrl,
        50,
      );
      expect(screen.getByText("Show Detail Episode 1")).toBeTruthy();
      expect(screen.getByRole("button", { name: "Load all episodes" })).toBeTruthy();
    });

    // Loading all episodes fetches full list.
    fireEvent.click(screen.getByRole("button", { name: "Load all episodes" }));
    await waitFor(() => {
      expect(serviceMock.podcastBrowseShow).toHaveBeenLastCalledWith(
        show.feedUrl,
        show.collectionViewUrl,
        0,
      );
      expect(screen.getByText("Show Detail Episode 2")).toBeTruthy();
    });

    // Clicking an episode in inline browse view triggers transient playback.
    fireEvent.click(screen.getByText("Show Detail Episode 2"));
    await waitFor(() => {
      expect(serviceMock.podcastPlayTransient).toHaveBeenLastCalledWith(
        expect.objectContaining({
          title: "Show Detail Episode 2",
          url: "https://cdn.example.test/u2.mp3",
        }),
      );
    });

    // Going back returns to search results.
    fireEvent.click(screen.getByRole("button", { name: /Back to results/i }));
    await waitFor(() => expect(screen.getByRole("heading", { name: "Top Results" })).toBeTruthy());

    // Quick "+" subscribe button on the show card subscribes directly without opening the detail view.
    serviceMock.podcastSubscribe.mockResolvedValueOnce({
      ...sampleFeed,
      id: "feed-501",
      url: show.feedUrl,
      title: show.collectionName,
      subscribed: true,
    });
    serviceMock.podcastListFeeds.mockResolvedValueOnce([
      { ...sampleFeed, id: "feed-501", url: show.feedUrl, title: show.collectionName, subscribed: true },
    ]);
    fireEvent.click(screen.getByRole("button", { name: "Subscribe" }));
    await waitFor(() => {
      expect(serviceMock.podcastSubscribe).toHaveBeenCalledWith(show.feedUrl);
      expect(screen.getAllByRole("button", { name: /Subscribed/i }).length).toBeGreaterThan(0);
    });
    expect(usePodcast.getState().browseShowUrl).toBe("");
  });

  it("highlights and toggles pause on a Discover episode when backend resolves a local episode with a different URL", async () => {
    const dirEp = {
      trackId: "7001",
      trackName: "Matched Episode",
      episodeGuid: "guid-matched-1",
      collectionId: "700",
      collectionName: "Subscribed Pod",
      feedUrl: "https://example.org/rss.xml",
      episodeUrl: "https://apple-proxy.example.org/ep1-tracking.mp3",
      localFeedId: "feed-1",
    };
    serviceMock.podcastSearchGrouped.mockResolvedValueOnce({
      query: "Matched",
      country: "US",
      topResults: [{ kind: "episode", episode: dirEp }],
      shows: [],
      channels: [],
      episodes: [dirEp],
    });
    // Backend matches local episode whose stored RSS enclosure URL differs from the directory URL.
    serviceMock.podcastPlayTransient.mockResolvedValueOnce({
      sessionId: 77,
      episode: {
        ...sampleEpisode,
        id: "ep-local-1",
        feedId: "feed-1",
        guid: "guid-matched-1",
        title: "Matched Episode",
        url: "https://rss-cdn.example.org/ep1-canonical.mp3",
      },
      showSettings: {
        speed: 0,
        sort: "",
        skipBack: 15,
        skipForward: 15,
        skipIntro: 0,
        skipOutro: 0,
        completionSeconds: 0,
        autoDownload: false,
        autoCleanup: false,
      },
      playUrl: "https://rss-cdn.example.org/ep1-canonical.mp3",
      offline: false,
      ephemeral: false,
      startMs: 0,
      rate: 1,
      skipBack: 15,
      skipForward: 15,
    });

    const togglePlay = vi.fn();
    useRadio.setState({ source: "podcast-discover", togglePlay });
    render(<PodcastView />);

    const searchInput = screen.getByPlaceholderText("Search Apple Podcasts…");
    fireEvent.change(searchInput, { target: { value: "Matched" } });
    fireEvent.submit(searchInput.closest("form")!);
    await waitFor(() => expect(screen.getAllByText("Matched Episode").length).toBeGreaterThan(0));

    // Clicking Play passes episodeGuid and resolves to the local episode with a different URL.
    fireEvent.click(screen.getAllByRole("button", { name: "Play" })[0]!);
    await waitFor(() => {
      expect(serviceMock.podcastPlayTransient).toHaveBeenCalledWith(
        expect.objectContaining({
          guid: "guid-matched-1",
          url: "https://apple-proxy.example.org/ep1-tracking.mp3",
          localFeedId: "feed-1",
        }),
      );
    });

    // Simulate active playback; the Discover card must match and toggle pause instead of replaying.
    act(() => {
      useRadio.setState({ playState: "playing" });
    });
    const pauseButtons = screen.getAllByRole("button", { name: "Pause" });
    expect(pauseButtons.length).toBeGreaterThan(0);
    fireEvent.click(pauseButtons[0]!);
    expect(togglePlay).toHaveBeenCalledOnce();
    expect(serviceMock.podcastPlayTransient).toHaveBeenCalledTimes(1);
  });

  it("handles multi-candidate browse response with null episodes without crashing or showing Subscribe", async () => {
    usePodcast.setState({
      browseShowUrl: "https://example.test/page",
      browseShowData: {
        feed: { ...sampleFeed, id: "", url: "", title: "", author: "", description: "", subscribed: false },
        subscriptionUrl: "https://example.test/page",
        episodes: null as unknown as PodcastEpisodeDetail[],
        candidateUrls: ["https://a.test/rss", "https://b.test/rss"],
      },
      browseShowLoading: false,
      browseShowError: "",
    });

    render(<PodcastBrowseShowDetail />);
    expect(screen.getByText("https://a.test/rss")).toBeTruthy();
    expect(screen.getByText("https://b.test/rss")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Subscribe" })).toBeNull();
    expect(screen.queryByRole("combobox", { name: "Sort order" })).toBeNull();

    expect(await usePodcast.getState().subscribeBrowseShow()).toBeNull();
  });

  it("sorts ascending-order browse feeds newest-first under default newest sort", () => {
    usePodcast.setState({
      browseShowUrl: sampleFeed.url,
      browseShowData: {
        feed: { ...sampleFeed, id: "", subscribed: false },
        subscriptionUrl: sampleFeed.url,
        episodes: [
          { ...sampleEpisode, guid: "ep-old", title: "Older", published: "2026-01-15T10:00:00Z", sourceOrder: 0 },
          { ...sampleEpisode, guid: "ep-new", title: "Latest", published: "2026-12-06T10:00:00Z", sourceOrder: 1 },
        ],
      },
      browseShowLoading: false,
      browseShowError: "",
    });

    const { container } = render(<PodcastBrowseShowDetail />);
    const renderedTitles = () =>
      Array.from(container.querySelectorAll("p[title]")).map((el) => el.getAttribute("title"));

    expect(renderedTitles()).toEqual(["Latest", "Older"]);

    fireEvent.change(screen.getByRole("combobox", { name: "Sort order" }), { target: { value: "oldest" } });
    expect(renderedTitles()).toEqual(["Older", "Latest"]);
  });

  it("labels Apple directory 200-episode cap clearly without claiming a full list or looping Load all", () => {
    const cappedEpisodes = [
      { ...sampleEpisode, guid: "ep-1", title: "Ep 1", published: "2026-12-06T10:00:00Z" },
      { ...sampleEpisode, guid: "ep-2", title: "Ep 2", published: "2026-12-05T10:00:00Z" },
    ];

    // 1. Initial truncated page on a capped directory show labels the cap on the load button.
    usePodcast.setState({
      browseShowUrl: "https://podcasts.apple.com/cn/podcast/id1559695855",
      browseShowData: {
        feed: { ...sampleFeed, id: "", subscribed: false, url: "https://podcasts.apple.com/cn/podcast/id1559695855" },
        subscriptionUrl: "https://podcasts.apple.com/cn/podcast/id1559695855",
        episodes: cappedEpisodes,
        episodesTruncated: true,
        episodesCap: 200,
      },
      browseShowLoading: false,
      browseShowLoadingAll: false,
      browseShowError: "",
    });

    const { rerender } = render(<PodcastBrowseShowDetail />);
    expect(screen.getByText(/2\+ episodes/)).toBeTruthy();
    expect(screen.getByRole("button", { name: "Load more episodes (up to 200)" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Load all episodes" })).toBeNull();

    // 2. After loading up to the directory cap (episodesTruncated=false, episodesCap=200),
    // shows "2+ episodes" + cap notice and hides the load button to prevent infinite loading.
    act(() => {
      usePodcast.setState({
        browseShowData: {
          feed: { ...sampleFeed, id: "", subscribed: false, url: "https://podcasts.apple.com/cn/podcast/id1559695855" },
          subscriptionUrl: "https://podcasts.apple.com/cn/podcast/id1559695855",
          episodes: cappedEpisodes,
          episodesTruncated: false,
          episodesCap: 200,
        },
      });
    });
    rerender(<PodcastBrowseShowDetail />);
    expect(screen.getByText(/2\+ episodes/)).toBeTruthy();
    expect(screen.queryByText(/\b2 episodes\b/)).toBeNull();
    expect(screen.getByText("Showing up to 200 recent episodes (directory limit)")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Load/i })).toBeNull();
  });

  it("displays background syncing status and feed refresh error banner with retry in Subscriptions and ShowDetail", async () => {
    const syncingFeed: PodcastFeed = {
      ...sampleFeed,
      id: "feed-syncing",
      title: "Syncing Show",
      initialSyncPending: true,
      episodeCount: 0,
      unplayedCount: 0,
      error: "",
    };
    const erroredFeed: PodcastFeed = {
      ...sampleFeed,
      id: "feed-errored",
      title: "Errored Show",
      initialSyncPending: true,
      episodeCount: 0,
      unplayedCount: 0,
      error: "radio:podcastHTTP: 503",
    };

    serviceMock.podcastListFeeds.mockResolvedValue([syncingFeed, erroredFeed]);
    usePodcast.setState({
      feeds: [syncingFeed, erroredFeed],
      feedsLoaded: true,
      selectedFeedId: null,
    });

    const { unmount } = render(<PodcastSubscriptions />);
    await waitFor(() => {
      expect(screen.getByText("Syncing…")).toBeTruthy();
      expect(screen.getByText("Syncing Show")).toBeTruthy();
    });
    unmount();

    // Open the syncing show detail: shows syncing banner instead of empty episodes message.
    usePodcast.setState({
      feeds: [syncingFeed, erroredFeed],
      selectedFeedId: syncingFeed.id,
      showEpisodes: [],
      showTotal: 0,
      showLoading: false,
    });
    const { rerender } = render(<PodcastShowDetail />);
    expect(screen.getAllByText("Syncing episodes in the background…").length).toBeGreaterThan(0);
    expect(screen.queryByText("No episodes match the current filter.")).toBeNull();

    // Switch to errored show detail: shows error banner and Retry button triggering refresh.
    act(() => {
      usePodcast.setState({ selectedFeedId: erroredFeed.id });
    });
    rerender(<PodcastShowDetail />);
    expect(screen.getByRole("alert").textContent).toContain("503");
    serviceMock.podcastRefresh.mockResolvedValueOnce([]);
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => {
      expect(serviceMock.podcastRefresh).toHaveBeenCalledWith(erroredFeed.id);
    });
  });

  it("progressively loads Top 200 charts via IntersectionObserver and Load more, supports rank jump, hide subscribed, and restores scroll position", async () => {
    const observers: {
      cb: IntersectionObserverCallback;
      options?: IntersectionObserverInit;
      disconnect: ReturnType<typeof vi.fn>;
    }[] = [];
    const OriginalIO = globalThis.IntersectionObserver;
    const origScrollIntoViewDesc = Object.getOwnPropertyDescriptor(Element.prototype, "scrollIntoView");
    class MockIO implements IntersectionObserver {
      readonly root = null;
      readonly rootMargin = "";
      readonly scrollMargin = "";
      readonly thresholds = [0];
      disconnect = vi.fn();
      observe = vi.fn();
      takeRecords = () => [];
      unobserve = vi.fn();
      constructor(cb: IntersectionObserverCallback, options?: IntersectionObserverInit) {
        observers.push({ cb, options, disconnect: this.disconnect });
      }
    }
    globalThis.IntersectionObserver = MockIO as unknown as typeof IntersectionObserver;

    try {
      const items200 = Array.from({ length: 200 }, (_, i) => ({
        collectionId: String(2000 + i),
        collectionName: `Top Show ${i + 1}`,
        artistName: `Host ${i + 1}`,
        artworkUrl: `https://cdn.example.test/art-${i + 1}.jpg`,
        collectionViewUrl: `https://podcasts.apple.com/us/podcast/id${2000 + i}`,
        chartRank: i + 1,
        localFeedId: i === 0 || i === 104 ? `feed-${i + 1}` : undefined,
      }));
      serviceMock.podcastCharts.mockResolvedValueOnce({
        country: "US",
        random: false,
        items: items200,
      });
      serviceMock.podcastPreview.mockResolvedValue({
        feed: { ...sampleFeed, id: "", subscribed: false, title: "Top Show 102", url: "https://example.test/102.xml" },
        subscriptionUrl: "https://podcasts.apple.com/us/podcast/id2101",
        episodes: [],
      });

      useRadio.setState({ source: "podcast-discover" });
      render(<PodcastView />);

      // Initial render shows 24 of 200 with a single IPC request and lazy-loaded artwork.
      await waitFor(() => expect(screen.getByText("Top Show 1")).toBeTruthy());
      expect(serviceMock.podcastCharts).toHaveBeenCalledTimes(1);
      expect(serviceMock.podcastCharts).toHaveBeenCalledWith("", "", 200, false);
      expect(document.querySelectorAll("[data-chart-card-id]").length).toBe(24);
      expect(screen.getByText("200 shows")).toBeTruthy();
      expect(screen.getByText("Showing 24 of 200")).toBeTruthy();
      const firstImg = document.querySelector("img") as HTMLImageElement;
      expect(firstImg.getAttribute("loading")).toBe("lazy");
      expect(firstImg.getAttribute("decoding")).toBe("async");

      // Observer binds to actual scroll container with 400px prefetch margin.
      expect(observers.length).toBeGreaterThan(0);
      const firstObs = observers[observers.length - 1]!;
      expect(firstObs.options?.root).toBe(document.querySelector('[data-discover-scroller="true"]'));
      expect(firstObs.options?.rootMargin).toBe("0px 0px 400px 0px");

      // Trigger IntersectionObserver -> disconnects old observer and loads next 24 (48 total) without extra IPC call.
      act(() => {
        firstObs.cb([{ isIntersecting: true } as IntersectionObserverEntry], {} as IntersectionObserver);
      });
      await waitFor(() => expect(document.querySelectorAll("[data-chart-card-id]").length).toBe(48));
      expect(firstObs.disconnect).toHaveBeenCalled();
      expect(serviceMock.podcastCharts).toHaveBeenCalledTimes(1);

      // Re-firing the already-disposed observer must be a no-op.
      act(() => {
        firstObs.cb([{ isIntersecting: true } as IntersectionObserverEntry], {} as IntersectionObserver);
      });
      expect(document.querySelectorAll("[data-chart-card-id]").length).toBe(48);

      // Manual "Load more" fallback -> 72 total.
      fireEvent.click(screen.getByRole("button", { name: "Load more" }));
      expect(document.querySelectorAll("[data-chart-card-id]").length).toBe(72);

      // Rank jump to 101–150 expands list to include rank #101, scrolls specifically card #101 (id 2100), and focuses its primary action.
      const jumpBtn = screen.getByRole("button", { name: "101–150" });
      const scrolledCardIds: string[] = [];
      Object.defineProperty(Element.prototype, "scrollIntoView", {
        configurable: true,
        writable: true,
        value: vi.fn(function (this: Element) {
          scrolledCardIds.push(this.getAttribute("data-chart-card-id") ?? "");
        }),
      });
      fireEvent.click(jumpBtn);
      await waitFor(() => expect(screen.getByText("Top Show 101")).toBeTruthy());
      expect(document.querySelectorAll("[data-chart-card-id]").length).toBeGreaterThanOrEqual(124);
      expect(scrolledCardIds).toContain("2100");
      const card101 = document.querySelector('[data-chart-card-id="2100"]') as HTMLElement;
      expect(document.activeElement).toBe(within(card101).getByRole("button", { name: "View show" }));

      // Scroll deeply -> floating Back to top button appears; entering unsubscribed detail and returning restores scrollTop, count, and focus.
      const scroller = document.querySelector('[data-discover-scroller="true"]') as HTMLDivElement;
      scroller.scrollTop = 1850;
      fireEvent.scroll(scroller);
      expect(screen.getByRole("button", { name: "Back to top" })).toBeTruthy();

      const card102 = document.querySelector('[data-chart-card-id="2101"]') as HTMLElement;
      fireEvent.click(within(card102).getByRole("button", { name: "View show" }));
      await waitFor(() => expect(screen.getByRole("button", { name: /Back to Discover/i })).toBeTruthy());

      fireEvent.click(screen.getByRole("button", { name: /Back to Discover/i }));
      await waitFor(() => expect(screen.getByText("Top Show 102")).toBeTruthy());
      const restoredScroller = document.querySelector('[data-discover-scroller="true"]') as HTMLDivElement;
      expect(restoredScroller.scrollTop).toBe(1850);
      expect(document.querySelectorAll("[data-chart-card-id]").length).toBeGreaterThanOrEqual(124);
      const restoredCard102 = document.querySelector('[data-chart-card-id="2101"]') as HTMLElement;
      expect(document.activeElement).toBe(within(restoredCard102).getByRole("button", { name: "View show" }));

      // Entering a subscribed show (unmounts PodcastDiscover) and switching back also restores scrollTop, count, and focus.
      const card105 = document.querySelector('[data-chart-card-id="2104"]') as HTMLElement;
      fireEvent.click(within(card105).getByRole("button", { name: /Subscribed/i }));
      await waitFor(() => expect(useRadio.getState().source).toBe("podcast-subscriptions"));
      act(() => {
        useRadio.getState().setSource("podcast-discover");
      });
      await waitFor(() => expect(screen.getByText("Top Show 105")).toBeTruthy());
      const remountedScroller = document.querySelector('[data-discover-scroller="true"]') as HTMLDivElement;
      expect(remountedScroller.scrollTop).toBe(1850);
      const remountedCard105 = document.querySelector('[data-chart-card-id="2104"]') as HTMLElement;
      expect(document.activeElement).toBe(within(remountedCard105).getByRole("button", { name: /Subscribed/i }));

      // Hide subscribed filters out the 2 subscribed items (200 -> 198 shows) and hides Top Show 1 & Top Show 105.
      fireEvent.click(screen.getByLabelText("Hide subscribed"));
      expect(screen.getByText("198 shows")).toBeTruthy();
      expect(screen.queryByText("Top Show 1")).toBeNull();
      expect(screen.queryByText("Top Show 105")).toBeNull();
      expect(screen.getByText("Top Show 2")).toBeTruthy();
    } finally {
      globalThis.IntersectionObserver = OriginalIO;
      if (origScrollIntoViewDesc) {
        Object.defineProperty(Element.prototype, "scrollIntoView", origScrollIntoViewDesc);
      } else {
        delete (Element.prototype as Partial<Element>).scrollIntoView;
      }
    }
  });

  it("ignores disposed StrictMode observers, invalidates stale detail anchors on re-scroll, and moves focus on hide-subscribed quick subscribe", async () => {
    const observers: { cb: IntersectionObserverCallback; disconnect: ReturnType<typeof vi.fn> }[] = [];
    const OriginalIO = globalThis.IntersectionObserver;
    const origScrollIntoViewDesc = Object.getOwnPropertyDescriptor(Element.prototype, "scrollIntoView");
    const scrolledCardIds: string[] = [];
    class MockIO implements IntersectionObserver {
      readonly root = null;
      readonly rootMargin = "";
      readonly scrollMargin = "";
      readonly thresholds = [0];
      disconnect = vi.fn();
      observe = vi.fn();
      takeRecords = () => [];
      unobserve = vi.fn();
      constructor(cb: IntersectionObserverCallback) {
        observers.push({ cb, disconnect: this.disconnect });
      }
    }
    globalThis.IntersectionObserver = MockIO as unknown as typeof IntersectionObserver;
    Object.defineProperty(Element.prototype, "scrollIntoView", {
      configurable: true,
      writable: true,
      value: vi.fn(function (this: Element) {
        scrolledCardIds.push(this.getAttribute("data-chart-card-id") ?? "");
      }),
    });

    try {
      const items60 = Array.from({ length: 60 }, (_, i) => ({
        collectionId: String(6000 + i),
        collectionName: `Strict Show ${i + 1}`,
        artistName: `Host ${i + 1}`,
        collectionViewUrl: `https://podcasts.apple.com/us/podcast/id${6000 + i}`,
        chartRank: i + 1,
      }));
      serviceMock.podcastPreview.mockResolvedValue({
        feed: { ...sampleFeed, id: "", subscribed: false, title: "Strict Show 2", url: "https://example.test/6001.xml" },
        subscriptionUrl: "https://podcasts.apple.com/us/podcast/id6001",
        episodes: [],
      });

      useRadio.setState({ source: "podcast-discover" });
      usePodcast.setState({
        discoverMode: "charts",
        discoverItems: items60,
        discoverViewSeq: 1,
        discoverChartVisibleCount: 24,
        discoverLoading: false,
      });
      render(
        <StrictMode>
          <PodcastView />
        </StrictMode>,
      );

      expect(screen.getByText("Strict Show 1")).toBeTruthy();
      expect(document.querySelectorAll("[data-chart-card-id]").length).toBe(24);
      // StrictMode creates and disposes an initial observer before mounting the live one.
      expect(observers.length).toBeGreaterThanOrEqual(2);
      const staleObs = observers[0]!;
      expect(staleObs.disconnect).toHaveBeenCalled();

      // Firing the disposed StrictMode observer callback must NOT append items.
      act(() => {
        staleObs.cb([{ isIntersecting: true } as IntersectionObserverEntry], {} as IntersectionObserver);
      });
      expect(document.querySelectorAll("[data-chart-card-id]").length).toBe(24);

      // 1. Click card #2 (id 6001) into detail, then return -> scroll further down, leave via sidebar, resize across lg breakpoint (1030 -> 1010px) -> must NOT jump back to stale card #2.
      const card2 = document.querySelector('[data-chart-card-id="6001"]') as HTMLElement;
      fireEvent.click(within(card2).getByRole("button", { name: "View show" }));
      await waitFor(() => expect(screen.getByRole("button", { name: /Back to Discover/i })).toBeTruthy());
      fireEvent.click(screen.getByRole("button", { name: /Back to Discover/i }));
      await waitFor(() => expect(screen.getByText("Strict Show 2")).toBeTruthy());

      const scroller = document.querySelector('[data-discover-scroller="true"]') as HTMLDivElement;
      Object.defineProperty(scroller, "clientWidth", { configurable: true, value: 1030 });
      scroller.scrollTop = 900;
      fireEvent.scroll(scroller);

      // Switch sidebar away (unmounts PodcastDiscover) and back with narrower width crossing lg breakpoint (1030 -> 1010).
      act(() => {
        useRadio.getState().setSource("podcast-subscriptions");
      });
      // Stale observer callback after unmount must NOT mutate store visibleCount.
      const lastLiveObs = observers[observers.length - 1]!;
      act(() => {
        lastLiveObs.cb([{ isIntersecting: true } as IntersectionObserverEntry], {} as IntersectionObserver);
      });
      expect(usePodcast.getState().discoverChartVisibleCount).toBe(24);
      expect(usePodcast.getState().discoverChartAnchorId).toBe("");

      act(() => {
        useRadio.getState().setSource("podcast-discover");
      });
      await waitFor(() => expect(screen.getByText("Strict Show 2")).toBeTruthy());
      expect(scrolledCardIds).not.toContain("6001");
      expect((document.querySelector('[data-discover-scroller="true"]') as HTMLDivElement).scrollTop).toBe(900);

      // 2. Hide-subscribed + quick subscribe on card #1 (6000) moves keyboard focus to card #2 (6001).
      fireEvent.click(screen.getByLabelText("Hide subscribed"));
      serviceMock.podcastSubscribe.mockResolvedValueOnce({
        ...sampleFeed,
        id: "feed-6000",
        url: "https://example.test/6000.xml",
        aliasUrls: ["https://podcasts.apple.com/us/podcast/id6000"],
      });
      const card1 = document.querySelector('[data-chart-card-id="6000"]') as HTMLElement;
      const subBtn = within(card1).getByRole("button", { name: "Subscribe" });
      subBtn.focus();
      fireEvent.click(subBtn);

      await waitFor(() => expect(screen.queryByText("Strict Show 1")).toBeNull());
      const nextCard = document.querySelector('[data-chart-card-id="6001"]') as HTMLElement;
      expect(document.activeElement).toBe(within(nextCard).getByRole("button", { name: "View show" }));
    } finally {
      globalThis.IntersectionObserver = OriginalIO;
      if (origScrollIntoViewDesc) {
        Object.defineProperty(Element.prototype, "scrollIntoView", origScrollIntoViewDesc);
      } else {
        delete (Element.prototype as Partial<Element>).scrollIntoView;
      }
    }
  });

  it("handles short charts, empty charts, all-subscribed hidden state, and single-shuffle Surprise Me batches", async () => {
    // 1. Short chart (41 items): 24 -> 41 with dynamic end notice.
    const short41 = Array.from({ length: 41 }, (_, i) => ({
      collectionId: String(3000 + i),
      collectionName: `Gov Show ${i + 1}`,
      artistName: "Gov Host",
      chartRank: i + 1,
    }));
    serviceMock.podcastCharts.mockResolvedValueOnce({ country: "CN", category: "1511", random: false, items: short41 });

    useRadio.setState({ source: "podcast-discover" });
    render(<PodcastView />);

    await waitFor(() => expect(screen.getByText("Showing 24 of 41")).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "Load more" }));
    expect(document.querySelectorAll("[data-chart-card-id]").length).toBe(41);
    expect(screen.getByText("Showing all 41 shows in this chart")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Load more" })).toBeNull();
    // Only one "Back to top" button exists whether scrolled past 600px or not.
    expect(screen.getAllByRole("button", { name: "Back to top" })).toHaveLength(1);
    const shortScroller = document.querySelector('[data-discover-scroller="true"]') as HTMLDivElement;
    shortScroller.scrollTop = 750;
    fireEvent.scroll(shortScroller);
    expect(screen.getAllByRole("button", { name: "Back to top" })).toHaveLength(1);

    // 1b. Medium chart (146 items): final rank jump pill reflects actual max rank (101–146, not 101–150).
    const chart146 = Array.from({ length: 146 }, (_, i) => ({
      collectionId: String(3500 + i),
      collectionName: `Fiction Show ${i + 1}`,
      artistName: "Host",
      chartRank: i + 1,
    }));
    serviceMock.podcastCharts.mockResolvedValueOnce({ country: "MO", random: false, items: chart146 });
    fireEvent.click(screen.getByRole("button", { name: "Top charts" }));
    await waitFor(() => expect(screen.getByText("146 shows")).toBeTruthy());
    expect(screen.getByRole("button", { name: "1–50" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "51–100" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "101–146" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "101–150" })).toBeNull();

    // 2. Random mode: single 200-limit request (30 returned), 12 -> 24 -> 30 without extra requests, then reshuffle.
    const random30 = Array.from({ length: 30 }, (_, i) => ({
      collectionId: String(4000 + i),
      collectionName: `Random Pick ${i + 1}`,
      artistName: "Random Host",
      chartRank: i + 1,
    }));
    serviceMock.podcastCharts.mockResolvedValueOnce({ country: "CN", random: true, items: random30 });
    fireEvent.click(screen.getByRole("button", { name: "Surprise me" }));

    await waitFor(() => expect(screen.getByText("Explored 12 of 30 in this round")).toBeTruthy());
    expect(serviceMock.podcastCharts).toHaveBeenCalledTimes(3);
    expect(serviceMock.podcastCharts).toHaveBeenLastCalledWith("", "", 200, true);
    expect(document.querySelectorAll("[data-chart-card-id]").length).toBe(12);

    fireEvent.click(screen.getByRole("button", { name: "Show 12 more" }));
    expect(document.querySelectorAll("[data-chart-card-id]").length).toBe(24);
    expect(serviceMock.podcastCharts).toHaveBeenCalledTimes(3);

    fireEvent.click(screen.getByRole("button", { name: "Show 6 more" }));
    expect(document.querySelectorAll("[data-chart-card-id]").length).toBe(30);
    expect(screen.getByText("You've seen all 30 shows in this round.")).toBeTruthy();
    expect(serviceMock.podcastCharts).toHaveBeenCalledTimes(3);

    // Reshuffle triggers a fresh random request; 1-item singular copy uses proper grammar.
    serviceMock.podcastCharts.mockResolvedValueOnce({
      country: "CN",
      random: true,
      items: [{ collectionId: "5001", collectionName: "All Subbed", artistName: "Host", localFeedId: "f-sub", chartRank: 1 }],
    });
    const reshuffleButtons = screen.getAllByRole("button", { name: "Reshuffle" });
    fireEvent.click(reshuffleButtons[0]!);
    await waitFor(() => expect(screen.getByText("All Subbed")).toBeTruthy());
    expect(serviceMock.podcastCharts).toHaveBeenCalledTimes(4);
    expect(screen.getByText("You've seen the 1 show in this round.")).toBeTruthy();

    // 3. All shows subscribed + Hide subscribed -> shows grammatical singular recovery state & button.
    fireEvent.click(screen.getByLabelText("Hide subscribed"));
    expect(screen.getByText("The 1 show in this chart is already subscribed.")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Show subscribed" }));
    expect(screen.getByText("All Subbed")).toBeTruthy();

    // 4. Empty chart renders explicit empty state message.
    serviceMock.podcastCharts.mockResolvedValueOnce({ country: "CN", random: false, items: [] });
    fireEvent.click(screen.getByRole("button", { name: "Top charts" }));
    await waitFor(() =>
      expect(
        screen.getByText("No chart entries available for this region and category. Try another category or region."),
      ).toBeTruthy(),
    );
  });
});

// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type {
  PodcastBookmark,
  PodcastChapter,
  PodcastEpisodeDetail,
  PodcastFeed,
  PodcastTranscriptCue,
} from "../../mygo";

const serviceMock = vi.hoisted(() => ({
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
}));

vi.mock("mygo-runtime", () => ({
  currentWindow: { setTitle: vi.fn().mockResolvedValue(undefined) },
  isMyGo: () => false,
  onLocaleChange: () => () => {},
}));

vi.mock("../../mygo", () => ({
  Service: serviceMock,
  events: {
    sleepTimerChanged: { on: vi.fn(() => () => {}) },
    podcastChanged: { on: vi.fn(() => () => {}) },
    podcastDownloadProgress: { on: vi.fn(() => () => {}) },
  },
}));

vi.mock("../../player", () => ({
  player: {
    stop: vi.fn(),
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
    discoverLoading: false,
    discoverQuery: "",
    discoverCategory: "",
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
    });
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
});

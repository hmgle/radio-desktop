import { beforeEach, describe, expect, it, vi } from "vitest";
import type { PodcastEpisodeDetail, PodcastFeed } from "../mygo";

vi.mock("../mygo", () => ({
  Service: {
    podcastListFeeds: vi.fn(),
    podcastLibrary: vi.fn(),
    podcastRefresh: vi.fn(),
    podcastUnsubscribe: vi.fn(),
    podcastGetShowSettings: vi.fn(),
    podcastUpdateShowSettings: vi.fn(),
    podcastMarkEpisodes: vi.fn(),
    podcastSaveEpisode: vi.fn(),
    podcastDismissInbox: vi.fn(),
    podcastCategories: vi.fn(),
    podcastCharts: vi.fn(),
    podcastSearch: vi.fn(),
    podcastSearchGrouped: vi.fn(),
    podcastChannelShows: vi.fn(),
    podcastPreview: vi.fn(),
    podcastSubscribe: vi.fn(),
    podcastListQueue: vi.fn(),
    podcastQueueAdd: vi.fn(),
    podcastQueueNext: vi.fn(),
    podcastQueueRemove: vi.fn(),
    podcastQueueMove: vi.fn(),
    podcastQueueClear: vi.fn(),
    podcastListDownloads: vi.fn(),
    podcastDownloadStats: vi.fn(),
    podcastDownloadEnqueue: vi.fn(),
    podcastDownloadPause: vi.fn(),
    podcastDownloadResume: vi.fn(),
    podcastDownloadCancel: vi.fn(),
    podcastDownloadRemove: vi.fn(),
    podcastChapters: vi.fn(),
    podcastListBookmarks: vi.fn(),
    podcastAddBookmark: vi.fn(),
    podcastEditBookmark: vi.fn(),
    podcastDeleteBookmark: vi.fn(),
    podcastLoadTranscript: vi.fn(),
    podcastImportTranscriptDialog: vi.fn(),
    podcastImportOPMLDialog: vi.fn(),
    podcastExportOPMLDialog: vi.fn(),
  },
  events: {
    podcastChanged: { on: vi.fn() },
    podcastDownloadProgress: { on: vi.fn() },
  },
}));

const sampleFeed: PodcastFeed = {
  id: "f1",
  url: "https://example.test/feed.xml",
  title: "Sample Show",
  author: "Host",
  description: "Desc",
  image: "",
  website: "",
  subscribed: true,
  failures: 0,
  revision: 1,
  unplayedCount: 2,
  episodeCount: 2,
};

const sampleEp: PodcastEpisodeDetail = {
  id: "ep1",
  feedId: "f1",
  title: "Episode 1",
  description: "",
  url: "https://example.test/ep1.mp3",
  positionMs: 0,
  durationMs: 300_000,
  completed: false,
  sourceOrder: 0,
  feedTitle: "Sample Show",
  feedAuthor: "Host",
  feedImage: "",
  saved: false,
  queued: false,
  inInbox: true,
  offlineAvailable: false,
};

describe("podcast store", () => {
  beforeEach(() => {
    vi.resetModules();
    vi.clearAllMocks();
  });

  it("loads feeds, patches download progress live, and dismisses inbox items", async () => {
    const { Service, events } = await import("../mygo");
    const { usePodcast } = await import("./podcast");

    vi.mocked(Service.podcastListFeeds).mockResolvedValue([sampleFeed]);
    vi.mocked(Service.podcastLibrary).mockResolvedValue({ items: [sampleEp], total: 1, offset: 0, hasMore: false });
    vi.mocked(Service.podcastDismissInbox).mockResolvedValue(undefined);

    usePodcast.getState().initListeners();
    await usePodcast.getState().loadFeeds();
    await usePodcast.getState().loadLibrary(true);
    expect(usePodcast.getState().feeds).toHaveLength(1);
    expect(usePodcast.getState().libraryItems).toHaveLength(1);

    const onProgress = vi.mocked(events.podcastDownloadProgress.on).mock.calls[0]![0];
    onProgress({ episodeId: "ep1", state: "downloading", bytes: 500, totalBytes: 1000, bytesPerSecond: 250 });
    expect(usePodcast.getState().libraryItems[0]?.downloadState).toBe("downloading");
    expect(usePodcast.getState().libraryItems[0]?.downloadBytes).toBe(500);

    await usePodcast.getState().dismissInbox("ep1");
    expect(usePodcast.getState().libraryItems).toHaveLength(0);
    expect(usePodcast.getState().libraryTotal).toBe(0);
  });

  it("annotates discover results when subscribing from preview", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");

    vi.mocked(Service.podcastListFeeds).mockResolvedValue([sampleFeed]);
    vi.mocked(Service.podcastSubscribe).mockResolvedValue(sampleFeed);

    usePodcast.setState({
      discoverItems: [
        {
          collectionId: "1",
          collectionName: "Sample Show",
          artistName: "Host",
          feedUrl: "https://example.test/feed.xml",
        },
      ],
    });
    const sub = await usePodcast.getState().confirmSubscribe("https://example.test/feed.xml");
    expect(sub?.id).toBe("f1");
    expect(usePodcast.getState().discoverItems[0]?.localFeedId).toBe("f1");
  });

  it("ignores stale preview responses after closing or opening a newer preview", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");

    let resolveA!: (v: Awaited<ReturnType<typeof Service.podcastPreview>>) => void;
    let resolveB!: (v: Awaited<ReturnType<typeof Service.podcastPreview>>) => void;
    vi.mocked(Service.podcastPreview)
      .mockReturnValueOnce(new Promise((r) => { resolveA = r; }))
      .mockReturnValueOnce(new Promise((r) => { resolveB = r; }));

    const pA = usePodcast.getState().openPreview("https://example.test/a.xml");
    usePodcast.getState().closePreview();
    const pB = usePodcast.getState().openPreview("https://example.test/b.xml");

    resolveB({ feed: { ...sampleFeed, id: "b", title: "Show B" }, episodes: [], subscriptionUrl: "https://example.test/b.xml" });
    await pB;
    resolveA({ feed: { ...sampleFeed, id: "a", title: "Show A" }, episodes: [], subscriptionUrl: "https://example.test/a.xml" });
    await pA;

    expect(usePodcast.getState().previewData?.feed.title).toBe("Show B");
  });

  it("clears stale showSettings between shows, guards out-of-order loads, isolates feedsQuery, and clears localFeedId on unsubscribe", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");

    const cfgA = { speed: 2, sort: "", skipBack: 15, skipForward: 30, skipIntro: 0, skipOutro: 0, completionSeconds: 30, autoDownload: false, autoCleanup: false };
    const cfgB = { ...cfgA, speed: 1 };
    const cfgC = { ...cfgA, speed: 1.5 };

    vi.mocked(Service.podcastListFeeds).mockResolvedValue([sampleFeed, { ...sampleFeed, id: "f2", title: "Other Show" }]);
    vi.mocked(Service.podcastUpdateShowSettings).mockResolvedValue(cfgA);
    vi.mocked(Service.podcastUnsubscribe).mockResolvedValue(undefined);
    vi.mocked(Service.podcastLibrary).mockResolvedValue({ items: [], total: 0, offset: 0, hasMore: false });

    await usePodcast.getState().saveShowSettings("a", cfgA);
    expect(usePodcast.getState().showSettings).toBeNull();

    // Open B, then immediately open C before B resolves -> B must NOT overwrite C.
    let resolveB!: (v: typeof cfgB) => void;
    let resolveC!: (v: typeof cfgC) => void;
    vi.mocked(Service.podcastGetShowSettings)
      .mockReturnValueOnce(new Promise((r) => { resolveB = r; }))
      .mockReturnValueOnce(new Promise((r) => { resolveC = r; }));

    const pB = usePodcast.getState().openShowSettings("b");
    expect(usePodcast.getState().showSettings).toBeNull();
    const pC = usePodcast.getState().openShowSettings("c");
    resolveC(cfgC);
    await pC;
    resolveB(cfgB);
    await pB;
    expect(usePodcast.getState().showSettingsFeedId).toBe("c");
    expect(usePodcast.getState().showSettings?.speed).toBe(1.5);

    // feedsQuery must NOT overwrite full feeds list in store.
    await usePodcast.getState().loadFeeds();
    usePodcast.getState().setFeedsQuery("Sample");
    expect(usePodcast.getState().feeds).toHaveLength(2);
    expect(Service.podcastListFeeds).toHaveBeenLastCalledWith("");

    // Unsubscribing clears localFeedId in discoverItems.
    usePodcast.setState({
      discoverItems: [{ collectionId: "1", collectionName: "Sample Show", artistName: "Host", localFeedId: "f1" }],
    });
    await usePodcast.getState().unsubscribeFeed("f1");
    expect(usePodcast.getState().discoverItems[0]?.localFeedId).toBeUndefined();
  });

  it("preserves loaded multi-page range on podcastChanged events and clears selections on filter/view changes", async () => {
    const { Service, events } = await import("../mygo");
    const { usePodcast } = await import("./podcast");

    const mkEps = (start: number, count: number) =>
      Array.from({ length: count }, (_, i) => ({ ...sampleEp, id: `ep-${start + i}`, title: `Ep ${start + i}` }));

    vi.mocked(Service.podcastListFeeds).mockResolvedValue([sampleFeed]);
    vi.mocked(Service.podcastListDownloads).mockResolvedValue([]);
    vi.mocked(Service.podcastDownloadStats).mockResolvedValue({
      downloads: 0, completed: 0, bytes: 0, availableBytes: 0, directory: "",
    });
    vi.mocked(Service.podcastLibrary)
      .mockResolvedValueOnce({ items: mkEps(0, 100), total: 250, offset: 0, hasMore: true })
      .mockResolvedValueOnce({ items: mkEps(100, 100), total: 250, offset: 100, hasMore: true })
      .mockResolvedValueOnce({ items: mkEps(0, 200), total: 250, offset: 0, hasMore: true })
      .mockResolvedValueOnce({ items: mkEps(0, 5), total: 5, offset: 0, hasMore: false });

    usePodcast.getState().initListeners();
    await usePodcast.getState().loadLibrary(true);
    await usePodcast.getState().loadLibrary(false);
    expect(usePodcast.getState().libraryItems).toHaveLength(200);

    // Select an episode on page 2, then trigger a downloads event -> must preserve 200 items, NOT reset to 100!
    usePodcast.getState().toggleEpisodeSelected("ep-150");
    const onChanged = vi.mocked(events.podcastChanged.on).mock.calls[0]![0];
    onChanged("downloads");
    await vi.waitFor(() => {
      expect(Service.podcastLibrary).toHaveBeenCalledWith(expect.objectContaining({ limit: 200, offset: 0 }));
    });
    expect(usePodcast.getState().libraryItems).toHaveLength(200);
    expect(usePodcast.getState().selectedEpisodeIds).toEqual(["ep-150"]);

    // Changing filter clears selectedEpisodeIds so invisible items are never batch-marked.
    usePodcast.getState().setLibraryFilter({ libraryQuery: "narrow" });
    expect(usePodcast.getState().selectedEpisodeIds).toEqual([]);
  });

  it("does not revert bookmarksEpisodeId when a pending addBookmark resolves after switching episodes", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");

    vi.mocked(Service.podcastListBookmarks).mockResolvedValue([]);
    await usePodcast.getState().loadBookmarks("ep-a");

    let resolveAdd!: (bm: Awaited<ReturnType<typeof Service.podcastAddBookmark>>) => void;
    vi.mocked(Service.podcastAddBookmark).mockImplementationOnce(() => new Promise((r) => { resolveAdd = r; }));
    const task = usePodcast.getState().addBookmark("ep-a", 2000, "note");
    await usePodcast.getState().loadBookmarks("ep-b");

    resolveAdd({ id: "bm-1", episodeId: "ep-a", positionMs: 2000, note: "note" });
    await task;
    expect(usePodcast.getState().bookmarksEpisodeId).toBe("ep-b");
  });

  it("prevents stale confirmSubscribe and saveShowSettings from closing or navigating away from a newer dialog", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");

    vi.mocked(Service.podcastListFeeds).mockResolvedValue([sampleFeed]);
    vi.mocked(Service.podcastPreview).mockImplementation(async (url) => ({
      feed: { ...sampleFeed, url, title: `Show ${url}` },
      episodes: [],
      subscriptionUrl: url,
    }));

    let resolveSubA!: (feed: PodcastFeed) => void;
    vi.mocked(Service.podcastSubscribe).mockImplementationOnce(() => new Promise((r) => { resolveSubA = r; }));

    await usePodcast.getState().openPreview("https://example.test/a.xml");
    const subTask = usePodcast.getState().confirmSubscribe("https://example.test/a.xml");
    usePodcast.getState().closePreview();
    await usePodcast.getState().openPreview("https://example.test/b.xml");

    resolveSubA(sampleFeed);
    const navTarget = await subTask;
    expect(navTarget).toBeNull();
    expect(usePodcast.getState().previewOpen).toBe(true);
    expect(usePodcast.getState().previewData?.subscriptionUrl).toBe("https://example.test/b.xml");
    expect(Service.podcastListFeeds).toHaveBeenCalled();

    // Same protection for saveShowSettings A racing against newly opened settings for B.
    const cfgA = { speed: 1.5, sort: "", skipBack: 15, skipForward: 30, skipIntro: 0, skipOutro: 0, completionSeconds: 30, autoDownload: false, autoCleanup: false };
    const cfgB = { ...cfgA, speed: 2.0 };
    let resolveSaveA!: (cfg: typeof cfgA) => void;
    vi.mocked(Service.podcastGetShowSettings).mockResolvedValueOnce(cfgA).mockResolvedValueOnce(cfgB);
    vi.mocked(Service.podcastUpdateShowSettings).mockImplementationOnce(() => new Promise((r) => { resolveSaveA = r; }));

    await usePodcast.getState().openShowSettings("feed-a");
    const saveTask = usePodcast.getState().saveShowSettings("feed-a", cfgA);
    await usePodcast.getState().openShowSettings("feed-b");
    resolveSaveA(cfgA);
    await saveTask;

    expect(usePodcast.getState().showSettingsFeedId).toBe("feed-b");
    expect(usePodcast.getState().showSettings?.speed).toBe(2.0);
  });

  it("isolates show vs library batch selection during background preserve refreshes", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");

    const showEp = { ...sampleEp, id: "ep-show-only", title: "Show Episode" };
    const inboxEp = { ...sampleEp, id: "ep-inbox-only", title: "Inbox Episode" };

    vi.mocked(Service.podcastLibrary).mockImplementation(async (q) =>
      q.feedId === "f1"
        ? { items: [showEp], total: 1, offset: 0, hasMore: false }
        : { items: [inboxEp], total: 1, offset: 0, hasMore: false },
    );

    usePodcast.setState({ feeds: [sampleFeed], libraryView: "inbox" });
    await usePodcast.getState().openShow("f1");
    usePodcast.getState().toggleEpisodeSelected("ep-show-only", "show");

    // Background library preserve refresh with hidden inbox items MUST NOT clear show selection.
    await usePodcast.getState().loadLibrary("preserve");
    expect(usePodcast.getState().selectionScope).toBe("show");
    expect(usePodcast.getState().selectedEpisodeIds).toEqual(["ep-show-only"]);

    // Conversely, selecting in library is unaffected by background show preserve refresh.
    usePodcast.getState().toggleEpisodeSelected("ep-inbox-only", "library");
    await usePodcast.getState().loadShowEpisodes("preserve");
    expect(usePodcast.getState().selectionScope).toBe("library");
    expect(usePodcast.getState().selectedEpisodeIds).toEqual(["ep-inbox-only"]);
  });

  it("loads grouped directory search, syncs subscribe/unsubscribe across all sections, and opens channels", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");

    const showItem = {
      collectionId: "101",
      collectionName: "Sample Show",
      artistId: "999",
      artistName: "Sample Network",
      feedUrl: "https://example.test/feed.xml",
    };
    const channelItem = {
      id: "id:999",
      artistId: "999",
      name: "Sample Network",
      showCount: 1,
      shows: [showItem],
    };
    const episodeItem = {
      trackId: "501",
      trackName: "Episode Alpha",
      collectionId: "101",
      collectionName: "Sample Show",
      feedUrl: "https://example.test/feed.xml",
      durationMs: 600_000,
    };

    vi.mocked(Service.podcastSearchGrouped).mockResolvedValue({
      query: "Sample",
      country: "US",
      topResults: [
        { kind: "show", show: showItem },
        { kind: "channel", channel: channelItem },
        { kind: "episode", episode: episodeItem },
      ],
      shows: [showItem],
      channels: [channelItem],
      episodes: [episodeItem],
    });
    vi.mocked(Service.podcastChannelShows).mockResolvedValue([
      showItem,
      { collectionId: "102", collectionName: "Second Show", artistId: "999", artistName: "Sample Network", feedUrl: "https://example.test/feed2.xml" },
    ]);
    vi.mocked(Service.podcastSubscribe).mockResolvedValue(sampleFeed);
    vi.mocked(Service.podcastUnsubscribe).mockResolvedValue(undefined);
    vi.mocked(Service.podcastListFeeds).mockResolvedValue([sampleFeed]);
    vi.mocked(Service.podcastLibrary).mockResolvedValue({ items: [], total: 0, offset: 0, hasMore: false });

    await usePodcast.getState().searchDirectory("Sample", "US");
    expect(Service.podcastSearchGrouped).toHaveBeenCalledWith("Sample", "US", 25);
    expect(usePodcast.getState().discoverSearch?.episodes).toHaveLength(1);
    expect(usePodcast.getState().discoverSearch?.channels).toHaveLength(1);

    await usePodcast.getState().openChannel(channelItem);
    expect(Service.podcastChannelShows).toHaveBeenCalledWith("999", "US", 50);
    expect(usePodcast.getState().activeChannelShows).toHaveLength(2);

    await usePodcast.getState().confirmSubscribe("https://example.test/feed.xml");
    const afterSub = usePodcast.getState();
    expect(afterSub.discoverSearch?.shows[0]?.localFeedId).toBe("f1");
    expect(afterSub.discoverSearch?.episodes[0]?.localFeedId).toBe("f1");
    expect(afterSub.discoverSearch?.topResults[0]?.show?.localFeedId).toBe("f1");
    expect(afterSub.discoverSearch?.topResults[2]?.episode?.localFeedId).toBe("f1");
    expect(afterSub.activeChannelShows[0]?.localFeedId).toBe("f1");

    await usePodcast.getState().unsubscribeFeed("f1");
    const afterUnsub = usePodcast.getState();
    expect(afterUnsub.discoverSearch?.shows[0]?.localFeedId).toBeUndefined();
    expect(afterUnsub.discoverSearch?.episodes[0]?.localFeedId).toBeUndefined();
    expect(afterUnsub.activeChannelShows[0]?.localFeedId).toBeUndefined();
  });
});

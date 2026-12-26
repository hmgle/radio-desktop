import { beforeEach, describe, expect, it, vi } from "vitest";
import type { PodcastDirectoryItem, PodcastEpisodeDetail, PodcastFeed } from "../mygo";

vi.mock("../mygo", () => ({
  Service: {
    podcastListFeeds: vi.fn(),
    podcastLibrary: vi.fn(),
    podcastRefresh: vi.fn(),
    podcastUnsubscribe: vi.fn(),
    podcastGetShowSettings: vi.fn(),
    podcastPatchShowSettings: vi.fn(),
    podcastMarkEpisodes: vi.fn(),
    podcastSaveEpisode: vi.fn(),
    podcastDismissInbox: vi.fn(),
    podcastCategories: vi.fn(),
    podcastCharts: vi.fn(),
    podcastSearch: vi.fn(),
    podcastSearchGrouped: vi.fn(),
    podcastChannelShows: vi.fn(),
    podcastBrowseShow: vi.fn(),
    podcastPreview: vi.fn(),
    podcastSubscribe: vi.fn(),
    podcastSubscribeWithFallback: vi.fn(),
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
    podcastBookmarksChanged: { on: vi.fn() },
    podcastUnsubscribed: { on: vi.fn() },
    podcastShowSettingsChanged: { on: vi.fn() },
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
    vi.mocked(Service.podcastPatchShowSettings).mockResolvedValue(cfgA);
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

  it("reloads only the notified bookmark owner and ignores late responses after switching", async () => {
    const { Service, events } = await import("../mygo");
    const { usePodcast } = await import("./podcast");
    usePodcast.getState().initListeners();
    const changed = vi.mocked(events.podcastBookmarksChanged.on).mock.calls[0]![0];
    const a = { id: "1", episodeId: "a", positionMs: 0, note: "A" };
    const b = { ...a, id: "2", episodeId: "b", note: "B" };
    const list = vi.mocked(Service.podcastListBookmarks);
    list.mockResolvedValueOnce([]);
    await usePodcast.getState().loadBookmarks("a");
    changed({ episodeId: "b" });
    expect(list).toHaveBeenCalledTimes(1);

    // A local write receives the same event as an IPC write. Only reload once.
    list.mockResolvedValueOnce([a]);
    vi.mocked(Service.podcastAddBookmark).mockImplementationOnce(async () => {
      changed({ episodeId: "a" });
      return a;
    });
    await usePodcast.getState().addBookmark("a", 0, "A");
    expect(list).toHaveBeenCalledTimes(2);
    expect(usePodcast.getState().bookmarks).toEqual([a]);

    let finish!: (items: typeof a[]) => void;
    list.mockImplementationOnce(() => new Promise((r) => { finish = r; }));
    changed({ episodeId: "a" });
    expect(list).toHaveBeenLastCalledWith("a");
    list.mockResolvedValueOnce([b]);
    await usePodcast.getState().loadBookmarks("b");
    finish([a]);
    await Promise.resolve();
    expect(usePodcast.getState().bookmarks).toEqual([b]);
    expect(usePodcast.getState().bookmarksEpisodeId).toBe("b");

    list.mockResolvedValueOnce([]);
    changed({ episodeId: "b" });
    await vi.waitFor(() => expect(usePodcast.getState().bookmarks).toEqual([]));
    expect(Service.podcastLibrary).not.toHaveBeenCalled();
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
    vi.mocked(Service.podcastPatchShowSettings).mockImplementationOnce(() => new Promise((r) => { resolveSaveA = r; }));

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

  it("merges matched channel shows with lookup results without dropping unmatched IDs and exposes lookup errors", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");

    const matchedOnly = {
      collectionId: "6812430636",
      collectionName: "NPR Special Merged By Name",
      artistName: "NPR",
      feedUrl: "https://feeds.npr.org/special.xml",
    };
    const sharedInitial = {
      collectionId: "121493675",
      collectionName: "NPR News Now",
      artistId: "125443881",
      artistName: "NPR",
      feedUrl: "https://feeds.npr.org/500005/podcast.xml",
    };
    const lookupOnly = {
      collectionId: "1222114325",
      collectionName: "Up First from NPR",
      artistId: "125443881",
      artistName: "NPR",
      feedUrl: "https://feeds.npr.org/510318/podcast.xml",
    };
    const channel = {
      id: "id:125443881",
      artistId: "125443881",
      name: "NPR",
      showCount: 2,
      shows: [matchedOnly, sharedInitial],
    };

    // Lookup returns shared + lookupOnly, omitting matchedOnly.
    vi.mocked(Service.podcastChannelShows).mockResolvedValueOnce([
      { ...sharedInitial, primaryGenreName: "Daily News" },
      lookupOnly,
    ]);
    await usePodcast.getState().openChannel(channel);
    const merged = usePodcast.getState().activeChannelShows;
    expect(merged.map((s) => s.collectionId)).toEqual(["6812430636", "121493675", "1222114325"]);
    expect(merged[1]?.primaryGenreName).toBe("Daily News");
    expect(usePodcast.getState().activeChannelError).toBe("");

    // When lookup fails with initial matched shows present, keep matched shows AND surface the error.
    vi.mocked(Service.podcastChannelShows).mockRejectedValueOnce(new Error("radio:podcastRateLimited"));
    await usePodcast.getState().openChannel({ ...channel, id: "id:125443881-retry" });
    expect(usePodcast.getState().activeChannelShows.map((s) => s.collectionId)).toEqual(["6812430636", "121493675"]);
    expect(usePodcast.getState().activeChannelError).toContain("podcastRateLimited");
  });

  it("preserves subscription mutations made while channel lookup, search, or charts responses are in flight", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");

    const showInit = {
      collectionId: "1",
      collectionName: "Initial Show",
      artistId: "55",
      artistName: "Net",
      feedUrl: "https://example.test/init.xml",
    };
    const showUnsub = {
      collectionId: "2",
      collectionName: "Unsub Show",
      artistId: "55",
      artistName: "Net",
      feedUrl: "https://example.test/unsub.xml",
      localFeedId: "feed-unsub",
    };
    const showLookupOnly = {
      collectionId: "3",
      collectionName: "Lookup Only Show",
      artistId: "55",
      artistName: "Net",
      feedUrl: "https://example.test/lookup-only.xml",
    };

    let resolveLookup!: (v: PodcastDirectoryItem[]) => void;
    vi.mocked(Service.podcastChannelShows).mockImplementationOnce(
      () => new Promise((r) => { resolveLookup = r; }),
    );
    vi.mocked(Service.podcastSubscribe).mockImplementation(async (rawURL) => ({
      ...sampleFeed,
      id: rawURL.includes("lookup-only") ? "feed-lookup-only" : "feed-init",
      url: rawURL,
    }));
    vi.mocked(Service.podcastUnsubscribe).mockResolvedValue(undefined);
    vi.mocked(Service.podcastListFeeds).mockResolvedValue([]);
    vi.mocked(Service.podcastLibrary).mockResolvedValue({ items: [], total: 0, offset: 0, hasMore: false });

    const lookupTask = usePodcast.getState().openChannel({
      id: "id:55",
      artistId: "55",
      name: "Net",
      showCount: 2,
      shows: [showInit, showUnsub],
    });

    // While lookup is still pending: subscribe to showInit, subscribe to showLookupOnly, and unsubscribe showUnsub.
    await usePodcast.getState().confirmSubscribe("https://example.test/init.xml");
    await usePodcast.getState().confirmSubscribe("https://example.test/lookup-only.xml");
    await usePodcast.getState().unsubscribeFeed("feed-unsub");

    // Delayed lookup resolves with stale pre-mutation localFeedId values.
    resolveLookup([
      { ...showInit, localFeedId: undefined },
      { ...showUnsub, localFeedId: "feed-unsub" },
      { ...showLookupOnly, localFeedId: undefined },
    ]);
    await lookupTask;

    const afterLookup = usePodcast.getState().activeChannelShows;
    expect(afterLookup.find((s) => s.collectionId === "1")?.localFeedId).toBe("feed-init");
    expect(afterLookup.find((s) => s.collectionId === "2")?.localFeedId).toBeUndefined();
    expect(afterLookup.find((s) => s.collectionId === "3")?.localFeedId).toBe("feed-lookup-only");

    // Same in-flight protection for delayed searchDirectory and loadCharts responses.
    let resolveSearch!: (v: Awaited<ReturnType<typeof Service.podcastSearchGrouped>>) => void;
    vi.mocked(Service.podcastSearchGrouped).mockImplementationOnce(
      () => new Promise((r) => { resolveSearch = r; }),
    );
    const searchTask = usePodcast.getState().searchDirectory("Net", "US");
    await usePodcast.getState().confirmSubscribe("https://example.test/search-sub.xml");
    resolveSearch({
      query: "Net",
      country: "US",
      topResults: [{ kind: "show", show: { collectionId: "9", collectionName: "Search Sub", artistName: "Net", feedUrl: "https://example.test/search-sub.xml" } }],
      shows: [{ collectionId: "9", collectionName: "Search Sub", artistName: "Net", feedUrl: "https://example.test/search-sub.xml" }],
      channels: [],
      episodes: [],
    });
    await searchTask;
    expect(usePodcast.getState().discoverSearch?.shows[0]?.localFeedId).toBe("feed-init");
    expect(usePodcast.getState().discoverSearch?.topResults[0]?.show?.localFeedId).toBe("feed-init");

    let resolveCharts!: (v: Awaited<ReturnType<typeof Service.podcastCharts>>) => void;
    vi.mocked(Service.podcastCharts).mockImplementationOnce(
      () => new Promise((r) => { resolveCharts = r; }),
    );
    const chartsTask = usePodcast.getState().loadCharts({ country: "US", random: false });
    await usePodcast.getState().unsubscribeFeed("feed-chart-old");
    resolveCharts({
      country: "US",
      random: false,
      items: [{ collectionId: "10", collectionName: "Chart Show", artistName: "Host", feedUrl: "https://example.test/c.xml", localFeedId: "feed-chart-old" }],
    });
    await chartsTask;
    expect(usePodcast.getState().discoverItems[0]?.localFeedId).toBeUndefined();
  });

  it("replays delayed search rows by mutation order across RSS, Apple and feed IDs", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");
    let resolve!: (v: Awaited<ReturnType<typeof Service.podcastSearchGrouped>>) => void;
    vi.mocked(Service.podcastSearchGrouped).mockImplementationOnce(() => new Promise((r) => { resolve = r; }));
    vi.mocked(Service.podcastListFeeds).mockResolvedValue([]);
    vi.mocked(Service.podcastLibrary).mockResolvedValue({ items: [], total: 0, offset: 0, hasMore: false });
    vi.mocked(Service.podcastUnsubscribe).mockResolvedValue(undefined);
    const subscribe = async (id: string, url: string) => {
      vi.mocked(Service.podcastSubscribe).mockResolvedValueOnce({ ...sampleFeed, id, url });
      await usePodcast.getState().confirmSubscribe(url);
    };
    const unsubscribe = async (id: string, url?: string) => {
      usePodcast.setState({ feeds: url ? [{ ...sampleFeed, id, url }] : [] });
      await usePodcast.getState().unsubscribeFeed(id);
    };
    const row = (id: number, localFeedId?: string) => ({
      collectionId: String(id), collectionName: "Show", artistName: "Host", localFeedId,
      feedUrl: `https://example.test/${id}.xml`,
      collectionViewUrl: `https://podcasts.apple.com/us/podcast/id${id}`,
    });
    const a = row(1, "old"), b = row(2), c = row(3), d = row(4, "initial");
    const pending = usePodcast.getState().searchDirectory("Show", "US");
    await unsubscribe("old", a.collectionViewUrl);
    await subscribe("new", a.feedUrl);
    await subscribe("third", b.collectionViewUrl);
    await unsubscribe("third", b.feedUrl);
    await subscribe("fourth", c.collectionViewUrl);
    await unsubscribe("fourth");
    await unsubscribe("initial");
    // Reusing an ID for a different URL must not restore an old association.
    await subscribe("initial", row(5).feedUrl);
    resolve({
      query: "Show", country: "US", shows: [a, b, c, d, row(5)], episodes: [], channels: [],
      topResults: [{ kind: "show", show: a }],
    });
    await pending;
    const search = usePodcast.getState().discoverSearch;
    expect(search?.shows.map((it) => it.localFeedId)).toEqual(["new", undefined, undefined, undefined, "initial"]);
    expect(search?.topResults[0]?.show?.localFeedId).toBe("new");
  });

  it("clears stale discover results when a subsequent search, region switch, or charts load fails", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");

    const showA = {
      collectionId: "1",
      collectionName: "Alpha Show",
      artistName: "Alpha",
      feedUrl: "https://example.test/a.xml",
    };
    vi.mocked(Service.podcastSearchGrouped)
      .mockResolvedValueOnce({
        query: "Alpha",
        country: "US",
        topResults: [{ kind: "show", show: showA }],
        shows: [showA],
        channels: [],
        episodes: [],
      })
      .mockRejectedValueOnce(new Error("radio:podcastRateLimited"));

    await usePodcast.getState().searchDirectory("Alpha", "US");
    expect(usePodcast.getState().discoverSearch?.shows).toHaveLength(1);

    // Search B fails -> A's results must be cleared rather than shown under query B.
    await usePodcast.getState().searchDirectory("Beta", "US");
    expect(usePodcast.getState().discoverQuery).toBe("Beta");
    expect(usePodcast.getState().discoverSearch).toBeNull();
    expect(usePodcast.getState().discoverItems).toEqual([]);
    expect(usePodcast.getState().discoverError).toContain("podcastRateLimited");

    // Search A succeeds again, then switching back to Top Charts fails -> must not show A's shows as charts.
    vi.mocked(Service.podcastSearchGrouped).mockResolvedValueOnce({
      query: "Alpha",
      country: "US",
      topResults: [{ kind: "show", show: showA }],
      shows: [showA],
      channels: [],
      episodes: [],
    });
    await usePodcast.getState().searchDirectory("Alpha", "US");
    expect(usePodcast.getState().discoverItems).toHaveLength(1);

    vi.mocked(Service.podcastCharts).mockRejectedValueOnce(new Error("network down"));
    await usePodcast.getState().loadCharts({ random: false });
    expect(usePodcast.getState().discoverMode).toBe("charts");
    expect(usePodcast.getState().discoverItems).toEqual([]);
    expect(usePodcast.getState().discoverSearch).toBeNull();
    expect(usePodcast.getState().discoverError).toContain("network down");
  });

  it("does not resurrect unsubscribed localFeedId from delayed listFeeds and syncs discover sections on OPML import", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");

    // 1) Unsubscribe succeeds while follow-up listFeeds is delayed; a new search runs before listFeeds finishes.
    let resolveListFeeds!: (feeds: PodcastFeed[]) => void;
    vi.mocked(Service.podcastUnsubscribe).mockResolvedValueOnce(undefined);
    vi.mocked(Service.podcastListFeeds).mockImplementationOnce(
      () => new Promise((r) => { resolveListFeeds = r; }),
    );
    vi.mocked(Service.podcastLibrary).mockResolvedValue({ items: [], total: 0, offset: 0, hasMore: false });
    vi.mocked(Service.podcastSearchGrouped).mockResolvedValueOnce({
      query: "Sample",
      country: "US",
      topResults: [{ kind: "show", show: { collectionId: "1", collectionName: "Sample Show", artistName: "Host", feedUrl: sampleFeed.url } }],
      shows: [{ collectionId: "1", collectionName: "Sample Show", artistName: "Host", feedUrl: sampleFeed.url }],
      channels: [],
      episodes: [],
    });

    usePodcast.setState({ feeds: [sampleFeed] });
    const unsubTask = usePodcast.getState().unsubscribeFeed(sampleFeed.id);
    // Let podcastUnsubscribe finish and block on listFeeds.
    await vi.waitFor(() => expect(Service.podcastListFeeds).toHaveBeenCalledTimes(1));

    await usePodcast.getState().searchDirectory("Sample", "US");
    expect(usePodcast.getState().discoverSearch?.shows[0]?.localFeedId).toBeUndefined();
    expect(usePodcast.getState().discoverSearch?.topResults[0]?.show?.localFeedId).toBeUndefined();

    resolveListFeeds([]);
    await unsubTask;
    expect(usePodcast.getState().discoverSearch?.shows[0]?.localFeedId).toBeUndefined();

    // 2) Existing search & channel results update immediately after OPML import without re-searching.
    const opmlShow = {
      collectionId: "77",
      collectionName: "OPML Show",
      artistId: "700",
      artistName: "OPML Net",
      feedUrl: "https://example.test/opml.xml",
    };
    const opmlChannel = {
      id: "id:700",
      artistId: "700",
      name: "OPML Net",
      showCount: 1,
      shows: [opmlShow],
    };
    const opmlEp = {
      trackId: "7701",
      trackName: "OPML Ep 1",
      collectionId: "77",
      collectionName: "OPML Show",
      feedUrl: "https://example.test/opml.xml",
    };
    usePodcast.setState({
      feeds: [],
      discoverItems: [opmlShow],
      discoverSearch: {
        query: "OPML",
        country: "US",
        topResults: [
          { kind: "show", show: opmlShow },
          { kind: "channel", channel: opmlChannel },
          { kind: "episode", episode: opmlEp },
        ],
        shows: [opmlShow],
        channels: [opmlChannel],
        episodes: [opmlEp],
      },
      activeChannel: opmlChannel,
      activeChannelShows: [opmlShow],
    });
    vi.mocked(Service.podcastImportOPMLDialog).mockResolvedValueOnce({
      total: 1,
      imported: 1,
      failed: 0,
      cancelled: false,
      results: [{ ok: true, feedId: "feed-opml", url: "https://example.test/opml.xml", title: "OPML Show" }],
    });
    vi.mocked(Service.podcastListFeeds).mockResolvedValueOnce([
      { ...sampleFeed, id: "feed-opml", url: "https://example.test/opml.xml", title: "OPML Show" },
    ]);

    await usePodcast.getState().importOPML();
    const afterOpml = usePodcast.getState();
    expect(afterOpml.discoverItems[0]?.localFeedId).toBe("feed-opml");
    expect(afterOpml.discoverSearch?.shows[0]?.localFeedId).toBe("feed-opml");
    expect(afterOpml.discoverSearch?.episodes[0]?.localFeedId).toBe("feed-opml");
    expect(afterOpml.discoverSearch?.channels[0]?.shows?.[0]?.localFeedId).toBe("feed-opml");
    expect(afterOpml.discoverSearch?.topResults[0]?.show?.localFeedId).toBe("feed-opml");
    expect(afterOpml.discoverSearch?.topResults[2]?.episode?.localFeedId).toBe("feed-opml");
    expect(afterOpml.activeChannelShows[0]?.localFeedId).toBe("feed-opml");
  });

  it("preserves Auto discoverCountry, uses resolved search country for channel lookup, and does not push stale global toast on channel error", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");
    const { useNotifications } = await import("../notifications");

    useNotifications.setState({ notice: null, pendingBackground: null });
    usePodcast.setState({ discoverCountry: "" });

    const ch = {
      id: "id:125443881",
      artistId: "125443881",
      name: "NPR",
      showCount: 1,
      shows: [{ collectionId: "1", collectionName: "NPR News", artistName: "NPR", feedUrl: "https://npr.org/1.xml" }],
    };
    vi.mocked(Service.podcastSearchGrouped)
      .mockResolvedValueOnce({
        query: "NPR",
        country: "US",
        topResults: [],
        shows: ch.shows,
        channels: [ch],
        episodes: [],
      })
      .mockResolvedValueOnce({
        query: "BBC",
        country: "GB",
        topResults: [],
        shows: [],
        channels: [],
        episodes: [],
      });
    vi.mocked(Service.podcastCharts).mockResolvedValueOnce({
      country: "CN",
      random: false,
      items: [],
    });
    vi.mocked(Service.podcastChannelShows).mockRejectedValueOnce(new Error("radio:podcastRateLimited"));

    await usePodcast.getState().searchDirectory("NPR");
    expect(Service.podcastSearchGrouped).toHaveBeenNthCalledWith(1, "NPR", "", 25);
    expect(usePodcast.getState().discoverCountry).toBe("");

    // Channel lookup uses the search's resolved country ("US"), and failure stays inline without adding a global toast.
    await usePodcast.getState().openChannel(ch);
    expect(Service.podcastChannelShows).toHaveBeenCalledWith("125443881", "US", 50);
    expect(usePodcast.getState().activeChannelError).toContain("podcastRateLimited");
    expect(useNotifications.getState().notice).toBeNull();

    // Subsequent search and charts still pass "" (Auto) instead of getting pinned to "US".
    await usePodcast.getState().searchDirectory("BBC");
    expect(Service.podcastSearchGrouped).toHaveBeenNthCalledWith(2, "BBC", "", 25);
    expect(usePodcast.getState().discoverCountry).toBe("");

    await usePodcast.getState().loadCharts({ random: false });
    expect(Service.podcastCharts).toHaveBeenCalledWith("", "", 200, false);
    expect(usePodcast.getState().discoverCountry).toBe("");
  });

  it("manages Top 200 chart slicing, hide-subscribed clamping, scroll snapshot, and external feed sync on unrendered ranks", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast, PODCAST_CHART_BATCH_SIZE, PODCAST_RANDOM_BATCH_SIZE } = await import("./podcast");

    const chart200 = Array.from({ length: 200 }, (_, i) => ({
      collectionId: String(1000 + i),
      collectionName: `Chart Show ${i + 1}`,
      artistName: `Host ${i + 1}`,
      collectionViewUrl: `https://podcasts.apple.com/us/podcast/id${1000 + i}`,
      chartRank: i + 1,
    }));

    vi.mocked(Service.podcastCharts).mockResolvedValueOnce({
      country: "US",
      random: false,
      items: chart200,
    });

    await usePodcast.getState().loadCharts({ country: "US", category: "", random: false });
    expect(Service.podcastCharts).toHaveBeenCalledWith("US", "", 200, false);
    expect(usePodcast.getState().discoverItems).toHaveLength(200);
    expect(usePodcast.getState().discoverChartVisibleCount).toBe(PODCAST_CHART_BATCH_SIZE);

    // Progressive batch increment & rank jump ensureVisible.
    usePodcast.getState().loadMoreDiscoverCharts();
    expect(usePodcast.getState().discoverChartVisibleCount).toBe(PODCAST_CHART_BATCH_SIZE * 2);
    usePodcast.getState().ensureDiscoverChartVisible(150);
    expect(usePodcast.getState().discoverChartVisibleCount).toBe(150);

    // Save scroll snapshot for current viewSeq.
    const seq = usePodcast.getState().discoverViewSeq;
    usePodcast.getState().saveDiscoverChartScroll({ viewSeq: seq, scrollTop: 1450, anchorId: "1149", containerWidth: 900 });
    expect(usePodcast.getState().discoverChartScrollTop).toBe(1450);
    expect(usePodcast.getState().discoverChartAnchorId).toBe("1149");

    // External subscribe to rank #150 via loadFeeds({ syncDiscover: true }) annotates rank #150.
    vi.mocked(Service.podcastListFeeds).mockResolvedValueOnce([
      {
        ...sampleFeed,
        id: "feed-150",
        url: "https://example.test/150.xml",
        aliasUrls: ["https://podcasts.apple.com/us/podcast/id1149"],
        subscribed: true,
      },
    ]);
    await usePodcast.getState().loadFeeds({ syncDiscover: true });
    expect(usePodcast.getState().discoverItems[149]?.localFeedId).toBe("feed-150");

    // External unsubscribe clears localFeedId on rank #150.
    vi.mocked(Service.podcastListFeeds).mockResolvedValueOnce([]);
    await usePodcast.getState().loadFeeds({ syncDiscover: true });
    expect(usePodcast.getState().discoverItems[149]?.localFeedId).toBeUndefined();

    // Random mode requests 200 pool and resets visible count to 12 and clears scroll snapshot.
    vi.mocked(Service.podcastCharts).mockResolvedValueOnce({
      country: "US",
      random: true,
      items: chart200,
    });
    await usePodcast.getState().loadCharts({ country: "US", category: "", random: true });
    expect(Service.podcastCharts).toHaveBeenLastCalledWith("US", "", 200, true);
    expect(usePodcast.getState().discoverChartVisibleCount).toBe(PODCAST_RANDOM_BATCH_SIZE);
    expect(usePodcast.getState().discoverChartScrollViewSeq).toBe(-1);
  });

  it("handles external subscription races: superseded loadFeeds, late chart arrival, and full discover search/channel sync", async () => {
    const { Service, events } = await import("../mygo");
    const { usePodcast } = await import("./podcast");

    const deferred = <T,>() => {
      let resolve!: (v: T) => void;
      const promise = new Promise<T>((r) => {
        resolve = r;
      });
      return { promise, resolve };
    };

    const show150 = {
      collectionId: "1149",
      collectionName: "Chart Show 150",
      artistName: "Host 150",
      feedUrl: "https://example.test/150.xml",
      collectionViewUrl: "https://podcasts.apple.com/us/podcast/id1149",
      chartRank: 150,
    };
    const feed150: PodcastFeed = {
      ...sampleFeed,
      id: "feed-150",
      title: "Chart Show 150",
      url: "https://example.test/150.xml",
      aliasUrls: ["https://podcasts.apple.com/us/podcast/id1149"],
      subscribed: true,
    };

    usePodcast.getState().initListeners();
    const onChanged = vi.mocked(events.podcastChanged.on).mock.calls[0]![0];

    // 1. P1-1 + P2-4: podcastChanged("feeds") starts loadFeeds A (syncDiscover=true),
    // ordinary loadFeeds B supersedes A and completes first -> B must STILL reconcile charts, search, channel, and browseShowData.
    usePodcast.setState({
      discoverItems: [show150],
      discoverSearch: {
        query: "150",
        country: "US",
        topResults: [{ kind: "show", show: show150 }],
        shows: [show150],
        channels: [{ id: "ch1", name: "Net", showCount: 1, shows: [show150] }],
        episodes: [
          {
            trackId: "ep150",
            trackName: "Ep 150",
            collectionId: "1149",
            collectionName: "Chart Show 150",
            feedUrl: show150.feedUrl,
            collectionViewUrl: show150.collectionViewUrl,
          },
        ],
      },
      activeChannel: { id: "ch1", name: "Net", showCount: 1, shows: [show150] },
      activeChannelShows: [show150],
      browseShowUrl: show150.collectionViewUrl,
      browseShowData: {
        feed: { ...feed150, id: "", subscribed: false },
        subscriptionUrl: show150.collectionViewUrl,
        episodes: [],
      },
    });

    const feedsA = deferred<PodcastFeed[]>();
    const feedsB = deferred<PodcastFeed[]>();
    vi.mocked(Service.podcastListFeeds)
      .mockReturnValueOnce(feedsA.promise)
      .mockReturnValueOnce(feedsB.promise);
    vi.mocked(Service.podcastLibrary).mockResolvedValue({ items: [], total: 0, offset: 0, hasMore: false });
    vi.mocked(Service.podcastListQueue).mockResolvedValue([]);

    onChanged("feeds"); // Starts Request A (syncDiscover=true)
    const ordinaryLoad = usePodcast.getState().loadFeeds(); // Starts Request B (ordinary)
    feedsB.resolve([feed150]);
    await ordinaryLoad;
    feedsA.resolve([]); // Stale Request A resolves later and must be ignored.
    await Promise.resolve();

    const afterRace1 = usePodcast.getState();
    expect(afterRace1.discoverItems[0]?.localFeedId).toBe("feed-150");
    expect(afterRace1.discoverSearch?.shows[0]?.localFeedId).toBe("feed-150");
    expect(afterRace1.discoverSearch?.topResults[0]?.show?.localFeedId).toBe("feed-150");
    expect(afterRace1.discoverSearch?.episodes[0]?.localFeedId).toBe("feed-150");
    expect(afterRace1.discoverSearch?.channels[0]?.shows?.[0]?.localFeedId).toBe("feed-150");
    expect(afterRace1.activeChannel?.shows?.[0]?.localFeedId).toBe("feed-150");
    expect(afterRace1.activeChannelShows[0]?.localFeedId).toBe("feed-150");
    expect(afterRace1.browseShowData?.feed.subscribed).toBe(true);
    expect(afterRace1.browseShowData?.feed.id).toBe("feed-150");

    // 2. P1-2 (subscribe): loadCharts starts while unsubscribed; external subscribe completes before late chart response arrives.
    const lateCharts = deferred<{ country: string; random: boolean; items: import("../mygo").PodcastDirectoryItem[] }>();
    const feed200: PodcastFeed = {
      ...sampleFeed,
      id: "feed-200",
      url: "https://example.test/200.xml",
      aliasUrls: ["https://podcasts.apple.com/us/podcast/id2000"],
      subscribed: true,
    };
    const show200 = {
      collectionId: "2000",
      collectionName: "Late Chart Show",
      artistName: "Host",
      collectionViewUrl: "https://podcasts.apple.com/us/podcast/id2000",
      chartRank: 150,
    };
    vi.mocked(Service.podcastCharts).mockReturnValueOnce(lateCharts.promise);
    const chartPromise = usePodcast.getState().loadCharts({ country: "US", random: false });

    // External subscribe arrives and commits while chart request is still in-flight (discoverItems is []).
    vi.mocked(Service.podcastListFeeds).mockResolvedValueOnce([feed150, feed200]);
    onChanged("feeds");
    await vi.waitFor(() => expect(usePodcast.getState().feeds).toHaveLength(2));

    // Late chart arrives WITHOUT feed-200 annotated -> must still show feed-200 as subscribed.
    lateCharts.resolve({ country: "US", random: false, items: [show200] });
    await chartPromise;
    expect(usePodcast.getState().discoverItems[0]?.localFeedId).toBe("feed-200");

    // 3. P1-2 (unsubscribe): late chart arrives WITH stale localFeedId after external unsubscribe already committed.
    const lateUnsubCharts = deferred<{ country: string; random: boolean; items: import("../mygo").PodcastDirectoryItem[] }>();
    vi.mocked(Service.podcastCharts).mockReturnValueOnce(lateUnsubCharts.promise);
    const chartPromise2 = usePodcast.getState().loadCharts({ country: "US", random: false });

    vi.mocked(Service.podcastListFeeds).mockResolvedValueOnce([]);
    onChanged("feeds");
    await vi.waitFor(() => expect(usePodcast.getState().feeds).toHaveLength(0));

    lateUnsubCharts.resolve({
      country: "US",
      random: false,
      items: [{ ...show200, localFeedId: "feed-200" }],
    });
    await chartPromise2;
    expect(usePodcast.getState().discoverItems[0]?.localFeedId).toBeUndefined();
  });

  it("ignores stale search/charts retry callbacks after switching region or view, while preserving normal retry and country sync", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");
    const { useNotifications } = await import("../notifications");

    useNotifications.setState({ notice: null, pendingBackground: null });
    usePodcast.setState({ discoverCountry: "US" });

    const cnShow = {
      collectionId: "200",
      collectionName: "CN Result",
      artistName: "CN Host",
      feedUrl: "https://example.cn/feed.xml",
    };

    // 1) US search fails -> toast retry captured -> switch to CN & succeed -> old US retry must be a no-op.
    vi.mocked(Service.podcastSearchGrouped)
      .mockRejectedValueOnce(new Error("us timeout"))
      .mockResolvedValueOnce({
        query: "abc",
        country: "CN",
        topResults: [{ kind: "show", show: cnShow }],
        shows: [cnShow],
        channels: [],
        episodes: [],
      });

    await usePodcast.getState().searchDirectory("abc", "US");
    expect(usePodcast.getState().discoverCountry).toBe("US");
    const staleUsRetry = useNotifications.getState().notice?.retry;
    expect(staleUsRetry).toBeTypeOf("function");

    usePodcast.getState().setDiscoverCountry("CN");
    await vi.waitFor(() => expect(usePodcast.getState().discoverSearch?.country).toBe("CN"));
    expect(Service.podcastSearchGrouped).toHaveBeenCalledTimes(2);

    await staleUsRetry?.();
    expect(Service.podcastSearchGrouped).toHaveBeenCalledTimes(2);
    expect(usePodcast.getState().discoverCountry).toBe("CN");
    expect(usePodcast.getState().discoverSearch?.shows[0]?.collectionName).toBe("CN Result");

    // 2) Normal retry while still on the failed search works cleanly.
    vi.mocked(Service.podcastSearchGrouped)
      .mockRejectedValueOnce(new Error("transient"))
      .mockResolvedValueOnce({
        query: "xyz",
        country: "CN",
        topResults: [{ kind: "show", show: cnShow }],
        shows: [cnShow],
        channels: [],
        episodes: [],
      });
    await usePodcast.getState().searchDirectory("xyz", "CN");
    const activeRetry = useNotifications.getState().notice?.retry;
    expect(activeRetry).toBeTypeOf("function");
    await activeRetry?.();
    expect(Service.podcastSearchGrouped).toHaveBeenLastCalledWith("xyz", "CN", 25);
    expect(usePodcast.getState().discoverSearch?.shows[0]?.collectionName).toBe("CN Result");

    // 3) Stale charts retry is also ignored after moving to a new search.
    vi.mocked(Service.podcastCharts).mockRejectedValueOnce(new Error("charts down"));
    await usePodcast.getState().loadCharts({ country: "US", random: false });
    const staleChartsRetry = useNotifications.getState().notice?.retry;
    expect(staleChartsRetry).toBeTypeOf("function");

    vi.mocked(Service.podcastSearchGrouped).mockResolvedValueOnce({
      query: "auto",
      country: "US",
      topResults: [],
      shows: [],
      channels: [],
      episodes: [],
    });
    await usePodcast.getState().searchDirectory("auto", "");
    expect(usePodcast.getState().discoverCountry).toBe("");

    await staleChartsRetry?.();
    expect(Service.podcastCharts).toHaveBeenCalledTimes(1);
    expect(usePodcast.getState().discoverMode).toBe("search");
  });

  it("browses unsubscribed shows inline, guards stale responses, loads all episodes, and syncs subscribe/unsubscribe state", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");

    let resolveA!: (v: Awaited<ReturnType<typeof Service.podcastBrowseShow>>) => void;
    let resolveB!: (v: Awaited<ReturnType<typeof Service.podcastBrowseShow>>) => void;
    vi.mocked(Service.podcastBrowseShow)
      .mockReturnValueOnce(new Promise((r) => { resolveA = r; }))
      .mockReturnValueOnce(new Promise((r) => { resolveB = r; }))
      .mockResolvedValueOnce({
        feed: { ...sampleFeed, id: "", subscribed: false, url: "https://example.test/b.xml", title: "Show B" },
        episodes: [sampleEp, { ...sampleEp, id: "", guid: "ep2", title: "Episode 2", url: "https://example.test/ep2.mp3" }],
        episodesTruncated: false,
        subscriptionUrl: "https://example.test/b.xml",
      });

    const pA = usePodcast.getState().openBrowseShow("https://example.test/a.xml");
    const pB = usePodcast.getState().openBrowseShow("https://example.test/b.xml");

    resolveB({
      feed: { ...sampleFeed, id: "", subscribed: false, url: "https://example.test/b.xml", title: "Show B" },
      episodes: [sampleEp],
      episodesTruncated: true,
      subscriptionUrl: "https://example.test/b.xml",
    });
    await pB;
    resolveA({
      feed: { ...sampleFeed, id: "", subscribed: false, url: "https://example.test/a.xml", title: "Show A" },
      episodes: [],
      subscriptionUrl: "https://example.test/a.xml",
    });
    await pA;

    expect(usePodcast.getState().browseShowData?.feed.title).toBe("Show B");
    expect(usePodcast.getState().browseShowData?.episodesTruncated).toBe(true);

    // Load all episodes updates browseShowData cleanly.
    await usePodcast.getState().loadAllBrowseEpisodes();
    expect(Service.podcastBrowseShow).toHaveBeenLastCalledWith("https://example.test/b.xml", "", 0);
    expect(usePodcast.getState().browseShowData?.episodes).toHaveLength(2);
    expect(usePodcast.getState().browseShowData?.episodesTruncated).toBe(false);

    // Subscribing from browse view updates browseShowData & discoverItems.
    usePodcast.setState({
      discoverItems: [
        {
          collectionId: "b1",
          collectionName: "Show B",
          artistName: "Host",
          feedUrl: "https://example.test/b.xml",
        },
      ],
    });
    const subscribedB = { ...sampleFeed, id: "feed-b", url: "https://example.test/b.xml", title: "Show B", subscribed: true };
    vi.mocked(Service.podcastSubscribe).mockResolvedValueOnce(subscribedB);
    vi.mocked(Service.podcastListFeeds).mockResolvedValueOnce([subscribedB]);
    const res = await usePodcast.getState().subscribeBrowseShow();
    expect(res?.id).toBe("feed-b");
    expect(usePodcast.getState().browseShowData?.feed.subscribed).toBe(true);
    expect(usePodcast.getState().browseShowData?.feed.id).toBe("feed-b");
    expect(usePodcast.getState().discoverItems[0]?.localFeedId).toBe("feed-b");

    // Unsubscribing clears browseShowData.feed.subscribed.
    vi.mocked(Service.podcastUnsubscribe).mockResolvedValueOnce(undefined);
    vi.mocked(Service.podcastListFeeds).mockResolvedValueOnce([]);
    vi.mocked(Service.podcastLibrary).mockResolvedValueOnce({ items: [], total: 0, offset: 0, hasMore: false });
    await usePodcast.getState().unsubscribeFeed("feed-b");
    expect(usePodcast.getState().browseShowData?.feed.subscribed).toBe(false);
    expect(usePodcast.getState().browseShowData?.feed.id).toBe("");
  });

  it("quick-subscribes by URL with automatic Apple fallback and per-URL in-flight guard", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");

    const blockedRss = "https://feed.xyzfm.space/blocked";
    const appleUrl = "https://podcasts.apple.com/cn/podcast/show/id1559695855?uo=4";
    const subscribedShow = {
      ...sampleFeed,
      id: "feed-apple",
      url: "https://podcasts.apple.com/cn/podcast/id1559695855",
      title: "知行小酒馆",
      subscribed: true,
    };

    usePodcast.setState({
      discoverItems: [
        {
          collectionId: "1559695855",
          collectionName: "知行小酒馆",
          artistName: "有知有行",
          feedUrl: blockedRss,
          collectionViewUrl: appleUrl,
        },
      ],
    });
    vi.mocked(Service.podcastSubscribeWithFallback).mockResolvedValueOnce(subscribedShow);
    vi.mocked(Service.podcastListFeeds).mockResolvedValueOnce([subscribedShow]);

    const feed = await usePodcast.getState().subscribeShowByUrl(blockedRss, appleUrl);
    expect(feed?.id).toBe("feed-apple");
    expect(Service.podcastSubscribeWithFallback).toHaveBeenCalledWith(blockedRss, appleUrl);
    expect(usePodcast.getState().discoverItems[0]?.localFeedId).toBe("feed-apple");
    expect(usePodcast.getState().subscribingUrls[blockedRss]).toBeUndefined();
  });

  it("handles concurrent subscribeBrowseShow and loadAllBrowseEpisodes without stranding busy state or clobbering subscription", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");

    const showUrl = "https://example.test/concurrent.xml";
    const initialData = {
      feed: { ...sampleFeed, id: "", subscribed: false, url: showUrl, title: "Concurrent Show" },
      episodes: [sampleEp],
      episodesTruncated: true,
      subscriptionUrl: showUrl,
    };
    const fullStaleData = {
      feed: { ...sampleFeed, id: "", subscribed: false, url: showUrl, title: "Concurrent Show" },
      episodes: [sampleEp, { ...sampleEp, id: "", guid: "ep2", title: "Episode 2", url: "https://example.test/ep2.mp3" }],
      episodesTruncated: false,
      subscriptionUrl: showUrl,
    };
    const subscribedFeed = { ...sampleFeed, id: "feed-conc", subscribed: true, url: showUrl, title: "Concurrent Show" };

    // Case 1: subscribe starts -> loadAll starts and resolves FIRST -> subscribe resolves SECOND.
    let resolveSub1!: (f: PodcastFeed) => void;
    let resolveAll1!: (p: Awaited<ReturnType<typeof Service.podcastBrowseShow>>) => void;
    vi.mocked(Service.podcastBrowseShow)
      .mockResolvedValueOnce(initialData)
      .mockReturnValueOnce(new Promise((r) => { resolveAll1 = r; }));
    vi.mocked(Service.podcastSubscribe).mockReturnValueOnce(new Promise((r) => { resolveSub1 = r; }));
    vi.mocked(Service.podcastListFeeds).mockResolvedValue([subscribedFeed]);

    await usePodcast.getState().openBrowseShow(showUrl);
    const pSub1 = usePodcast.getState().subscribeBrowseShow();
    expect(usePodcast.getState().browseShowSubscribing).toBe(true);

    const pAll1 = usePodcast.getState().loadAllBrowseEpisodes();
    expect(usePodcast.getState().browseShowLoadingAll).toBe(true);
    expect(usePodcast.getState().browseShowSubscribing).toBe(true);

    resolveAll1(fullStaleData);
    await pAll1;
    expect(usePodcast.getState().browseShowData?.episodes).toHaveLength(2);
    expect(usePodcast.getState().browseShowSubscribing).toBe(true);

    resolveSub1(subscribedFeed);
    await pSub1;
    expect(usePodcast.getState().browseShowSubscribing).toBe(false);
    expect(usePodcast.getState().browseShowData?.feed.subscribed).toBe(true);
    expect(usePodcast.getState().browseShowData?.feed.id).toBe("feed-conc");

    // Case 2: subscribe resolves FIRST -> stale loadAll (with subscribed: false) resolves SECOND.
    const showUrl2 = "https://example.test/concurrent-2.xml";
    const initialData2 = {
      feed: { ...sampleFeed, id: "", subscribed: false, url: showUrl2, title: "Concurrent Show 2" },
      episodes: [sampleEp],
      episodesTruncated: true,
      subscriptionUrl: showUrl2,
    };
    const staleAllData2 = {
      feed: { ...sampleFeed, id: "", subscribed: false, url: showUrl2, title: "Concurrent Show 2" },
      episodes: [sampleEp, { ...sampleEp, id: "", guid: "ep2", title: "Episode 2", url: "https://example.test/ep2.mp3" }],
      episodesTruncated: false,
      subscriptionUrl: showUrl2,
    };
    const subscribedFeed2 = { ...sampleFeed, id: "feed-conc-2", subscribed: true, url: showUrl2, title: "Concurrent Show 2" };

    let resolveSub2!: (f: PodcastFeed) => void;
    let resolveAll2!: (p: Awaited<ReturnType<typeof Service.podcastBrowseShow>>) => void;
    vi.mocked(Service.podcastBrowseShow)
      .mockResolvedValueOnce(initialData2)
      .mockReturnValueOnce(new Promise((r) => { resolveAll2 = r; }));
    vi.mocked(Service.podcastSubscribe).mockReturnValueOnce(new Promise((r) => { resolveSub2 = r; }));
    vi.mocked(Service.podcastListFeeds).mockResolvedValue([subscribedFeed, subscribedFeed2]);

    await usePodcast.getState().openBrowseShow(showUrl2);
    const pSub2 = usePodcast.getState().subscribeBrowseShow();
    const pAll2 = usePodcast.getState().loadAllBrowseEpisodes();

    resolveSub2(subscribedFeed2);
    await pSub2;
    expect(usePodcast.getState().browseShowSubscribing).toBe(false);
    expect(usePodcast.getState().browseShowData?.feed.subscribed).toBe(true);

    resolveAll2(staleAllData2);
    await pAll2;
    expect(usePodcast.getState().browseShowData?.episodes).toHaveLength(2);
    expect(usePodcast.getState().browseShowData?.feed.subscribed).toBe(true);
    expect(usePodcast.getState().browseShowData?.feed.id).toBe("feed-conc-2");
    expect(usePodcast.getState().browseShowSubscribing).toBe(false);

    // Case 3: failed subscribe after concurrent loadAll still clears browseShowSubscribing.
    const showUrl3 = "https://example.test/concurrent-3.xml";
    let rejectSub3!: (err: Error) => void;
    let resolveAll3!: (p: Awaited<ReturnType<typeof Service.podcastBrowseShow>>) => void;
    vi.mocked(Service.podcastBrowseShow)
      .mockResolvedValueOnce({ ...initialData, feed: { ...initialData.feed, url: showUrl3 }, subscriptionUrl: showUrl3 })
      .mockReturnValueOnce(new Promise((r) => { resolveAll3 = r; }));
    vi.mocked(Service.podcastSubscribe).mockReturnValueOnce(new Promise((_, rej) => { rejectSub3 = rej; }));

    await usePodcast.getState().openBrowseShow(showUrl3);
    const pSub3 = usePodcast.getState().subscribeBrowseShow();
    const pAll3 = usePodcast.getState().loadAllBrowseEpisodes();
    resolveAll3({ ...fullStaleData, feed: { ...fullStaleData.feed, url: showUrl3 }, subscriptionUrl: showUrl3 });
    await pAll3;
    rejectSub3(new Error("network fail"));
    await pSub3;
    expect(usePodcast.getState().browseShowSubscribing).toBe(false);
  });

  it("prevents duplicate subscribe and preserves subscription state when opening View show right after quick subscribe", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");

    const rssUrl = "https://feed.xyzfm.space/quick";
    const searchAppleUrl = "https://podcasts.apple.com/cn/podcast/quick-show/id1559695855?uo=4";
    const canonicalAppleUrl = "https://podcasts.apple.com/cn/podcast/id1559695855";
    const subscribedFeed = { ...sampleFeed, id: "feed-quick", subscribed: true, url: canonicalAppleUrl, title: "Quick Show" };

    let resolveSub!: (f: PodcastFeed) => void;
    let resolveBrowse!: (p: Awaited<ReturnType<typeof Service.podcastBrowseShow>>) => void;
    vi.mocked(Service.podcastSubscribeWithFallback).mockReturnValueOnce(new Promise((r) => { resolveSub = r; }));
    vi.mocked(Service.podcastBrowseShow).mockReturnValueOnce(new Promise((r) => { resolveBrowse = r; }));
    vi.mocked(Service.podcastListFeeds).mockResolvedValue([subscribedFeed]);

    // 1. User clicks "+" quick subscribe on card, then immediately clicks "View show".
    const pQuick = usePodcast.getState().subscribeShowByUrl(rssUrl, searchAppleUrl);
    const pBrowse = usePodcast.getState().openBrowseShow(rssUrl, searchAppleUrl);

    expect(usePodcast.getState().browseShowSubscribing).toBe(true);

    // 2. Attempting to subscribe again from browse view while quick subscribe is in-flight is a no-op.
    const dup = await usePodcast.getState().subscribeBrowseShow();
    expect(dup).toBeNull();
    expect(Service.podcastSubscribeWithFallback).toHaveBeenCalledTimes(1);

    // 3. Quick subscribe finishes BEFORE openBrowseShow resolves with stale subscribed: false.
    resolveSub(subscribedFeed);
    await pQuick;
    expect(usePodcast.getState().browseShowSubscribing).toBe(false);

    resolveBrowse({
      feed: { ...sampleFeed, id: "", subscribed: false, url: canonicalAppleUrl, title: "Quick Show" },
      episodes: [sampleEp],
      episodesTruncated: false,
      subscriptionUrl: searchAppleUrl,
    });
    await pBrowse;

    // Browse view reflects the completed subscription instead of regressing to unsubscribed.
    expect(usePodcast.getState().browseShowData?.feed.subscribed).toBe(true);
    expect(usePodcast.getState().browseShowData?.feed.id).toBe("feed-quick");
    expect(usePodcast.getState().browseShowSubscribing).toBe(false);
  });

  it("ignores stale loadFeeds responses that arrive after unsubscribeFeed", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast, findSubscribedFeedId } = await import("./podcast");

    const feedA: PodcastFeed = {
      ...sampleFeed,
      id: "feed-a",
      url: "https://example.test/a.xml",
      aliasUrls: ["https://podcasts.apple.com/cn/podcast/id111"],
      subscribed: true,
    };
    usePodcast.setState({
      feeds: [feedA],
      feedsLoaded: true,
      subscribedByUrlKey: {
        "https://example.test/a.xml": "feed-a",
        "apple-id:111": "feed-a",
      },
    });

    // Case 1: loadFeeds #1 starts before unsubscribe; unsubscribe finishes (#2 resolves []);
    // then stale loadFeeds #1 resolves with [feedA] -> must NOT resurrect feedA.
    let resolveStaleLoad!: (feeds: PodcastFeed[]) => void;
    vi.mocked(Service.podcastListFeeds)
      .mockReturnValueOnce(new Promise((r) => { resolveStaleLoad = r; }))
      .mockResolvedValueOnce([]);
    vi.mocked(Service.podcastUnsubscribe).mockResolvedValueOnce(undefined);
    vi.mocked(Service.podcastLibrary).mockResolvedValue({ items: [], total: 0, offset: 0, hasMore: false });

    const pStale = usePodcast.getState().loadFeeds();
    await usePodcast.getState().unsubscribeFeed("feed-a");
    expect(usePodcast.getState().feeds).toEqual([]);
    expect(findSubscribedFeedId(usePodcast.getState(), ["https://podcasts.apple.com/cn/podcast/id111"])).toBe("");

    resolveStaleLoad([feedA]);
    await pStale;
    expect(usePodcast.getState().feeds).toEqual([]);
    expect(findSubscribedFeedId(usePodcast.getState(), ["https://podcasts.apple.com/cn/podcast/id111"])).toBe("");

    // Case 2: loadFeeds #1 starts before unsubscribe; unsubscribe triggers loadFeeds #2 (still pending);
    // stale loadFeeds #1 resolves BEFORE #2 -> must be ignored and keep feedsLoading true until #2 completes.
    usePodcast.setState({ feeds: [feedA], feedsLoaded: true });
    let resolveStale2!: (feeds: PodcastFeed[]) => void;
    let resolveFresh2!: (feeds: PodcastFeed[]) => void;
    vi.mocked(Service.podcastListFeeds)
      .mockReturnValueOnce(new Promise((r) => { resolveStale2 = r; }))
      .mockReturnValueOnce(new Promise((r) => { resolveFresh2 = r; }));
    vi.mocked(Service.podcastUnsubscribe).mockResolvedValueOnce(undefined);

    const pStale2 = usePodcast.getState().loadFeeds();
    const pUnsub2 = usePodcast.getState().unsubscribeFeed("feed-a");
    await Promise.resolve();
    await Promise.resolve();

    resolveStale2([feedA]);
    await pStale2;
    expect(usePodcast.getState().feeds).toEqual([]);
    expect(usePodcast.getState().feedsLoading).toBe(true);

    resolveFresh2([]);
    await pUnsub2;
    expect(usePodcast.getState().feeds).toEqual([]);
    expect(usePodcast.getState().feedsLoading).toBe(false);
  });

  it("prefers podcastSubscribeWithSeed with inferred discover/preview metadata when supported", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");

    const seedMock = vi.fn();
    (Service as unknown as Record<string, unknown>).podcastSubscribeWithSeed = seedMock;
    try {
      const feedUrl = "https://seed.example.test/feed.xml";
      const appleUrl = "https://podcasts.apple.com/cn/podcast/seed/id888888?uo=4";
      const syncedFeed: PodcastFeed = {
        ...sampleFeed,
        id: "feed-seed",
        url: feedUrl,
        title: "Seeded Show",
        author: "Seed Host",
        initialSyncPending: true,
        episodeCount: 0,
        unplayedCount: 0,
      };
      usePodcast.setState({
        discoverItems: [
          {
            collectionId: "888888",
            collectionName: "Seeded Show",
            artistName: "Seed Host",
            artworkUrl: "https://cdn.example.test/art.jpg",
            feedUrl,
            collectionViewUrl: appleUrl,
          },
        ],
      });
      seedMock.mockResolvedValueOnce(syncedFeed);
      vi.mocked(Service.podcastListFeeds).mockResolvedValueOnce([syncedFeed]);

      const res = await usePodcast.getState().subscribeShowByUrl(feedUrl, appleUrl);
      expect(res?.id).toBe("feed-seed");
      expect(seedMock).toHaveBeenCalledWith({
        url: feedUrl,
        fallbackUrl: appleUrl,
        title: "Seeded Show",
        author: "Seed Host",
        image: "https://cdn.example.test/art.jpg",
        website: appleUrl,
        description: undefined,
      });

      // confirmSubscribe also forwards preview metadata through podcastSubscribeWithSeed.
      usePodcast.setState({
        previewOpen: true,
        previewData: {
          feed: { ...sampleFeed, id: "", subscribed: false, url: "https://prev.example.test/rss.xml", title: "Previewed", author: "Prev Host", image: "https://cdn.example.test/p.jpg" },
          episodes: [],
          subscriptionUrl: "https://prev.example.test/rss.xml",
        },
      });
      const prevSub: PodcastFeed = { ...sampleFeed, id: "feed-prev", url: "https://prev.example.test/rss.xml", title: "Previewed", initialSyncPending: true };
      seedMock.mockResolvedValueOnce(prevSub);
      vi.mocked(Service.podcastListFeeds).mockResolvedValueOnce([prevSub]);
      const confirmed = await usePodcast.getState().confirmSubscribe("https://prev.example.test/rss.xml");
      expect(confirmed?.id).toBe("feed-prev");
      expect(seedMock).toHaveBeenLastCalledWith({
        url: "https://prev.example.test/rss.xml",
        title: "Previewed",
        author: "Prev Host",
        image: "https://cdn.example.test/p.jpg",
        website: undefined,
        description: "Desc",
      });
    } finally {
      delete (Service as unknown as Record<string, unknown>).podcastSubscribeWithSeed;
    }
  });

  it("keeps a newer external show patch when the opening read resolves last", async () => {
    const { Service, events } = await import("../mygo");
    const { usePodcast } = await import("./podcast");
    usePodcast.getState().initListeners();
    const cfg = { speed: 1.3, sort: "", skipIntro: 0, skipOutro: 0, completionSeconds: 0,
      skipBack: 0, skipForward: 0, autoDownload: false, autoCleanup: false };
    let resolve!: (v: typeof cfg) => void;
    vi.mocked(Service.podcastGetShowSettings)
      .mockReturnValueOnce(new Promise((r) => { resolve = r; }))
      .mockResolvedValueOnce({ ...cfg, speed: 2 });
    const opening = usePodcast.getState().openShowSettings("f1");
    await vi.mocked(events.podcastShowSettingsChanged.on).mock.calls.at(-1)![0]("f1");
    resolve(cfg);
    await opening;
    expect(usePodcast.getState().showSettings?.speed).toBe(2);
    vi.mocked(Service.podcastPatchShowSettings).mockResolvedValueOnce({ ...cfg, speed: 2, skipIntro: 15 });
    await usePodcast.getState().saveShowSettings("f1", { skipIntro: 15 });
    expect(Service.podcastPatchShowSettings).toHaveBeenCalledWith("f1", { skipIntro: 15 });
  });

  it("syncs external show preferences and clears an unsubscribed show and filters", async () => {
    const { Service, events } = await import("../mygo");
    const { usePodcast } = await import("./podcast");
    usePodcast.getState().initListeners();
    usePodcast.setState({ feeds: [sampleFeed], selectedFeedId: "f1", libraryFeedId: "f1", showSettingsFeedId: "f1",
      selectionScope: "show", selectedEpisodeIds: ["ep"], showTotal: 1 });
    vi.mocked(Service.podcastLibrary).mockResolvedValue({ items: [], total: 0, offset: 0, hasMore: false });
    vi.mocked(Service.podcastGetShowSettings).mockResolvedValue({
      speed: 2, sort: "oldest", skipIntro: 1, skipOutro: 0, completionSeconds: 5,
      skipBack: 0, skipForward: 0, autoDownload: false, autoCleanup: false,
    });
    await vi.mocked(events.podcastShowSettingsChanged.on).mock.calls.at(-1)![0]("f1");
    expect(usePodcast.getState()).toMatchObject({ showSort: "oldest", showSettings: { speed: 2 } });
    vi.mocked(events.podcastUnsubscribed.on).mock.calls.at(-1)![0]("f1");
    expect(usePodcast.getState()).toMatchObject({ feeds: [], selectedFeedId: null, showTotal: 0,
      libraryFeedId: "", showSettingsFeedId: null, showSettings: null, selectedEpisodeIds: [] });
  });

  it("reloads feeds and show episodes only once per podcastChanged('feeds') event", async () => {
    const { Service, events } = await import("../mygo");
    const { usePodcast } = await import("./podcast");

    let onChanged: ((reason: string) => void) | undefined;
    vi.mocked(events.podcastChanged.on).mockImplementation((cb: (reason: string) => void) => {
      onChanged = cb;
      return () => {};
    });
    usePodcast.getState().initListeners();

    vi.mocked(Service.podcastListFeeds).mockClear();
    vi.mocked(Service.podcastLibrary).mockClear();
    vi.mocked(Service.podcastListFeeds).mockResolvedValue([sampleFeed]);
    vi.mocked(Service.podcastLibrary).mockResolvedValue({ items: [], total: 0, offset: 0, hasMore: false });
    usePodcast.setState({ selectedFeedId: "f1" });

    expect(onChanged).toBeTypeOf("function");
    onChanged!("feeds");
    await new Promise((r) => setTimeout(r, 0));

    expect(Service.podcastListFeeds).toHaveBeenCalledTimes(1);
    // 1 call for selected show episodes + 1 call for library view (not 2 show calls).
    expect(Service.podcastLibrary).toHaveBeenCalledTimes(2);
  });

  it("C5: ignores stale out-of-order loadQueue and loadDownloads responses after mutations", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");

    let resolveStaleQueue!: (v: PodcastEpisodeDetail[]) => void;
    const staleQueueP = new Promise<PodcastEpisodeDetail[]>((r) => {
      resolveStaleQueue = r;
    });
    vi.mocked(Service.podcastListQueue).mockReturnValueOnce(staleQueueP);
    vi.mocked(Service.podcastQueueClear).mockResolvedValueOnce(undefined);

    const loadP = usePodcast.getState().loadQueue();
    await usePodcast.getState().queueClear();
    expect(usePodcast.getState().queue).toEqual([]);

    resolveStaleQueue([sampleEp]);
    await loadP;
    expect(usePodcast.getState().queue).toEqual([]);

    // Same guard for loadDownloads: older request finishing after newer request.
    let resolveOldDl!: (v: PodcastEpisodeDetail[]) => void;
    const oldDlP = new Promise<PodcastEpisodeDetail[]>((r) => {
      resolveOldDl = r;
    });
    vi.mocked(Service.podcastListDownloads)
      .mockReturnValueOnce(oldDlP)
      .mockResolvedValueOnce([]);
    vi.mocked(Service.podcastDownloadStats).mockResolvedValue({
      downloads: 0,
      completed: 0,
      bytes: 0,
      availableBytes: 0,
      directory: "",
    });

    const dl1 = usePodcast.getState().loadDownloads();
    await usePodcast.getState().loadDownloads();
    expect(usePodcast.getState().downloads).toEqual([]);

    resolveOldDl([sampleEp]);
    await dl1;
    expect(usePodcast.getState().downloads).toEqual([]);
  });

  it("unifies storageSummary ownership, deduplicates passive scans, and serializes forced refreshes", async () => {
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");

    const mkSummary = (audioBytes: number) => ({
      audioBytes,
      audioCompletedBytes: audioBytes,
      audioPartialBytes: 0,
      audioCompletedCount: audioBytes > 0 ? 1 : 0,
      audioActiveCount: 0,
      playedAudioBytes: 0,
      playedAudioCount: 0,
      partialReclaimBytes: 0,
      partialReclaimCount: 0,
      speechModelsBytes: 0,
      speechModelsInstalled: 0,
      speechRuntimeBytes: 0,
      speechTempBytes: 0,
      transcriptCacheBytes: 0,
      transcriptCacheCount: 0,
      transcriptReclaimBytes: 0,
      transcriptReclaimCount: 0,
      totalBytes: audioBytes,
      maxStorageBytes: 0,
      availableBytes: 1_000_000,
      downloadDir: "/d",
      dataDir: "/data",
    });

    const summaryMock = vi.fn();
    const cleanupMock = vi.fn().mockResolvedValue({ rule: "played", removedCount: 1, freedBytes: 500, skippedActive: 0 });
    (Service as unknown as Record<string, unknown>).storageGetSummary = summaryMock;
    (Service as unknown as Record<string, unknown>).storageCleanup = cleanupMock;
    try {
      vi.mocked(Service.podcastListDownloads).mockResolvedValue([]);
      vi.mocked(Service.podcastDownloadStats).mockResolvedValue({
        downloads: 0,
        completed: 0,
        bytes: 0,
        availableBytes: 1_000_000,
        directory: "/d",
      });

      // 1. loadDownloads never invokes storageGetSummary directly.
      await usePodcast.getState().loadDownloads();
      expect(summaryMock).not.toHaveBeenCalled();

      // 2. Concurrent passive loadStorageSummary calls deduplicate into a single RPC.
      let resolveFirst!: (v: ReturnType<typeof mkSummary>) => void;
      summaryMock.mockReturnValueOnce(new Promise((r) => { resolveFirst = r; }));
      const p1 = usePodcast.getState().loadStorageSummary();
      const p2 = usePodcast.getState().loadStorageSummary();
      expect(summaryMock).toHaveBeenCalledTimes(1);

      // 3. A forced refresh arriving while scan #1 is in flight queues ONE serial follow-up
      // rather than launching an overlapping scan whose stale sibling could clobber it.
      let resolveSecond!: (v: ReturnType<typeof mkSummary>) => void;
      summaryMock.mockReturnValueOnce(new Promise((r) => { resolveSecond = r; }));
      const pForced = usePodcast.getState().loadStorageSummary({ force: true });
      expect(summaryMock).toHaveBeenCalledTimes(1); // still serial until #1 settles

      resolveFirst(mkSummary(1000));
      await Promise.resolve();
      await Promise.resolve();
      expect(summaryMock).toHaveBeenCalledTimes(2);
      expect(usePodcast.getState().storageSummary?.audioBytes).toBe(1000);
      expect(usePodcast.getState().storageLoading).toBe(true);

      resolveSecond(mkSummary(200));
      await Promise.all([p1, p2, pForced]);
      expect(usePodcast.getState().storageSummary?.audioBytes).toBe(200);
      expect(usePodcast.getState().storageLoading).toBe(false);

      // 4. cleanupStorage triggers exactly ONE storageGetSummary call (not two via loadDownloads).
      summaryMock.mockClear();
      summaryMock.mockResolvedValueOnce(mkSummary(0));
      await usePodcast.getState().cleanupStorage("played");
      expect(summaryMock).toHaveBeenCalledTimes(1);
      expect(usePodcast.getState().storageSummary?.audioBytes).toBe(0);

      // 5. podcastChanged('storage'/'downloads') during initial scan (while storageSummary is still null)
      // queues a follow-up scan instead of being dropped.
      let onChanged: ((reason: string) => void) | undefined;
      const { events } = await import("../mygo");
      vi.mocked(events.podcastChanged.on).mockImplementation((cb: (reason: string) => void) => {
        onChanged = cb;
        return () => {};
      });
      usePodcast.getState().initListeners();
      usePodcast.setState({ storageSummary: null, storageLoading: false });
      summaryMock.mockClear();
      let resolveInit!: (v: ReturnType<typeof mkSummary>) => void;
      summaryMock
        .mockReturnValueOnce(new Promise((r) => { resolveInit = r; }))
        .mockResolvedValueOnce(mkSummary(900));

      const pInit = usePodcast.getState().loadStorageSummary();
      expect(usePodcast.getState().storageSummary).toBeNull();
      expect(usePodcast.getState().storageLoading).toBe(true);
      onChanged?.("storage");
      resolveInit(mkSummary(0));
      await pInit;
      expect(summaryMock).toHaveBeenCalledTimes(2);
      expect(usePodcast.getState().storageSummary?.audioBytes).toBe(900);
    } finally {
      delete (Service as unknown as Record<string, unknown>).storageGetSummary;
      delete (Service as unknown as Record<string, unknown>).storageCleanup;
    }
  });
});

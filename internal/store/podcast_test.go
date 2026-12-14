package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"radio-desktop/internal/model"
)

func TestSchemaV3MigrationAndRejection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "radio.db")
	// Simulate a v1 database created by an earlier release.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaV1 + "PRAGMA user_version = 1;"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()

	st, err := Open(path)
	if err != nil {
		t.Fatalf("migrate v1 -> v3: %v", err)
	}
	var ver int
	if err := st.db.QueryRow("PRAGMA user_version").Scan(&ver); err != nil || ver != currentSchemaVersion {
		t.Fatalf("user_version = %d (want %d), err = %v", ver, currentSchemaVersion, err)
	}
	if _, err := st.db.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	st.Close()

	if newer, err := Open(path); err == nil {
		newer.Close()
		t.Fatal("expected error opening schema v99")
	}
}

func TestPodcastSubscribeRefreshInboxAndProgress(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	preview := model.PodcastPreview{
		Feed: model.PodcastFeed{
			URL:    "https://example.test/feed.xml",
			Title:  "Tech Talk",
			Author: "Alice",
			Image:  "https://example.test/cover.jpg",
		},
		Episodes: []model.PodcastEpisode{
			{GUID: "ep-1", Title: "Episode 1", Published: "2026-01-01T00:00:00Z", URL: "https://example.test/1.mp3", Bytes: 1000, DurationMs: 60000, SourceOrder: 1},
			{GUID: "ep-2", Title: "Episode 2", Published: "2026-01-02T00:00:00Z", URL: "https://example.test/2.mp3", Bytes: 2000, DurationMs: 120000, SourceOrder: 0},
		},
	}

	feed, err := st.SubscribePodcast(preview, "https://podcasts.apple.com/us/podcast/id123")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if !feed.Subscribed || feed.Revision != 1 {
		t.Fatalf("unexpected feed state: %+v", feed)
	}

	// Alias lookup should resolve to the same feed.
	urls, err := st.SubscribedPodcastURLMap()
	if err != nil {
		t.Fatal(err)
	}
	if urls["https://podcasts.apple.com/us/podcast/id123"] != feed.ID || urls[feed.URL] != feed.ID {
		t.Fatalf("missing subscribed URL mappings: %+v", urls)
	}

	// Initial subscription must NOT flood the inbox.
	inbox, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "inbox"})
	if err != nil || inbox.Total != 0 {
		t.Fatalf("expected empty inbox after initial subscribe, got %+v, %v", inbox, err)
	}

	// Enable auto-download before refreshing with a new episode.
	if _, err := st.SavePodcastShowSettings(feed.ID, model.PodcastShowSettings{
		Speed:        1.25,
		AutoDownload: true,
		AutoCleanup:  true,
	}); err != nil {
		t.Fatal(err)
	}

	// Mark ep-2 completed; refresh will change ep-2's bytes so completed resets while position stays.
	allEps, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", FeedID: feed.ID})
	if err != nil || len(allEps.Items) != 2 {
		t.Fatalf("list episodes: %+v, %v", allEps, err)
	}
	ep2 := allEps.Items[0] // newest first -> ep-2
	if ep2.GUID != "ep-2" {
		t.Fatalf("expected ep-2 first, got %+v", ep2)
	}
	if err := st.SavePodcastProgress(ep2.ID, ep2.Media(), 90000, 120000, true); err != nil {
		t.Fatal(err)
	}

	refreshed := model.PodcastPreview{
		Feed: feed,
		Episodes: []model.PodcastEpisode{
			{GUID: "ep-3", Title: "Episode 3 New", Published: "2026-01-03T00:00:00Z", URL: "https://example.test/3.mp3", Bytes: 3000, DurationMs: 180000, SourceOrder: 0},
			{GUID: "ep-2", Title: "Episode 2", Published: "2026-01-02T00:00:00Z", URL: "https://example.test/2.mp3", Bytes: 2500, DurationMs: 120000, SourceOrder: 1},
		},
	}
	newCount, err := st.RefreshMergePodcast(feed, &refreshed)
	if err != nil || newCount != 1 {
		t.Fatalf("refresh merge: newCount=%d err=%v", newCount, err)
	}

	// Refresh does not delete temporarily absent ep-1, adds ep-3 to inbox & download queue,
	// and resets ep-2 completed while keeping position.
	allAfter, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", FeedID: feed.ID})
	if err != nil || allAfter.Total != 3 {
		t.Fatalf("expected 3 retained episodes, got %+v, %v", allAfter, err)
	}
	inboxAfter, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "inbox"})
	if err != nil || inboxAfter.Total != 1 || inboxAfter.Items[0].GUID != "ep-3" {
		t.Fatalf("expected ep-3 in inbox, got %+v, %v", inboxAfter, err)
	}
	ep3 := inboxAfter.Items[0]
	if ep3.DownloadState != model.DownloadQueued {
		t.Fatalf("expected auto-download queued for ep-3, got %q", ep3.DownloadState)
	}

	gotEp2, err := st.GetPodcastEpisode(ep2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotEp2.Completed || gotEp2.PositionMs != 90000 {
		t.Fatalf("expected ep-2 completed reset & position kept, got completed=%v pos=%d", gotEp2.Completed, gotEp2.PositionMs)
	}

	// Stale progress save with old media fingerprint must be ignored.
	if err := st.SavePodcastProgress(ep2.ID, ep2.Media(), 110000, 120000, true); err != nil {
		t.Fatal(err)
	}
	gotEp2, _ = st.GetPodcastEpisode(ep2.ID)
	if gotEp2.Completed || gotEp2.PositionMs != 90000 {
		t.Fatalf("stale media save overwrote refreshed episode: %+v", gotEp2)
	}

	// Dismiss inbox, save, history, continue listening, bookmarks, queue.
	if err := st.DismissPodcastInbox(ep3.ID); err != nil {
		t.Fatal(err)
	}
	inboxDismissed, _ := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "inbox"})
	if inboxDismissed.Total != 0 {
		t.Fatalf("inbox not dismissed: %+v", inboxDismissed)
	}

	if err := st.SavePodcastEpisode(ep3.ID, true); err != nil {
		t.Fatal(err)
	}
	savedPage, _ := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "saved"})
	if savedPage.Total != 1 || savedPage.Items[0].ID != ep3.ID {
		t.Fatalf("saved page mismatch: %+v", savedPage)
	}

	contPage, _ := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "continue"})
	if contPage.Total != 1 || contPage.Items[0].ID != ep2.ID {
		t.Fatalf("continue page mismatch: %+v", contPage)
	}

	if err := st.AddPodcastPlay(ep2.ID); err != nil {
		t.Fatal(err)
	}
	histPage, _ := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "history"})
	if histPage.Total != 1 || histPage.Items[0].ID != ep2.ID {
		t.Fatalf("history page mismatch: %+v", histPage)
	}

	// Bookmarks CRUD.
	bm, err := st.AddPodcastBookmark(ep2.ID, 42000, "Key quote")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdatePodcastBookmark(bm.ID, "Updated quote"); err != nil {
		t.Fatal(err)
	}
	bms, err := st.ListPodcastBookmarks(ep2.ID)
	if err != nil || len(bms) != 1 || bms[0].Note != "Updated quote" {
		t.Fatalf("bookmarks mismatch: %+v, %v", bms, err)
	}

	// Queue operations.
	ep1 := allAfter.Items[2]
	if err := st.PodcastQueueAdd(ep1.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.PodcastQueueAdd(ep2.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.PodcastQueueNext(ep3.ID, ep1.ID); err != nil {
		t.Fatal(err)
	}
	q, err := st.ListPodcastQueue()
	if err != nil || len(q) != 3 || q[0].ID != ep1.ID || q[1].ID != ep3.ID || q[2].ID != ep2.ID {
		t.Fatalf("unexpected queue order: %+v, %v", q, err)
	}
	nextID, err := st.PodcastQueueConsume(ep1.ID)
	if err != nil || nextID != ep3.ID {
		t.Fatalf("queue consume: next=%q err=%v", nextID, err)
	}
	if err := st.PodcastQueueMove(ep2.ID, 0); err != nil {
		t.Fatal(err)
	}
	q, _ = st.ListPodcastQueue()
	if len(q) != 2 || q[0].ID != ep2.ID {
		t.Fatalf("queue move failed: %+v", q)
	}

	// DownloadedOnly checks real file on disk.
	audioFile := filepath.Join(t.TempDir(), "ep3.audio")
	if err := os.WriteFile(audioFile, []byte("ID3audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePodcastDownload(model.PodcastDownload{
		EpisodeID: ep3.ID,
		State:     model.DownloadComplete,
		URL:       ep3.URL,
		Media:     ep3.Media(),
		Bytes:     8,
		Path:      audioFile,
	}); err != nil {
		t.Fatal(err)
	}
	dlPage, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", DownloadedOnly: true})
	if err != nil || dlPage.Total != 1 || !dlPage.Items[0].OfflineAvailable {
		t.Fatalf("downloaded only mismatch: %+v, %v", dlPage, err)
	}

	// Unsubscribe retains local progress and bookmarks.
	if err := st.UnsubscribePodcast(feed.ID); err != nil {
		t.Fatal(err)
	}
	feeds, _ := st.ListPodcastFeeds(ctx, "")
	if len(feeds) != 0 {
		t.Fatalf("expected 0 subscribed feeds, got %d", len(feeds))
	}
	bmsAfter, _ := st.ListPodcastBookmarks(ep2.ID)
	if len(bmsAfter) != 1 {
		t.Fatalf("unsubscribe lost bookmarks: %+v", bmsAfter)
	}
}

func TestSavePodcastProgressPreservesCompletedAndResetClearsIt(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://example.test/p.xml", Title: "Progress Pod"},
		Episodes: []model.PodcastEpisode{
			{GUID: "g1", Title: "Ep 1", URL: "https://example.test/1.mp3", Bytes: 1000, DurationMs: 600_000},
		},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	page, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", FeedID: feed.ID})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("list: %+v, %v", page, err)
	}
	ep := page.Items[0]

	// Cross completion threshold.
	if err := st.SavePodcastProgress(ep.ID, ep.Media(), 575_000, 600_000, true); err != nil {
		t.Fatal(err)
	}
	// A subsequent periodic progress tick with completed=false must NOT clear completed.
	if err := st.SavePodcastProgress(ep.ID, ep.Media(), 585_000, 600_000, false); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetPodcastEpisode(ep.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Completed || got.PositionMs != 585_000 {
		t.Fatalf("expected completed preserved at 585000ms, got completed=%v pos=%d", got.Completed, got.PositionMs)
	}

	// ResetPodcastProgress with mismatched media is ignored.
	if err := st.ResetPodcastProgress(ep.ID, model.PodcastEpisodeMedia{URL: "https://example.test/other.mp3"}, 0); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetPodcastEpisode(ep.ID)
	if !got.Completed {
		t.Fatalf("mismatched media reset completed unexpectedly: %+v", got)
	}

	// ResetPodcastProgress with matching media clears completed and sets replay position.
	if err := st.ResetPodcastProgress(ep.ID, ep.Media(), 15_000); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetPodcastEpisode(ep.ID)
	if got.Completed || got.PositionMs != 15_000 || got.ObservedDurationMs != 600_000 {
		t.Fatalf("unexpected state after ResetPodcastProgress: completed=%v pos=%d dur=%d", got.Completed, got.PositionMs, got.ObservedDurationMs)
	}
}

func TestFindPodcastEpisodeID(t *testing.T) {
	st := testStore(t)
	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://example.test/find.xml", Title: "Find Show"},
		Episodes: []model.PodcastEpisode{
			{GUID: "guid-1", Title: "Episode One", URL: "https://cdn.example.test/ep1.mp3", Published: "2026-12-01T00:00:00Z"},
			{Title: "Episode Two", URL: "https://cdn.example.test/ep2.mp3", Published: "2026-12-02T00:00:00Z"},
		},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID})
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("query: %+v, %v", page, err)
	}
	byTitle := map[string]string{}
	for _, it := range page.Items {
		byTitle[it.Title] = it.ID
	}

	// Match by GUID even when enclosure URL differs (e.g. CDN/tracking redirect).
	if id, ok, err := st.FindPodcastEpisodeID(feed.ID, "guid-1", "https://proxy.example.test/ep1-redirect.mp3"); err != nil || !ok || id != byTitle["Episode One"] {
		t.Fatalf("by GUID: id=%q ok=%v err=%v", id, ok, err)
	}
	// Match by enclosure URL even when stored identity is GUID and caller has no GUID.
	if id, ok, err := st.FindPodcastEpisodeID(feed.ID, "", "https://cdn.example.test/ep1.mp3"); err != nil || !ok || id != byTitle["Episode One"] {
		t.Fatalf("by JSON URL: id=%q ok=%v err=%v", id, ok, err)
	}
	// Match by URL identity.
	if id, ok, err := st.FindPodcastEpisodeID(feed.ID, "", "https://cdn.example.test/ep2.mp3"); err != nil || !ok || id != byTitle["Episode Two"] {
		t.Fatalf("by URL identity: id=%q ok=%v err=%v", id, ok, err)
	}
	// Distinct non-empty GUID must NOT match an older episode even on URL collision.
	if id, ok, err := st.FindPodcastEpisodeID(feed.ID, "guid-new", "https://cdn.example.test/ep1.mp3"); err != nil || ok {
		t.Fatalf("conflicting GUID should not match, got id=%q ok=%v err=%v", id, ok, err)
	}
	// Unsynced new episode with new GUID & URL returns ok=false (no title-only aliasing).
	if id, ok, err := st.FindPodcastEpisodeID(feed.ID, "guid-999", "https://cdn.example.test/ep999.mp3"); err != nil || ok {
		t.Fatalf("expected no match for new episode, got id=%q ok=%v err=%v", id, ok, err)
	}
}

func TestListPodcastFeedsIncludesAliasURLs(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	feed, err := st.SubscribePodcastWithAliases(
		model.PodcastPreview{
			Feed: model.PodcastFeed{
				URL:   "https://podcasts.apple.com/cn/podcast/id1559695855",
				Title: "Aliased Show",
			},
			Episodes: []model.PodcastEpisode{
				{GUID: "g1", Title: "Ep 1", URL: "https://media.example.test/ep1.m4a"},
			},
		},
		"https://podcasts.apple.com/cn/podcast/show/id1559695855?uo=4",
		"https://feed.xyzfm.space/j8yp8gxkmgqr",
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(feed.AliasURLs) < 3 {
		t.Fatalf("expected SubscribePodcastWithAliases to return aliases, got %+v", feed.AliasURLs)
	}

	listed, err := st.ListPodcastFeeds(ctx, "")
	if err != nil || len(listed) != 1 {
		t.Fatalf("ListPodcastFeeds: %+v, %v", listed, err)
	}
	joined := strings.Join(listed[0].AliasURLs, ",")
	for _, want := range []string{
		"https://podcasts.apple.com/cn/podcast/id1559695855",
		"https://podcasts.apple.com/cn/podcast/show/id1559695855?uo=4",
		"https://feed.xyzfm.space/j8yp8gxkmgqr",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected alias %q in ListPodcastFeeds output %+v", want, listed[0].AliasURLs)
		}
	}
}

func TestInitialSyncPendingAvoidsInboxFloodEvenAfterErrorAndPreservesMetadata(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	// Optimistic seed subscription with 0 episodes and InitialSyncPending=true.
	feed, err := st.SubscribePodcastWithAliases(
		model.PodcastPreview{
			Feed: model.PodcastFeed{
				URL:                "https://seed.example.test/rss.xml",
				Title:              "Seed Show",
				Author:             "Seed Author",
				Image:              "https://cdn.example.test/art.jpg",
				Description:        "Seed Desc",
				InitialSyncPending: true,
			},
		},
		"https://seed.example.test/rss.xml",
		"https://podcasts.apple.com/cn/podcast/id123456",
	)
	if err != nil {
		t.Fatal(err)
	}
	if !feed.InitialSyncPending || feed.RefreshedAt != "" {
		t.Fatalf("expected pending initial sync with empty RefreshedAt, got %+v", feed)
	}
	if _, err := st.SavePodcastShowSettings(feed.ID, model.PodcastShowSettings{AutoDownload: true}); err != nil {
		t.Fatal(err)
	}

	// Simulate first background sync failure: InitialSyncPending must stay true.
	if err := st.RecordPodcastRefreshError(feed, "timeout"); err != nil {
		t.Fatal(err)
	}
	afterErr, err := st.GetPodcastFeed(feed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !afterErr.InitialSyncPending || afterErr.Failures != 1 {
		t.Fatalf("expected InitialSyncPending preserved after error, got %+v", afterErr)
	}

	// Retry succeeds with 2 historical episodes and sparse metadata (empty Author/Image).
	initialPreview := &model.PodcastPreview{
		Feed: model.PodcastFeed{
			URL:   feed.URL,
			Title: "Seed Show",
		},
		Episodes: []model.PodcastEpisode{
			{GUID: "g2", Title: "Ep 2", Published: "2026-12-10T10:00:00Z", URL: "https://cdn.example.test/2.mp3"},
			{GUID: "g1", Title: "Ep 1", Published: "2026-12-09T10:00:00Z", URL: "https://cdn.example.test/1.mp3"},
		},
	}
	if _, err := st.RefreshMergePodcast(afterErr, initialPreview); err != nil {
		t.Fatal(err)
	}
	synced, err := st.GetPodcastFeed(feed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if synced.InitialSyncPending || synced.Error != "" {
		t.Fatalf("expected InitialSyncPending cleared after first sync, got %+v", synced)
	}
	if synced.Author != "Seed Author" || synced.Image != "https://cdn.example.test/art.jpg" || synced.Description != "Seed Desc" {
		t.Fatalf("expected fallback metadata preserved, got %+v", synced)
	}
	inbox, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "inbox"})
	if err != nil || inbox.Total != 0 {
		t.Fatalf("initial sync must NOT flood inbox, got total=%d err=%v", inbox.Total, err)
	}
	dls, err := st.ListRawPodcastDownloads()
	if err != nil || len(dls) != 0 {
		t.Fatalf("initial sync must NOT trigger auto-download flood, got %+v err=%v", dls, err)
	}

	// Subsequent refresh with a genuinely new episode MUST enter Inbox and AutoDownload.
	nextPreview := &model.PodcastPreview{
		Feed: model.PodcastFeed{URL: feed.URL, Title: "Seed Show"},
		Episodes: []model.PodcastEpisode{
			{GUID: "g3", Title: "Ep 3", Published: "2026-12-12T10:00:00Z", URL: "https://cdn.example.test/3.mp3"},
			{GUID: "g2", Title: "Ep 2", Published: "2026-12-10T10:00:00Z", URL: "https://cdn.example.test/2.mp3"},
			{GUID: "g1", Title: "Ep 1", Published: "2026-12-09T10:00:00Z", URL: "https://cdn.example.test/1.mp3"},
		},
	}
	newCount, err := st.RefreshMergePodcast(synced, nextPreview)
	if err != nil || newCount != 1 {
		t.Fatalf("expected 1 new episode, got count=%d err=%v", newCount, err)
	}
	inbox2, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "inbox"})
	if err != nil || inbox2.Total != 1 || inbox2.Items[0].GUID != "g3" {
		t.Fatalf("expected Ep 3 in inbox, got %+v err=%v", inbox2.Items, err)
	}
}

func TestResubscribePodcastPreservesLocalDataAndAliases(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	feed, err := st.SubscribePodcastWithAliases(
		model.PodcastPreview{
			Feed: model.PodcastFeed{URL: "https://resub.example.test/feed.xml", Title: "Resub Show"},
			Episodes: []model.PodcastEpisode{
				{GUID: "g1", Title: "Ep 1", URL: "https://cdn.example.test/ep1.mp3"},
			},
		},
		"https://resub.example.test/feed.xml",
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UnsubscribePodcast(feed.ID); err != nil {
		t.Fatal(err)
	}

	resub, err := st.ResubscribePodcast(feed.ID, "https://podcasts.apple.com/us/podcast/id555")
	if err != nil {
		t.Fatal(err)
	}
	if !resub.Subscribed || resub.RefreshedAt != "" {
		t.Fatalf("expected resubscribed feed with empty RefreshedAt, got %+v", resub)
	}
	if !strings.Contains(strings.Join(resub.AliasURLs, ","), "https://podcasts.apple.com/us/podcast/id555") {
		t.Fatalf("expected new alias persisted, got %+v", resub.AliasURLs)
	}
	allEps, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", FeedID: feed.ID})
	if err != nil || allEps.Total != 1 {
		t.Fatalf("expected existing local episode preserved, got total=%d err=%v", allEps.Total, err)
	}
	if _, err := st.SavePodcastShowSettings(feed.ID, model.PodcastShowSettings{AutoDownload: true}); err != nil {
		t.Fatal(err)
	}
	// Episodes published while unsubscribed belong in the library only.
	count, err := st.RefreshMergePodcast(resub, &model.PodcastPreview{
		Feed: model.PodcastFeed{URL: feed.URL, Title: feed.Title},
		Episodes: []model.PodcastEpisode{
			{GUID: "g2", Title: "Missed", URL: "https://cdn.example.test/ep2.mp3"},
		},
	})
	if err != nil || count != 0 {
		t.Fatalf("resubscription backfill counted %d new episodes, err=%v", count, err)
	}
	inbox, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "inbox"})
	if err != nil || inbox.Total != 0 {
		t.Fatalf("resubscription backfill added %d inbox items, err=%v", inbox.Total, err)
	}
	if downloads, err := st.ListRawPodcastDownloads(); err != nil || len(downloads) != 0 {
		t.Fatalf("resubscription scheduled downloads: %+v, err=%v", downloads, err)
	}
}

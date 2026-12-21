package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
	bm, err := st.CreateBookmark(ctx, ep2.ID, 42000, "Key quote", BookmarkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.EditBookmark(ctx, bm.Bookmark.ID, "Updated quote", BookmarkOptions{}); err != nil {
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

func TestQueryPodcastLibraryDownloadedOnlyPaginationRealTimeAndStatDedup(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	dlDir := t.TempDir()

	base := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	eps := make([]model.PodcastEpisode, 10)
	for i := range eps {
		eps[i] = model.PodcastEpisode{
			GUID:       fmt.Sprintf("g-%02d", i),
			Title:      fmt.Sprintf("Episode %02d", i),
			Published:  base.Add(time.Duration(i) * time.Hour).Format(time.RFC3339),
			URL:        fmt.Sprintf("https://cdn.example.test/ep-%02d.mp3", i),
			Bytes:      int64(1000 + i),
			DurationMs: int64(60_000 + i*1000),
		}
	}
	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed:     model.PodcastFeed{URL: "https://dl-test.example.test/feed.xml", Title: "DL Show", Author: "Host"},
		Episodes: eps,
	}, "https://dl-test.example.test/feed.xml")
	if err != nil {
		t.Fatal(err)
	}
	allPage, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", FeedID: feed.ID, Sort: "oldest", Limit: 20})
	if err != nil || len(allPage.Items) != 10 {
		t.Fatalf("setup list: len=%d err=%v", len(allPage.Items), err)
	}
	byGUID := make(map[string]model.PodcastEpisodeDetail, 10)
	for _, item := range allPage.Items {
		byGUID[item.GUID] = item
	}

	writeAudio := func(name string, content []byte) string {
		p := filepath.Join(dlDir, name)
		if err := os.WriteFile(p, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// Set up:
	// - g-00..g-05: valid distinct audio files (6 valid)
	// - g-06: externally deleted file (still complete in DB)
	// - g-07: externally truncated 0-byte file
	// - g-08: path points to a directory
	// - g-09: stale media (bytes mismatch)
	paths := make(map[string]string)
	for i := 0; i < 6; i++ {
		guid := fmt.Sprintf("g-%02d", i)
		ep := byGUID[guid]
		p := writeAudio(guid+".mp3", []byte("audio-bytes"))
		paths[guid] = p
		if err := st.SavePodcastDownload(model.PodcastDownload{
			EpisodeID: ep.ID,
			State:     model.DownloadComplete,
			URL:       ep.URL,
			Media:     ep.Media(),
			Bytes:     11,
			Path:      p,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// g-06: missing file
	{
		ep := byGUID["g-06"]
		missingPath := filepath.Join(dlDir, "deleted.mp3")
		paths["g-06"] = missingPath
		if err := st.SavePodcastDownload(model.PodcastDownload{
			EpisodeID: ep.ID, State: model.DownloadComplete, URL: ep.URL, Media: ep.Media(), Path: missingPath,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// g-07: zero-byte file
	{
		ep := byGUID["g-07"]
		emptyPath := writeAudio("empty.mp3", nil)
		paths["g-07"] = emptyPath
		if err := st.SavePodcastDownload(model.PodcastDownload{
			EpisodeID: ep.ID, State: model.DownloadComplete, URL: ep.URL, Media: ep.Media(), Path: emptyPath,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// g-08: directory path
	{
		ep := byGUID["g-08"]
		dirPath := filepath.Join(dlDir, "as-dir")
		if err := os.MkdirAll(dirPath, 0o755); err != nil {
			t.Fatal(err)
		}
		paths["g-08"] = dirPath
		if err := st.SavePodcastDownload(model.PodcastDownload{
			EpisodeID: ep.ID, State: model.DownloadComplete, URL: ep.URL, Media: ep.Media(), Path: dirPath,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// g-09: stale media (bytes mismatch) with existing file on disk
	{
		ep := byGUID["g-09"]
		stalePath := writeAudio("stale.mp3", []byte("stale-audio"))
		paths["g-09"] = stalePath
		staleMedia := ep.Media()
		staleMedia.Bytes++
		if err := st.SavePodcastDownload(model.PodcastDownload{
			EpisodeID: ep.ID, State: model.DownloadComplete, URL: ep.URL, Media: staleMedia, Path: stalePath,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Track stat calls to verify no double-statting between candidate validation
	// and page hydration, and zero stats for media-mismatched rows.
	var statCalls atomic.Int64
	st.statFile = func(p string) (os.FileInfo, error) {
		statCalls.Add(1)
		return os.Stat(p)
	}

	// 1. Paginate newest first (Limit 2): g-05,g-04 | g-03,g-02 | g-01,g-00 | past-end.
	p1, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", DownloadedOnly: true, Sort: "newest", Limit: 2, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	if p1.Total != 6 || !p1.HasMore || len(p1.Items) != 2 || p1.Items[0].GUID != "g-05" || p1.Items[1].GUID != "g-04" {
		t.Fatalf("page 1 mismatch: total=%d hasMore=%v guids=%v", p1.Total, p1.HasMore, []string{p1.Items[0].GUID, p1.Items[1].GUID})
	}
	if !p1.Items[0].OfflineAvailable || p1.Items[0].DownloadState != model.DownloadComplete {
		t.Fatalf("page 1 item 0 download state invalid: %+v", p1.Items[0])
	}
	// Candidates passing SQL media check: g-00..g-08 (9 distinct paths). g-09 rejected in SQL (0 stats).
	// Phase 2 hydrates 2 items with 0 additional stats => exactly 9 stats.
	if got := statCalls.Load(); got != 9 {
		t.Fatalf("expected 9 stat calls (no double-stat on page items, 0 on stale media), got %d", got)
	}

	p2, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", DownloadedOnly: true, Sort: "newest", Limit: 2, Offset: 2})
	if err != nil || p2.Total != 6 || !p2.HasMore || len(p2.Items) != 2 || p2.Items[0].GUID != "g-03" || p2.Items[1].GUID != "g-02" {
		t.Fatalf("page 2 mismatch: %+v, err=%v", p2, err)
	}
	p3, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", DownloadedOnly: true, Sort: "newest", Limit: 2, Offset: 4})
	if err != nil || p3.Total != 6 || p3.HasMore || len(p3.Items) != 2 || p3.Items[0].GUID != "g-01" || p3.Items[1].GUID != "g-00" {
		t.Fatalf("page 3 mismatch: %+v, err=%v", p3, err)
	}
	pPast, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", DownloadedOnly: true, Sort: "newest", Limit: 2, Offset: 20})
	if err != nil || pPast.Total != 6 || pPast.HasMore || pPast.Items == nil || len(pPast.Items) != 0 {
		t.Fatalf("past-end page mismatch: %+v, err=%v", pPast, err)
	}

	// 2. Oldest & title ordering + views (saved, continue, history) + status filters.
	oldest, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", DownloadedOnly: true, Sort: "oldest", Limit: 3})
	if err != nil || oldest.Total != 6 || oldest.Items[0].GUID != "g-00" || oldest.Items[2].GUID != "g-02" {
		t.Fatalf("oldest sort mismatch: %+v, err=%v", oldest, err)
	}
	if err := st.SavePodcastEpisode(byGUID["g-02"].ID, true); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePodcastEpisode(byGUID["g-06"].ID, true); err != nil { // missing file
		t.Fatal(err)
	}
	savedPage, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "saved", DownloadedOnly: true})
	if err != nil || savedPage.Total != 1 || len(savedPage.Items) != 1 || savedPage.Items[0].GUID != "g-02" || !savedPage.Items[0].Saved {
		t.Fatalf("saved downloaded view mismatch: %+v, err=%v", savedPage, err)
	}
	if err := st.SavePodcastProgress(byGUID["g-01"].ID, byGUID["g-01"].Media(), 15_000, 61_000, false); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePodcastProgress(byGUID["g-04"].ID, byGUID["g-04"].Media(), 64_000, 64_000, true); err != nil {
		t.Fatal(err)
	}
	if err := st.AddPodcastPlay(byGUID["g-01"].ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if err := st.AddPodcastPlay(byGUID["g-04"].ID); err != nil {
		t.Fatal(err)
	}
	contPage, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "continue", DownloadedOnly: true})
	if err != nil || contPage.Total != 1 || contPage.Items[0].GUID != "g-01" {
		t.Fatalf("continue downloaded view mismatch: %+v, err=%v", contPage, err)
	}
	histPage, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "history", DownloadedOnly: true})
	if err != nil || histPage.Total != 2 || histPage.Items[0].GUID != "g-04" || histPage.Items[1].GUID != "g-01" {
		t.Fatalf("history downloaded view mismatch: %+v, err=%v", histPage, err)
	}
	playedPage, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", DownloadedOnly: true, Status: "played"})
	if err != nil || playedPage.Total != 1 || playedPage.Items[0].GUID != "g-04" {
		t.Fatalf("played status filter mismatch: %+v, err=%v", playedPage, err)
	}

	// 3. Real-time external file deletion, truncation, recreation, and media change (zero stale cache).
	if err := os.Remove(paths["g-05"]); err != nil {
		t.Fatal(err)
	}
	afterDel, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", DownloadedOnly: true, Sort: "newest", Limit: 10})
	if err != nil || afterDel.Total != 5 || afterDel.Items[0].GUID != "g-04" {
		t.Fatalf("external delete not reflected immediately: total=%d items=%+v err=%v", afterDel.Total, afterDel.Items, err)
	}
	// Recreate g-05 externally -> immediately visible again.
	if err := os.WriteFile(paths["g-05"], []byte("restored"), 0o600); err != nil {
		t.Fatal(err)
	}
	afterRestore, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", DownloadedOnly: true, Sort: "newest", Limit: 10})
	if err != nil || afterRestore.Total != 6 || afterRestore.Items[0].GUID != "g-05" {
		t.Fatalf("external restore not reflected immediately: total=%d err=%v", afterRestore.Total, err)
	}
	// Refresh feed changing g-04's enclosure Bytes -> immediately excluded as stale without calling stat on it.
	updatedEps := slices.Clone(eps)
	updatedEps[4].Bytes = 999_999
	if _, err := st.RefreshMergePodcast(feed, &model.PodcastPreview{Feed: feed, Episodes: updatedEps}); err != nil {
		t.Fatal(err)
	}
	afterMediaChange, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", DownloadedOnly: true, Sort: "newest", Limit: 10})
	if err != nil || afterMediaChange.Total != 5 {
		t.Fatalf("media change not reflected immediately: total=%d err=%v", afterMediaChange.Total, err)
	}
	for _, it := range afterMediaChange.Items {
		if it.GUID == "g-04" {
			t.Fatalf("stale media episode g-04 should have been excluded")
		}
	}

	// 4. Missing parent directory short-circuit avoids per-file stat storm.
	missingSubDir := filepath.Join(dlDir, "unmounted-drive")
	for i := 0; i < 6; i++ {
		guid := fmt.Sprintf("g-%02d", i)
		ep := byGUID[guid]
		if i == 4 {
			ep.Bytes = 999_999
		}
		if err := st.SavePodcastDownload(model.PodcastDownload{
			EpisodeID: ep.ID,
			State:     model.DownloadComplete,
			URL:       ep.URL,
			Media:     ep.Media(),
			Path:      filepath.Join(missingSubDir, guid+".mp3"),
		}); err != nil {
			t.Fatal(err)
		}
	}
	statCalls.Store(0)
	unmountedPage, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", DownloadedOnly: true, Limit: 10})
	if err != nil || unmountedPage.Total != 0 || len(unmountedPage.Items) != 0 {
		t.Fatalf("expected 0 items for unmounted dir: %+v, err=%v", unmountedPage, err)
	}
	// 6 files in missingSubDir => 2 file stats + 1 dir stat = 3 stats (plus 3 other existing invalid paths in dlDir = 6 total).
	if got := statCalls.Load(); got != 6 {
		t.Fatalf("expected missing-dir short-circuit to do 6 stats total (not 9), got %d", got)
	}

	// 5. Shared file path across multiple episodes stats only once per query.
	sharedFile := writeAudio("shared.mp3", []byte("shared-audio"))
	for i := 0; i < 5; i++ {
		guid := fmt.Sprintf("g-%02d", i)
		ep := byGUID[guid]
		if i == 4 {
			ep.Bytes = 999_999
		}
		if err := st.SavePodcastDownload(model.PodcastDownload{
			EpisodeID: ep.ID,
			State:     model.DownloadComplete,
			URL:       ep.URL,
			Media:     ep.Media(),
			Path:      sharedFile,
		}); err != nil {
			t.Fatal(err)
		}
	}
	statCalls.Store(0)
	sharedPage, err := st.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", DownloadedOnly: true, Limit: 2})
	if err != nil || sharedPage.Total != 5 || len(sharedPage.Items) != 2 || !sharedPage.HasMore {
		t.Fatalf("shared path page mismatch: %+v, err=%v", sharedPage, err)
	}
	// 1 stat for sharedFile + 1 for g-05 (missingSubDir) + 3 for g-06..g-08 = 5 stats (not 9 or 11).
	if got := statCalls.Load(); got != 5 {
		t.Fatalf("expected shared path deduplication (5 stats), got %d", got)
	}
}

func TestSchemaV4ToV5MigrationBackfillsDownloadedValidationColumns(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "v4.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.Exec(schemaV1 + schemaV3 + schemaV4 + `
		ALTER TABLE podcast_episodes ADD COLUMN enclosure_url TEXT NOT NULL DEFAULT '';
		PRAGMA user_version = 4;
	`); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}

	feed := model.PodcastFeed{ID: "f-v4", URL: "https://v4.example.test/feed.xml", Title: "V4 Show", Subscribed: true}
	feedJSON, _ := json.Marshal(feed)
	if _, err := rawDB.Exec("INSERT INTO podcast_feeds(id, url, subscribed, json) VALUES(?, ?, 1, ?)", feed.ID, feed.URL, string(feedJSON)); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}

	validFile := filepath.Join(dir, "ok.mp3")
	if err := os.WriteFile(validFile, []byte("ok"), 0o600); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}

	insertEp := func(ep model.PodcastEpisode) {
		raw, _ := json.Marshal(ep)
		if _, err := rawDB.Exec(
			"INSERT INTO podcast_episodes(id, feed_id, identity, title_lower, published, source_order, enclosure_url, json) VALUES(?, ?, ?, ?, ?, ?, ?, ?)",
			ep.ID, ep.FeedID, "guid:"+ep.GUID, strings.ToLower(ep.Title), ep.Published, ep.SourceOrder, ep.URL, string(raw),
		); err != nil {
			rawDB.Close()
			t.Fatal(err)
		}
	}
	epOK := model.PodcastEpisode{ID: "ep-ok", FeedID: feed.ID, GUID: "ok", Title: "OK Ep", Published: "2026-01-03T00:00:00Z", URL: "https://v4.example.test/ok.mp3", Bytes: 2048, DurationMs: 120_000}
	epStale := model.PodcastEpisode{ID: "ep-stale", FeedID: feed.ID, GUID: "stale", Title: "Stale Ep", Published: "2026-01-02T00:00:00Z", URL: "https://v4.example.test/stale.mp3", Bytes: 4096, DurationMs: 240_000}
	epBadJSON := model.PodcastEpisode{ID: "ep-bad", FeedID: feed.ID, GUID: "bad", Title: "Bad JSON Ep", Published: "2026-01-01T00:00:00Z", URL: "https://v4.example.test/bad.mp3", Bytes: 1024, DurationMs: 60_000}
	insertEp(epOK)
	insertEp(epStale)
	insertEp(epBadJSON)

	dlOK, _ := json.Marshal(model.PodcastDownload{EpisodeID: epOK.ID, State: model.DownloadComplete, URL: epOK.URL, Media: epOK.Media(), Path: validFile})
	staleMedia := epStale.Media()
	staleMedia.DurationMs = 999_999
	dlStale, _ := json.Marshal(model.PodcastDownload{EpisodeID: epStale.ID, State: model.DownloadComplete, URL: epStale.URL, Media: staleMedia, Path: validFile})

	if _, err := rawDB.Exec("INSERT INTO podcast_downloads(episode_id, state, enqueued_at, json) VALUES(?, 'complete', '', ?)", epOK.ID, string(dlOK)); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if _, err := rawDB.Exec("INSERT INTO podcast_downloads(episode_id, state, enqueued_at, json) VALUES(?, 'complete', '', ?)", epStale.ID, string(dlStale)); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if _, err := rawDB.Exec("INSERT INTO podcast_downloads(episode_id, state, enqueued_at, json) VALUES(?, 'complete', '', '{not-json')", epBadJSON.ID); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	rawDB.Close()

	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("migrate v4 -> v5 failed: %v", err)
	}
	defer st.Close()

	var ver int
	if err := st.db.QueryRow("PRAGMA user_version").Scan(&ver); err != nil || ver != currentSchemaVersion {
		t.Fatalf("user_version = %d, want %d (err=%v)", ver, currentSchemaVersion, err)
	}
	page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", DownloadedOnly: true})
	if err != nil {
		t.Fatalf("QueryPodcastLibrary after v4->v5 migration: %v", err)
	}
	if page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != epOK.ID || !page.Items[0].OfflineAvailable {
		t.Fatalf("unexpected migrated DownloadedOnly page: %+v", page)
	}
}

func TestOfflineFileCheckerKeepsLiteralParentPath(t *testing.T) {
	// Traversing ".." after a symlink may reach a different directory
	// than filepath.Clean would suggest.
	dir := t.TempDir()
	prefix := filepath.Join(dir, "link") + string(os.PathSeparator) + ".." + string(os.PathSeparator)
	check := newOfflineFileChecker(func(path string) (os.FileInfo, error) {
		if path == filepath.Join(dir, "ok.mp3") {
			return os.Stat(filepath.Join(dir, "ok.mp3"))
		}
		return nil, os.ErrNotExist
	})
	if err := os.WriteFile(filepath.Join(dir, "ok.mp3"), []byte("audio"), 0600); err != nil {
		t.Fatal(err)
	}
	check.valid(prefix + "missing1")
	check.valid(prefix + "missing2")
	if !check.valid(filepath.Join(dir, "ok.mp3")) {
		t.Fatal("missing symlink parent hid a valid file in the literal directory")
	}
}

func TestQueryPodcastDownloadsPaginationOrderingStatAvoidanceAndContext(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(filepath.Join(dir, "downloads.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://dl.example/rss.xml", Title: "Show"},
		Episodes: []model.PodcastEpisode{
			{GUID: "g-dl", Title: "Downloading", URL: "https://dl.example/dl.mp3", Bytes: 1000},
			{GUID: "g-q1", Title: "Queued 1", URL: "https://dl.example/q1.mp3", Bytes: 1000},
			{GUID: "g-q2", Title: "Queued 2", URL: "https://dl.example/q2.mp3", Bytes: 1000},
			{GUID: "g-ok1", Title: "Complete 1", URL: "https://dl.example/ok1.mp3", Bytes: 1000},
			{GUID: "g-ok2", Title: "Complete 2", URL: "https://dl.example/ok2.mp3", Bytes: 1000},
			{GUID: "g-miss", Title: "Stale Missing", URL: "https://dl.example/miss.mp3", Bytes: 1000},
			{GUID: "g-mismatch", Title: "Stale Mismatch", URL: "https://dl.example/mis.mp3", Bytes: 1000},
			{GUID: "g-explicit-stale", Title: "Explicit Stale", URL: "https://dl.example/es.mp3", Bytes: 1000},
			{GUID: "g-removed", Title: "Removed", URL: "https://dl.example/rm.mp3", Bytes: 1000},
		},
	}, "https://dl.example/rss.xml")
	if err != nil {
		t.Fatal(err)
	}
	allEps, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID, Limit: 20})
	if err != nil || len(allEps.Items) != 9 {
		t.Fatalf("seed episodes: len=%d err=%v", len(allEps.Items), err)
	}
	epByGUID := map[string]model.PodcastEpisodeDetail{}
	for _, it := range allEps.Items {
		epByGUID[it.GUID] = it
	}

	ok1Path := filepath.Join(dir, "ok1.audio")
	ok2Path := filepath.Join(dir, "ok2.audio")
	if err := os.WriteFile(ok1Path, []byte("audio-1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ok2Path, []byte("audio-2"), 0o600); err != nil {
		t.Fatal(err)
	}
	missPath := filepath.Join(dir, "missing.audio")

	save := func(guid string, dl model.PodcastDownload) {
		t.Helper()
		ep := epByGUID[guid]
		dl.EpisodeID = ep.ID
		if dl.URL == "" {
			dl.URL = ep.URL
			dl.Media = ep.Media()
		}
		if err := st.SavePodcastDownload(dl); err != nil {
			t.Fatal(err)
		}
	}

	save("g-dl", model.PodcastDownload{State: model.DownloadDownloading, EnqueuedAt: "2026-01-01T00:00:01Z"})
	save("g-q1", model.PodcastDownload{State: model.DownloadQueued, EnqueuedAt: "2026-01-01T00:00:03Z"})
	save("g-q2", model.PodcastDownload{State: model.DownloadQueued, EnqueuedAt: "2026-01-01T00:00:02Z"})
	save("g-ok1", model.PodcastDownload{State: model.DownloadComplete, Path: ok1Path, EnqueuedAt: "2026-01-01T00:00:05Z"})
	save("g-ok2", model.PodcastDownload{State: model.DownloadComplete, Path: ok2Path, EnqueuedAt: "2026-01-01T00:00:04Z"})
	save("g-miss", model.PodcastDownload{State: model.DownloadComplete, Path: missPath, EnqueuedAt: "2026-01-01T00:00:06Z"})
	save("g-mismatch", model.PodcastDownload{
		State:      model.DownloadComplete,
		URL:        "https://dl.example/old.mp3",
		Media:      model.PodcastEpisodeMedia{URL: "https://dl.example/old.mp3", Bytes: 1000},
		Path:       ok1Path,
		EnqueuedAt: "2026-01-01T00:00:07Z",
	})
	save("g-explicit-stale", model.PodcastDownload{State: model.DownloadStale, EnqueuedAt: "2026-01-01T00:00:08Z"})
	save("g-removed", model.PodcastDownload{State: model.DownloadRemoved, EnqueuedAt: "2026-01-01T00:00:09Z"})

	var statCalls int
	st.statFile = func(p string) (os.FileInfo, error) {
		statCalls++
		return os.Stat(p)
	}

	// 1. Ordinary state filter (--state queued --limit 1) must do ZERO file stats and exact Total.
	statCalls = 0
	qPage, err := st.QueryPodcastDownloads(context.Background(), model.DownloadQueued, 1, 0)
	if err != nil {
		t.Fatalf("QueryPodcastDownloads(queued): %v", err)
	}
	if statCalls != 0 {
		t.Fatalf("queued filter should not stat any complete files, got %d stat calls", statCalls)
	}
	if qPage.Total != 2 || len(qPage.Items) != 1 || !qPage.HasMore || qPage.Items[0].GUID != "g-q1" {
		t.Fatalf("unexpected queued page 0: %+v", qPage)
	}

	// 2. Unfiltered first page containing only non-complete rows must also do ZERO file stats.
	statCalls = 0
	headPage, err := st.QueryPodcastDownloads(context.Background(), "", 3, 0)
	if err != nil {
		t.Fatalf("QueryPodcastDownloads(unfiltered head): %v", err)
	}
	if statCalls != 0 {
		t.Fatalf("unfiltered head page of downloading+queued should do 0 stats, got %d", statCalls)
	}
	if headPage.Total != 8 || len(headPage.Items) != 3 || !headPage.HasMore {
		t.Fatalf("unexpected unfiltered head page: total=%d len=%d hasMore=%v", headPage.Total, len(headPage.Items), headPage.HasMore)
	}
	if headPage.Items[0].GUID != "g-dl" || headPage.Items[1].GUID != "g-q1" || headPage.Items[2].GUID != "g-q2" {
		t.Fatalf("unexpected unfiltered head order: %s, %s, %s", headPage.Items[0].GUID, headPage.Items[1].GUID, headPage.Items[2].GUID)
	}

	// 3. Unfiltered full order matches ListPodcastDownloads exactly (excluding removed).
	fullList, err := st.ListPodcastDownloads()
	if err != nil {
		t.Fatalf("ListPodcastDownloads: %v", err)
	}
	fullQuery, err := st.QueryPodcastDownloads(context.Background(), "", 50, 0)
	if err != nil {
		t.Fatalf("QueryPodcastDownloads(all): %v", err)
	}
	if fullQuery.Total != len(fullList) || len(fullQuery.Items) != len(fullList) {
		t.Fatalf("unfiltered count mismatch: query=%d/%d list=%d", len(fullQuery.Items), fullQuery.Total, len(fullList))
	}
	for i := range fullList {
		if fullQuery.Items[i].ID != fullList[i].ID || fullQuery.Items[i].DownloadState != fullList[i].DownloadState {
			t.Fatalf("order/state mismatch at %d: query=(%s,%s) list=(%s,%s)", i, fullQuery.Items[i].ID, fullQuery.Items[i].DownloadState, fullList[i].ID, fullList[i].DownloadState)
		}
	}

	// 4. Complete filter evaluates actual disk availability & media match with exact Total/HasMore.
	cPage1, err := st.QueryPodcastDownloads(context.Background(), model.DownloadComplete, 1, 0)
	if err != nil {
		t.Fatalf("QueryPodcastDownloads(complete, page 1): %v", err)
	}
	if cPage1.Total != 2 || len(cPage1.Items) != 1 || !cPage1.HasMore || cPage1.Items[0].GUID != "g-ok1" || !cPage1.Items[0].OfflineAvailable {
		t.Fatalf("unexpected complete page 1: %+v", cPage1)
	}
	cPage2, err := st.QueryPodcastDownloads(context.Background(), model.DownloadComplete, 1, 1)
	if err != nil {
		t.Fatalf("QueryPodcastDownloads(complete, page 2): %v", err)
	}
	if cPage2.Total != 2 || len(cPage2.Items) != 1 || cPage2.HasMore || cPage2.Items[0].GUID != "g-ok2" || !cPage2.Items[0].OfflineAvailable {
		t.Fatalf("unexpected complete page 2: %+v", cPage2)
	}

	// 5. Stale filter matches media-mismatched complete, missing-file complete, and explicit stale in exact order.
	sPage, err := st.QueryPodcastDownloads(context.Background(), model.DownloadStale, 10, 0)
	if err != nil {
		t.Fatalf("QueryPodcastDownloads(stale): %v", err)
	}
	if sPage.Total != 3 || len(sPage.Items) != 3 || sPage.HasMore {
		t.Fatalf("unexpected stale page: total=%d len=%d hasMore=%v", sPage.Total, len(sPage.Items), sPage.HasMore)
	}
	wantStaleGUIDs := []string{"g-mismatch", "g-miss", "g-explicit-stale"}
	for i, want := range wantStaleGUIDs {
		if sPage.Items[i].GUID != want || sPage.Items[i].DownloadState != model.DownloadStale || sPage.Items[i].OfflineAvailable {
			t.Fatalf("stale item[%d] = (%s, state=%s, offline=%v), want (%s, stale, false)",
				i, sPage.Items[i].GUID, sPage.Items[i].DownloadState, sPage.Items[i].OfflineAvailable, want)
		}
	}

	// 6. Filtering by removed always returns an empty page (contract excludes removed).
	rmPage, err := st.QueryPodcastDownloads(context.Background(), model.DownloadRemoved, 10, 0)
	if err != nil {
		t.Fatalf("QueryPodcastDownloads(removed): %v", err)
	}
	if rmPage.Total != 0 || len(rmPage.Items) != 0 || rmPage.HasMore {
		t.Fatalf("removed filter must return empty page, got %+v", rmPage)
	}

	// 7. Canceled context aborts cleanly.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := st.QueryPodcastDownloads(canceledCtx, "", 10, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestPublicSubscriptionRefreshAndIdentity(t *testing.T) {
	st := testStore(t)
	seed := model.PodcastFeed{Title: "Test", URL: "https://example.test/rss"}
	f, action, err := st.SubscribePublicFeed(seed, "https://example.test/alias")
	if err != nil || action != "subscribed" || !f.PublicOnly || !f.InitialSyncPending {
		t.Fatal(f, action, err)
	}
	preview := model.PodcastPreview{Feed: seed, Episodes: []model.PodcastEpisode{{GUID: "g", Title: "Story", URL: "https://example.test/mp3"}}}
	if _, err := st.RefreshMergePodcast(f, &preview); err != nil {
		t.Fatal(err)
	}
	live, err := st.SubscribedFeed(t.Context(), f.ID)
	if err != nil || !live.PublicOnly || live.InitialSyncPending || live.EpisodeCount != 1 || live.UnplayedCount != 1 {
		t.Fatal(live, err)
	}
	again, action, err := st.SubscribePublicFeed(seed)
	if err != nil || action != "already_subscribed" || again.Revision != live.Revision {
		t.Fatal(again, action, err)
	}
	for _, tc := range []struct {
		exclude, guid, url string
		want               bool
	}{
		{"", "g", "", true}, {"", "", "https://example.test/mp3", true}, {f.ID, "g", "", false}, {"", "other", "", false},
	} {
		got, err := st.HasSimilarSubscribedEpisode(t.Context(), tc.exclude, tc.guid, tc.url)
		if err != nil || got != tc.want {
			t.Fatal(tc, got, err)
		}
	}
	other := model.PodcastFeed{Title: "Other", URL: "https://example.test/other"}
	if _, _, err := st.SubscribePublicFeed(other); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.SubscribePublicFeed(other, "https://example.test/alias"); !errors.Is(err, ErrPodcastURLConflict) {
		t.Fatal(err)
	}
	if err := st.UnsubscribePodcast(f.ID); err != nil {
		t.Fatal(err)
	}
	if dup, err := st.HasSimilarSubscribedEpisode(t.Context(), "", "g", ""); err != nil || dup {
		t.Fatal(dup, err)
	}
}

func TestPublicResubscribeByAppleIDKeepsSettings(t *testing.T) {
	for _, byAlias := range []bool{false, true} {
		t.Run(fmt.Sprintf("alias=%v", byAlias), func(t *testing.T) {
			st := testStore(t)
			us := "https://podcasts.apple.com/us/podcast/show/id123"
			cn := "https://podcasts.apple.com/cn/podcast/id123"
			original := model.PodcastFeed{URL: us, Title: "Show"}
			var aliases []string
			if byAlias {
				original.URL = "https://example.test/old"
				aliases = []string{us}
			}
			old, err := st.SubscribePodcastWithAliases(model.PodcastPreview{Feed: original}, original.URL, aliases...)
			if err != nil {
				t.Fatal(err)
			}
			cfg := model.PodcastShowSettings{Sort: "oldest", Speed: 1.75, SkipIntro: 23}
			if _, err := st.SavePodcastShowSettings(old.ID, cfg); err != nil {
				t.Fatal(err)
			}
			if err := st.UnsubscribePodcast(old.ID); err != nil {
				t.Fatal(err)
			}
			seed := model.PodcastFeed{URL: cn, Title: "Show"}
			if byAlias {
				seed.URL = "https://example.test/changed"
			}
			resumed, action, err := st.SubscribePublicFeed(seed, cn)
			if err != nil || action != "resubscribed" || resumed.ID != old.ID || !resumed.PublicOnly || !resumed.InitialSyncPending {
				t.Fatalf("resubscribe: %+v %s %v", resumed, action, err)
			}
			if got, err := st.PodcastShowSettings(resumed.ID); err != nil || got != cfg {
				t.Fatal(got, err)
			}
			if got, err := st.SubscribedFeed(t.Context(), old.ID); err != nil || got.Sort != cfg.Sort {
				t.Fatal(got, err)
			}
			again, action, err := st.SubscribePublicFeed(model.PodcastFeed{URL: "https://itunes.apple.com/podcast?id=123"})
			if err != nil || action != "already_subscribed" || again.ID != old.ID || again.Revision != resumed.Revision {
				t.Fatal(again, action, err)
			}
			other, action, err := st.SubscribePublicFeed(model.PodcastFeed{URL: "https://example.test/podcast/id123"})
			if err != nil || other.ID == old.ID || action != "subscribed" {
				t.Fatal(other, action, err)
			}
			if _, _, err := st.SubscribePublicFeed(model.PodcastFeed{URL: other.URL}, "https://podcasts.apple.com/gb/podcast/id123"); !errors.Is(err, ErrPodcastURLConflict) {
				t.Fatal(err)
			}
		})
	}
}

package podcast

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"radio-desktop/internal/model"
	"radio-desktop/internal/store"
)

func testPodcastStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func waitSignal(t *testing.T, ch <-chan struct{}, desc string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %s", desc)
	}
}

func TestManagerEnqueueRefreshRequeuesAfterUnsubscribeResubscribeInFlight(t *testing.T) {
	var hits atomic.Int32
	req1Started := make(chan struct{})
	releaseReq1 := make(chan struct{})
	req2Started := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		switch n {
		case 1:
			close(req1Started)
			select {
			case <-releaseReq1:
			case <-r.Context().Done():
				return
			}
		case 2:
			close(req2Started)
		}
		fmt.Fprintf(w, `<rss version="2.0"><channel><title>Resub Show</title>
			<item><guid>ep-%d</guid><title>Ep %d</title><enclosure url="https://example.test/ep-%d.mp3" type="audio/mpeg"/></item>
		</channel></rss>`, n, n, n)
	}))
	defer srv.Close()

	st := testPodcastStore(t)
	feedURL := srv.URL + "/feed.xml"
	feed, err := st.SubscribePodcastWithAliases(model.PodcastPreview{
		Feed: model.PodcastFeed{
			URL:                feedURL,
			Title:              "Resub Show",
			InitialSyncPending: true,
		},
	}, feedURL)
	if err != nil {
		t.Fatal(err)
	}

	syncedCh := make(chan struct{}, 8)
	mgr := NewManager(ManagerConfig{
		Store:        st,
		Client:       NewClient(srv.Client().Transport),
		DataDir:      t.TempDir(),
		RefreshHours: func() int { return 0 }, // Auto-refresh disabled
		OnChanged: func(reason string) {
			if reason == "feeds" {
				select {
				case syncedCh <- struct{}{}:
				default:
				}
			}
		},
	})
	mgr.Start(context.Background())
	defer mgr.Close()

	mgr.EnqueueRefresh(feed)
	waitSignal(t, req1Started, "request #1 to enter HTTP handler")

	// Same-revision duplicate while in-flight must not trigger an extra fetch.
	mgr.EnqueueRefresh(feed)

	// Unsubscribe (rev 2) and immediately re-subscribe (rev 3) while req #1 (rev 1) is blocked.
	if err := st.UnsubscribePodcast(feed.ID); err != nil {
		t.Fatal(err)
	}
	resub, err := st.SubscribePodcastWithAliases(model.PodcastPreview{
		Feed: model.PodcastFeed{
			URL:                feedURL,
			Title:              "Resub Show",
			InitialSyncPending: true,
		},
	}, feedURL)
	if err != nil {
		t.Fatal(err)
	}
	if resub.ID != feed.ID || resub.Revision != 3 || !resub.InitialSyncPending {
		t.Fatalf("unexpected resubscribed feed: %+v", resub)
	}

	// Enqueue for the new revision (twice to verify same-revision dedup on follow-up).
	mgr.EnqueueRefresh(resub)
	mgr.EnqueueRefresh(resub)

	// Unblock stale request #1 -> its writeback (rev 1) is ignored by store,
	// so Manager must automatically run request #2 against rev 3.
	close(releaseReq1)
	waitSignal(t, req2Started, "follow-up request #2 for new revision")

	deadline := time.Now().Add(3 * time.Second)
	for {
		cur, gerr := st.GetPodcastFeed(feed.ID)
		if gerr != nil {
			t.Fatal(gerr)
		}
		if !cur.InitialSyncPending && cur.RefreshedAt != "" {
			if cur.Revision != 4 {
				t.Fatalf("expected revision 4 after follow-up sync, got %d", cur.Revision)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("feed remained pending after follow-up sync: %+v", cur)
		}
		select {
		case <-syncedCh:
		case <-time.After(10 * time.Millisecond):
		}
	}

	// Give the loop a brief window to ensure no 3rd duplicate request is dispatched.
	mgr.Close()
	if got := hits.Load(); got != 2 {
		t.Fatalf("expected exactly 2 HTTP fetches (1 stale + 1 follow-up), got %d", got)
	}
	page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID})
	if err != nil || page.Total != 1 || page.Items[0].GUID != "ep-2" {
		t.Fatalf("expected ep-2 persisted from follow-up sync, got total=%d items=%+v err=%v", page.Total, page.Items, err)
	}
}

func TestManagerEnqueueRefreshDeduplicatesSameRevisionWhileInFlight(t *testing.T) {
	var hits atomic.Int32
	reqStarted := make(chan struct{})
	releaseReq := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			close(reqStarted)
			select {
			case <-releaseReq:
			case <-r.Context().Done():
				return
			}
		}
		fmt.Fprint(w, `<rss version="2.0"><channel><title>Dedup Show</title>
			<item><guid>e1</guid><title>Ep 1</title><enclosure url="https://example.test/e1.mp3" type="audio/mpeg"/></item>
		</channel></rss>`)
	}))
	defer srv.Close()

	st := testPodcastStore(t)
	feed, err := st.SubscribePodcastWithAliases(model.PodcastPreview{
		Feed: model.PodcastFeed{
			URL:                srv.URL + "/feed.xml",
			Title:              "Dedup Show",
			InitialSyncPending: true,
		},
	}, srv.URL+"/feed.xml")
	if err != nil {
		t.Fatal(err)
	}

	changedCh := make(chan struct{}, 4)
	mgr := NewManager(ManagerConfig{
		Store:        st,
		Client:       NewClient(srv.Client().Transport),
		DataDir:      t.TempDir(),
		RefreshHours: func() int { return 0 },
		OnChanged: func(reason string) {
			if reason == "feeds" {
				select {
				case changedCh <- struct{}{}:
				default:
				}
			}
		},
	})
	mgr.Start(context.Background())
	defer mgr.Close()

	mgr.EnqueueRefresh(feed)
	waitSignal(t, reqStarted, "in-flight request start")

	// Enqueue repeatedly while same revision is already in-flight.
	mgr.EnqueueRefresh(feed)
	mgr.EnqueueRefresh(feed)
	mgr.EnqueueRefresh(feed)

	close(releaseReq)
	waitSignal(t, changedCh, "feed refresh completion")
	mgr.Close()

	if got := hits.Load(); got != 1 {
		t.Fatalf("expected 1 deduplicated HTTP fetch for same revision, got %d", got)
	}
	cur, err := st.GetPodcastFeed(feed.ID)
	if err != nil || cur.InitialSyncPending {
		t.Fatalf("expected synced feed, got %+v err=%v", cur, err)
	}
}

func TestManagerPeriodicRefreshNotifiesOncePerBatch(t *testing.T) {
	st := testPodcastStore(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<rss><channel><title>Show</title><item><title>One</title>
			<enclosure url="https://example.test/1.mp3" type="audio/mpeg"/></item></channel></rss>`)
	}))
	defer srv.Close()
	for i := range 6 {
		url := fmt.Sprintf("%s/%d", srv.URL, i)
		_, err := st.SubscribePodcast(model.PodcastPreview{Feed: model.PodcastFeed{
			URL: url, Title: "Show", RefreshedAt: "2020-01-01T00:00:00Z",
		}}, url)
		if err != nil {
			t.Fatal(err)
		}
	}
	var notifications atomic.Int32
	done := make(chan struct{}, 1)
	mgr := NewManager(ManagerConfig{
		Store: st, Client: NewClient(srv.Client().Transport), DataDir: t.TempDir(),
		OnChanged: func(reason string) {
			if reason == "feeds" && notifications.Add(1) == 1 {
				done <- struct{}{}
			}
		},
	})
	mgr.initialRefreshDelay = time.Millisecond
	mgr.Start(t.Context())
	defer mgr.Close()
	waitSignal(t, done, "periodic batch")
	feeds, err := st.ListPodcastFeeds(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range feeds {
		if f.EpisodeCount != 1 {
			t.Fatalf("periodic notification before batch completed: %+v", f)
		}
	}
	mgr.Close()
	if got := notifications.Load(); got != 1 {
		t.Fatalf("got %d notifications, want one per batch", got)
	}
}

func TestManagerImmediateQueueNotBlockedBySlowPeriodicRefreshes(t *testing.T) {
	var curInFlight, maxInFlight atomic.Int32
	periodicStarted := make(chan string, 10)
	releasePeriodic := make(chan struct{})
	fastDone := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		active := curInFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if active <= prev || maxInFlight.CompareAndSwap(prev, active) {
				break
			}
		}
		defer curInFlight.Add(-1)

		if r.URL.Path == "/fast.xml" {
			fmt.Fprint(w, `<rss version="2.0"><channel><title>Fast Show</title>
				<item><guid>fast-1</guid><title>Fast Ep</title><enclosure url="https://example.test/fast.mp3" type="audio/mpeg"/></item>
			</channel></rss>`)
			return
		}
		periodicStarted <- r.URL.Path
		select {
		case <-releasePeriodic:
		case <-r.Context().Done():
			return
		}
		fmt.Fprintf(w, `<rss version="2.0"><channel><title>Slow %s</title>
			<item><guid>slow-%s</guid><title>Slow Ep</title><enclosure url="https://example.test/slow.mp3" type="audio/mpeg"/></item>
		</channel></rss>`, r.URL.Path, r.URL.Path)
	}))
	defer srv.Close()

	st := testPodcastStore(t)
	// Create 4 overdue periodic feeds (more than maxPeriodicRefreshSlots == 3).
	for i := 0; i < 4; i++ {
		u := fmt.Sprintf("%s/slow-%d.xml", srv.URL, i)
		_, err := st.SubscribePodcastWithAliases(model.PodcastPreview{
			Feed: model.PodcastFeed{
				URL:         u,
				Title:       fmt.Sprintf("Slow %d", i),
				RefreshedAt: "2020-01-01T00:00:00Z",
			},
		}, u)
		if err != nil {
			t.Fatal(err)
		}
	}

	var fastIDMu sync.Mutex
	var fastFeedID string
	mgr := NewManager(ManagerConfig{
		Store:        st,
		Client:       NewClient(srv.Client().Transport),
		DataDir:      t.TempDir(),
		RefreshHours: func() int { return 1 },
		OnChanged: func(reason string) {
			if reason != "feeds" {
				return
			}
			fastIDMu.Lock()
			fid := fastFeedID
			fastIDMu.Unlock()
			if fid == "" {
				return
			}
			if f, err := st.GetPodcastFeed(fid); err == nil && !f.InitialSyncPending {
				select {
				case <-fastDone:
				default:
					close(fastDone)
				}
			}
		},
	})
	mgr.initialRefreshDelay = time.Millisecond
	mgr.refreshInterval = time.Hour
	mgr.Start(context.Background())
	defer func() {
		select {
		case <-releasePeriodic:
		default:
			close(releasePeriodic)
		}
		mgr.Close()
	}()

	// Wait until all 3 periodic slots are saturated and blocked in HTTP.
	for i := 0; i < maxPeriodicRefreshSlots; i++ {
		select {
		case <-periodicStarted:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for periodic refresh #%d to start", i+1)
		}
	}

	// Ensure periodic refreshes do not consume the 4th slot reserved for immediate/manual work.
	select {
	case extra := <-periodicStarted:
		t.Fatalf("periodic refreshes exceeded slot cap (%d), unexpectedly started %s", maxPeriodicRefreshSlots, extra)
	case <-time.After(40 * time.Millisecond):
	}

	// Now subscribe a new fast show and enqueue immediate refresh while all 3 slow periodic feeds are still blocked.
	fastFeed, err := st.SubscribePodcastWithAliases(model.PodcastPreview{
		Feed: model.PodcastFeed{
			URL:                srv.URL + "/fast.xml",
			Title:              "Fast Show",
			InitialSyncPending: true,
		},
	}, srv.URL+"/fast.xml")
	if err != nil {
		t.Fatal(err)
	}
	fastIDMu.Lock()
	fastFeedID = fastFeed.ID
	fastIDMu.Unlock()

	mgr.EnqueueRefresh(fastFeed)

	// Fast immediate sync MUST complete even though slow periodic refreshes are still blocked.
	waitSignal(t, fastDone, "immediate refresh to finish while periodic refreshes are blocked")

	page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: fastFeed.ID})
	if err != nil || page.Total != 1 {
		t.Fatalf("expected fast immediate feed episode persisted, got total=%d err=%v", page.Total, err)
	}

	close(releasePeriodic)
	// The 4th periodic feed should now start and finish cleanly.
	select {
	case <-periodicStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for 4th periodic feed after releasing blocked ones")
	}

	if peak := maxInFlight.Load(); peak > maxConcurrentRefreshes {
		t.Fatalf("peak concurrent refreshes = %d, exceeded maxConcurrentRefreshes = %d", peak, maxConcurrentRefreshes)
	}
}

func TestManagerUnifiedDedupCoversWritebackAndPreservesManualSemantics(t *testing.T) {
	t.Run("manual joins in-flight background refresh and receives post-writeback result", func(t *testing.T) {
		var hits atomic.Int32
		started := make(chan struct{})
		release := make(chan struct{})

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hits.Add(1) == 1 {
				close(started)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			fmt.Fprint(w, `<rss version="2.0"><channel><title>Shared Show</title>
				<item><guid>g1</guid><title>Ep 1</title><enclosure url="https://example.test/1.mp3" type="audio/mpeg"/></item>
				<item><guid>g2</guid><title>Ep 2</title><enclosure url="https://example.test/2.mp3" type="audio/mpeg"/></item>
			</channel></rss>`)
		}))
		defer srv.Close()

		st := testPodcastStore(t)
		feed, err := st.SubscribePodcastWithAliases(model.PodcastPreview{
			Feed: model.PodcastFeed{URL: srv.URL + "/feed.xml", Title: "Shared Show"},
			Episodes: []model.PodcastEpisode{
				{GUID: "g1", Title: "Ep 1", URL: "https://example.test/1.mp3"},
			},
		}, srv.URL+"/feed.xml")
		if err != nil {
			t.Fatal(err)
		}

		mgr := NewManager(ManagerConfig{
			Store:        st,
			Client:       NewClient(srv.Client().Transport),
			DataDir:      t.TempDir(),
			RefreshHours: func() int { return 0 },
		})
		mgr.Start(context.Background())
		defer mgr.Close()

		mgr.EnqueueRefresh(feed)
		waitSignal(t, started, "background refresh start")

		type manualOut struct {
			res []model.PodcastRefreshResult
			err error
		}
		manualDone := make(chan manualOut, 1)
		go func() {
			res, err := mgr.RefreshFeeds(context.Background(), feed.ID)
			manualDone <- manualOut{res: res, err: err}
		}()

		// Give manual RefreshFeeds a moment to attach to the existing flight.
		time.Sleep(30 * time.Millisecond)
		if got := hits.Load(); got != 1 {
			t.Fatalf("expected manual refresh to dedup onto in-flight background refresh, got %d hits", got)
		}

		close(release)
		out := <-manualDone
		if out.err != nil || len(out.res) != 1 || !out.res[0].OK || out.res[0].NewEpisodes != 1 {
			t.Fatalf("unexpected manual refresh result: res=%+v err=%v", out.res, out.err)
		}
		// Writeback must ALREADY be committed when RefreshFeeds returns.
		page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID})
		if err != nil || page.Total != 2 {
			t.Fatalf("expected 2 episodes committed before manual RefreshFeeds returned, got total=%d err=%v", page.Total, err)
		}
		mgr.Close()
		if got := hits.Load(); got != 1 {
			t.Fatalf("expected 1 total HTTP fetch, got %d", got)
		}
	})

	t.Run("canceling manual waiter does not abort background refresh", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		bgDone := make(chan struct{}, 2)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-started:
			default:
				close(started)
			}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			fmt.Fprint(w, `<rss version="2.0"><channel><title>Cancel Waiter Show</title>
				<item><guid>e1</guid><title>Ep 1</title><enclosure url="https://example.test/1.mp3" type="audio/mpeg"/></item>
			</channel></rss>`)
		}))
		defer srv.Close()

		st := testPodcastStore(t)
		feed, err := st.SubscribePodcastWithAliases(model.PodcastPreview{
			Feed: model.PodcastFeed{
				URL:                srv.URL + "/feed.xml",
				Title:              "Cancel Waiter Show",
				InitialSyncPending: true,
			},
		}, srv.URL+"/feed.xml")
		if err != nil {
			t.Fatal(err)
		}

		mgr := NewManager(ManagerConfig{
			Store:        st,
			Client:       NewClient(srv.Client().Transport),
			DataDir:      t.TempDir(),
			RefreshHours: func() int { return 0 },
			OnChanged: func(reason string) {
				if reason == "feeds" {
					select {
					case bgDone <- struct{}{}:
					default:
					}
				}
			},
		})
		mgr.Start(context.Background())
		defer mgr.Close()

		mgr.EnqueueRefresh(feed)
		waitSignal(t, started, "background refresh start")

		manualCtx, cancelManual := context.WithCancel(context.Background())
		manualErr := make(chan error, 1)
		go func() {
			_, err := mgr.RefreshFeeds(manualCtx, feed.ID)
			manualErr <- err
		}()
		time.Sleep(25 * time.Millisecond)
		cancelManual()

		select {
		case err := <-manualErr:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled from manual waiter, got %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("manual RefreshFeeds did not return promptly on context cancellation")
		}

		// Background flight must still complete once released.
		close(release)
		waitSignal(t, bgDone, "background refresh completion after manual cancel")
		cur, err := st.GetPodcastFeed(feed.ID)
		if err != nil || cur.InitialSyncPending {
			t.Fatalf("expected background refresh to finish cleanly, got %+v err=%v", cur, err)
		}
	})

	t.Run("canceling manual-owned flight re-enqueues coalesced EnqueueRefresh", func(t *testing.T) {
		var hits atomic.Int32
		req1Started := make(chan struct{})
		bgDone := make(chan struct{}, 2)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hits.Add(1) == 1 {
				close(req1Started)
				<-r.Context().Done()
				return
			}
			fmt.Fprint(w, `<rss version="2.0"><channel><title>Manual Cancel Recovery</title>
				<item><guid>e1</guid><title>Ep 1</title><enclosure url="https://example.test/1.mp3" type="audio/mpeg"/></item>
			</channel></rss>`)
		}))
		defer srv.Close()

		st := testPodcastStore(t)
		feed, err := st.SubscribePodcastWithAliases(model.PodcastPreview{
			Feed: model.PodcastFeed{
				URL:                srv.URL + "/feed.xml",
				Title:              "Manual Cancel Recovery",
				InitialSyncPending: true,
			},
		}, srv.URL+"/feed.xml")
		if err != nil {
			t.Fatal(err)
		}

		mgr := NewManager(ManagerConfig{
			Store:        st,
			Client:       NewClient(srv.Client().Transport),
			DataDir:      t.TempDir(),
			RefreshHours: func() int { return 0 },
			OnChanged: func(reason string) {
				if reason == "feeds" {
					select {
					case bgDone <- struct{}{}:
					default:
					}
				}
			},
		})
		// Start after manual refresh acquires the flight so startup recovery doesn't race req #1.
		manualCtx, cancelManual := context.WithCancel(context.Background())
		manualErr := make(chan error, 1)
		go func() {
			_, err := mgr.RefreshFeeds(manualCtx, feed.ID)
			manualErr <- err
		}()
		waitSignal(t, req1Started, "manual-owned flight start")

		mgr.Start(context.Background())
		defer mgr.Close()

		// Coalesce an EnqueueRefresh onto the manual-owned flight, then cancel manualCtx.
		mgr.EnqueueRefresh(feed)
		cancelManual()

		if err := <-manualErr; !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled from manual RefreshFeeds, got %v", err)
		}
		waitSignal(t, bgDone, "re-enqueued background refresh after manual cancel")

		cur, err := st.GetPodcastFeed(feed.ID)
		if err != nil || cur.InitialSyncPending {
			t.Fatalf("expected feed synced by re-enqueued background refresh, got %+v err=%v", cur, err)
		}
	})

	t.Run("unified concurrency ceiling across manual, immediate, and periodic refreshes", func(t *testing.T) {
		var curInFlight, maxInFlight atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			active := curInFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if active <= prev || maxInFlight.CompareAndSwap(prev, active) {
					break
				}
			}
			defer curInFlight.Add(-1)
			time.Sleep(15 * time.Millisecond)
			fmt.Fprintf(w, `<rss version="2.0"><channel><title>Show %s</title>
				<item><guid>e-%s</guid><title>Ep</title><enclosure url="https://example.test%s.mp3" type="audio/mpeg"/></item>
			</channel></rss>`, r.URL.Path, r.URL.Path, r.URL.Path)
		}))
		defer srv.Close()

		st := testPodcastStore(t)
		feeds := make([]model.PodcastFeed, 0, 10)
		for i := 0; i < 10; i++ {
			u := fmt.Sprintf("%s/f-%d.xml", srv.URL, i)
			f, err := st.SubscribePodcastWithAliases(model.PodcastPreview{
				Feed: model.PodcastFeed{
					URL:         u,
					Title:       fmt.Sprintf("Show %d", i),
					RefreshedAt: "2020-01-01T00:00:00Z",
				},
			}, u)
			if err != nil {
				t.Fatal(err)
			}
			feeds = append(feeds, f)
		}

		mgr := NewManager(ManagerConfig{
			Store:        st,
			Client:       NewClient(srv.Client().Transport),
			DataDir:      t.TempDir(),
			RefreshHours: func() int { return 1 },
		})
		mgr.initialRefreshDelay = time.Millisecond
		mgr.refreshInterval = time.Hour
		mgr.Start(context.Background())
		defer mgr.Close()

		// Fire immediate enqueues and two concurrent manual RefreshFeeds calls simultaneously.
		for _, feed := range feeds[:5] {
			mgr.EnqueueRefresh(feed)
		}
		var wg sync.WaitGroup
		errs := make(chan error, 2)
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				res, err := mgr.RefreshFeeds(context.Background(), "")
				if err != nil {
					errs <- err
					return
				}
				if len(res) != len(feeds) {
					errs <- fmt.Errorf("expected %d results, got %d", len(feeds), len(res))
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}

		if peak := maxInFlight.Load(); peak > maxConcurrentRefreshes {
			t.Fatalf("peak concurrent refreshes = %d, exceeded maxConcurrentRefreshes = %d", peak, maxConcurrentRefreshes)
		}
	})
}

func TestManagerStartupRecoversUnattemptedInitialSyncWhenAutoRefreshDisabled(t *testing.T) {
	var pendingHits, failedInitialHits, dueOldHits, failedEmptyRefHits atomic.Int32
	pendingDone := make(chan struct{}, 2)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pending.xml":
			pendingHits.Add(1)
		case "/failed-initial.xml":
			failedInitialHits.Add(1)
		case "/due-old.xml":
			dueOldHits.Add(1)
		case "/failed-empty-ref.xml":
			failedEmptyRefHits.Add(1)
		}
		fmt.Fprintf(w, `<rss version="2.0"><channel><title>Show %s</title>
			<item><guid>e1</guid><title>Ep 1</title><enclosure url="https://example.test/e1.mp3" type="audio/mpeg"/></item>
		</channel></rss>`, r.URL.Path)
	}))
	defer srv.Close()

	st := testPodcastStore(t)

	// 1. Unattempted InitialSyncPending feed (app exited before first sync finished) -> MUST recover.
	feedPending, err := st.SubscribePodcastWithAliases(model.PodcastPreview{
		Feed: model.PodcastFeed{
			URL:                srv.URL + "/pending.xml",
			Title:              "Pending Show",
			InitialSyncPending: true,
		},
	}, srv.URL+"/pending.xml")
	if err != nil {
		t.Fatal(err)
	}

	// 2. InitialSyncPending feed that already failed an attempt -> MUST NOT retry when auto-refresh is off.
	feedFailed, err := st.SubscribePodcastWithAliases(model.PodcastPreview{
		Feed: model.PodcastFeed{
			URL:                srv.URL + "/failed-initial.xml",
			Title:              "Failed Initial Show",
			InitialSyncPending: true,
		},
	}, srv.URL+"/failed-initial.xml")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordPodcastRefreshError(feedFailed, "timeout"); err != nil {
		t.Fatal(err)
	}

	// 3. Normal overdue feed -> MUST NOT refresh when auto-refresh is off.
	_, err = st.SubscribePodcastWithAliases(model.PodcastPreview{
		Feed: model.PodcastFeed{
			URL:         srv.URL + "/due-old.xml",
			Title:       "Overdue Show",
			RefreshedAt: "2020-01-01T00:00:00Z",
		},
	}, srv.URL+"/due-old.xml")
	if err != nil {
		t.Fatal(err)
	}

	// 4. Defensive case: InitialSyncPending with empty RefreshedAt but recorded failure -> MUST NOT retry.
	feedFailedEmpty, err := st.SubscribePodcastWithAliases(model.PodcastPreview{
		Feed: model.PodcastFeed{
			URL:                srv.URL + "/failed-empty-ref.xml",
			Title:              "Failed Empty Ref",
			InitialSyncPending: true,
		},
	}, srv.URL+"/failed-empty-ref.xml")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordPodcastRefreshError(feedFailedEmpty, "radio:podcastHTTP: 500"); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ManagerConfig{
		Store:        st,
		Client:       NewClient(srv.Client().Transport),
		DataDir:      t.TempDir(),
		RefreshHours: func() int { return 0 }, // Auto-refresh disabled
		OnChanged: func(reason string) {
			if reason == "feeds" {
				select {
				case pendingDone <- struct{}{}:
				default:
				}
			}
		},
	})
	mgr.initialRefreshDelay = 10 * time.Millisecond
	mgr.refreshInterval = 20 * time.Millisecond
	mgr.Start(context.Background())

	waitSignal(t, pendingDone, "startup recovery of unattempted InitialSyncPending feed")
	// Let at least one periodic tick elapse to verify disabled auto-refresh is still respected.
	time.Sleep(50 * time.Millisecond)
	mgr.Close()

	updated, err := st.GetPodcastFeed(feedPending.ID)
	if err != nil || updated.InitialSyncPending || updated.RefreshedAt == "" {
		t.Fatalf("expected pending feed recovered on startup, got %+v err=%v", updated, err)
	}
	if got := pendingHits.Load(); got != 1 {
		t.Fatalf("expected 1 startup recovery fetch for pending feed, got %d", got)
	}
	if got := failedInitialHits.Load(); got != 0 {
		t.Fatalf("must not retry failed InitialSyncPending feed when auto-refresh is off, got %d hits", got)
	}
	if got := dueOldHits.Load(); got != 0 {
		t.Fatalf("must not refresh overdue normal feed when auto-refresh is off, got %d hits", got)
	}
	if got := failedEmptyRefHits.Load(); got != 0 {
		t.Fatalf("must not retry feed with recorded error when auto-refresh is off, got %d hits", got)
	}

	// Verify defensive predicate rejects feeds with any recorded error/failure even if RefreshedAt is empty.
	if shouldRecoverInitialSync(model.PodcastFeed{Subscribed: true, InitialSyncPending: true, Failures: 1}) {
		t.Fatal("shouldRecoverInitialSync must reject feeds with Failures > 0")
	}
	if shouldRecoverInitialSync(model.PodcastFeed{Subscribed: true, InitialSyncPending: true, Error: "boom"}) {
		t.Fatal("shouldRecoverInitialSync must reject feeds with non-empty Error")
	}
	if !shouldRecoverInitialSync(model.PodcastFeed{Subscribed: true, InitialSyncPending: true}) {
		t.Fatal("shouldRecoverInitialSync must accept subscribed unattempted InitialSyncPending feeds")
	}
}

func TestManagerEnqueueRefreshRequeuesOnSingleRevisionBumpInFlight(t *testing.T) {
	var hits atomic.Int32
	req1Started := make(chan struct{})
	releaseReq1 := make(chan struct{})
	req2Started := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		switch n {
		case 1:
			close(req1Started)
			select {
			case <-releaseReq1:
			case <-r.Context().Done():
				return
			}
		case 2:
			close(req2Started)
		}
		fmt.Fprintf(w, `<rss version="2.0"><channel><title>Single Bump Show</title>
			<item><guid>ep-%d</guid><title>Ep %d</title><enclosure url="https://example.test/sb-%d.mp3" type="audio/mpeg"/></item>
		</channel></rss>`, n, n, n)
	}))
	defer srv.Close()

	st := testPodcastStore(t)
	feedURL := srv.URL + "/feed.xml"
	feed, err := st.SubscribePodcastWithAliases(model.PodcastPreview{
		Feed: model.PodcastFeed{
			URL:                feedURL,
			Title:              "Single Bump Show",
			InitialSyncPending: true,
		},
	}, feedURL)
	if err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ManagerConfig{
		Store:        st,
		Client:       NewClient(srv.Client().Transport),
		DataDir:      t.TempDir(),
		RefreshHours: func() int { return 0 },
	})
	mgr.Start(context.Background())
	defer mgr.Close()

	mgr.EnqueueRefresh(feed)
	waitSignal(t, req1Started, "request #1 start")

	// External SubscribePodcastWithAliases bumps revision by +1 (rev 1 -> rev 2) with InitialSyncPending=true.
	bumped, err := st.SubscribePodcastWithAliases(model.PodcastPreview{
		Feed: model.PodcastFeed{
			URL:                feedURL,
			Title:              "Single Bump Show",
			InitialSyncPending: true,
		},
	}, feedURL)
	if err != nil || bumped.Revision != 2 {
		t.Fatalf("expected revision 2, got %+v err=%v", bumped, err)
	}
	mgr.EnqueueRefresh(bumped)

	close(releaseReq1)
	waitSignal(t, req2Started, "follow-up request #2 after +1 revision bump")

	deadline := time.Now().Add(3 * time.Second)
	for {
		cur, gerr := st.GetPodcastFeed(feed.ID)
		if gerr != nil {
			t.Fatal(gerr)
		}
		if !cur.InitialSyncPending && cur.Revision == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("feed remained pending after +1 revision bump: %+v", cur)
		}
		time.Sleep(10 * time.Millisecond)
	}
	mgr.Close()
	if got := hits.Load(); got != 2 {
		t.Fatalf("expected 2 fetches, got %d", got)
	}
}

func TestDownloadResumeHandles416OnEOFPartAndSerializesPause(t *testing.T) {
	audio := append([]byte("ID3\x03\x00\x00\x00\x00\x00\x00"), make([]byte, 256)...)
	const etag = `"v1-audio"`
	var range416Hits, fullHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", "audio/mpeg")
		if r.Header.Get("Range") != "" {
			range416Hits.Add(1)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(audio)))
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		fullHits.Add(1)
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(audio)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(audio)
	}))
	defer srv.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "c6.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dataDir := t.TempDir()

	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: srv.URL + "/rss.xml", Title: "DL Show"},
		Episodes: []model.PodcastEpisode{
			{GUID: "ep-416", Title: "EOF Part Ep", URL: srv.URL + "/audio.mp3", Bytes: int64(len(audio))},
		},
	}, srv.URL+"/rss.xml")
	if err != nil {
		t.Fatal(err)
	}
	page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID, Limit: 5})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("query episodes: %v", err)
	}
	ep := page.Items[0]

	// Seed a paused download whose .part file is already at EOF with strong ETag.
	dlDir := filepath.Join(dataDir, "podcasts")
	partPath := stagingPath(dlDir, ep.ID)
	if err := os.MkdirAll(filepath.Dir(partPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partPath, audio, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePodcastDownload(model.PodcastDownload{
		EpisodeID:  ep.ID,
		State:      model.DownloadPaused,
		URL:        ep.URL,
		Media:      ep.Media(),
		Bytes:      int64(len(audio)),
		TotalBytes: int64(len(audio)),
		ETag:       etag,
		Generation: 2,
	}); err != nil {
		t.Fatal(err)
	}

	doneCh := make(chan struct{}, 1)
	mgr := NewManager(ManagerConfig{
		Store:   st,
		Client:  NewClient(srv.Client().Transport),
		DataDir: dataDir,
		OnProgress: func(ev DownloadProgressEvent) {
			if ev.EpisodeID == ep.ID && ev.State == model.DownloadComplete {
				select {
				case doneCh <- struct{}{}:
				default:
				}
			}
		},
	})
	mgr.Start(context.Background())
	defer mgr.Close()

	if _, err := mgr.EnqueueDownload(ep.ID); err != nil {
		t.Fatalf("EnqueueDownload: %v", err)
	}
	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		dl, _, _ := st.GetPodcastDownload(ep.ID)
		t.Fatalf("timed out waiting for 416 resume completion; state=%+v", dl)
	}
	if range416Hits.Load() != 1 || fullHits.Load() != 1 {
		t.Fatalf("expected 1 Range 416 + 1 full GET retry, got 416=%d full=%d", range416Hits.Load(), fullHits.Load())
	}
	// Pause after completion must preserve DownloadComplete and leave no orphan .part.
	paused, err := mgr.PauseDownload(ep.ID)
	if err != nil {
		t.Fatalf("PauseDownload after complete: %v", err)
	}
	if paused.State != model.DownloadComplete {
		t.Fatalf("PauseDownload clobbered completed state: %+v", paused)
	}
	if _, err := os.Stat(DownloadPath(dlDir, ep.ID)); err != nil {
		t.Fatalf("expected final audio file on disk: %v", err)
	}
	if _, err := os.Stat(partPath); !os.IsNotExist(err) {
		t.Fatalf("expected .part removed after completion, err=%v", err)
	}
}

func TestDownloadLateResponseDoesNotTruncateOrRecreatePart(t *testing.T) {
	audio := append([]byte("ID3\x03\x00\x00\x00\x00\x00\x00"), make([]byte, 256)...)
	existingPart := []byte("keep-partial-bytes")

	for _, action := range []string{"pause", "cancel", "remove"} {
		t.Run(action, func(t *testing.T) {
			st, err := store.Open(filepath.Join(t.TempDir(), "late.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			dataDir := t.TempDir()
			dlDir := filepath.Join(dataDir, "podcasts")

			feed, err := st.SubscribePodcast(model.PodcastPreview{
				Feed: model.PodcastFeed{URL: "https://dl.example/rss.xml", Title: "Show"},
				Episodes: []model.PodcastEpisode{
					{GUID: "g1", Title: "Ep 1", URL: "https://dl.example/ep1.mp3", Bytes: int64(len(audio))},
				},
			}, "https://dl.example/rss.xml")
			if err != nil {
				t.Fatal(err)
			}
			page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID, Limit: 5})
			if err != nil || len(page.Items) != 1 {
				t.Fatalf("query episodes: %v", err)
			}
			ep := page.Items[0]

			partPath := stagingPath(dlDir, ep.ID)
			if err := os.MkdirAll(filepath.Dir(partPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(partPath, existingPart, 0o600); err != nil {
				t.Fatal(err)
			}
			claimed := model.PodcastDownload{
				EpisodeID:  ep.ID,
				State:      model.DownloadDownloading,
				URL:        ep.URL,
				Media:      ep.Media(),
				Bytes:      int64(len(existingPart)),
				TotalBytes: int64(len(audio)),
				ETag:       `"v1"`,
				Generation: 2,
			}
			if err := st.SavePodcastDownload(claimed); err != nil {
				t.Fatal(err)
			}

			var mgr *Manager
			rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				// Simulate Pause/Cancel/Remove racing just before HTTP 200 returns.
				switch action {
				case "pause":
					_, _ = mgr.PauseDownload(ep.ID)
				case "cancel":
					_, _ = mgr.CancelDownload(ep.ID)
				case "remove":
					_ = mgr.RemoveDownload(ep.ID)
				}
				rec := httptest.NewRecorder()
				rec.Header().Set("Content-Type", "audio/mpeg")
				rec.Header().Set("Content-Length", fmt.Sprintf("%d", len(audio)))
				rec.WriteHeader(http.StatusOK)
				_, _ = rec.Write(audio)
				return rec.Result(), nil
			})
			mgr = NewManager(ManagerConfig{
				Store:   st,
				Client:  NewClient(rt),
				DataDir: dataDir,
			})

			_ = mgr.downloadOne(context.Background(), claimed)

			got, err := os.ReadFile(partPath)
			if action == "pause" {
				if err != nil || string(got) != string(existingPart) {
					t.Fatalf("pause lost partial data: got=%q err=%v", string(got), err)
				}
			} else if !os.IsNotExist(err) {
				t.Fatalf("%s recreated .part file: got=%q err=%v", action, string(got), err)
			}
		})
	}
}

func TestDownloadCASRejectsSameGenerationNonDownloadingRow(t *testing.T) {
	audio := append([]byte("ID3\x03\x00\x00\x00\x00\x00\x00"), make([]byte, 256)...)
	st, err := store.Open(filepath.Join(t.TempDir(), "cas.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dataDir := t.TempDir()

	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://dl.example/rss.xml", Title: "Show"},
		Episodes: []model.PodcastEpisode{
			{GUID: "g1", Title: "Ep 1", URL: "https://dl.example/ep1.mp3", Bytes: int64(len(audio))},
		},
	}, "https://dl.example/rss.xml")
	if err != nil {
		t.Fatal(err)
	}
	page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID, Limit: 5})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("query episodes: %v", err)
	}
	ep := page.Items[0]

	// Persisted row is paused at generation 2; a superseded worker holding generation 2
	// must be rejected by UpdatePodcastDownloadCAS and must never complete it.
	if err := st.SavePodcastDownload(model.PodcastDownload{
		EpisodeID:  ep.ID,
		State:      model.DownloadPaused,
		Generation: 2,
	}); err != nil {
		t.Fatal(err)
	}

	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Type", "audio/mpeg")
		rec.Header().Set("Content-Length", fmt.Sprintf("%d", len(audio)))
		rec.WriteHeader(http.StatusOK)
		_, _ = rec.Write(audio)
		return rec.Result(), nil
	})
	mgr := NewManager(ManagerConfig{
		Store:   st,
		Client:  NewClient(rt),
		DataDir: dataDir,
	})
	staleClaim := model.PodcastDownload{
		EpisodeID:  ep.ID,
		State:      model.DownloadDownloading,
		Generation: 2,
	}
	_ = mgr.downloadOne(context.Background(), staleClaim)

	cur, found, err := st.GetPodcastDownload(ep.ID)
	if err != nil || !found || cur.State != model.DownloadPaused {
		t.Fatalf("superseded worker overwrote paused row: found=%v cur=%+v err=%v", found, cur, err)
	}
}

func TestDownloadOpenFailurePreservesPreviousETag(t *testing.T) {
	newData := []byte("ID3new-audio")
	oldPart := []byte("ID3old")

	st := testPodcastStore(t)
	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://dl.example/rss.xml", Title: "Show"},
		Episodes: []model.PodcastEpisode{
			{GUID: "ep-etag", Title: "Ep ETag", URL: "https://dl.example/ep1.mp3", Mime: "audio/mpeg", Bytes: int64(len(newData))},
		},
	}, "https://dl.example/rss.xml")
	if err != nil {
		t.Fatal(err)
	}
	page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID, Limit: 5})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("query episodes: %v", err)
	}
	ep := page.Items[0]

	dataDir := t.TempDir()
	dlDir := filepath.Join(dataDir, "podcasts")
	partPath := stagingPath(dlDir, ep.ID)
	savedPart := partPath + ".saved"
	if err := os.MkdirAll(filepath.Dir(partPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partPath, oldPart, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePodcastDownload(model.PodcastDownload{
		EpisodeID:  ep.ID,
		State:      model.DownloadPaused,
		URL:        ep.URL,
		Media:      ep.Media(),
		Bytes:      int64(len(oldPart)),
		TotalBytes: int64(len(newData)),
		ETag:       `"old"`,
		Generation: 2,
	}); err != nil {
		t.Fatal(err)
	}

	var attempt atomic.Int32
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		n := attempt.Add(1)
		// On attempt 1, inject a portable OpenFile failure (root/Windows-safe):
		// os.Stat already observed the 6-byte old .part; replacing it with a
		// directory makes os.OpenFile fail before truncation.
		if n == 1 {
			if err := os.Rename(partPath, savedPart); err != nil {
				t.Errorf("save part: %v", err)
			}
			if err := os.Mkdir(partPath, 0o755); err != nil {
				t.Errorf("mkdir part: %v", err)
			}
		}
		rec := httptest.NewRecorder()
		rec.Header().Set("ETag", `"new"`)
		rec.Header().Set("Content-Type", "audio/mpeg")
		if req.Header.Get("Range") == "bytes=6-" && req.Header.Get("If-Range") == `"new"` {
			rec.Header().Set("Content-Range", fmt.Sprintf("bytes 6-%d/%d", len(newData)-1, len(newData)))
			rec.WriteHeader(http.StatusPartialContent)
			_, _ = rec.Write(newData[6:])
			return rec.Result(), nil
		}
		rec.Header().Set("Content-Length", fmt.Sprintf("%d", len(newData)))
		rec.WriteHeader(http.StatusOK)
		_, _ = rec.Write(newData)
		return rec.Result(), nil
	})
	mgr := NewManager(ManagerConfig{
		Store:   st,
		Client:  NewClient(rt),
		DataDir: dataDir,
	})

	// Attempt 1: OpenFile fails after receiving 200 + ETag "new"; persisted row
	// must NOT adopt ETag "new" for untouched old .part bytes.
	q, err := mgr.EnqueueDownload(ep.ID)
	if err != nil {
		t.Fatal(err)
	}
	claim, ok, err := st.ClaimPodcastDownload(q)
	if err != nil || !ok {
		t.Fatalf("claim 1: ok=%v err=%v", ok, err)
	}
	if err := mgr.downloadOne(context.Background(), claim); err == nil {
		t.Fatal("expected attempt 1 to fail when .part cannot be opened")
	}
	afterFail, found, err := st.GetPodcastDownload(ep.ID)
	if err != nil || !found {
		t.Fatalf("get after fail: found=%v err=%v", found, err)
	}
	if afterFail.ETag == `"new"` {
		t.Fatalf("open failure persisted new ETag on untouched old .part: %+v", afterFail)
	}

	// Restore the original old .part file and retry; resume must NOT splice new
	// tail bytes onto old prefix bytes.
	if err := os.Remove(partPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(savedPart, partPath); err != nil {
		t.Fatal(err)
	}
	q2, err := mgr.EnqueueDownload(ep.ID)
	if err != nil {
		t.Fatal(err)
	}
	claim2, ok, err := st.ClaimPodcastDownload(q2)
	if err != nil || !ok {
		t.Fatalf("claim 2: ok=%v err=%v", ok, err)
	}
	if err := mgr.downloadOne(context.Background(), claim2); err != nil {
		t.Fatalf("attempt 2 failed: %v", err)
	}
	got, err := os.ReadFile(DownloadPath(dlDir, ep.ID))
	if err != nil || string(got) != string(newData) {
		t.Fatalf("final file corrupted: got=%q want=%q err=%v", string(got), string(newData), err)
	}
}

func TestDownloadEnqueueIdempotencyAndConcurrency(t *testing.T) {
	audio := append([]byte("ID3\x03\x00\x00\x00\x00\x00\x00"), make([]byte, 256)...)
	st, err := store.Open(filepath.Join(t.TempDir(), "idempotent.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://dl.example/rss.xml", Title: "Show"},
		Episodes: []model.PodcastEpisode{
			{GUID: "g1", Title: "Ep 1", URL: "https://dl.example/ep1.mp3", Bytes: int64(len(audio))},
			{GUID: "g2", Title: "Ep 2", URL: "https://dl.example/ep2.mp3", Bytes: int64(len(audio))},
		},
	}, "https://dl.example/rss.xml")
	if err != nil {
		t.Fatal(err)
	}
	page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID, Limit: 10})
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("query episodes: len=%d err=%v", len(page.Items), err)
	}
	var ep1, ep2 model.PodcastEpisodeDetail
	for _, it := range page.Items {
		if it.GUID == "g1" {
			ep1 = it
		} else {
			ep2 = it
		}
	}

	startedCh := make(chan struct{}, 2)
	releaseCh := make(chan struct{})
	var reqCount atomic.Int32
	doneCh := make(chan string, 4)

	coord := NewEpisodeCoordinator()
	dataDir := t.TempDir()
	mgr := NewManager(ManagerConfig{
		Store:       st,
		Coordinator: coord,
		Client: NewClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			reqCount.Add(1)
			select {
			case startedCh <- struct{}{}:
			default:
			}
			select {
			case <-releaseCh:
			case <-req.Context().Done():
				return nil, req.Context().Err()
			}
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "audio/mpeg")
			rec.Header().Set("Content-Length", fmt.Sprintf("%d", len(audio)))
			rec.WriteHeader(http.StatusOK)
			_, _ = rec.Write(audio)
			return rec.Result(), nil
		})),
		DataDir: dataDir,
		OnProgress: func(ev DownloadProgressEvent) {
			if ev.State == model.DownloadComplete {
				select {
				case doneCh <- ev.EpisodeID:
				default:
				}
			}
		},
	})

	// 1. Concurrent enqueue on fresh ep2 (scheduler not started yet): exactly 1 enqueued, rest already_queued.
	const workers = 8
	outcomes := make([]DownloadMutationOutcome, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			outcomes[idx], errs[idx] = mgr.EnqueueDownloadWithOutcome(ep2.ID)
		}(i)
	}
	wg.Wait()
	enqueuedCount := 0
	alreadyQueuedCount := 0
	var firstGen int64
	var firstEnqueuedAt string
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d err: %v", i, errs[i])
		}
		switch outcomes[i].Action {
		case "enqueued":
			if !outcomes[i].Changed {
				t.Fatalf("enqueued must have Changed=true: %+v", outcomes[i])
			}
			enqueuedCount++
			firstGen = outcomes[i].Download.Generation
			firstEnqueuedAt = outcomes[i].Download.EnqueuedAt
		case "already_queued":
			if outcomes[i].Changed {
				t.Fatalf("already_queued must have Changed=false: %+v", outcomes[i])
			}
			alreadyQueuedCount++
		default:
			t.Fatalf("unexpected action %q", outcomes[i].Action)
		}
	}
	if enqueuedCount != 1 || alreadyQueuedCount != workers-1 {
		t.Fatalf("concurrent enqueue counts: enqueued=%d already_queued=%d", enqueuedCount, alreadyQueuedCount)
	}
	// Verify generation and EnqueuedAt stayed untouched across repeat enqueues.
	cur2, found, err := st.GetPodcastDownload(ep2.ID)
	if err != nil || !found || cur2.Generation != firstGen || cur2.EnqueuedAt != firstEnqueuedAt {
		t.Fatalf("repeat enqueue mutated queued row: got=%+v want gen=%d enqueuedAt=%s", cur2, firstGen, firstEnqueuedAt)
	}

	// Pause & cancel idempotency on queued ep2.
	p1, err := mgr.PauseDownloadWithOutcome(ep2.ID)
	if err != nil || p1.Action != "paused" || !p1.Changed {
		t.Fatalf("first pause: %+v err=%v", p1, err)
	}
	p2, err := mgr.PauseDownloadWithOutcome(ep2.ID)
	if err != nil || p2.Action != "already_paused" || p2.Changed || p2.Download.Generation != p1.Download.Generation {
		t.Fatalf("repeat pause must be idempotent: %+v err=%v", p2, err)
	}
	c1, err := mgr.CancelDownloadWithOutcome(ep2.ID)
	if err != nil || c1.Action != "cancelled" || !c1.Changed {
		t.Fatalf("first cancel: %+v err=%v", c1, err)
	}
	c2, err := mgr.CancelDownloadWithOutcome(ep2.ID)
	if err != nil || c2.Action != "already_cancelled" || c2.Changed || c2.Download.Generation != c1.Download.Generation {
		t.Fatalf("repeat cancel must be idempotent: %+v err=%v", c2, err)
	}
	p3, err := mgr.PauseDownloadWithOutcome(ep2.ID)
	if err != nil || p3.Action != "noop" || p3.Changed || p3.Download.State != model.DownloadCancelled {
		t.Fatalf("pause on cancelled must be noop: %+v err=%v", p3, err)
	}

	// 2. Start scheduler and enqueue ep1; repeat enqueue while actively downloading must NOT restart or cancel it.
	mgr.Start(context.Background())
	defer mgr.Close()

	r1, err := mgr.EnqueueDownloadWithOutcome(ep1.ID)
	if err != nil || r1.Action != "enqueued" || !r1.Changed {
		t.Fatalf("enqueue ep1: %+v err=%v", r1, err)
	}
	select {
	case <-startedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for ep1 download worker to start")
	}

	rWhileActive, err := mgr.EnqueueDownloadWithOutcome(ep1.ID)
	if err != nil || rWhileActive.Action != "already_downloading" || rWhileActive.Changed {
		t.Fatalf("repeat enqueue while downloading: %+v err=%v", rWhileActive, err)
	}

	close(releaseCh)
	select {
	case id := <-doneCh:
		if id != ep1.ID {
			t.Fatalf("unexpected completed episode %q", id)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for ep1 download to complete")
	}
	if reqCount.Load() != 1 {
		t.Fatalf("active download was restarted: HTTP requests = %d, want 1", reqCount.Load())
	}

	// 3. Repeat enqueue / pause / cancel after valid completion must preserve completed file.
	rComplete, err := mgr.EnqueueDownloadWithOutcome(ep1.ID)
	if err != nil || rComplete.Action != "already_complete" || rComplete.Changed {
		t.Fatalf("repeat enqueue after complete: %+v err=%v", rComplete, err)
	}
	pComplete, err := mgr.PauseDownloadWithOutcome(ep1.ID)
	if err != nil || pComplete.Action != "already_complete" || pComplete.Changed {
		t.Fatalf("pause after complete: %+v err=%v", pComplete, err)
	}
	cComplete, err := mgr.CancelDownloadWithOutcome(ep1.ID)
	if err != nil || cComplete.Action != "already_complete" || cComplete.Changed {
		t.Fatalf("cancel after complete: %+v err=%v", cComplete, err)
	}
	finalPath := DownloadPath(mgr.DownloadDir(), ep1.ID)
	if _, err := os.Stat(finalPath); err != nil {
		t.Fatalf("completed audio file must not be deleted by cancel: %v", err)
	}

	// 4. Delete completed file from disk -> enqueue detects missing/stale file and re-downloads.
	if err := os.Remove(finalPath); err != nil {
		t.Fatal(err)
	}
	rStale, err := mgr.EnqueueDownloadWithOutcome(ep1.ID)
	if err != nil || rStale.Action != "enqueued" || !rStale.Changed || rStale.Download.Bytes != 0 {
		t.Fatalf("enqueue after missing file must re-queue with reset bytes: %+v err=%v", rStale, err)
	}
	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for stale file re-download")
	}
	if _, err := os.Stat(finalPath); err != nil {
		t.Fatalf("expected re-downloaded audio file on disk: %v", err)
	}

	// 5. Transcription busy rejects download mutations with ErrSubtitleBusy.
	if err := coord.TryAcquire(ep2.ID, OpTranscription); err != nil {
		t.Fatal(err)
	}
	defer coord.Release(ep2.ID, OpTranscription)
	if _, err := mgr.EnqueueDownloadWithOutcome(ep2.ID); !errors.Is(err, ErrSubtitleBusy) {
		t.Fatalf("expected ErrSubtitleBusy on enqueue during transcription, got %v", err)
	}
	if _, err := mgr.PauseDownloadWithOutcome(ep2.ID); !errors.Is(err, ErrSubtitleBusy) {
		t.Fatalf("expected ErrSubtitleBusy on pause during transcription, got %v", err)
	}
	if _, err := mgr.CancelDownloadWithOutcome(ep2.ID); !errors.Is(err, ErrSubtitleBusy) {
		t.Fatalf("expected ErrSubtitleBusy on cancel during transcription, got %v", err)
	}
}

func TestDownloadCancelStagingCleanupFailureRetryAndNoResume(t *testing.T) {
	audio := append([]byte("ID3\x03\x00\x00\x00\x00\x00\x00"), make([]byte, 256)...)
	st, err := store.Open(filepath.Join(t.TempDir(), "cancel-retry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://dl.example/rss.xml", Title: "Show"},
		Episodes: []model.PodcastEpisode{
			{GUID: "g1", Title: "Ep 1", URL: "https://dl.example/ep1.mp3", Bytes: int64(len(audio))},
		},
	}, "https://dl.example/rss.xml")
	if err != nil {
		t.Fatal(err)
	}
	page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID, Limit: 5})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("query episodes: len=%d err=%v", len(page.Items), err)
	}
	ep := page.Items[0]

	var sawRangeHeader atomic.Bool
	dataDir := t.TempDir()
	mgr := NewManager(ManagerConfig{
		Store:   st,
		DataDir: dataDir,
		Client: NewClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.Header.Get("Range") != "" || req.Header.Get("If-Range") != "" {
				sawRangeHeader.Store(true)
			}
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "audio/mpeg")
			rec.Header().Set("Content-Length", fmt.Sprintf("%d", len(audio)))
			rec.WriteHeader(http.StatusOK)
			_, _ = rec.Write(audio)
			return rec.Result(), nil
		})),
	})

	dlDir := mgr.DownloadDir()
	partPath := stagingPath(dlDir, ep.ID)
	// Simulate an unremovable staging entry using a non-empty directory at partPath.
	if err := os.MkdirAll(partPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(partPath, "blocker"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Seed paused download with strong ETag/Last-Modified validators.
	if err := st.SavePodcastDownload(model.PodcastDownload{
		EpisodeID:  ep.ID,
		State:      model.DownloadPaused,
		URL:        ep.URL,
		Media:      ep.Media(),
		Bytes:      64,
		TotalBytes: int64(len(audio)),
		ETag:       `"strong-etag"`,
		Modified:   "Wed, 21 Oct 2015 07:28:00 GMT",
		Generation: 2,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. First cancel must stop/transition DB to cancelled, clear validators, AND return cleanup error.
	res1, err := mgr.CancelDownloadWithOutcome(ep.ID)
	if err == nil {
		t.Fatalf("expected error when staging path cannot be removed, got nil (res=%+v)", res1)
	}
	cur, found, gerr := st.GetPodcastDownload(ep.ID)
	if gerr != nil || !found {
		t.Fatalf("get download after failed cancel: found=%v err=%v", found, gerr)
	}
	if cur.State != model.DownloadCancelled || cur.Bytes != 0 || cur.ETag != "" || cur.Modified != "" {
		t.Fatalf("cancel must persist cancelled state and clear resume validators: %+v", cur)
	}

	// 2. Repeat cancel while blocker directory still exists must STILL fail (not falsely succeed as already_cancelled).
	if res2, err := mgr.CancelDownloadWithOutcome(ep.ID); err == nil {
		t.Fatalf("repeat cancel while staging still unremovable must return error, got nil (res=%+v)", res2)
	}

	// 3. Replace non-empty directory with a residual .part file -> retry cancel cleans it up!
	if err := os.RemoveAll(partPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partPath, []byte("residual-stale-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	res3, err := mgr.CancelDownloadWithOutcome(ep.ID)
	if err != nil {
		t.Fatalf("retry cancel after recovery failed: %v", err)
	}
	if res3.Action != model.DownloadCancelled || !res3.Changed {
		t.Fatalf("retry cancel removing residual file should report cancelled/changed: %+v", res3)
	}
	if _, statErr := os.Stat(partPath); !os.IsNotExist(statErr) {
		t.Fatalf("residual .part file should be removed, stat err=%v", statErr)
	}

	// 4. Subsequent cancel with nothing left on disk is cleanly idempotent.
	res4, err := mgr.CancelDownloadWithOutcome(ep.ID)
	if err != nil || res4.Action != "already_cancelled" || res4.Changed {
		t.Fatalf("idempotent cancel after cleanup unexpected: %+v err=%v", res4, err)
	}

	// 4b. Dangling symlink at .part must be removed (not skipped as missing by os.Stat).
	t.Run("dangling_symlink", func(t *testing.T) {
		danglingTarget := filepath.Join(t.TempDir(), "does-not-exist.part")
		if err := os.Symlink(danglingTarget, partPath); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlink creation unavailable on Windows: %v", err)
			}
			t.Fatalf("create dangling symlink: %v", err)
		}
		resLink, err := mgr.CancelDownloadWithOutcome(ep.ID)
		if err != nil || resLink.Action != model.DownloadCancelled || !resLink.Changed {
			t.Fatalf("cancel on dangling symlink .part failed: %+v err=%v", resLink, err)
		}
		if _, lerr := os.Lstat(partPath); !os.IsNotExist(lerr) {
			t.Fatalf("dangling symlink .part was left behind, Lstat err=%v", lerr)
		}
	})

	// 5. Even if a residual .part reappears before re-enqueue, cleared validators prevent Range resume.
	if err := os.WriteFile(partPath, []byte("corrupt-residual-prefix"), 0o600); err != nil {
		t.Fatal(err)
	}
	q, err := mgr.EnqueueDownload(ep.ID)
	if err != nil {
		t.Fatal(err)
	}
	claimed, ok, err := st.ClaimPodcastDownload(q)
	if err != nil || !ok {
		t.Fatalf("ClaimPodcastDownload: ok=%v err=%v", ok, err)
	}
	if err := mgr.downloadOne(context.Background(), claimed); err != nil {
		t.Fatalf("re-download after cancel failed: %v", err)
	}
	if sawRangeHeader.Load() {
		t.Fatal("re-download after cancel must not send Range/If-Range resume headers")
	}
	got, err := os.ReadFile(DownloadPath(dlDir, ep.ID))
	if err != nil || string(got) != string(audio) {
		t.Fatalf("final audio corrupted after cancel+re-download: len=%d err=%v", len(got), err)
	}
}

func TestManagerPublicOnlyAppleFallback(t *testing.T) {
	const rss = "https://[fc00::1]/rss"
	apple := DirectoryShowURL("123", "US")
	for _, primary := range []string{apple, rss} {
		t.Run(primary, func(t *testing.T) {
			st := testPodcastStore(t)
			feed, _, err := st.SubscribePublicFeed(model.PodcastFeed{URL: primary, Title: "Seed"}, apple, rss)
			if err != nil {
				t.Fatal(err)
			}
			tr := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
				t.Error("unexpected feed dial")
				return nil, errors.New("dial")
			}}
			tr.RegisterProtocol("https", roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Host != "itunes.apple.com" || req.URL.Path != "/lookup" || req.URL.Query().Get("id") != "123" {
					t.Errorf("unexpected request %s", req.URL)
				}
				body := `{"results":[{"kind":"podcast","collectionName":"Story","feedUrl":"` + rss + `"},{"kind":"podcast-episode","trackName":"Chapter","episodeUrl":"https://example.org/episode"}]}`
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			}))
			synced := make(chan struct{}, 1)
			mgr := NewManager(ManagerConfig{
				Store: st, Client: NewClient(tr), DataDir: t.TempDir(),
				RefreshHours: func() int { return 0 },
				OnChanged: func(reason string) {
					if reason == "feeds" {
						select {
						case synced <- struct{}{}:
						default:
						}
					}
				},
			})
			mgr.Start(t.Context())
			defer mgr.Close()
			waitSignal(t, synced, "public initial sync")
			updated, err := st.SubscribedFeed(t.Context(), feed.ID)
			if err != nil || !updated.PublicOnly || updated.InitialSyncPending || updated.Error != "" || updated.EpisodeCount != 1 || updated.URL != primary || updated.Title != "Story" {
				t.Fatal(updated, err)
			}
		})
	}
}

func TestManagerRefreshErrorPrivacy(t *testing.T) {
	const feedURL = "http://198.18.0.98/private?token=secret"
	for _, public := range []bool{true, false} {
		t.Run(fmt.Sprintf("public=%t", public), func(t *testing.T) {
			st := testPodcastStore(t)
			seed := model.PodcastFeed{URL: feedURL, Title: "Story"}
			var feed model.PodcastFeed
			var err error
			if public {
				feed, _, err = st.SubscribePublicFeed(seed)
			} else {
				feed, err = st.SubscribePodcast(model.PodcastPreview{Feed: seed}, feedURL)
			}
			if err != nil {
				t.Fatal(err)
			}
			tr := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
				if public {
					t.Error("public request reached dialer")
				}
				return nil, errors.New("test network failure")
			}}
			mgr := NewManager(ManagerConfig{Store: st, Client: NewClient(tr), DataDir: t.TempDir()})
			result, err := mgr.RefreshFeeds(t.Context(), feed.ID)
			if err != nil || len(result) != 1 || result[0].OK {
				t.Fatal(result, err)
			}
			updated, err := st.GetPodcastFeed(feed.ID)
			if err != nil || updated.Failures != 1 || updated.Error != result[0].Error {
				t.Fatal(updated, err)
			}
			if public {
				if !updated.InitialSyncPending || updated.Error != ErrPublicTarget.Error() {
					t.Fatal(updated)
				}
			} else if !strings.Contains(updated.Error, "test network failure") {
				t.Fatalf("GUI refresh error lost: %s", updated.Error)
			}
		})
	}
	if got := publicRefreshError(errors.New("dial 10.1.2.3:443 via private.example")); got != "podcast refresh failed" {
		t.Fatal(got)
	}
}

func TestManagerAutoCleanupWakesOnQueueRemove(t *testing.T) {
	st := testPodcastStore(t)
	dataDir := t.TempDir()

	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://example.org/cleanup-q.xml", Title: "Cleanup Show"},
		Episodes: []model.PodcastEpisode{
			{GUID: "ep-q1", Title: "Queued Played Ep", URL: "https://example.org/ep-q1.mp3", Bytes: 256, DurationMs: 60_000},
		},
	}, "https://example.org/cleanup-q.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SavePodcastShowSettings(feed.ID, model.PodcastShowSettings{AutoCleanup: true}); err != nil {
		t.Fatal(err)
	}
	page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID, Limit: 5})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("seed episode: %v", err)
	}
	ep := page.Items[0]

	// Put episode in queue and mark it played with a completed download file.
	if err := st.PodcastQueueAdd(ep.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePodcastProgress(ep.ID, ep.Media(), 60_000, 60_000, true); err != nil {
		t.Fatal(err)
	}
	dlDir := filepath.Join(dataDir, "podcasts")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	filePath := DownloadPath(dlDir, ep.ID)
	if err := os.WriteFile(filePath, []byte("completed-audio-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePodcastDownload(model.PodcastDownload{
		EpisodeID:  ep.ID,
		State:      model.DownloadComplete,
		URL:        ep.URL,
		Media:      ep.Media(),
		Bytes:      20,
		TotalBytes: 20,
		Path:       filePath,
		Generation: 1,
	}); err != nil {
		t.Fatal(err)
	}

	cleaned := make(chan struct{}, 2)
	mgr := NewManager(ManagerConfig{
		Store:        st,
		Client:       NewClient(nil),
		DataDir:      dataDir,
		RefreshHours: func() int { return 0 },
		OnProgress: func(ev DownloadProgressEvent) {
			if ev.EpisodeID == ep.ID && ev.State == model.DownloadRemoved {
				select {
				case cleaned <- struct{}{}:
				default:
				}
			}
		},
	})
	mgr.Start(context.Background())
	defer mgr.Close()

	// While queued, auto-cleanup must keep the file intact.
	mgr.Wake()
	time.Sleep(60 * time.Millisecond)
	if _, err := os.Stat(filePath); err != nil {
		t.Fatalf("queued episode download was unexpectedly deleted: %v", err)
	}

	// Removing from queue and waking manager must promptly auto-clean the played file.
	if err := st.PodcastQueueRemove(ep.ID); err != nil {
		t.Fatal(err)
	}
	mgr.Wake()
	waitSignal(t, cleaned, "auto-cleanup after queue removal")

	if _, err := os.Stat(filePath); !os.IsNotExist(err) {
		t.Fatalf("expected downloaded file removed after queue removal, stat err=%v", err)
	}
}

func TestManagerDownloadLoopBackoffRetriesOnDBError(t *testing.T) {
	st := testPodcastStore(t)
	dataDir := t.TempDir()

	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://example.org/backoff.xml", Title: "Backoff Show"},
		Episodes: []model.PodcastEpisode{
			{GUID: "ep-b1", Title: "Played Ep", URL: "https://example.org/ep-b1.mp3", Bytes: 128, DurationMs: 60_000},
		},
	}, "https://example.org/backoff.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SavePodcastShowSettings(feed.ID, model.PodcastShowSettings{AutoCleanup: true}); err != nil {
		t.Fatal(err)
	}
	page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID, Limit: 5})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("seed episode: %v", err)
	}
	ep := page.Items[0]
	if err := st.SavePodcastProgress(ep.ID, ep.Media(), 60_000, 60_000, true); err != nil {
		t.Fatal(err)
	}
	dlDir := filepath.Join(dataDir, "podcasts")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	filePath := DownloadPath(dlDir, ep.ID)
	if err := os.WriteFile(filePath, []byte("audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePodcastDownload(model.PodcastDownload{
		EpisodeID:  ep.ID,
		State:      model.DownloadComplete,
		URL:        ep.URL,
		Media:      ep.Media(),
		Bytes:      5,
		TotalBytes: 5,
		Path:       filePath,
		Generation: 1,
	}); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	var tsMu sync.Mutex
	var timestamps []time.Time
	cleaned := make(chan struct{}, 1)

	mgr := NewManager(ManagerConfig{
		Store:        st,
		Client:       NewClient(nil),
		DataDir:      dataDir,
		RefreshHours: func() int { return 0 },
		OnProgress: func(ev DownloadProgressEvent) {
			if ev.EpisodeID == ep.ID && ev.State == model.DownloadRemoved {
				select {
				case cleaned <- struct{}{}:
				default:
				}
			}
		},
	})
	mgr.scheduleErrBaseBackoff = 15 * time.Millisecond
	mgr.scheduleErrMaxBackoff = 40 * time.Millisecond
	mgr.scheduledDownloadsFn = func() ([]model.PodcastDownload, error) {
		n := calls.Add(1)
		tsMu.Lock()
		timestamps = append(timestamps, time.Now())
		tsMu.Unlock()
		if n <= 3 {
			return nil, errors.New("simulated transient sqlite error")
		}
		return st.ScheduledPodcastDownloads()
	}

	// Verify bounded exponential backoff formula directly.
	if got := mgr.scheduleErrBackoff(1); got != 15*time.Millisecond {
		t.Fatalf("backoff(1) = %v, want 15ms", got)
	}
	if got := mgr.scheduleErrBackoff(2); got != 30*time.Millisecond {
		t.Fatalf("backoff(2) = %v, want 30ms", got)
	}
	if got := mgr.scheduleErrBackoff(3); got != 40*time.Millisecond {
		t.Fatalf("backoff(3) = %v, want capped 40ms", got)
	}
	if got := mgr.scheduleErrBackoff(20); got != 40*time.Millisecond {
		t.Fatalf("backoff(20) = %v, want capped 40ms", got)
	}

	mgr.Start(context.Background())
	defer mgr.Close()

	// Without any external Wake(), downloadLoop must retry with backoff and succeed on attempt #4.
	waitSignal(t, cleaned, "backoff recovery after transient DB errors")

	if got := calls.Load(); got < 4 {
		t.Fatalf("scheduledDownloadsFn calls = %d, want >= 4", got)
	}
	tsMu.Lock()
	defer tsMu.Unlock()
	if len(timestamps) >= 4 {
		// Total elapsed across 3 backoff waits (15ms + 30ms + 40ms = 85ms) should not spin tightly.
		if elapsed := timestamps[3].Sub(timestamps[0]); elapsed < 60*time.Millisecond {
			t.Fatalf("backoff retries fired too quickly: elapsed=%v, want >= 60ms", elapsed)
		}
	}
}

func TestManagerAutoCleanupReconcilesDeletedFileAndPropagatesDBError(t *testing.T) {
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "radio.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	execSQL := func(query string) {
		t.Helper()
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}

	ep := seedTestEpisodes(t, st, "https://example.org/reconcile.xml", []model.PodcastEpisode{
		{GUID: "ep-r1", Title: "Played Ep", URL: "https://example.org/ep-r1.mp3", DurationMs: 60_000},
	})["ep-r1"]
	if _, err := st.SavePodcastShowSettings(ep.FeedID, model.PodcastShowSettings{AutoCleanup: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePodcastProgress(ep.ID, ep.Media(), 60_000, 60_000, true); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(ManagerConfig{Store: st, Client: NewClient(nil), DataDir: dataDir})
	if err := os.MkdirAll(mgr.DownloadDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	path := DownloadPath(mgr.DownloadDir(), ep.ID)
	if err := os.WriteFile(path, []byte("audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePodcastDownload(model.PodcastDownload{
		EpisodeID: ep.ID, State: model.DownloadComplete, URL: ep.URL, Media: ep.Media(),
		Bytes: 5, TotalBytes: 5, Path: path, Generation: 1,
	}); err != nil {
		t.Fatal(err)
	}

	// Fail the episode lookup after the download usage query has succeeded.
	execSQL("ALTER TABLE podcast_feeds RENAME TO unavailable_feeds")
	if _, _, _, _, err := mgr.removeDownloadIfMatching(ep.ID, 1, "auto_cleanup", nil); err == nil {
		t.Fatal("expected episode lookup error")
	}
	execSQL("ALTER TABLE unavailable_feeds RENAME TO podcast_feeds")

	// Fail the DB write after unlink and retry with the original generation.
	execSQL("CREATE TRIGGER fail_update BEFORE UPDATE ON podcast_downloads BEGIN SELECT RAISE(ABORT, 'write failed'); END")
	if _, freed, _, _, err := mgr.removeDownloadIfMatching(ep.ID, 1, "auto_cleanup", nil); err == nil || freed != 5 {
		t.Fatalf("expected failed write after freeing 5 bytes, got freed=%d err=%v", freed, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected deleted audio, got %v", err)
	}
	execSQL("DROP TRIGGER fail_update")
	for _, rule := range []string{"played", "all_downloads", "quota_evict", "auto_cleanup"} {
		removed, freed, _, _, err := mgr.removeDownloadIfMatching(ep.ID, 1, rule, nil)
		if err != nil || removed != (rule == "auto_cleanup") || freed != 0 {
			t.Fatalf("%s with missing file: removed=%v freed=%d err=%v", rule, removed, freed, err)
		}
	}
	dl, found, err := st.GetPodcastDownload(ep.ID)
	if err != nil || !found || dl.State != model.DownloadRemoved || dl.Path != "" {
		t.Fatalf("expected reconciled download, got %+v found=%v err=%v", dl, found, err)
	}
}

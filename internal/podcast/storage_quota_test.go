package podcast

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"radio-desktop/internal/model"
	"radio-desktop/internal/store"
)

func makeMP3Payload(size int) []byte {
	head := []byte("ID3\x03\x00\x00\x00\x00\x00\x00")
	if size <= len(head) {
		return head[:size]
	}
	return append(head, bytes.Repeat([]byte{0x55}, size-len(head))...)
}

func seedTestEpisodes(t *testing.T, st *store.Store, feedURL string, eps []model.PodcastEpisode) map[string]model.PodcastEpisode {
	t.Helper()
	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed:     model.PodcastFeed{URL: feedURL, Title: "Quota Show"},
		Episodes: eps,
	}, feedURL)
	if err != nil {
		t.Fatalf("SubscribePodcast: %v", err)
	}
	page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{
		View:   "all",
		FeedID: feed.ID,
		Limit:  len(eps) + 10,
	})
	if err != nil || len(page.Items) != len(eps) {
		t.Fatalf("QueryPodcastLibrary: %d, %v", len(page.Items), err)
	}
	out := make(map[string]model.PodcastEpisode, len(page.Items))
	for _, it := range page.Items {
		out[it.GUID] = it.PodcastEpisode
	}
	return out
}

func waitDownloadState(t *testing.T, st *store.Store, epID string, wantStates ...string) model.PodcastDownload {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		dl, ok, err := st.GetPodcastDownload(epID)
		if err == nil && ok {
			for _, w := range wantStates {
				if dl.State == w {
					return dl
				}
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	dl, _, _ := st.GetPodcastDownload(epID)
	t.Fatalf("episode %s state = %q (err=%q), want one of %v", epID, dl.State, dl.Error, wantStates)
	return dl
}

func TestQuotaRejectsChunkedUnknownLengthOverCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		flusher, _ := w.(http.Flusher)
		var total int
		if r.URL.Path == "/big.mp3" {
			total = 16 * 1024
		} else {
			total = 8 * 1024
		}
		payload := makeMP3Payload(total)
		// Force chunked transfer encoding (no Content-Length) by flushing in small chunks.
		for off := 0; off < len(payload); off += 2048 {
			end := min(off+2048, len(payload))
			_, _ = w.Write(payload[off:end])
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	st, err := store.Open(filepath.Join(dataDir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	eps := seedTestEpisodes(t, st, srv.URL+"/feed.xml", []model.PodcastEpisode{
		{GUID: "big", Title: "Chunked Big", URL: srv.URL + "/big.mp3", Bytes: 0},
		{GUID: "ok", Title: "Chunked Fits", URL: srv.URL + "/ok.mp3", Bytes: 0},
	})

	mgr := NewManager(ManagerConfig{
		Store:           st,
		Client:          NewClient(srv.Client().Transport),
		DataDir:         dataDir,
		MaxStorageBytes: func() int64 { return 10 * 1024 },
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)
	defer mgr.Close()

	if _, err := mgr.EnqueueDownload(eps["big"].ID); err != nil {
		t.Fatal(err)
	}
	failed := waitDownloadState(t, st, eps["big"].ID, model.DownloadFailed)
	if failed.Error != ErrStorageLimitExceeded.Error() {
		t.Fatalf("big error = %q, want %q", failed.Error, ErrStorageLimitExceeded.Error())
	}
	if sz := sumPathsBytes([]string{stagingPath(mgr.DownloadDir(), eps["big"].ID)}); sz != 0 {
		t.Fatalf("expected aborted chunked .part removed, got %d bytes", sz)
	}

	// Reservation from failed chunked download must have been released so an 8KB chunked download fits.
	if _, err := mgr.EnqueueDownload(eps["ok"].ID); err != nil {
		t.Fatal(err)
	}
	done := waitDownloadState(t, st, eps["ok"].ID, model.DownloadComplete)
	if done.Bytes != 8*1024 {
		t.Fatalf("ok bytes = %d, want 8192", done.Bytes)
	}
}

func TestQuotaConcurrentDownloadsShareBudget(t *testing.T) {
	payload := makeMP3Payload(6000)
	var arrived atomic.Int32
	bothArrived := make(chan struct{})
	releaseBody := make(chan struct{})
	var closeOnce sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Header().Set("Content-Length", "6000")
		w.WriteHeader(http.StatusOK)
		if r.URL.Path == "/a.mp3" || r.URL.Path == "/b.mp3" {
			if arrived.Add(1) == 2 {
				closeOnce.Do(func() { close(bothArrived) })
			}
			select {
			case <-bothArrived:
			case <-r.Context().Done():
				return
			}
			select {
			case <-releaseBody:
			case <-r.Context().Done():
				return
			}
		}
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	st, err := store.Open(filepath.Join(dataDir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	eps := seedTestEpisodes(t, st, srv.URL+"/feed.xml", []model.PodcastEpisode{
		{GUID: "a", Title: "A", URL: srv.URL + "/a.mp3", Bytes: 6000},
		{GUID: "b", Title: "B", URL: srv.URL + "/b.mp3", Bytes: 6000},
	})

	mgr := NewManager(ManagerConfig{
		Store:           st,
		Client:          NewClient(srv.Client().Transport),
		DataDir:         dataDir,
		MaxStorageBytes: func() int64 { return 10_000 },
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)
	defer mgr.Close()

	if _, err := mgr.EnqueueDownload(eps["a"].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.EnqueueDownload(eps["b"].ID); err != nil {
		t.Fatal(err)
	}

	select {
	case <-bothArrived:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for both concurrent downloads to reach HTTP server")
	}
	close(releaseBody)

	dlA := waitDownloadState(t, st, eps["a"].ID, model.DownloadComplete, model.DownloadFailed)
	dlB := waitDownloadState(t, st, eps["b"].ID, model.DownloadComplete, model.DownloadFailed)

	completed := 0
	quotaFailed := 0
	for _, dl := range []model.PodcastDownload{dlA, dlB} {
		if dl.State == model.DownloadComplete {
			completed++
		} else if dl.State == model.DownloadFailed && dl.Error == ErrStorageLimitExceeded.Error() {
			quotaFailed++
		}
	}
	if completed != 1 || quotaFailed != 1 {
		t.Fatalf("expected 1 complete and 1 quota failure, got A=(%s,%q) B=(%s,%q)", dlA.State, dlA.Error, dlB.State, dlB.Error)
	}

	summary, err := mgr.DownloadStorageSummary()
	if err != nil {
		t.Fatal(err)
	}
	if summary.AudioBytes > 10_000 {
		t.Fatalf("total audio bytes %d exceeded 10000 cap", summary.AudioBytes)
	}
}

func TestQuotaFullRedownloadAnd416DoesNotDoubleCountPart(t *testing.T) {
	payload := makeMP3Payload(6000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		if r.URL.Path == "/416.mp3" && r.Header.Get("Range") != "" {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		// Both /200.mp3 (ignoring Range with 200 OK) and /416.mp3 retry return full 6000 bytes.
		w.Header().Set("Content-Length", "6000")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	for _, tc := range []struct {
		name string
		path string
	}{
		{"full-200-ignores-range", "/200.mp3"},
		{"416-fallback-to-full-200", "/416.mp3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			st, err := store.Open(filepath.Join(dataDir, "radio.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()

			eps := seedTestEpisodes(t, st, srv.URL+"/feed.xml", []model.PodcastEpisode{
				{GUID: "ep", Title: "Redownload", URL: srv.URL + tc.path, Bytes: 6000},
			})
			ep := eps["ep"]

			mgr := NewManager(ManagerConfig{
				Store:           st,
				Client:          NewClient(srv.Client().Transport),
				DataDir:         dataDir,
				MaxStorageBytes: func() int64 { return 7000 },
			})
			dlDir := mgr.DownloadDir()
			if err := os.MkdirAll(filepath.Join(dlDir, ".staging"), 0o755); err != nil {
				t.Fatal(err)
			}
			// Existing 4000-byte .part; 4000 + 6000 = 10000 > 7000, but true final size is 6000 <= 7000.
			if err := os.WriteFile(stagingPath(dlDir, ep.ID), bytes.Repeat([]byte("P"), 4000), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := st.SavePodcastDownload(model.PodcastDownload{
				EpisodeID:  ep.ID,
				State:      model.DownloadPaused,
				URL:        ep.URL,
				Media:      ep.Media(),
				Bytes:      4000,
				TotalBytes: 6000,
				ETag:       `"v1"`,
				Path:       DownloadPath(dlDir, ep.ID),
				Generation: 1,
			}); err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			mgr.Start(ctx)
			defer mgr.Close()

			if _, err := mgr.EnqueueDownload(ep.ID); err != nil {
				t.Fatal(err)
			}
			done := waitDownloadState(t, st, ep.ID, model.DownloadComplete)
			if done.Bytes != 6000 {
				t.Fatalf("bytes = %d, want 6000", done.Bytes)
			}
		})
	}
}

func TestQuotaNoPreHTTPEvictionAndAllOrNothingPreservesPlayed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing.mp3" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Header().Set("Content-Length", "5000")
		_, _ = w.Write(makeMP3Payload(5000))
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	st, err := store.Open(filepath.Join(dataDir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	eps := seedTestEpisodes(t, st, srv.URL+"/feed.xml", []model.PodcastEpisode{
		{GUID: "unplayed", Title: "Unplayed", URL: srv.URL + "/u.mp3", Bytes: 6000},
		{GUID: "played", Title: "Played", URL: srv.URL + "/p.mp3", Bytes: 2000},
		{GUID: "missing", Title: "Untrusted RSS Huge", URL: srv.URL + "/missing.mp3", Bytes: 50_000},
		{GUID: "toobig", Title: "Still Too Big", URL: srv.URL + "/5k.mp3", Bytes: 5000},
	})
	if _, err := st.MarkPodcastEpisodesBatch([]string{eps["played"].ID}, true); err != nil {
		t.Fatal(err)
	}

	// Cap = 10,000. Disk has unplayed 6,000 + played 2,000 = 8,000.
	mgr := NewManager(ManagerConfig{
		Store:           st,
		Client:          NewClient(srv.Client().Transport),
		DataDir:         dataDir,
		MaxStorageBytes: func() int64 { return 10_000 },
	})
	dlDir := mgr.DownloadDir()
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	seedDone := func(ep model.PodcastEpisode, sz int, ts string) {
		p := DownloadPath(dlDir, ep.ID)
		if err := os.WriteFile(p, makeMP3Payload(sz), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := st.SavePodcastDownload(model.PodcastDownload{
			EpisodeID:  ep.ID,
			State:      model.DownloadComplete,
			URL:        ep.URL,
			Media:      ep.Media(),
			Bytes:      int64(sz),
			TotalBytes: int64(sz),
			Path:       p,
			EnqueuedAt: ts,
			Generation: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	seedDone(eps["unplayed"], 6000, "2026-01-01T00:00:00Z")
	seedDone(eps["played"], 2000, "2026-01-02T00:00:00Z")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)
	defer mgr.Close()

	// 1. Untrusted RSS ep.Bytes=50000 with HTTP 404 must fail with HTTP 404 and NOT evict played episode.
	if _, err := mgr.EnqueueDownload(eps["missing"].ID); err != nil {
		t.Fatal(err)
	}
	waitDownloadState(t, st, eps["missing"].ID, model.DownloadFailed)
	if _, err := os.Stat(DownloadPath(dlDir, eps["played"].ID)); err != nil {
		t.Fatalf("played file should remain after HTTP 404: %v", err)
	}

	// 2. Incoming 5000 bytes: even evicting played (2000) leaves 6000 + 5000 = 11000 > 10000.
	// Must reject directly with ErrStorageLimitExceeded and keep played file intact!
	if _, err := mgr.EnqueueDownload(eps["toobig"].ID); err != nil {
		t.Fatal(err)
	}
	failed := waitDownloadState(t, st, eps["toobig"].ID, model.DownloadFailed)
	if failed.Error != ErrStorageLimitExceeded.Error() {
		t.Fatalf("toobig error = %q, want %q", failed.Error, ErrStorageLimitExceeded.Error())
	}
	if _, err := os.Stat(DownloadPath(dlDir, eps["played"].ID)); err != nil {
		t.Fatalf("played file must NOT be deleted when eviction cannot make enough room: %v", err)
	}
}

func TestCleanupDownloadsLiveRevalidationAllDownloadsAndBatchNotify(t *testing.T) {
	dataDir := t.TempDir()
	st, err := store.Open(filepath.Join(dataDir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	eps := seedTestEpisodes(t, st, "https://example.test/feed.xml", []model.PodcastEpisode{
		{GUID: "p1", Title: "Played 1", URL: "https://example.test/1.mp3", Bytes: 1000},
		{GUID: "p2", Title: "Played 2", URL: "https://example.test/2.mp3", Bytes: 1000},
		{GUID: "p3", Title: "Played 3", URL: "https://example.test/3.mp3", Bytes: 1000},
		{GUID: "q1", Title: "Queued", URL: "https://example.test/q.mp3", Bytes: 1000},
		{GUID: "d1", Title: "Downloading", URL: "https://example.test/d.mp3", Bytes: 1000},
	})
	if _, err := st.MarkPodcastEpisodesBatch([]string{eps["p1"].ID, eps["p2"].ID, eps["p3"].ID}, true); err != nil {
		t.Fatal(err)
	}

	var changedCount atomic.Int32
	mgr := NewManager(ManagerConfig{
		Store:   st,
		Client:  NewClient(nil),
		DataDir: dataDir,
		OnChanged: func(reason string) {
			if reason == "downloads" {
				changedCount.Add(1)
			}
		},
	})
	dlDir := mgr.DownloadDir()
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"p1", "p2", "p3"} {
		ep := eps[key]
		p := DownloadPath(dlDir, ep.ID)
		if err := os.WriteFile(p, makeMP3Payload(1000), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := st.SavePodcastDownload(model.PodcastDownload{
			EpisodeID:  ep.ID,
			State:      model.DownloadComplete,
			URL:        ep.URL,
			Media:      ep.Media(),
			Bytes:      1000,
			TotalBytes: 1000,
			Path:       p,
			Generation: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Seed queued & downloading records.
	if err := st.SavePodcastDownload(model.PodcastDownload{
		EpisodeID:  eps["q1"].ID,
		State:      model.DownloadQueued,
		URL:        eps["q1"].URL,
		Media:      eps["q1"].Media(),
		Generation: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePodcastDownload(model.PodcastDownload{
		EpisodeID:  eps["d1"].ID,
		State:      model.DownloadDownloading,
		URL:        eps["d1"].URL,
		Media:      eps["d1"].Media(),
		Generation: 1,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Live revalidation: generation mismatch or unplayed transition prevents deletion.
	if _, err := st.MarkPodcastEpisodesBatch([]string{eps["p3"].ID}, false); err != nil {
		t.Fatal(err)
	}
	removed, _, _, _, err := mgr.removeDownloadIfMatching(eps["p3"].ID, 1, "played", nil)
	if err != nil || removed {
		t.Fatalf("expected unplayed ep not removed, got removed=%v err=%v", removed, err)
	}
	// Restore played and bump generation (simulating concurrent state transition) -> stale gen skipped.
	if _, err := st.MarkPodcastEpisodesBatch([]string{eps["p3"].ID}, true); err != nil {
		t.Fatal(err)
	}
	dl3, _, _ := st.GetPodcastDownload(eps["p3"].ID)
	dl3.Generation = 2
	if err := st.SavePodcastDownload(dl3); err != nil {
		t.Fatal(err)
	}
	removed, _, skipped, _, err := mgr.removeDownloadIfMatching(eps["p3"].ID, 1, "played", nil)
	if err != nil || removed || !skipped {
		t.Fatalf("expected stale generation skipped, got removed=%v skipped=%v err=%v", removed, skipped, err)
	}

	// 2. Batch cleanup of 3 played episodes must fire onChanged("downloads") exactly ONCE.
	changedCount.Store(0)
	res, err := mgr.CleanupDownloads("played")
	if err != nil {
		t.Fatalf("CleanupDownloads(played): %v", err)
	}
	if res.RemovedCount != 3 || res.FreedBytes != 3000 {
		t.Fatalf("res = %+v, want removed=3 freed=3000", res)
	}
	if got := changedCount.Load(); got != 1 {
		t.Fatalf("onChanged(downloads) called %d times, want 1", got)
	}

	// 3. all_downloads must NOT cancel/remove queued or downloading records.
	res, err = mgr.CleanupDownloads("all_downloads")
	if err != nil {
		t.Fatalf("CleanupDownloads(all_downloads): %v", err)
	}
	if res.RemovedCount != 0 || res.SkippedActive != 2 {
		t.Fatalf("all_downloads res = %+v, want removed=0 skipped=2", res)
	}
	if q, ok, _ := st.GetPodcastDownload(eps["q1"].ID); !ok || q.State != model.DownloadQueued {
		t.Fatalf("queued download mutated: %+v", q)
	}
	if d, ok, _ := st.GetPodcastDownload(eps["d1"].ID); !ok || d.State != model.DownloadDownloading {
		t.Fatalf("downloading record mutated: %+v", d)
	}
}

func TestCleanupDownloadsOldDownloadDirPartAndRemoveFailure(t *testing.T) {
	dataDir := t.TempDir()
	dirA := filepath.Join(t.TempDir(), "dirA")
	dirB := filepath.Join(t.TempDir(), "dirB")
	if err := os.MkdirAll(filepath.Join(dirA, ".staging"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dirB, ".staging"), 0o755); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(filepath.Join(dataDir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	eps := seedTestEpisodes(t, st, "https://example.test/feed.xml", []model.PodcastEpisode{
		{GUID: "oldpart", Title: "Old Dir Part", URL: "https://example.test/old.mp3", Bytes: 2048},
		{GUID: "locked", Title: "Locked Audio", URL: "https://example.test/locked.mp3", Bytes: 1500},
	})
	if _, err := st.MarkPodcastEpisodesBatch([]string{eps["locked"].ID}, true); err != nil {
		t.Fatal(err)
	}

	// Simulate partial file created in dirA, then user switched downloadDir to dirB.
	oldPartPath := stagingPath(dirA, eps["oldpart"].ID)
	if err := os.WriteFile(oldPartPath, bytes.Repeat([]byte("P"), 1234), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePodcastDownload(model.PodcastDownload{
		EpisodeID:  eps["oldpart"].ID,
		State:      model.DownloadPaused,
		URL:        eps["oldpart"].URL,
		Media:      eps["oldpart"].Media(),
		Bytes:      1234,
		TotalBytes: 2048,
		Path:       DownloadPath(dirA, eps["oldpart"].ID),
		Generation: 1,
	}); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ManagerConfig{
		Store:       st,
		Client:      NewClient(nil),
		DataDir:     dataDir,
		DownloadDir: func() string { return dirB },
	})

	summary, err := mgr.DownloadStorageSummary()
	if err != nil {
		t.Fatal(err)
	}
	if summary.AudioPartialBytes != 1234 || summary.PartialReclaimCount != 1 || summary.PartialReclaimBytes != 1234 {
		t.Fatalf("old-dir partial not accounted in summary: %+v", summary)
	}

	res, err := mgr.CleanupDownloads("stale_partials")
	if err != nil {
		t.Fatalf("CleanupDownloads(stale_partials): %v", err)
	}
	if res.RemovedCount != 1 || res.FreedBytes != 1234 {
		t.Fatalf("stale_partials res = %+v, want removed=1 freed=1234", res)
	}
	if _, err := os.Stat(oldPartPath); !os.IsNotExist(err) {
		t.Fatalf("expected old-dir .part removed, stat err = %v", err)
	}

	// Test os.Remove failure preserves retryable DB state and returns error (non-root Unix).
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		roDir := filepath.Join(t.TempDir(), "readonly")
		if err := os.MkdirAll(roDir, 0o755); err != nil {
			t.Fatal(err)
		}
		lockedPath := DownloadPath(roDir, eps["locked"].ID)
		if err := os.WriteFile(lockedPath, makeMP3Payload(1500), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := st.SavePodcastDownload(model.PodcastDownload{
			EpisodeID:  eps["locked"].ID,
			State:      model.DownloadComplete,
			URL:        eps["locked"].URL,
			Media:      eps["locked"].Media(),
			Bytes:      1500,
			TotalBytes: 1500,
			Path:       lockedPath,
			Generation: 1,
		}); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(roDir, 0o555); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(roDir, 0o755)

		res, err := mgr.CleanupDownloads("played")
		if err == nil {
			t.Fatal("expected os.Remove failure error from CleanupDownloads")
		}
		if res.RemovedCount != 0 || res.FreedBytes != 0 {
			t.Fatalf("failed remove must not report freed bytes: %+v", res)
		}
		dl, ok, _ := st.GetPodcastDownload(eps["locked"].ID)
		if !ok || dl.State != model.DownloadComplete {
			t.Fatalf("failed remove must preserve retryable state, got %+v", dl)
		}
		// Quota budget must also refuse to evict/proceed when os.Remove fails!
		if err := st.SavePodcastDownload(model.PodcastDownload{
			EpisodeID:  "incoming",
			State:      model.DownloadDownloading,
			Generation: 1,
		}); err != nil {
			t.Fatal(err)
		}
		mgrCapped := NewManager(ManagerConfig{
			Store:           st,
			Client:          NewClient(nil),
			DataDir:         dataDir,
			DownloadDir:     func() string { return dirB },
			MaxStorageBytes: func() int64 { return 2000 },
		})
		if _, _, _, berr := mgrCapped.ensureDownloadBudget(context.Background(), "incoming", 1, 1000, 1000); berr != ErrStorageLimitExceeded {
			t.Fatalf("expected ErrStorageLimitExceeded when eviction os.Remove fails, got %v", berr)
		}
	}
}

func TestQuotaCanceledWorkerAndMidFlightCapChanges(t *testing.T) {
	for _, tc := range []struct {
		name       string
		initialCap int64
		newCap     int64
		cancelReq  bool
		seedPlayed bool
	}{
		{name: "cancel-late-200-no-evict", initialCap: 7000, newCap: 7000, cancelReq: true, seedPlayed: true},
		{name: "lower-cap-before-write-no-false-idle-evict", initialCap: 12000, newCap: 5000, seedPlayed: true},
		{name: "enable-cap-before-write", initialCap: 0, newCap: 5000, seedPlayed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			st, err := store.Open(filepath.Join(dataDir, "radio.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()

			eps := seedTestEpisodes(t, st, "https://example.test/feed.xml", []model.PodcastEpisode{
				{GUID: "x", Title: "X", URL: "https://example.test/x.mp3", Bytes: 6000},
				{GUID: "y", Title: "Y", URL: "https://example.test/y.mp3", Bytes: 4000},
			})
			x, y := eps["x"], eps["y"]

			var capBytes atomic.Int64
			capBytes.Store(tc.initialCap)

			rx, tx := io.Pipe()
			defer rx.Close()
			defer tx.Close()
			reqArrived := make(chan struct{})
			respond := make(chan struct{})
			began := make(chan struct{}, 1)

			rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				close(reqArrived)
				<-respond
				return &http.Response{
					StatusCode:    http.StatusOK,
					ContentLength: 6000,
					Header:        http.Header{"Content-Type": []string{"audio/mpeg"}},
					Body:          rx,
				}, nil
			})

			mgr := NewManager(ManagerConfig{
				Store:           st,
				Client:          NewClient(rt),
				DataDir:         dataDir,
				MaxStorageBytes: capBytes.Load,
				OnProgress: func(ev DownloadProgressEvent) {
					if ev.State == model.DownloadDownloading {
						select {
						case began <- struct{}{}:
						default:
						}
					}
				},
			})
			dlDir := mgr.DownloadDir()
			if err := os.MkdirAll(dlDir, 0o755); err != nil {
				t.Fatal(err)
			}
			py := DownloadPath(dlDir, y.ID)
			if tc.seedPlayed {
				// Played 4000-byte file: fits in 5000 cap on its own, must NOT be evicted by
				// either a canceled worker or idle enforcement reacting to a doomed worker's stale reservation.
				if err := os.WriteFile(py, makeMP3Payload(4000), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := st.SavePodcastDownload(model.PodcastDownload{
					EpisodeID:  y.ID,
					State:      model.DownloadComplete,
					URL:        y.URL,
					Media:      y.Media(),
					Bytes:      4000,
					TotalBytes: 4000,
					Path:       py,
					Generation: 1,
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := st.MarkPodcastEpisodesBatch([]string{y.ID}, true); err != nil {
					t.Fatal(err)
				}
			}

			if _, err := mgr.EnqueueDownload(x.ID); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			mgr.Start(ctx)
			defer mgr.Close()

			<-reqArrived
			if tc.cancelReq {
				if _, err := mgr.CancelDownload(x.ID); err != nil {
					t.Fatal(err)
				}
			}
			close(respond)

			if !tc.cancelReq {
				select {
				case <-began:
				case <-time.After(2 * time.Second):
					t.Fatal("timed out waiting for download to open staging file")
				}
				capBytes.Store(tc.newCap)
				mgr.Wake()
				// Give idle tick a moment to run with the lowered cap before body bytes arrive.
				time.Sleep(40 * time.Millisecond)
				go func() {
					_, _ = tx.Write(makeMP3Payload(6000))
					_ = tx.Close()
				}()
			}

			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) && mgr.ActiveDownloadCount() > 0 {
				time.Sleep(10 * time.Millisecond)
			}
			_ = rx.Close()

			dlX, _, _ := st.GetPodcastDownload(x.ID)
			dlY, _, _ := st.GetPodcastDownload(y.ID)
			sum, err := mgr.DownloadStorageSummary()
			if err != nil {
				t.Fatal(err)
			}

			if tc.cancelReq {
				if dlX.State != model.DownloadCancelled {
					t.Fatalf("expected x cancelled, got %+v", dlX)
				}
				if dlY.State != model.DownloadComplete {
					t.Fatalf("canceled worker must NOT evict y, got %+v", dlY)
				}
				return
			}

			if dlX.State != model.DownloadFailed || dlX.Error != ErrStorageLimitExceeded.Error() {
				t.Fatalf("expected x quota-failed, got state=%q err=%q", dlX.State, dlX.Error)
			}
			if sum.AudioBytes > tc.newCap {
				t.Fatalf("audioBytes %d exceeded new cap %d", sum.AudioBytes, tc.newCap)
			}
			if tc.seedPlayed && dlY.State != model.DownloadComplete {
				t.Fatalf("played y (4000B <= 5000B cap) must NOT be falsely evicted by stale reservation, got %+v", dlY)
			}
		})
	}
}

func TestQuotaSwitchDirRemovesOldPartialAndPreservesPathOnEarlyFail(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fail.mp3" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Header().Set("Content-Length", "6000")
		_, _ = w.Write(makeMP3Payload(6000))
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	oldDir := filepath.Join(t.TempDir(), "old")
	newDir := filepath.Join(t.TempDir(), "new")
	if err := os.MkdirAll(filepath.Join(oldDir, ".staging"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(filepath.Join(dataDir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	eps := seedTestEpisodes(t, st, srv.URL+"/feed.xml", []model.PodcastEpisode{
		{GUID: "ok", Title: "Switch Succeed", URL: srv.URL + "/ok.mp3", Bytes: 6000},
		{GUID: "fail", Title: "Switch Early Fail", URL: srv.URL + "/fail.mp3", Bytes: 6000},
	})
	okEp, failEp := eps["ok"], eps["fail"]

	oldOkPart := stagingPath(oldDir, okEp.ID)
	oldFailPart := stagingPath(oldDir, failEp.ID)
	if err := os.WriteFile(oldOkPart, bytes.Repeat([]byte("P"), 4000), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldFailPart, bytes.Repeat([]byte("F"), 2500), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		ep model.PodcastEpisode
		sz int64
	}{
		{okEp, 4000},
		{failEp, 2500},
	} {
		if err := st.SavePodcastDownload(model.PodcastDownload{
			EpisodeID:  item.ep.ID,
			State:      model.DownloadPaused,
			URL:        item.ep.URL,
			Media:      item.ep.Media(),
			Bytes:      item.sz,
			TotalBytes: 6000,
			Path:       DownloadPath(oldDir, item.ep.ID),
			Generation: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}

	mgr := NewManager(ManagerConfig{
		Store:           st,
		Client:          NewClient(srv.Client().Transport),
		DataDir:         dataDir,
		DownloadDir:     func() string { return newDir },
		MaxStorageBytes: func() int64 { return 10_000 },
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)
	defer mgr.Close()

	// 1. Successful retry in newDir removes oldDir/.staging/<id>.part so it cannot be orphaned.
	if _, err := mgr.EnqueueDownload(okEp.ID); err != nil {
		t.Fatal(err)
	}
	waitDownloadState(t, st, okEp.ID, model.DownloadComplete)
	if _, err := os.Stat(oldOkPart); !os.IsNotExist(err) {
		t.Fatalf("expected old-dir partial deleted on dir switch, stat err = %v", err)
	}

	// 2. Early HTTP 404 failure in newDir preserves oldDir Path so oldFailPart stays tracked and reclaimable.
	if _, err := mgr.EnqueueDownload(failEp.ID); err != nil {
		t.Fatal(err)
	}
	waitDownloadState(t, st, failEp.ID, model.DownloadFailed)
	sum, err := mgr.DownloadStorageSummary()
	if err != nil {
		t.Fatal(err)
	}
	if sum.AudioCompletedBytes != 6000 || sum.AudioPartialBytes != 2500 || sum.PartialReclaimCount != 1 {
		t.Fatalf("expected oldFailPart still tracked after early fail, got %+v", sum)
	}
	res, err := mgr.CleanupDownloads("stale_partials")
	if err != nil {
		t.Fatal(err)
	}
	if res.RemovedCount != 1 || res.FreedBytes != 2500 {
		t.Fatalf("cleanup stale_partials = %+v, want removed=1 freed=2500", res)
	}
	if _, err := os.Stat(oldFailPart); !os.IsNotExist(err) {
		t.Fatalf("expected oldFailPart removed, stat err = %v", err)
	}
}

func TestStorageAccountingIgnoresMissingFilesAndZeroByteFailedRecords(t *testing.T) {
	dataDir := t.TempDir()
	st, err := store.Open(filepath.Join(dataDir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	eps := seedTestEpisodes(t, st, "https://example.test/feed.xml", []model.PodcastEpisode{
		{GUID: "real", Title: "Real Played", URL: "https://example.test/real.mp3", Bytes: 3000},
		{GUID: "missing", Title: "Missing File Played", URL: "https://example.test/missing.mp3", Bytes: 3000},
		{GUID: "failed0", Title: "Failed No Part", URL: "https://example.test/failed.mp3", Bytes: 3000},
		{GUID: "part", Title: "Paused With Part", URL: "https://example.test/part.mp3", Bytes: 3000},
	})
	if _, err := st.MarkPodcastEpisodesBatch([]string{eps["real"].ID, eps["missing"].ID}, true); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ManagerConfig{Store: st, Client: NewClient(nil), DataDir: dataDir})
	dlDir := mgr.DownloadDir()
	if err := os.MkdirAll(filepath.Join(dlDir, ".staging"), 0o755); err != nil {
		t.Fatal(err)
	}
	realPath := DownloadPath(dlDir, eps["real"].ID)
	if err := os.WriteFile(realPath, makeMP3Payload(3000), 0o644); err != nil {
		t.Fatal(err)
	}
	partPath := stagingPath(dlDir, eps["part"].ID)
	if err := os.WriteFile(partPath, bytes.Repeat([]byte("P"), 1500), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, dl := range []model.PodcastDownload{
		{EpisodeID: eps["real"].ID, State: model.DownloadComplete, URL: eps["real"].URL, Media: eps["real"].Media(), Bytes: 3000, Path: realPath, Generation: 1},
		{EpisodeID: eps["missing"].ID, State: model.DownloadComplete, URL: eps["missing"].URL, Media: eps["missing"].Media(), Bytes: 3000, Path: DownloadPath(dlDir, eps["missing"].ID), Generation: 1},
		{EpisodeID: eps["failed0"].ID, State: model.DownloadFailed, URL: eps["failed0"].URL, Media: eps["failed0"].Media(), Bytes: 0, Error: "radio:podcastHTTP: 404", Generation: 1},
		{EpisodeID: eps["part"].ID, State: model.DownloadPaused, URL: eps["part"].URL, Media: eps["part"].Media(), Bytes: 1500, Path: DownloadPath(dlDir, eps["part"].ID), Generation: 1},
	} {
		if err := st.SavePodcastDownload(dl); err != nil {
			t.Fatal(err)
		}
	}

	sum, err := mgr.DownloadStorageSummary()
	if err != nil {
		t.Fatal(err)
	}
	stats, err := mgr.DownloadStats()
	if err != nil {
		t.Fatal(err)
	}
	if sum.AudioCompletedCount != 1 || sum.AudioCompletedBytes != 3000 || sum.PlayedAudioCount != 1 || sum.PlayedAudioBytes != 3000 {
		t.Fatalf("summary completed/played mismatch: %+v", sum)
	}
	if sum.PartialReclaimCount != 1 || sum.PartialReclaimBytes != 1500 || sum.AudioBytes != 4500 {
		t.Fatalf("summary partial mismatch: %+v", sum)
	}
	if stats.Completed != sum.AudioCompletedCount || stats.Bytes != sum.AudioBytes {
		t.Fatalf("DownloadStats (%+v) disagrees with DownloadStorageSummary (%+v)", stats, sum)
	}

	// Cleanup played only removes real file, not missing-file record.
	res, err := mgr.CleanupDownloads("played")
	if err != nil {
		t.Fatal(err)
	}
	if res.RemovedCount != 1 || res.FreedBytes != 3000 {
		t.Fatalf("cleanup played = %+v, want removed=1 freed=3000", res)
	}

	// Cleanup stale_partials removes only ep with real .part, preserving zero-byte failed error record.
	res, err = mgr.CleanupDownloads("stale_partials")
	if err != nil {
		t.Fatal(err)
	}
	if res.RemovedCount != 1 || res.FreedBytes != 1500 {
		t.Fatalf("cleanup stale_partials = %+v, want removed=1 freed=1500", res)
	}
	failedRow, ok, _ := st.GetPodcastDownload(eps["failed0"].ID)
	if !ok || failedRow.State != model.DownloadFailed {
		t.Fatalf("zero-byte failed record must be preserved, got %+v", failedRow)
	}
}

func TestDirAliasPreservesReusableAudioResumingPartAndDeduplicatesStats(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test requires Unix")
	}
	fullPayload := makeMP3Payload(6000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/resume.mp3" && r.Header.Get("Range") == "bytes=2000-" {
			w.Header().Set("Content-Type", "audio/mpeg")
			w.Header().Set("Content-Range", "bytes 2000-5999/6000")
			w.Header().Set("Content-Length", "4000")
			w.Header().Set("ETag", `"v1"`)
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(fullPayload[2000:])
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	st, err := store.Open(filepath.Join(dataDir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	eps := seedTestEpisodes(t, st, srv.URL+"/feed.xml", []model.PodcastEpisode{
		{GUID: "reuse", Title: "Reuse Alias", URL: srv.URL + "/reuse.mp3", Bytes: 4000},
		{GUID: "resume", Title: "Resume Alias", URL: srv.URL + "/resume.mp3", Bytes: 6000},
	})
	reuseEp, resumeEp := eps["reuse"], eps["resume"]

	mgr := NewManager(ManagerConfig{
		Store:           st,
		Client:          NewClient(srv.Client().Transport),
		DataDir:         dataDir,
		MaxStorageBytes: func() int64 { return 12_000 },
	})
	dd := mgr.DownloadDir()
	if err := os.MkdirAll(filepath.Join(dd, ".staging"), 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dataDir, "alias-podcasts")
	if err := os.Symlink(dd, alias); err != nil {
		t.Fatal(err)
	}

	// 1. Reusable complete audio whose DB Path uses symlink alias.
	realReusePath := DownloadPath(dd, reuseEp.ID)
	if err := os.WriteFile(realReusePath, makeMP3Payload(4000), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePodcastDownload(model.PodcastDownload{
		EpisodeID:  reuseEp.ID,
		State:      model.DownloadDownloading,
		URL:        reuseEp.URL,
		Media:      reuseEp.Media(),
		Bytes:      4000,
		TotalBytes: 4000,
		Path:       DownloadPath(alias, reuseEp.ID),
		Generation: 1,
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Paused partial whose DB Path uses symlink alias: must NOT double-count in summary
	// and must resume without deleting the aliased .part file.
	realPartPath := stagingPath(dd, resumeEp.ID)
	if err := os.WriteFile(realPartPath, fullPayload[:2000], 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePodcastDownload(model.PodcastDownload{
		EpisodeID:  resumeEp.ID,
		State:      model.DownloadPaused,
		URL:        resumeEp.URL,
		Media:      resumeEp.Media(),
		Bytes:      2000,
		TotalBytes: 6000,
		ETag:       `"v1"`,
		Path:       DownloadPath(alias, resumeEp.ID),
		Generation: 1,
	}); err != nil {
		t.Fatal(err)
	}

	// Summary before starting must deduplicate aliased paths (4000 + 2000 = 6000, NOT 12000).
	preSum, err := mgr.DownloadStorageSummary()
	if err != nil {
		t.Fatal(err)
	}
	if preSum.AudioBytes != 6000 || preSum.PartialReclaimBytes != 2000 {
		t.Fatalf("aliased paths double-counted: %+v", preSum)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)
	defer mgr.Close()

	// reuseEp should complete by reusing realReusePath without deleting it.
	waitDownloadState(t, st, reuseEp.ID, model.DownloadComplete)
	if _, err := os.Stat(realReusePath); err != nil {
		t.Fatalf("reused file deleted via alias path: %v", err)
	}

	// resumeEp should resume from 2000 via HTTP 206 and complete cleanly.
	if _, err := mgr.EnqueueDownload(resumeEp.ID); err != nil {
		t.Fatal(err)
	}
	doneResume := waitDownloadState(t, st, resumeEp.ID, model.DownloadComplete)
	if doneResume.Bytes != 6000 {
		t.Fatalf("resumed bytes = %d, want 6000", doneResume.Bytes)
	}
	postSum, err := mgr.DownloadStorageSummary()
	if err != nil {
		t.Fatal(err)
	}
	if postSum.AudioBytes != 10_000 || postSum.AudioCompletedCount != 2 {
		t.Fatalf("post summary = %+v, want audioBytes=10000 completed=2", postSum)
	}
}

func TestStaleLeftoverAudioAndZeroBytePartConsistency(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()

	dataDir := t.TempDir()
	st, err := store.Open(filepath.Join(dataDir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	eps := seedTestEpisodes(t, st, srv.URL+"/feed.xml", []model.PodcastEpisode{
		{GUID: "stale", Title: "Stale Leftover", URL: srv.URL + "/new.mp3", Bytes: 6000},
		{GUID: "zero", Title: "Zero Byte Part", URL: srv.URL + "/zero.mp3", Bytes: 6000},
	})
	staleEp, zeroEp := eps["stale"], eps["zero"]

	mgr := NewManager(ManagerConfig{
		Store:           st,
		Client:          NewClient(srv.Client().Transport),
		DataDir:         dataDir,
		MaxStorageBytes: func() int64 { return 7000 },
	})
	dd := mgr.DownloadDir()
	if err := os.MkdirAll(filepath.Join(dd, ".staging"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Complete file from an older URL; re-enqueuing hits HTTP 404 leaving staleEp.audio (4000B) on disk.
	staleAudio := DownloadPath(dd, staleEp.ID)
	if err := os.WriteFile(staleAudio, makeMP3Payload(4000), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePodcastDownload(model.PodcastDownload{
		EpisodeID:  staleEp.ID,
		State:      model.DownloadComplete,
		URL:        "https://example.test/old.mp3",
		Media:      staleEp.Media(),
		Bytes:      4000,
		Path:       staleAudio,
		Generation: 1,
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Failed download with an actual 0-byte .part file on disk.
	zeroPart := stagingPath(dd, zeroEp.ID)
	if err := os.WriteFile(zeroPart, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePodcastDownload(model.PodcastDownload{
		EpisodeID:  zeroEp.ID,
		State:      model.DownloadFailed,
		URL:        zeroEp.URL,
		Media:      zeroEp.Media(),
		Bytes:      0,
		Path:       DownloadPath(dd, zeroEp.ID),
		Error:      "radio:podcastHTTP: 404",
		Generation: 1,
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := mgr.EnqueueDownload(staleEp.ID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)
	defer mgr.Close()

	waitDownloadState(t, st, staleEp.ID, model.DownloadFailed)

	// Both summary and DownloadStats must report the leftover 4000B audio, and only 1 reclaimable item (not zeroEp).
	sum, err := mgr.DownloadStorageSummary()
	if err != nil {
		t.Fatal(err)
	}
	stats, err := mgr.DownloadStats()
	if err != nil {
		t.Fatal(err)
	}
	if sum.AudioBytes != 4000 || sum.AudioPartialBytes != 4000 || sum.PartialReclaimCount != 1 || sum.PartialReclaimBytes != 4000 {
		t.Fatalf("summary mismatch for stale leftover + zero-byte part: %+v", sum)
	}
	if stats.Bytes != 4000 || stats.Completed != 0 {
		t.Fatalf("DownloadStats mismatch: %+v", stats)
	}

	// Cleanup stale_partials must remove ONLY staleEp's 4000B file, preserving zeroEp's failed record.
	res, err := mgr.CleanupDownloads("stale_partials")
	if err != nil {
		t.Fatal(err)
	}
	if res.RemovedCount != 1 || res.FreedBytes != 4000 {
		t.Fatalf("cleanup stale_partials = %+v, want removed=1 freed=4000", res)
	}
	if _, err := os.Stat(staleAudio); !os.IsNotExist(err) {
		t.Fatalf("expected stale leftover audio deleted, stat err=%v", err)
	}
	zeroDL, ok, _ := st.GetPodcastDownload(zeroEp.ID)
	if !ok || zeroDL.State != model.DownloadFailed {
		t.Fatalf("zero-byte .part failed record must not be removed in batch cleanup, got %+v", zeroDL)
	}
}

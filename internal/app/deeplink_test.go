package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"radio-desktop/internal/directory"
	"radio-desktop/internal/model"
	"radio-desktop/internal/store"
)

func TestParseDeepLinkTable(t *testing.T) {
	const validUUID = "11111111-1111-1111-1111-111111111111"

	cases := []struct {
		name     string
		raw      string
		wantKind string
		wantTMs  *int64
		wantErr  bool
	}{
		{
			name:     "catalog station",
			raw:      "radiodesktop://station/" + validUUID + "?v=1&unknown=ignored",
			wantKind: "station",
		},
		{
			name:    "reject custom uuid in station path",
			raw:     "radiodesktop://station/custom-abcdef1234",
			wantErr: true,
		},
		{
			name:     "custom station with external url",
			raw:      "radiodesktop://station/custom?name=My%20Jazz%0aFM&url=https://stream.example.com/jazz.mp3",
			wantKind: "custom_station",
		},
		{
			name:    "block loopback custom station",
			raw:     "radiodesktop://station/custom?name=Local&url=http://127.0.0.1:8080/stream",
			wantErr: true,
		},
		{
			name:    "block RFC1918 private host",
			raw:     "radiodesktop://podcast/show?feed=http://192.168.1.5/feed.xml",
			wantErr: true,
		},
		{
			name:    "block link-local host",
			raw:     "radiodesktop://podcast/show?feed=http://169.254.169.254/latest/meta-data",
			wantErr: true,
		},
		{
			name:    "block file scheme",
			raw:     "radiodesktop://podcast/show?feed=file:///etc/passwd",
			wantErr: true,
		},
		{
			name:     "podcast show with fallback",
			raw:      "radiodesktop://podcast/show?feed=https://feeds.example.com/rss.xml&fallback=https://podcasts.apple.com/us/podcast/id123",
			wantKind: "podcast_show",
		},
		{
			name:     "podcast episode integer timestamp",
			raw:      "radiodesktop://podcast/episode?feed=https://feeds.example.com/rss.xml&guid=ep-42&t=754",
			wantKind: "podcast_episode",
			wantTMs:  int64Ptr(754_000),
		},
		{
			name:     "podcast episode duration timestamp",
			raw:      "radiodesktop://podcast/episode?feed=https://feeds.example.com/rss.xml&guid=ep-42&t=12m34s",
			wantKind: "podcast_episode",
			wantTMs:  int64Ptr(754_000),
		},
		{
			name:     "podcast episode colon timestamp",
			raw:      "radiodesktop://podcast/episode?feed=https://feeds.example.com/rss.xml&enclosure=https://cdn.example.com/ep42.mp3&t=00:12:34",
			wantKind: "podcast_episode",
			wantTMs:  int64Ptr(754_000),
		},
		{
			name:    "reject negative timestamp",
			raw:     "radiodesktop://podcast/episode?feed=https://feeds.example.com/rss.xml&guid=ep-42&t=-5",
			wantErr: true,
		},
		{
			name:    "reject unknown host",
			raw:     "radiodesktop://unknown/path",
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseDeepLink(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %+v", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", tc.raw, err)
			}
			if got.Kind != tc.wantKind {
				t.Fatalf("kind = %q, want %q", got.Kind, tc.wantKind)
			}
			if tc.wantTMs != nil {
				if got.StartAtMs == nil || *got.StartAtMs != *tc.wantTMs {
					t.Fatalf("startAtMs = %v, want %d", got.StartAtMs, *tc.wantTMs)
				}
			}
			if got.Kind == "custom_station" && got.CustomName != "My JazzFM" {
				t.Fatalf("control chars not stripped from CustomName: %q", got.CustomName)
			}
		})
	}
}

func FuzzParseDeepLink(f *testing.F) {
	f.Add("radiodesktop://station/11111111-1111-1111-1111-111111111111")
	f.Add("radiodesktop://station/custom?name=Test&url=https://example.com/a.mp3")
	f.Add("radiodesktop://podcast/show?feed=https://example.com/feed.xml")
	f.Add("radiodesktop://podcast/episode?feed=https://example.com/feed.xml&guid=1&t=12m34s")
	f.Add("radiodesktop://podcast/episode?feed=http://127.0.0.1/feed.xml&guid=1")
	f.Fuzz(func(t *testing.T, raw string) {
		_, _ = ParseDeepLink(raw)
	})
}

func TestDeepLinkQueueAndResolution(t *testing.T) {
	const remoteUUID = "22222222-2222-2222-2222-222222222222"
	const localUUID = "11111111-1111-1111-1111-111111111111"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/json/stations/byuuid" && r.URL.Query().Get("uuids") == remoteUUID {
			_ = json.NewEncoder(w).Encode([]model.Station{
				{
					StationUUID: remoteUUID,
					Name:        "Remote Radio",
					URL:         "https://remote.example.com/live.mp3",
					Country:     "JP",
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.PublishCatalog([]model.Station{
		{StationUUID: localUUID, Name: "Local Jazz", URL: "https://local.example.com/jazz.mp3"},
	}); err != nil {
		t.Fatal(err)
	}

	dir := directory.New(directory.Options{APIURL: srv.URL})
	svc := New(st, dir)
	defer Close(svc)

	// Pull queue deduplicates, bounds at 4, and clears on TakeDeepLinks.
	link1 := "radiodesktop://station/" + localUUID
	if !EnqueueDeepLink(svc, link1) {
		t.Fatal("expected valid link1 to enqueue")
	}
	if !EnqueueDeepLink(svc, link1) {
		t.Fatal("expected duplicate link1 to succeed without duplicating")
	}
	if EnqueueDeepLink(svc, "radiodesktop://station/bad-id") {
		t.Fatal("expected invalid link to be rejected")
	}
	gotQueue := svc.TakeDeepLinks()
	if len(gotQueue) != 1 || gotQueue[0] != link1 {
		t.Fatalf("TakeDeepLinks = %v, want [%s]", gotQueue, link1)
	}
	if again := svc.TakeDeepLinks(); len(again) != 0 {
		t.Fatalf("second TakeDeepLinks should be empty, got %v", again)
	}

	// Resolve local station directly.
	resLocal, err := svc.ResolveDeepLink(context.Background(), link1)
	if err != nil || resLocal.Kind != "station" || resLocal.NeedsConfirmation || resLocal.Station == nil || resLocal.Station.StationUUID != localUUID {
		t.Fatalf("unexpected local resolution: %+v, err=%v", resLocal, err)
	}

	// Resolve missing catalog station via Radio Browser by-UUID fallback and upsert locally.
	resRemote, err := svc.ResolveDeepLink(context.Background(), "radiodesktop://station/"+remoteUUID)
	if err != nil || resRemote.Kind != "station" || resRemote.Station == nil || resRemote.Station.Name != "Remote Radio" {
		t.Fatalf("unexpected remote resolution: %+v, err=%v", resRemote, err)
	}
	if persisted, ok, err := st.GetStation(remoteUUID); err != nil || !ok || persisted.Custom {
		t.Fatalf("expected non-custom catalog row persisted, got ok=%v custom=%v err=%v", ok, persisted.Custom, err)
	}

	// Custom station matching existing stream URL reuses existing station without duplicate.
	resReuse, err := svc.ResolveDeepLink(context.Background(), "radiodesktop://station/custom?name=Dup&url=https://local.example.com/jazz.mp3")
	if err != nil || resReuse.Kind != "station" || resReuse.ExistingStationUUID != localUUID {
		t.Fatalf("expected existing station reuse, got %+v err=%v", resReuse, err)
	}

	// Unknown custom station requires confirmation with display host.
	resCustom, err := svc.ResolveDeepLink(context.Background(), "radiodesktop://station/custom?name=Indie&url=https://indie.example.org/stream")
	if err != nil || resCustom.Kind != "custom_station_confirm" || !resCustom.NeedsConfirmation || resCustom.Host != "indie.example.org" {
		t.Fatalf("unexpected custom confirmation target: %+v err=%v", resCustom, err)
	}

	// Unknown podcast show requires confirmation with display host before any fetch.
	resShow, err := svc.ResolveDeepLink(context.Background(), "radiodesktop://podcast/show?feed=https://pod.example.org/rss.xml")
	if err != nil || resShow.Kind != "podcast_show_confirm" || !resShow.NeedsConfirmation || resShow.Host != "pod.example.org" {
		t.Fatalf("unexpected show confirmation target: %+v err=%v", resShow, err)
	}
}

func TestPodcastPlayEpisodeAtAndTransientStartAtMs(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	ConfigurePodcasts(svc, dir)
	defer Close(svc)

	// Ephemeral play honors explicit StartAtMs and clamps to duration.
	start := int64(42_000)
	info, err := svc.PodcastPlayTransient(model.PodcastTransientEpisode{
		Title:      "Guest Ep",
		FeedTitle:  "Guest Show",
		URL:        "https://cdn.example.com/ep.mp3",
		DurationMs: 100_000,
		StartAtMs:  &start,
	})
	if err != nil {
		t.Fatal(err)
	}
	if info.StartMs != 42_000 {
		t.Fatalf("transient StartMs = %d, want 42000", info.StartMs)
	}

	// Subscribed episode: PodcastPlayEpisodeAt overrides saved progress, clears completed, and reports previousPositionMs.
	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://feeds.example.com/show.xml", Title: "My Show"},
		Episodes: []model.PodcastEpisode{
			{GUID: "ep-1", Title: "Ep 1", URL: "https://cdn.example.com/ep1.mp3", DurationMs: 300_000},
		},
	}, "https://feeds.example.com/show.xml")
	if err != nil {
		t.Fatal(err)
	}
	epID, ok, err := st.FindPodcastEpisodeID(feed.ID, "ep-1", "")
	if err != nil || !ok {
		t.Fatalf("FindPodcastEpisodeID failed: ok=%v err=%v", ok, err)
	}
	epDetail, err := st.GetPodcastEpisode(epID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SavePodcastProgress(epID, epDetail.Media(), 120_000, 300_000, true); err != nil {
		t.Fatal(err)
	}

	// Transient redirect preserves StartAtMs!
	atMs := int64(30_000)
	subInfo, err := svc.PodcastPlayTransient(model.PodcastTransientEpisode{
		FeedURL:   "https://feeds.example.com/show.xml",
		GUID:      "ep-1",
		URL:       "https://cdn.example.com/ep1.mp3",
		StartAtMs: &atMs,
	})
	if err != nil {
		t.Fatal(err)
	}
	if subInfo.Ephemeral || subInfo.StartMs != 30_000 || subInfo.Episode.Completed {
		t.Fatalf("unexpected subscribed StartAtMs redirect: ephemeral=%v start=%d completed=%v", subInfo.Ephemeral, subInfo.StartMs, subInfo.Episode.Completed)
	}
	if subInfo.PreviousPositionMs == nil || *subInfo.PreviousPositionMs != 120_000 {
		t.Fatalf("expected previousPositionMs=120000, got %v", subInfo.PreviousPositionMs)
	}
}

func int64Ptr(v int64) *int64 { return &v }

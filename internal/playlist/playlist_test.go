package playlist

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"

	"radio-desktop/internal/model"
)

func TestParseM3UExtendedSample(t *testing.T) {
	sample := "\xef\xbb\xbf#EXTM3U url-tvg=\"https://cooltv.top/epg.xml.gz\"\r\n" +
		"#EXTINF:-1 tvg-id=\"\" tvg-name=\"\" tvg-logo=\"\" group-title=\"国家台\" radio=\"true\",test\r\n" +
		"http://jcslive2.radio.cn/118/jcs/92354/index.m3u8\r\n" +
		"#EXTINF:-1 tvg-id=\"cnr-music\" tvg-name=\"\" tvg-logo=\"https://cooltv.top/logo/cnrmusic.webp\" group-title=\"国家台\" radio=\"true\",音乐之声\r\n" +
		"https://satellitepull.cnr.cn/live/wxyyzs/playlist.m3u8\r\n\r\n" +
		"#EXTINF:-1 tvg-id=\"\" tvg-name=\"\" tvg-logo=\"https://cooltv.top/logo/voc.webp\" group-title=\"News, Talk\",中国之声\r\n" +
		"https://satellitepull.cnr.cn/live/wxzgzs/playlist.m3u8\r\n"

	base, _ := url.Parse("https://example.org/radio.txt")
	stations, err := ParseM3U([]byte(sample), base)
	if err != nil {
		t.Fatalf("ParseM3U unexpected error: %v", err)
	}
	if len(stations) != 3 {
		t.Fatalf("got %d stations, want 3", len(stations))
	}
	if stations[0].Name != "test" || stations[0].SourceGroup != "国家台" || stations[0].SourceOrder != 1 || stations[0].HLS != 1 {
		t.Fatalf("station[0] = %+v", stations[0])
	}
	if stations[1].Name != "音乐之声" || stations[1].SourceTvgID != "cnr-music" || stations[1].Favicon != "https://cooltv.top/logo/cnrmusic.webp" || stations[1].SourceOrder != 2 {
		t.Fatalf("station[1] = %+v", stations[1])
	}
	if stations[2].Name != "中国之声" || stations[2].SourceGroup != "News, Talk" || stations[2].SourceOrder != 3 {
		t.Fatalf("station[2] = %+v (comma inside quoted group-title)", stations[2])
	}
}

func TestParseM3URejectsSingleStationHLS(t *testing.T) {
	hlsMedia := "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:10\n#EXTINF:10.0,\nseg0.ts\n"
	if _, err := ParseM3U([]byte(hlsMedia), nil); !errors.Is(err, ErrHLSPlaylist) {
		t.Fatalf("media HLS err = %v, want ErrHLSPlaylist", err)
	}
	hlsMaster := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=128000\naudio.m3u8\n"
	if _, err := ParseM3U([]byte(hlsMaster), nil); !errors.Is(err, ErrHLSPlaylist) {
		t.Fatalf("master HLS err = %v, want ErrHLSPlaylist", err)
	}
}

func TestParseM3URejectsInvalidAndEmpty(t *testing.T) {
	if _, err := ParseM3U([]byte("not a playlist"), nil); !errors.Is(err, ErrNotM3U) {
		t.Fatalf("plain text err = %v, want ErrNotM3U", err)
	}
	if _, err := ParseM3U([]byte("#EXTM3U\n#EXTINF:-1,No URL\nftp://example.org/a.mp3\n"), nil); !errors.Is(err, ErrEmptyPlaylist) {
		t.Fatalf("non-http only err = %v, want ErrEmptyPlaylist", err)
	}
	base, _ := url.Parse("https://example.org/list.m3u")
	if _, err := ParseM3U([]byte("#EXTM3U\nService temporarily unavailable\n"), base); !errors.Is(err, ErrEmptyPlaylist) {
		t.Fatalf("error text after header err = %v, want ErrEmptyPlaylist", err)
	}
	if _, err := ParseM3U([]byte("#EXTM3U\n<html><body>502 Bad Gateway</body></html>\n"), base); !errors.Is(err, ErrEmptyPlaylist) {
		t.Fatalf("html error body err = %v, want ErrEmptyPlaylist", err)
	}
	if _, err := ParseM3U([]byte("#EXTM3U\nUnavailable\n"), base); !errors.Is(err, ErrEmptyPlaylist) {
		t.Fatalf("bare word error body err = %v, want ErrEmptyPlaylist", err)
	}
	// Legitimate relative stream URIs still resolve against the playlist URL.
	rel, err := ParseM3U([]byte("#EXTM3U\n#EXTINF:-1,Local Stream\nstreams/radio1.m3u8\n/live/radio2.mp3\n"), base)
	if err != nil || len(rel) != 2 {
		t.Fatalf("relative URIs = (%+v, %v), want 2 stations", rel, err)
	}
	if rel[0].URL != "https://example.org/streams/radio1.m3u8" || rel[1].URL != "https://example.org/live/radio2.mp3" {
		t.Fatalf("resolved relative URLs = (%q, %q)", rel[0].URL, rel[1].URL)
	}
}

func TestParseM3UDedupesIdenticalEntriesOnly(t *testing.T) {
	raw := "#EXTM3U\n" +
		"#EXTINF:-1 tvg-id=\"A\" group-title=\"G1\",Radio\nhttps://example.org/live1\n" +
		"#EXTINF:-1 tvg-id=\"A\" group-title=\"G1\",Radio\nhttps://example.org/live1\n" +
		"#EXTINF:-1 tvg-id=\"\" group-title=\"G1\",Radio\nhttps://example.org/live2\n"
	stations, err := ParseM3U([]byte(raw), nil)
	if err != nil {
		t.Fatalf("ParseM3U: %v", err)
	}
	if len(stations) != 2 {
		t.Fatalf("got %d stations, want 2 (exact duplicate collapsed, distinct line kept)", len(stations))
	}
	if stations[0].URL != "https://example.org/live1" || stations[0].SourceOrder != 1 {
		t.Fatalf("station[0] = %+v", stations[0])
	}
	if stations[1].URL != "https://example.org/live2" || stations[1].SourceOrder != 2 {
		t.Fatalf("station[1] = %+v", stations[1])
	}
}

func TestMatchSourceStationsRetainsLastTvgIDAcrossBlankRefresh(t *testing.T) {
	initial := []model.Station{
		{StationUUID: "sub-a", Name: "Radio", URL: "https://example.org/live", SourceTvgID: "A"},
	}
	// Refresh 1 omits tvg-id on the same stream URL.
	mid, err := MatchSourceStations("src-1", initial, []model.Station{
		{Name: "Radio", URL: "https://example.org/live", SourceTvgID: ""},
	}, nil)
	if err != nil {
		t.Fatalf("mid match: %v", err)
	}
	if mid.Upserts[0].StationUUID != "sub-a" || mid.Upserts[0].SourceTvgID != "A" {
		t.Fatalf("expected sub-a to retain SourceTvgID=A, got %+v", mid.Upserts[0])
	}

	// Refresh 2 assigns conflicting tvg-id B to the same URL: must not inherit sub-a.
	final, err := MatchSourceStations("src-1", mid.Upserts, []model.Station{
		{Name: "Radio", URL: "https://example.org/live", SourceTvgID: "B"},
	}, func() (string, error) { return "sub-b", nil })
	if err != nil {
		t.Fatalf("final match: %v", err)
	}
	if final.Upserts[0].StationUUID != "sub-b" || final.Upserts[0].SourceTvgID != "B" {
		t.Fatalf("expected fresh UUID sub-b for conflicting tvg-id, got %+v", final.Upserts[0])
	}
	if len(final.DeactivateUUIDs) != 1 || final.DeactivateUUIDs[0] != "sub-a" {
		t.Fatalf("expected sub-a deactivated, got %v", final.DeactivateUUIDs)
	}
}

func TestParseM3UEntryCap(t *testing.T) {
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	for i := 0; i < MaxPlaylistEntries+1; i++ {
		fmt.Fprintf(&b, "#EXTINF:-1,S%d\nhttps://example.org/%d.mp3\n", i, i)
	}
	if _, err := ParseM3U([]byte(b.String()), nil); !errors.Is(err, ErrTooManyEntries) {
		t.Fatalf("over-cap err = %v, want ErrTooManyEntries", err)
	}
}

func TestMatchSourceStationsThreeRoundsAndSafety(t *testing.T) {
	existing := []model.Station{
		{StationUUID: "sub-id", Name: "Old Name", URL: "https://old.example/1", SourceTvgID: "id-1", SourceGroup: "G1"},
		{StationUUID: "sub-url", Name: "Renamed", URL: "https://same.example/2", SourceGroup: "G1"},
		{StationUUID: "sub-gn", Name: "Voice", URL: "https://old.example/3?tok=a", SourceGroup: "National"},
		{StationUUID: "sub-conflict", Name: "Conflict", URL: "https://conflict.example/4", SourceTvgID: "id-A", SourceGroup: "G1"},
		{StationUUID: "sub-amb1", Name: "Dup", URL: "https://dup1.example/a", SourceGroup: "G2"},
		{StationUUID: "sub-amb2", Name: "Dup", URL: "https://dup2.example/b", SourceGroup: "G2"},
		{StationUUID: "sub-removed", Name: "Gone", URL: "https://gone.example/x", SourceGroup: "G3"},
	}
	incoming := []model.Station{
		{Name: "New Name", URL: "https://new.example/1", SourceTvgID: "id-1", SourceGroup: "G9"},
		{Name: "Renamed Twice", URL: "https://same.example/2", SourceGroup: "G8"},
		{Name: "Voice", URL: "https://new.example/3?tok=b", SourceGroup: "National"},
		// Same URL & (group, name) as sub-conflict, but different non-empty tvg-id -> MUST NOT merge!
		{Name: "Conflict", URL: "https://conflict.example/4", SourceTvgID: "id-B", SourceGroup: "G1"},
		// Both URLs rotated and (G2, Dup) is ambiguous -> MUST NOT merge either!
		{Name: "Dup", URL: "https://dup1-new.example/a", SourceGroup: "G2"},
		{Name: "Dup", URL: "https://dup2-new.example/b", SourceGroup: "G2"},
	}

	seq := 0
	gen := func() (string, error) {
		seq++
		return fmt.Sprintf("sub-new-%d", seq), nil
	}

	res, err := MatchSourceStations("src-1", existing, incoming, gen)
	if err != nil {
		t.Fatalf("MatchSourceStations: %v", err)
	}
	if len(res.Upserts) != len(incoming) {
		t.Fatalf("upserts = %d, want %d", len(res.Upserts), len(incoming))
	}
	if res.Upserts[0].StationUUID != "sub-id" {
		t.Errorf("round 1 tvg-id match failed: got %s", res.Upserts[0].StationUUID)
	}
	if res.Upserts[1].StationUUID != "sub-url" {
		t.Errorf("round 2 exact URL match failed: got %s", res.Upserts[1].StationUUID)
	}
	if res.Upserts[2].StationUUID != "sub-gn" {
		t.Errorf("round 3 (group,name) match failed: got %s", res.Upserts[2].StationUUID)
	}
	if !strings.HasPrefix(res.Upserts[3].StationUUID, "sub-new-") {
		t.Errorf("conflicting tvg-id unexpectedly merged into %s", res.Upserts[3].StationUUID)
	}
	if !strings.HasPrefix(res.Upserts[4].StationUUID, "sub-new-") || !strings.HasPrefix(res.Upserts[5].StationUUID, "sub-new-") {
		t.Errorf("ambiguous (group,name) unexpectedly merged: %s, %s", res.Upserts[4].StationUUID, res.Upserts[5].StationUUID)
	}
	for i, st := range res.Upserts {
		if st.SourceOrder != i+1 || st.SourceID != "src-1" {
			t.Errorf("upsert[%d] order/source = (%d, %q)", i, st.SourceOrder, st.SourceID)
		}
	}

	deact := map[string]bool{}
	for _, id := range res.DeactivateUUIDs {
		deact[id] = true
	}
	for _, want := range []string{"sub-conflict", "sub-amb1", "sub-amb2", "sub-removed"} {
		if !deact[want] {
			t.Errorf("expected %s to be deactivated; got %v", want, res.DeactivateUUIDs)
		}
	}
}

func TestFetcherBlocksPublicToLoopbackRedirectAndSizeCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.txt":
			_, _ = w.Write([]byte("#EXTM3U\n#EXTINF:-1,Radio One\nhttps://stream.example/live.m3u8\n"))
		case "/to-loopback":
			http.Redirect(w, r, "http://127.0.0.1:9999/secret", http.StatusFound)
		case "/huge":
			_, _ = w.Write([]byte("#EXTM3U\n"))
			chunk := strings.Repeat("a", 64*1024)
			for i := 0; i < (MaxPlaylistBytes/(64*1024))+2; i++ {
				_, _ = w.Write([]byte(chunk))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Explicit local test server works directly (user-entered local URL).
	f := NewFetcher(nil)
	stations, err := f.Fetch(context.Background(), srv.URL+"/ok.txt")
	if err != nil || len(stations) != 1 || stations[0].Name != "Radio One" {
		t.Fatalf("Fetch ok.txt = (%+v, %v)", stations, err)
	}

	// Size limit enforced.
	if _, err := f.Fetch(context.Background(), srv.URL+"/huge"); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("Fetch huge err = %v, want ErrTooLarge", err)
	}

	// Public host redirecting to loopback is blocked.
	fPub := NewFetcher(nil)
	fPub.lookup = func(_ context.Context, _, host string) ([]netip.Addr, error) {
		if host == "public.example" {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	u, _ := url.Parse(srv.URL)
	fPub.transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, u.Host)
	}
	if _, err := fPub.Fetch(context.Background(), "http://public.example/to-loopback"); !errors.Is(err, ErrRedirectBlocked) {
		t.Fatalf("public->loopback redirect err = %v, want ErrRedirectBlocked", err)
	}
}

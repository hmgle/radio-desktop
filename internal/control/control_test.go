package control

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"radio-desktop/internal/buildinfo"
)

func TestShouldDispatch(t *testing.T) {
	cases := []struct {
		args     []string
		wantMode DispatchMode
		wantRest []string
	}{
		{[]string{"/usr/bin/radio-desktop"}, DispatchNone, nil},
		{[]string{"/usr/bin/radio-desktop", "radiodesktop://station/abc"}, DispatchNone, nil},
		{[]string{"/usr/bin/radio-desktop", "ctl", "seek", "-15s"}, DispatchCTL, []string{"seek", "-15s"}},
		{[]string{"/usr/bin/radio-desktop", "mcp", "--allow-playback"}, DispatchMCP, []string{"--allow-playback"}},
		{[]string{"/usr/local/bin/radioctl", "seek", "-15s"}, DispatchCTL, []string{"seek", "-15s"}},
		{[]string{"radioctl", "status", "--json"}, DispatchCTL, []string{"status", "--json"}},
		{[]string{"radioctl", "mcp", "--allow-playback"}, DispatchMCP, []string{"--allow-playback"}},
		{[]string{"radioctl.exe", "toggle"}, DispatchCTL, []string{"toggle"}},
	}
	for _, tc := range cases {
		mode, rest := ShouldDispatch(tc.args)
		if mode != tc.wantMode {
			t.Errorf("ShouldDispatch(%v) mode = %q, want %q", tc.args, mode, tc.wantMode)
		}
		if strings.Join(rest, "|") != strings.Join(tc.wantRest, "|") {
			t.Errorf("ShouldDispatch(%v) rest = %v, want %v", tc.args, rest, tc.wantRest)
		}
	}
}

func TestParseOffsetsAndPositions(t *testing.T) {
	if ms, err := ParseSignedOffsetMs("+15s"); err != nil || ms != 15000 {
		t.Fatalf("+15s => %d, %v", ms, err)
	}
	if ms, err := ParseSignedOffsetMs("-15s"); err != nil || ms != -15000 {
		t.Fatalf("-15s => %d, %v", ms, err)
	}
	if ms, err := ParseSignedOffsetMs("-1m30s"); err != nil || ms != -90000 {
		t.Fatalf("-1m30s => %d, %v", ms, err)
	}
	if ms, err := ParseSignedOffsetMs("+500ms"); err != nil || ms != 500 {
		t.Fatalf("+500ms => %d, %v", ms, err)
	}
	if _, err := ParseSignedOffsetMs("15s"); err == nil {
		t.Fatal("expected unsigned offset 15s to be rejected")
	}

	if ms, err := ParsePositionMs("90s"); err != nil || ms != 90000 {
		t.Fatalf("90s => %d, %v", ms, err)
	}
	if ms, err := ParsePositionMs("01:30"); err != nil || ms != 90000 {
		t.Fatalf("01:30 => %d, %v", ms, err)
	}
	if ms, err := ParsePositionMs("1:02:03.5"); err != nil || ms != 3723500 {
		t.Fatalf("1:02:03.5 => %d, %v", ms, err)
	}
	for _, raw := range []string{"525600:01", "9223372036854775807:00", "8760:00:01"} {
		if _, err := ParsePositionMs(raw); ErrorCode(err) != CodeInvalidArgument {
			t.Errorf("accepted %s", raw)
		}
	}
	if got, err := ParsePositionMs("525600:00"); err != nil || got != 365*24*3600000 {
		t.Fatal(got, err)
	}
	if _, err := ParsePositionMs("-10s"); err == nil {
		t.Fatal("expected negative position to be rejected")
	}
}

type fakeBackend struct {
	mu       sync.Mutex
	posMs    int64
	rate     float64
	volume   int
	muted    bool
	state    string
	session  uint64
	subs     []chan PlaybackStatus
	commands []string
}

func newFakeBackend() *fakeBackend {
	return &fakeBackend{posMs: 60_000, rate: 1.0, volume: 80, state: "playing", session: 42}
}

func (f *fakeBackend) AppVersion() string     { return buildinfo.Version() }
func (f *fakeBackend) Capabilities() []string { return []string{"playback", "status.follow"} }

func (f *fakeBackend) snapshotLocked() PlaybackStatus {
	mk := "podcast"
	ep := "ep-1"
	title := "Episode One"
	pos := f.posMs
	dur := int64(180_000)
	rate := f.rate
	vol := f.volume
	muted := f.muted
	sid := f.session
	return PlaybackStatus{
		MediaKind:  &mk,
		EpisodeID:  &ep,
		Title:      &title,
		State:      f.state,
		PositionMs: &pos,
		DurationMs: &dur,
		Rate:       &rate,
		Volume:     &vol,
		Muted:      &muted,
		Capabilities: PlaybackCapabilities{
			CanPlay:    f.state != "playing",
			CanPause:   f.state == "playing",
			CanStop:    f.state != "idle",
			CanSeek:    true,
			CanSetRate: true,
		},
		SessionID: &sid,
		SampledAt: time.Now().UTC().Format(time.RFC3339Nano),
		Source:    "frontend",
	}
}

func (f *fakeBackend) Status(_ context.Context) (PlaybackStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snapshotLocked(), nil
}

func (f *fakeBackend) SubscribeStatus(_ context.Context) (<-chan PlaybackStatus, func()) {
	f.mu.Lock()
	ch := make(chan PlaybackStatus, 4)
	f.subs = append(f.subs, ch)
	f.mu.Unlock()
	return ch, func() {}
}

func (f *fakeBackend) PlaybackCommand(_ context.Context, method string, params PlaybackCommandParams) (PlaybackCommandResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if params.ExpectedSessionID != nil && *params.ExpectedSessionID != f.session {
		return PlaybackCommandResult{}, NewError(CodeStaleSession, "stale session")
	}
	if params.IfIdle && f.state == "playing" {
		return PlaybackCommandResult{}, NewError(CodeBusyPlaying, "already playing")
	}
	f.commands = append(f.commands, method)
	switch method {
	case "playback.seek":
		f.posMs = max(int64(0), f.posMs+*params.DeltaMs)
	case "playback.seek_to":
		f.posMs = *params.PositionMs
	case "playback.rate":
		f.rate = *params.Rate
	case "playback.volume":
		f.volume = *params.Volume
		f.muted = f.volume == 0
	case "playback.mute":
		f.muted = *params.Muted
		if !f.muted && f.volume == 0 {
			f.volume = 80
		}
	case "playback.pause":
		f.state = "paused"
	case "playback.play":
		f.state = "playing"
	case "playback.stop":
		f.state = "idle"
	}
	snap := f.snapshotLocked()
	for _, ch := range f.subs {
		select {
		case ch <- snap:
		default:
		}
	}
	return PlaybackCommandResult{Accepted: true, RequestID: "req-ok", Status: &snap}, nil
}

func TestServerClientAndCLIPlayback(t *testing.T) {
	tr := newTestTransport(t, "ctl.sock")

	// App not running yet -> CLI exits 1 with not_running.
	var out, errBuf bytes.Buffer
	code := RunCLI([]string{"status", "--json"}, CLIOptions{Transport: tr, Stdout: &out, Stderr: &errBuf})
	if code != 1 || !strings.Contains(out.String(), CodeNotRunning) {
		t.Fatalf("closed app status: code=%d out=%s err=%s", code, out.String(), errBuf.String())
	}

	fb := newFakeBackend()
	srv := NewServer(tr, fb, nil)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// Back-to-back relative seek -15s twice moves 30s (60s -> 30s).
	for i := 0; i < 2; i++ {
		out.Reset()
		errBuf.Reset()
		code = RunCLI([]string{"seek", "-15s", "--session-id", "42", "--json"}, CLIOptions{Transport: tr, Stdout: &out, Stderr: &errBuf})
		if code != 0 {
			t.Fatalf("seek %d failed: code=%d out=%s err=%s", i, code, out.String(), errBuf.String())
		}
	}
	var res PlaybackCommandResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.Status == nil || res.Status.PositionMs == nil || *res.Status.PositionMs != 30_000 {
		t.Fatalf("after double seek -15s, status=%+v", res.Status)
	}

	// Stale session guard rejects mismatched session.
	out.Reset()
	code = RunCLI([]string{"pause", "--session-id", "99", "--json"}, CLIOptions{Transport: tr, Stdout: &out, Stderr: &errBuf})
	if code != 1 || !strings.Contains(out.String(), CodeStaleSession) {
		t.Fatalf("expected stale_session, got code=%d out=%s", code, out.String())
	}

	// if-idle guard rejects play while playing.
	out.Reset()
	code = RunCLI([]string{"play", "--if-idle", "--json"}, CLIOptions{Transport: tr, Stdout: &out, Stderr: &errBuf})
	if code != 1 || !strings.Contains(out.String(), CodeBusyPlaying) {
		t.Fatalf("expected busy_playing, got code=%d out=%s", code, out.String())
	}

	// Rate & seek-to work.
	out.Reset()
	code = RunCLI([]string{"rate", "1.5", "--json"}, CLIOptions{Transport: tr, Stdout: &out, Stderr: &errBuf})
	if code != 0 || !strings.Contains(out.String(), `"rate":1.5`) {
		t.Fatalf("rate 1.5 failed: code=%d out=%s", code, out.String())
	}

	// Protocol version mismatch produces version_mismatch.
	conn, err := tr.Dial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte(`{"id":"v","protocolVersion":99,"method":"hello"}` + "\n"))
	buf := make([]byte, 4096)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(buf[:n]), CodeVersionMismatch) {
		t.Fatalf("expected version_mismatch, got %s", string(buf[:n]))
	}

	// status --follow streams initial status + update on change.
	followCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	client := NewClient(tr)
	var frames []PlaybackStatus
	done := make(chan error, 1)
	go func() {
		done <- client.FollowStatus(followCtx, func(st PlaybackStatus) error {
			frames = append(frames, st)
			if len(frames) >= 2 {
				cancel()
			}
			return nil
		})
	}()
	time.Sleep(50 * time.Millisecond)
	_, _ = client.Call(context.Background(), "playback.pause", PlaybackCommandParams{}, nil)
	if err := <-done; err != nil {
		t.Fatalf("FollowStatus error: %v", err)
	}
	if len(frames) < 2 || frames[len(frames)-1].State != "paused" {
		t.Fatalf("unexpected follow frames: %+v", frames)
	}

	// Close stops accepting connections cleanly.
	srv.Close()
	if _, err := tr.Dial(context.Background()); err == nil {
		t.Fatalf("expected Dial to fail after Close")
	}
}

func TestFollowDeduplicatesIdenticalSnapshots(t *testing.T) {
	tr := newTestTransport(t, "follow.sock")
	fb := newFakeBackend()
	srv := NewServer(tr, fb, nil)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	client := NewClient(tr)

	var mu sync.Mutex
	var frames []PlaybackStatus
	done := make(chan error, 1)
	go func() {
		done <- client.FollowStatus(ctx, func(st PlaybackStatus) error {
			mu.Lock()
			frames = append(frames, st)
			mu.Unlock()
			return nil
		})
	}()

	time.Sleep(80 * time.Millisecond)
	// Push two identical snapshots (differing only by SampledAt) -> should be deduplicated.
	fb.mu.Lock()
	dup := fb.snapshotLocked()
	for _, ch := range fb.subs {
		ch <- dup
		dup2 := fb.snapshotLocked()
		ch <- dup2
	}
	fb.mu.Unlock()

	time.Sleep(80 * time.Millisecond)
	// Now push an actual state change -> must be delivered.
	_, _ = client.Call(context.Background(), "playback.pause", PlaybackCommandParams{}, nil)
	time.Sleep(80 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(frames) != 2 {
		t.Fatalf("expected exactly 2 deduplicated frames (initial playing + paused), got %d: %+v", len(frames), frames)
	}
	if frames[0].State != "playing" || frames[1].State != "paused" {
		t.Fatalf("unexpected frame states: %+v", frames)
	}
}

func TestSanitizeDownloadErrorRedactsURLsAndPaths(t *testing.T) {
	cases := []struct {
		raw       string
		want      string
		forbidden []string
	}{
		{"", "", nil},
		{"radio:podcastHTTP: 404", "HTTP 404", []string{"radio:"}},
		{`Get "https://secret.example/feed/ep.mp3?token=xyz": dial tcp 1.2.3.4:443: no such host`, "network transfer failed", []string{"secret.example", "token=xyz", "1.2.3.4", "https://"}},
		{`Get "https://secret.example/ep.mp3": context deadline exceeded (Client.Timeout)`, "download timed out", []string{"secret.example", "https://"}},
		{`Get "https://secret.example/ep.mp3": tls: failed to verify certificate: x509: unknown authority`, "TLS connection failed", []string{"secret.example", "https://"}},
		{`open /home/alice/.local/share/radio-desktop/podcasts/.staging/ep1.part: permission denied`, "local storage permission denied", []string{"/home/alice", ".staging", "ep1.part"}},
		{`rename C:\Users\alice\podcasts\ep1.part C:\Users\alice\podcasts\ep1.audio: no such file or directory`, "local storage file missing", []string{"C:\\Users", "alice", ".audio", ".part"}},
		{"radio:podcastInsufficientSpace", "insufficient disk space", nil},
		{"radio:podcastStorageLimitExceeded", "podcast storage limit exceeded", nil},
		{"radio:podcastInvalidAudio", "downloaded file is not valid audio", nil},
		{"radio:podcastInvalidURL", "invalid episode media URL", nil},
		{"radio:podcastSubtitleBusy", "episode transcription is in progress", nil},
		{`unexpected failure touching /var/private/secret.db and https://cdn.internal/a?k=1`, "download failed", []string{"/var/private", "secret.db", "cdn.internal", "k=1"}},
	}
	for _, tc := range cases {
		got := SanitizeDownloadError(tc.raw)
		if got != tc.want {
			t.Errorf("SanitizeDownloadError(%q) = %q, want %q", tc.raw, got, tc.want)
		}
		for _, bad := range tc.forbidden {
			if strings.Contains(got, bad) {
				t.Errorf("SanitizeDownloadError(%q) leaked %q in %q", tc.raw, bad, got)
			}
		}
	}
}

func TestCLIDownloadsCommandsAndValidation(t *testing.T) {
	tr := newTestTransport(t, "ctl-dl.sock")
	var lastMethod string
	var lastParams json.RawMessage
	ext := func(_ context.Context, method string, params json.RawMessage) (any, bool, error) {
		lastMethod = method
		lastParams = append([]byte(nil), params...)
		switch method {
		case "downloads.list":
			return DownloadPage{
				PageMeta: PageMeta{Total: 1, Offset: 0, Limit: 10, HasMore: false},
				Items: []DownloadSummary{{
					EpisodeID:        "ep-17",
					FeedID:           "feed-1",
					Title:            "Ep 17",
					FeedTitle:        "Show",
					State:            "downloading",
					Bytes:            512,
					TotalBytes:       1024,
					BytesPerSecond:   128,
					OfflineAvailable: false,
				}},
			}, true, nil
		case "downloads.status":
			return DownloadSummary{
				EpisodeID:        "ep-17",
				Title:            "Ep 17",
				State:            "complete",
				Bytes:            1024,
				TotalBytes:       1024,
				OfflineAvailable: true,
			}, true, nil
		case "downloads.enqueue":
			return DownloadMutationResult{
				EpisodeID: "ep-17",
				Action:    "enqueued",
				Changed:   true,
				Download:  DownloadSummary{EpisodeID: "ep-17", State: "queued"},
			}, true, nil
		case "downloads.pause":
			return DownloadMutationResult{
				EpisodeID: "ep-17",
				Action:    "paused",
				Changed:   true,
				Download:  DownloadSummary{EpisodeID: "ep-17", State: "paused"},
			}, true, nil
		case "downloads.cancel":
			return DownloadMutationResult{
				EpisodeID: "ep-17",
				Action:    "cancelled",
				Changed:   true,
				Download:  DownloadSummary{EpisodeID: "ep-17", State: "cancelled"},
			}, true, nil
		default:
			return nil, false, nil
		}
	}
	srv := NewServer(tr, newFakeBackend(), ext)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	run := func(args ...string) (int, string, string) {
		var out, errBuf bytes.Buffer
		code := RunCLI(args, CLIOptions{Transport: tr, Stdout: &out, Stderr: &errBuf})
		return code, out.String(), errBuf.String()
	}

	// Help documents downloads and the MCP default.
	code, out, _ := run("--help")
	if code != 0 || !strings.Contains(out, "downloads list") || !strings.Contains(out, "All MCP tools are enabled by default") {
		t.Fatalf("help missing downloads/MCP default: code=%d out=%s", code, out)
	}

	// list with --state, --limit, --offset
	code, out, errOut := run("downloads", "list", "--state", "downloading", "--limit", "10", "--offset", "0", "--json")
	if code != 0 || lastMethod != "downloads.list" || !strings.Contains(out, `"ep-17"`) {
		t.Fatalf("downloads list failed: code=%d method=%s out=%s err=%s", code, lastMethod, out, errOut)
	}
	if !strings.Contains(string(lastParams), `"state":"downloading"`) {
		t.Fatalf("expected state filter in params, got %s", string(lastParams))
	}

	// status
	code, out, errOut = run("downloads", "status", "ep-17", "--json")
	if code != 0 || lastMethod != "downloads.status" || !strings.Contains(out, `"offlineAvailable":true`) {
		t.Fatalf("downloads status failed: code=%d method=%s out=%s err=%s", code, lastMethod, out, errOut)
	}

	// add -> downloads.enqueue
	code, out, errOut = run("downloads", "add", "ep-17", "--json")
	if code != 0 || lastMethod != "downloads.enqueue" || !strings.Contains(out, `"action":"enqueued"`) {
		t.Fatalf("downloads add failed: code=%d method=%s out=%s err=%s", code, lastMethod, out, errOut)
	}

	// pause
	code, out, errOut = run("downloads", "pause", "ep-17", "--json")
	if code != 0 || lastMethod != "downloads.pause" || !strings.Contains(out, `"action":"paused"`) {
		t.Fatalf("downloads pause failed: code=%d method=%s out=%s err=%s", code, lastMethod, out, errOut)
	}

	// cancel
	code, out, errOut = run("downloads", "cancel", "ep-17", "--json")
	if code != 0 || lastMethod != "downloads.cancel" || !strings.Contains(out, `"action":"cancelled"`) {
		t.Fatalf("downloads cancel failed: code=%d method=%s out=%s err=%s", code, lastMethod, out, errOut)
	}

	// Usage validation errors (exit code 2).
	for _, bad := range [][]string{
		{"downloads"},
		{"downloads", "list", "--state", "bogus"},
		{"downloads", "list", "extra-arg"},
		{"downloads", "status"},
		{"downloads", "add"},
		{"downloads", "remove"},
		{"downloads", "remove", "ep-17", "ep-18"},
		{"downloads", "stats", "extra"},
		{"downloads", "stats", "--json", "--json"},
	} {
		code, _, _ := run(bad...)
		if code != 2 {
			t.Errorf("RunCLI(%v) = %d, want exit code 2", bad, code)
		}
	}
}

type dialFuncTransport struct {
	dial func(ctx context.Context) (net.Conn, error)
}

func (d dialFuncTransport) Endpoint() string                           { return "pipe://test" }
func (d dialFuncTransport) Listen() (net.Listener, func(), error)      { return nil, func() {}, nil }
func (d dialFuncTransport) Dial(ctx context.Context) (net.Conn, error) { return d.dial(ctx) }

func TestClientCallNeverReplaysNonIdempotentMethod(t *testing.T) {
	var seekExecs atomic.Int32
	var statusExecs atomic.Int32
	var connSeq atomic.Int32
	var wg sync.WaitGroup

	tr := dialFuncTransport{dial: func(ctx context.Context) (net.Conn, error) {
		cConn, sConn := net.Pipe()
		id := connSeq.Add(1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer sConn.Close()
			r := bufio.NewReader(sConn)
			enc := json.NewEncoder(sConn)
			for {
				line, err := r.ReadBytes('\n')
				if err != nil {
					return
				}
				var req Request
				if err := json.Unmarshal(line, &req); err != nil {
					return
				}
				switch req.Method {
				case "status":
					n := statusExecs.Add(1)
					if id == 1 && n == 2 {
						// Simulate stale pooled connection closed before replying on 2nd read.
						return
					}
					_ = enc.Encode(Response{
						ID:              req.ID,
						ProtocolVersion: ProtocolVersion,
						OK:              true,
						Data:            PlaybackStatus{State: "paused"},
					})
				case "playback.seek":
					seekExecs.Add(1)
					// Server received and executed seek, then closed connection before replying.
					return
				}
			}
		}()
		return cConn, nil
	}}

	client := NewClient(tr)
	defer func() {
		_ = client.Close()
		wg.Wait()
	}()

	// 1. Warm up idle connection pool with a read.
	var st PlaybackStatus
	if _, err := client.Call(context.Background(), "status", nil, &st); err != nil {
		t.Fatalf("initial status failed: %v", err)
	}
	if st.State != "paused" {
		t.Fatalf("initial status = %+v, want paused", st)
	}

	// 2. Idempotent read transparently retries once when the pooled connection closes before reply.
	if _, err := client.Call(context.Background(), "status", nil, &st); err != nil {
		t.Fatalf("idempotent status retry failed: %v", err)
	}
	if got := statusExecs.Load(); got != 3 {
		t.Fatalf("status executions = %d, want 3 (initial + dropped pooled + fresh retry)", got)
	}

	// 3. Non-idempotent seek.relative ("playback.seek") MUST be executed at most once even when
	// a pooled connection exists and the server closes the connection before replying.
	delta := int64(15_000)
	_, err := client.Call(context.Background(), "playback.seek", PlaybackCommandParams{DeltaMs: &delta}, nil)
	if ErrorCode(err) != CodeNotRunning {
		t.Fatalf("playback.seek error = %v, want %s", err, CodeNotRunning)
	}
	if got := seekExecs.Load(); got != 1 {
		t.Fatalf("playback.seek executed %d times, want at most 1", got)
	}
}

func TestCLIHumanOutputGoldenMatchesBaseline(t *testing.T) {
	tr := newTestTransport(t, "golden-cli.sock")
	fb := newFakeBackend()
	var nilStatusPlayback atomic.Bool

	baseBackend := &goldenPlaybackBackend{fakeBackend: fb, nilStatus: &nilStatusPlayback}
	extra := func(_ context.Context, method string, raw json.RawMessage) (any, bool, error) {
		rem := int64(900_000)
		switch method {
		case "sleep.get":
			return SleepTimerStatus{Mode: "timer", RemainingMs: &rem, Generation: 3}, true, nil
		case "sleep.set":
			var p SleepSetParams
			_ = json.Unmarshal(raw, &p)
			if p.EndOfEpisode {
				return SleepMutationResult{Action: "set", Changed: true, Timer: SleepTimerStatus{Mode: "end", Generation: 4}}, true, nil
			}
			return SleepMutationResult{Action: "set", Changed: true, Timer: SleepTimerStatus{Mode: "timer", RemainingMs: &rem, Generation: 4}}, true, nil
		case "sleep.cancel":
			return SleepMutationResult{Action: "canceled", Changed: true, Timer: SleepTimerStatus{Mode: "off", Expired: false, Generation: 5}}, true, nil
		case "stations.search":
			return StationPage{Items: []StationSummary{{StationUUID: "st-1", Name: "Jazz FM", Country: "US"}}, Total: 1}, true, nil
		case "stations.play":
			if nilStatusPlayback.Load() {
				return PlaybackCommandResult{Accepted: true}, true, nil
			}
			st, _ := fb.Status(context.Background())
			return PlaybackCommandResult{Accepted: true, Status: &st}, true, nil
		case "favorites.list":
			return StationPage{Items: []StationSummary{{StationUUID: "st-1", Name: "Jazz FM", Country: "US"}}, Total: 1}, true, nil
		case "favorites.add":
			return FavoriteMutationResult{StationUUID: "st-1", Favorite: true}, true, nil
		case "favorites.remove":
			return FavoriteMutationResult{StationUUID: "st-1", Favorite: false}, true, nil
		case "episodes.search", "episodes.query":
			return EpisodePage{Items: []EpisodeSummary{{ID: "ep-1", FeedTitle: "Tech Show", Title: "Episode One"}}, Total: 1}, true, nil
		case "queue.list":
			return EpisodePage{Offset: 2, Items: []EpisodeSummary{{ID: "ep-1", Title: "Episode One"}}, Total: 3}, true, nil
		case "queue.add":
			return QueueMutationResult{Action: "added", EpisodeID: "ep-1", Total: 2}, true, nil
		case "queue.play_next":
			return QueueMutationResult{Action: "queued_next", EpisodeID: "ep-2", Total: 3}, true, nil
		case "queue.remove":
			return QueueMutationResult{Action: "removed", EpisodeID: "ep-1", Total: 2}, true, nil
		case "queue.move":
			return QueueMutationResult{Action: "moved", EpisodeID: "ep-2", Total: 3}, true, nil
		case "queue.clear":
			return QueueClearResult{Cleared: 3, Total: 0}, true, nil
		case "downloads.list":
			return DownloadPage{Items: []DownloadSummary{{EpisodeID: "ep-1", State: "downloading", Bytes: 512, TotalBytes: 1024, FeedTitle: "Tech Show", Title: "Episode One"}}, Total: 1}, true, nil
		case "downloads.status":
			var p DownloadEpisodeParams
			_ = json.Unmarshal(raw, &p)
			if p.EpisodeID == "ep-err" {
				return DownloadSummary{EpisodeID: "ep-err", State: "failed", Bytes: 100, Error: "network failed"}, true, nil
			}
			return DownloadSummary{EpisodeID: p.EpisodeID, State: "complete", Bytes: 2048, TotalBytes: 2048}, true, nil
		case "downloads.enqueue":
			return DownloadMutationResult{Action: "enqueued", EpisodeID: "ep-1", Changed: true, Download: DownloadSummary{EpisodeID: "ep-1", State: "queued"}}, true, nil
		case "downloads.pause":
			return DownloadMutationResult{Action: "paused", EpisodeID: "ep-1", Changed: true, Download: DownloadSummary{EpisodeID: "ep-1", State: "paused"}}, true, nil
		case "downloads.cancel":
			return DownloadMutationResult{Action: "cancelled", EpisodeID: "ep-1", Changed: true, Download: DownloadSummary{EpisodeID: "ep-1", State: "cancelled"}}, true, nil
		case "transcript.get":
			var p TranscriptQueryParams
			_ = json.Unmarshal(raw, &p)
			if p.EpisodeID == "ep-empty" {
				return map[string]any{"status": "no_speech", "items": []any{}}, true, nil
			}
			return map[string]any{"status": "ok", "items": []map[string]any{{"start_ms": 5000, "text": "Hello world"}}}, true, nil
		}
		return nil, false, nil
	}

	srv := NewServer(tr, baseBackend, extra)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	cases := []struct {
		name      string
		nilStatus bool
		args      []string
		want      string
	}{
		{"status", false, []string{"status"}, "playing · Episode One · 01:00/03:00\n"},
		{"play_nil_status", true, []string{"play"}, "ok\n"},
		{"seek_nil_status", true, []string{"seek", "+15s"}, ""},
		{"seek_to_with_status", false, []string{"seek-to", "01:30"}, "playing · Episode One · 01:30/03:00\n"},
		{"rate_with_status", false, []string{"rate", "1.5"}, "playing · Episode One · 01:30/03:00 · 1.5x\n"},
		{"volume_with_status", false, []string{"volume", "65"}, "volume=65 muted=false\n"},
		{"volume_nil_status", true, []string{"volume", "65"}, "volume=65\n"},
		{"mute_with_status", false, []string{"mute"}, "volume=65 muted=true\n"},
		{"mute_nil_status", true, []string{"mute"}, "muted\n"},
		{"unmute_nil_status", true, []string{"unmute"}, "unmuted\n"},
		{"sleep_get", false, []string{"sleep", "get"}, "timer remaining=15:00 gen=3\n"},
		{"sleep_set_minutes", false, []string{"sleep", "set", "--minutes", "15"}, "timer remaining=15:00 gen=4\n"},
		{"sleep_set_end", false, []string{"sleep", "set", "--end-of-episode"}, "end-of-episode gen=4\n"},
		{"sleep_cancel", false, []string{"sleep", "cancel"}, "canceled (off gen=5)\n"},
		{"stations_search", false, []string{"stations", "search", "jazz"}, "st-1\tJazz FM\tUS\n"},
		{"stations_play_nil_status", true, []string{"stations", "play", "st-1"}, ""},
		{"favorites_list", false, []string{"favorites", "list"}, "st-1\tJazz FM\n"},
		{"favorites_add", false, []string{"favorites", "add", "st-1"}, "st-1 favorite=true\n"},
		{"favorites_remove", false, []string{"favorites", "remove", "st-1"}, "st-1 favorite=false\n"},
		{"episodes_search", false, []string{"episodes", "search", "one"}, "ep-1\tTech Show\tEpisode One\n"},
		{"queue_list", false, []string{"queue", "list"}, "2\tep-1\tEpisode One\n"},
		{"queue_add", false, []string{"queue", "add", "ep-1"}, "added ep-1 (queue=2)\n"},
		{"queue_play_next", false, []string{"queue", "play-next", "ep-2"}, "queued_next ep-2 (queue=3)\n"},
		{"queue_remove", false, []string{"queue", "remove", "ep-1"}, "removed ep-1 (queue=2)\n"},
		{"queue_move", false, []string{"queue", "move", "ep-2", "1"}, "moved ep-2 to 1 (queue=3)\n"},
		{"queue_clear", false, []string{"queue", "clear"}, "cleared 3 (queue=0)\n"},
		{"downloads_list", false, []string{"downloads", "list"}, "ep-1\tdownloading\t512/1024\tTech Show\tEpisode One\n"},
		{"downloads_status_ok", false, []string{"downloads", "status", "ep-1"}, "ep-1\tcomplete\t2048/2048\n"},
		{"downloads_status_err", false, []string{"downloads", "status", "ep-err"}, "ep-err\tfailed\t100B\terror=network failed\n"},
		{"downloads_add", false, []string{"downloads", "add", "ep-1"}, "enqueued ep-1 (state=queued)\n"},
		{"downloads_pause", false, []string{"downloads", "pause", "ep-1"}, "paused ep-1 (state=paused)\n"},
		{"downloads_cancel", false, []string{"downloads", "cancel", "ep-1"}, "cancelled ep-1 (state=cancelled)\n"},
		{"transcript_empty", false, []string{"transcript", "ep-empty"}, "(no_speech)\n"},
		{"transcript_cues", false, []string{"transcript", "ep-1"}, "[00:05] Hello world\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nilStatusPlayback.Store(tc.nilStatus)
			var out, errBuf bytes.Buffer
			code := RunCLI(tc.args, CLIOptions{Transport: tr, Stdout: &out, Stderr: &errBuf})
			if code != 0 {
				t.Fatalf("RunCLI(%v) exited %d, stderr=%q", tc.args, code, errBuf.String())
			}
			if got := out.String(); got != tc.want {
				t.Fatalf("RunCLI(%v) stdout = %q, want %q", tc.args, got, tc.want)
			}
		})
	}
}

type goldenPlaybackBackend struct {
	*fakeBackend
	nilStatus *atomic.Bool
}

func (g *goldenPlaybackBackend) PlaybackCommand(ctx context.Context, method string, params PlaybackCommandParams) (PlaybackCommandResult, error) {
	res, err := g.fakeBackend.PlaybackCommand(ctx, method, params)
	if err == nil && g.nilStatus.Load() {
		res.Status = nil
	}
	return res, err
}

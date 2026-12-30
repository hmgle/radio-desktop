package control

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"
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

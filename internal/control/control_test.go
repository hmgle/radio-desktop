package control

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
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
	if _, err := ParsePositionMs("-10s"); err == nil {
		t.Fatal("expected negative position to be rejected")
	}
}

func TestIdentityHashAndSocketSafety(t *testing.T) {
	prod := Identity{Identifier: "com.hmgle.radio-desktop", Name: "radio-desktop"}.Hash()
	dev := Identity{Identifier: "com.hmgle.radio-desktop.dev", Name: "radio-desktop"}.Hash()
	if prod == dev {
		t.Fatalf("dev and prod identity hashes collided: %s", prod)
	}

	// XDG fallback warns on stderr and keeps path within sun_path limit.
	t.Setenv(EnvSocketPath, "")
	t.Setenv("XDG_RUNTIME_DIR", "")
	var stderr bytes.Buffer
	tr, err := ResolveDefaultTransport(DefaultIdentity(), &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Endpoint()) > maxUnixSocketPath {
		t.Fatalf("socket path too long: %d (%s)", len(tr.Endpoint()), tr.Endpoint())
	}

	// Symlink directory must be rejected.
	base := t.TempDir()
	realDir := filepath.Join(base, "real")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(base, "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	symTr, err := NewUnixTransport(filepath.Join(linkDir, "c.sock"), &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := symTr.Listen(); err == nil {
		t.Fatal("expected Listen to reject symlink directory")
	}

	// Non-private directory must be rejected on Dial.
	pubDir := filepath.Join(base, "pub")
	if err := os.MkdirAll(pubDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(pubDir, 0o755)
	pubTr, err := NewUnixTransport(filepath.Join(pubDir, "c.sock"), &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pubTr.Dial(context.Background()); err == nil {
		t.Fatal("expected Dial to reject non-private directory")
	}
}

type fakeBackend struct {
	mu       sync.Mutex
	posMs    int64
	rate     float64
	state    string
	session  uint64
	subs     []chan PlaybackStatus
	commands []string
}

func newFakeBackend() *fakeBackend {
	return &fakeBackend{posMs: 60_000, rate: 1.0, state: "playing", session: 42}
}

func (f *fakeBackend) AppVersion() string     { return "0.6.6" }
func (f *fakeBackend) Capabilities() []string { return []string{"playback", "status.follow"} }

func (f *fakeBackend) snapshotLocked() PlaybackStatus {
	mk := "podcast"
	ep := "ep-1"
	title := "Episode One"
	pos := f.posMs
	dur := int64(180_000)
	rate := f.rate
	sid := f.session
	return PlaybackStatus{
		MediaKind:  &mk,
		EpisodeID:  &ep,
		Title:      &title,
		State:      f.state,
		PositionMs: &pos,
		DurationMs: &dur,
		Rate:       &rate,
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
	sock := filepath.Join(t.TempDir(), "ctl.sock")
	tr, err := NewUnixTransport(sock, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}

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
	conn, err := net.Dial("unix", sock)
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

	// Close removes the socket cleanly.
	srv.Close()
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Fatalf("expected socket to be removed on Close, stat err=%v", err)
	}
}

func TestFollowDeduplicatesIdenticalSnapshots(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "follow-dedup.sock")
	tr, err := NewUnixTransport(sock, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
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

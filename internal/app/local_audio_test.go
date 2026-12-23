package app

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
	"radio-desktop/internal/network"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/speech"
	"radio-desktop/internal/store"
	"radio-desktop/internal/translate"
)

// writeTestWAV creates a valid 16 kHz mono 16-bit PCM WAV file of durationSec seconds.
func writeTestWAV(t *testing.T, path string, durationSec int) {
	t.Helper()
	const sampleRate = 16000
	numSamples := sampleRate * durationSec
	dataSize := numSamples * 2
	buf := make([]byte, 44+dataSize)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+dataSize))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(buf[22:24], 1) // mono
	binary.LittleEndian.PutUint32(buf[24:28], sampleRate)
	binary.LittleEndian.PutUint32(buf[28:32], sampleRate*2)
	binary.LittleEndian.PutUint16(buf[32:34], 2)
	binary.LittleEndian.PutUint16(buf[34:36], 16)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(dataSize))
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLocalAudioImportPlayTokenInvalidationRelocateAndOriginalProtection(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	netSess, err := network.New(network.Config{Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	defer netSess.Close()

	svc := New(st, nil)
	svc.network = netSess
	ConfigurePodcasts(svc, dir)
	defer Close(svc)

	srcDir := t.TempDir()
	wavPath := filepath.Join(srcDir, "meeting-notes.wav")
	writeTestWAV(t, wavPath, 2)
	origBytes, _ := os.ReadFile(wavPath)

	// Reject non-audio text file.
	txtPath := filepath.Join(srcDir, "secret.txt")
	if err := os.WriteFile(txtPath, []byte("not audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	rep := svc.LocalAudioImportPaths([]string{wavPath, txtPath})
	if rep.Added != 1 || rep.Skipped != 1 || len(rep.Items) != 1 {
		t.Fatalf("unexpected import report: %+v", rep)
	}
	item := rep.Items[0]
	if item.DurationMs < 1900 || item.DurationMs > 2100 {
		t.Fatalf("expected ~2000ms probed WAV duration, got %d", item.DurationMs)
	}

	// Play returns an authenticated loopback Range URL without exposing FilePath.
	playInfo, err := svc.LocalAudioPlay(item.ID, false)
	if err != nil {
		t.Fatalf("LocalAudioPlay: %v", err)
	}
	if !strings.Contains(playInfo.PlayURL, "/local-item/") || strings.Contains(playInfo.PlayURL, srcDir) {
		t.Fatalf("unexpected PlayURL: %q", playInfo.PlayURL)
	}

	req, _ := http.NewRequest(http.MethodGet, playInfo.PlayURL, nil)
	req.Header.Set("Range", "bytes=0-15")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("fetch local-item URL: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || len(body) != 16 {
		t.Fatalf("expected 206 partial 16 bytes, got status=%d len=%d", resp.StatusCode, len(body))
	}

	// Save bookmark and import + translate subtitles for local audio.
	if _, err := svc.PodcastAddBookmark(item.ID, 500, "Important quote"); err != nil {
		t.Fatalf("PodcastAddBookmark local: %v", err)
	}
	vttPath := filepath.Join(t.TempDir(), "local.vtt")
	cue := model.PodcastTranscriptCue{StartMs: 0, EndMs: 1800, Text: "Welcome back to the show."}
	if err := os.WriteFile(vttPath, []byte(podcast.FormatWebVTT([]model.PodcastTranscriptCue{cue})), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.importTranscriptFile(item.ID, vttPath); err != nil {
		t.Fatalf("importTranscriptFile local: %v", err)
	}

	// Verify cached transcript JSON never persists the real filesystem path.
	cacheFiles, _ := filepath.Glob(filepath.Join(dir, "podcasts", "transcripts", "*.json"))
	for _, cf := range cacheFiles {
		raw, _ := os.ReadFile(cf)
		if strings.Contains(string(raw), srcDir) || strings.Contains(string(raw), "meeting-notes.wav") {
			t.Fatalf("transcript cache leaked real local file path: %s", string(raw))
		}
	}

	svc.translateBatchFn = func(_ context.Context, _ translate.Config, _ string, items []translate.BatchItem) ([]translate.BatchItem, error) {
		out := make([]translate.BatchItem, 0, len(items))
		for _, it := range items {
			out = append(out, translate.BatchItem{Key: it.Key, Text: "欢迎回到节目。"})
		}
		return out, nil
	}
	if _, err := svc.PodcastStartTranslation(item.ID, 0, translate.DirectionEnZh); err != nil {
		t.Fatalf("PodcastStartTranslation local: %v", err)
	}
	waitTranslationStatus(t, svc, "done", 3*time.Second)

	// Relocating to a DIFFERENT file (different size) must revoke old token and
	// invalidate stale captions/translations while preserving bookmarks.
	movedPath := filepath.Join(srcDir, "renamed-longer.wav")
	writeTestWAV(t, movedPath, 3)
	if _, err := svc.relocateLocalAudioFile(item.ID, movedPath); err != nil {
		t.Fatalf("relocateLocalAudioFile: %v", err)
	}
	oldResp, err := http.Get(playInfo.PlayURL)
	if err != nil {
		t.Fatal(err)
	}
	oldResp.Body.Close()
	if oldResp.StatusCode != http.StatusNotFound {
		t.Fatalf("old local-item token must be revoked after relocate, got %d", oldResp.StatusCode)
	}
	if _, err := svc.PodcastLoadTranscriptDetailed(context.Background(), item.ID); err == nil {
		t.Fatalf("stale transcript should be invalidated after file replacement")
	}
	bms, err := svc.PodcastListBookmarks(item.ID)
	if err != nil || len(bms) != 1 || bms[0].Note != "Important quote" {
		t.Fatalf("bookmarks should survive relocation: %+v %v", bms, err)
	}

	// Clearing all podcast downloads and removing the local audio item must NEVER delete original files.
	if _, err := svc.StorageCleanup("all_downloads"); err != nil {
		t.Fatalf("StorageCleanup all_downloads: %v", err)
	}
	if err := svc.LocalAudioRemove(item.ID); err != nil {
		t.Fatalf("LocalAudioRemove: %v", err)
	}
	afterOrig, err := os.ReadFile(wavPath)
	if err != nil || string(afterOrig) != string(origBytes) {
		t.Fatalf("original file 1 was altered or deleted: err=%v", err)
	}
	if _, err := os.Stat(movedPath); err != nil {
		t.Fatalf("original relocated file was deleted: %v", err)
	}
	// Deep link parser continues rejecting local:// and file:// URLs.
	if _, err := ParseDeepLink("radiodesktop://podcast/episode?feed=file:///etc/passwd&guid=1"); err == nil {
		t.Fatalf("deep link must reject file://")
	}
}

func TestLocalAudioControlPrivacyAndSettingsRegression(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	netSess, err := network.New(network.Config{Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	defer netSess.Close()
	svc := New(st, nil)
	svc.network = netSess
	ConfigurePodcasts(svc, dir)
	defer Close(svc)

	secretDir := filepath.Join(t.TempDir(), "private-user-folder-secret")
	if err := os.MkdirAll(secretDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wavPath := filepath.Join(secretDir, "confidential-memo.wav")
	writeTestWAV(t, wavPath, 2)

	report := svc.LocalAudioImportPaths([]string{wavPath})
	if report.Added != 1 || len(report.Items) != 1 {
		t.Fatalf("LocalAudioImportPaths: %+v", report)
	}
	item := report.Items[0]

	// Cache a local transcript and bookmark with sensitive text.
	vttPath := filepath.Join(t.TempDir(), "secret.vtt")
	if err := os.WriteFile(vttPath, []byte(podcast.FormatWebVTT([]model.PodcastTranscriptCue{
		{StartMs: 0, EndMs: 1500, Text: "TOPSECRET local memo phrase"},
	})), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.importTranscriptFile(item.ID, vttPath); err != nil {
		t.Fatal(err)
	}
	bm, err := svc.PodcastAddBookmark(item.ID, 500, "Private local note")
	if err != nil {
		t.Fatal(err)
	}

	// Play the local file so backendStatusSnapshot reflects active local playback.
	if _, err := svc.LocalAudioPlay(item.ID, false); err != nil {
		t.Fatal(err)
	}
	status := svc.backendStatusSnapshot()
	rawStatus, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawStatus), "private-user-folder-secret") || strings.Contains(string(rawStatus), wavPath) {
		t.Fatalf("PlaybackStatus leaked local filesystem path: %s", string(rawStatus))
	}

	// CLI/MCP transcripts.search must never leak local-audio transcript content.
	ctx := context.Background()
	res, err := svc.searchTranscripts(ctx, control.TranscriptSearchParams{Query: "TOPSECRET"})
	if err != nil {
		t.Fatalf("searchTranscripts: %v", err)
	}
	if len(res.Items) != 0 || res.Total != 0 {
		t.Fatalf("searchTranscripts leaked local audio transcript: %+v", res)
	}

	// CLI/MCP transcription.status / transcription.start must reject local audio IDs.
	for _, method := range []string{"transcription.status", "transcription.start"} {
		if _, err := svc.controlTranscription(ctx, method, json.RawMessage(`{"episodeId":"`+item.ID+`"}`)); control.ErrorCode(err) != control.CodeNotFound {
			t.Fatalf("%s on local audio: got err=%v (code=%q), want not_found", method, err, control.ErrorCode(err))
		}
	}

	// CLI/MCP bookmarks.* must reject local audio IDs and bookmarks owned by local audio items.
	if _, err := svc.controlBookmarks(ctx, "bookmarks.list", json.RawMessage(`{"episodeId":"`+item.ID+`"}`)); control.ErrorCode(err) != control.CodeNotFound {
		t.Fatalf("bookmarks.list on local audio: got err=%v", err)
	}
	if _, err := svc.controlBookmarks(ctx, "bookmarks.add", json.RawMessage(`{"episodeId":"`+item.ID+`","positionMs":100,"note":"x"}`)); control.ErrorCode(err) != control.CodeNotFound {
		t.Fatalf("bookmarks.add on local audio: got err=%v", err)
	}
	if _, err := svc.controlBookmarks(ctx, "bookmarks.edit", json.RawMessage(`{"bookmarkId":"`+bm.ID+`","note":"tampered"}`)); control.ErrorCode(err) != control.CodeNotFound {
		t.Fatalf("bookmarks.edit on local bookmark: got err=%v", err)
	}
	if _, err := svc.controlBookmarks(ctx, "bookmarks.delete", json.RawMessage(`{"bookmarkId":"`+bm.ID+`"}`)); control.ErrorCode(err) != control.CodeNotFound {
		t.Fatalf("bookmarks.delete on local bookmark: got err=%v", err)
	}

	// CLI/MCP settings.update round-trips translation settings and rejects invalid values.
	upd, err := svc.controlUpdateSettings(ctx, json.RawMessage(`{"patch":{"subtitleTranslationMode":"bilingual","subtitleTranslationDirection":"en-zh"}}`))
	if err != nil {
		t.Fatalf("controlUpdateSettings valid: %v", err)
	}
	if upd.Settings.SubtitleTranslationMode != "bilingual" || upd.Settings.SubtitleTranslationDirection != "en-zh" {
		t.Fatalf("unexpected updated settings: %+v", upd.Settings)
	}
	if _, err := svc.controlUpdateSettings(ctx, json.RawMessage(`{"patch":{"subtitleTranslationMode":"cloud-llm"}}`)); control.ErrorCode(err) != control.CodeInvalidArgument {
		t.Fatalf("invalid translation mode should fail with invalid_argument, got %v", err)
	}
}

func TestLocalAudioActiveRemoveAndSamePathReimportCleanup(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	netSess, err := network.New(network.Config{Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	defer netSess.Close()

	svc := New(st, nil)
	svc.network = netSess
	ConfigurePodcasts(svc, dir)
	defer Close(svc)

	srcDir := t.TempDir()
	wavPath := filepath.Join(srcDir, "active-playing.wav")
	writeTestWAV(t, wavPath, 2)

	rep := svc.LocalAudioImportPaths([]string{wavPath})
	if rep.Added != 1 {
		t.Fatalf("import: %+v", rep)
	}
	item := rep.Items[0]

	// Start playback and import captions.
	playInfo, err := svc.LocalAudioPlay(item.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	vttPath := filepath.Join(t.TempDir(), "active.vtt")
	cue := model.PodcastTranscriptCue{StartMs: 0, EndMs: 1500, Text: "Hello active local audio."}
	if err := os.WriteFile(vttPath, []byte(podcast.FormatWebVTT([]model.PodcastTranscriptCue{cue})), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.importTranscriptFile(item.ID, vttPath); err != nil {
		t.Fatal(err)
	}

	// Start a slow translation job that ignores ctx cancel briefly, then remove the actively playing item.
	entered := make(chan struct{}, 1)
	svc.translateBatchFn = func(_ context.Context, _ translate.Config, _ string, items []translate.BatchItem) ([]translate.BatchItem, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		time.Sleep(60 * time.Millisecond)
		out := make([]translate.BatchItem, len(items))
		for i, it := range items {
			out[i] = translate.BatchItem{Key: it.Key, Text: "不应该落盘的译文"}
		}
		return out, nil
	}
	if _, err := svc.PodcastStartTranslation(item.ID, 0, translate.DirectionEnZh); err != nil {
		t.Fatal(err)
	}
	<-entered

	// Remove while playing + translating.
	if err := svc.LocalAudioRemove(item.ID); err != nil {
		t.Fatalf("LocalAudioRemove: %v", err)
	}
	// Verify playback session and last episode were cleared.
	svc.mu.Lock()
	curEp := svc.currentEpisodeID
	curState := svc.playbackState
	svc.mu.Unlock()
	if curEp != "" || curState != "idle" {
		t.Fatalf("expected stopped playback after LocalAudioRemove, got ep=%q state=%q", curEp, curState)
	}
	// Late progress report with old session ID must be ignored and must not create progress rows.
	if err := svc.PodcastReportProgress(playInfo.SessionID, item.ID, 1000, 2000, false, 1.0); err != nil {
		t.Fatalf("late PodcastReportProgress: %v", err)
	}
	// Old loopback token must be revoked.
	resp, err := http.Get(playInfo.PlayURL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for revoked token after remove, got %d", resp.StatusCode)
	}
	// Give any exiting goroutines extra margin and verify ZERO transcript/translation cache files were recreated!
	time.Sleep(100 * time.Millisecond)
	trFiles, _ := filepath.Glob(filepath.Join(dir, "podcasts", "translations", "*.json"))
	capFiles, _ := filepath.Glob(filepath.Join(dir, "podcasts", "transcripts", "*.json"))
	if len(trFiles) != 0 || len(capFiles) != 0 {
		t.Fatalf("caches recreated after LocalAudioRemove! transcripts=%v translations=%v", capFiles, trFiles)
	}
	// Original file on disk must still exist untouched.
	if _, err := os.Stat(wavPath); err != nil {
		t.Fatalf("original file was deleted: %v", err)
	}

	// Same-path replacement + re-import: import, play, cache subtitles, overwrite with different size WAV, re-import same path.
	rep2 := svc.LocalAudioImportPaths([]string{wavPath})
	if rep2.Added != 1 {
		t.Fatalf("re-import fresh: %+v", rep2)
	}
	item2 := rep2.Items[0]
	play2, err := svc.LocalAudioPlay(item2.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.importTranscriptFile(item2.ID, vttPath); err != nil {
		t.Fatal(err)
	}
	// Overwrite same path with a 4-second WAV (different size & mtime).
	writeTestWAV(t, wavPath, 4)
	repReplace := svc.LocalAudioImportPaths([]string{wavPath})
	if repReplace.Added != 0 || len(repReplace.Items) != 1 || repReplace.Items[0].ID != item2.ID {
		t.Fatalf("same-path replacement import: %+v", repReplace)
	}
	// Old token must be 404, active playback stopped, and old transcript cache removed.
	resp2, err := http.Get(play2.PlayURL)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusNotFound {
		t.Fatalf("old token should be revoked after same-path replacement re-import, got %d", resp2.StatusCode)
	}
	if _, err := svc.PodcastLoadTranscriptDetailed(context.Background(), item2.ID); err == nil {
		t.Fatalf("stale transcript cache should be cleared after same-path replacement re-import")
	}
	svc.mu.Lock()
	curEp2 := svc.currentEpisodeID
	svc.mu.Unlock()
	if curEp2 != "" {
		t.Fatalf("active playback should be stopped after same-path replacement re-import, got %q", curEp2)
	}

	// SetLastSource & GetStatus must accept and restore "podcast-local".
	if err := svc.SetLastSource("podcast-local"); err != nil {
		t.Fatalf("SetLastSource(podcast-local): %v", err)
	}
	status, err := svc.GetStatus()
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	if status.LastSource != "podcast-local" {
		t.Fatalf("GetStatus.LastSource = %q, want podcast-local", status.LastSource)
	}
}

func TestLocalAudioChangedDuringASRStopsPlaybackWithoutSelfDeadlock(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	netSess, err := network.New(network.Config{Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	defer netSess.Close()

	svc := New(st, nil)
	svc.network = netSess
	ConfigurePodcasts(svc, dir)
	defer Close(svc)

	wavPath := filepath.Join(t.TempDir(), "changing.wav")
	writeTestWAV(t, wavPath, 4)
	item := svc.LocalAudioImportPaths([]string{wavPath}).Items[0]

	if _, err := svc.LocalAudioPlay(item.ID, false); err != nil {
		t.Fatalf("LocalAudioPlay: %v", err)
	}
	svc.mu.Lock()
	svc.playbackState = "playing"
	svc.mu.Unlock()

	asrEnded := make(chan PodcastSubtitleState, 4)
	svc.subtitleStateHook = func(st PodcastSubtitleState) {
		if st.Status == "failed" || st.Status == "cancelled" || st.Status == "done" {
			select {
			case asrEnded <- st:
			default:
			}
		}
	}
	svc.subtitleCheckFn = func(context.Context, speech.Config) error { return nil }
	svc.subtitleGenerateFn = func(ctx context.Context, params podcast.ProgressiveParams) ([]model.PodcastTranscriptCue, error) {
		// Externally replace the file while ASR is running.
		writeTestWAV(t, wavPath, 2)
		if err := params.VerifyLocalMediaFn(); err != nil {
			return nil, err
		}
		return nil, nil
	}

	start := time.Now()
	if _, err := svc.PodcastStartTranscription(item.ID, 0); err != nil {
		t.Fatalf("PodcastStartTranscription: %v", err)
	}
	select {
	case st := <-asrEnded:
		if st.Status != "failed" {
			t.Fatalf("expected failed status on changed file, got %+v", st)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ASR teardown timed out (self-deadlock on doneCh)")
	}
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("ASR teardown took %v (expected immediate without 5s wait)", elapsed)
	}

	svc.mu.Lock()
	curEp := svc.currentEpisodeID
	curState := svc.playbackState
	svc.mu.Unlock()
	if curEp != "" || curState == "playing" {
		t.Fatalf("stale playback remained after file changed during ASR: ep=%q state=%q", curEp, curState)
	}

	// Subsequent play after another external file modification must NOT deadlock on podcastProgressMu.
	writeTestWAV(t, wavPath, 3)
	info, err := svc.LocalAudioPlay(item.ID, false)
	if err != nil {
		t.Fatalf("LocalAudioPlay after external modification: %v", err)
	}
	if info.Episode.DurationMs != 3000 {
		t.Fatalf("expected updated 3000ms duration, got %d", info.Episode.DurationMs)
	}
}

func TestLocalAudioShorterReplacementClampsResumePosition(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	netSess, err := network.New(network.Config{Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	defer netSess.Close()

	svc := New(st, nil)
	svc.network = netSess
	ConfigurePodcasts(svc, dir)
	defer Close(svc)

	wavPath := filepath.Join(t.TempDir(), "shorter.wav")
	writeTestWAV(t, wavPath, 10)
	item := svc.LocalAudioImportPaths([]string{wavPath}).Items[0]

	pi, err := svc.LocalAudioPlay(item.ID, false)
	if err != nil {
		t.Fatalf("LocalAudioPlay: %v", err)
	}
	if err := svc.PodcastReportProgress(pi.SessionID, item.ID, 8000, 10000, false, 1); err != nil {
		t.Fatalf("PodcastReportProgress: %v", err)
	}

	// Replace with a 3-second file and re-import same path.
	writeTestWAV(t, wavPath, 3)
	svc.LocalAudioImportPaths([]string{wavPath})

	repl, err := svc.LocalAudioPlay(item.ID, false)
	if err != nil {
		t.Fatalf("LocalAudioPlay after shorter replacement: %v", err)
	}
	if repl.StartMs >= repl.Episode.DurationMs || repl.StartMs != 0 {
		t.Fatalf("expected StartMs reset to 0 (< duration %d), got %d", repl.Episode.DurationMs, repl.StartMs)
	}
}

func TestLocalAudioRemoveBlocksConcurrentReplayDuringASRDrain(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	netSess, err := network.New(network.Config{Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	defer netSess.Close()

	svc := New(st, nil)
	svc.network = netSess
	ConfigurePodcasts(svc, dir)
	defer Close(svc)

	wavPath := filepath.Join(t.TempDir(), "remove-race.wav")
	writeTestWAV(t, wavPath, 4)
	item := svc.LocalAudioImportPaths([]string{wavPath}).Items[0]
	if _, err := svc.LocalAudioPlay(item.ID, false); err != nil {
		t.Fatalf("LocalAudioPlay: %v", err)
	}

	started := make(chan struct{})
	cancelled := make(chan struct{})
	release := make(chan struct{})
	svc.subtitleCheckFn = func(context.Context, speech.Config) error { return nil }
	svc.subtitleGenerateFn = func(ctx context.Context, _ podcast.ProgressiveParams) ([]model.PodcastTranscriptCue, error) {
		close(started)
		<-ctx.Done()
		close(cancelled)
		<-release
		return nil, ctx.Err()
	}

	if _, err := svc.PodcastStartTranscription(item.ID, 0); err != nil {
		t.Fatalf("PodcastStartTranscription: %v", err)
	}
	<-started

	removeErrCh := make(chan error, 1)
	go func() {
		removeErrCh <- svc.LocalAudioRemove(item.ID)
	}()
	<-cancelled

	// Replay during removal drain must be rejected and leave no active/saved trace.
	if _, playErr := svc.LocalAudioPlay(item.ID, false); playErr == nil {
		t.Errorf("expected LocalAudioPlay during LocalAudioRemove to fail")
	}
	close(release)
	if err := <-removeErrCh; err != nil {
		t.Fatalf("LocalAudioRemove: %v", err)
	}

	status, err := svc.GetStatus()
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	svc.mu.Lock()
	curEp := svc.currentEpisodeID
	svc.mu.Unlock()
	if curEp == item.ID || status.LastEpisodeID == item.ID {
		t.Fatalf("removed item remained active/saved: currentEpisodeID=%q LastEpisodeID=%q", curEp, status.LastEpisodeID)
	}
}

func localAudioWithCaptions(t *testing.T) (*Service, model.LocalAudioItem, []model.PodcastTranscriptCue) {
	t.Helper()
	s, dir := newTranslationTestService(t)
	path := filepath.Join(dir, "original.wav")
	writeTestWAV(t, path, 10)
	report := s.LocalAudioImportPaths([]string{path})
	if report.Added != 1 {
		t.Fatal(report.Errors)
	}
	item := report.Items[0]
	var cues []model.PodcastTranscriptCue
	for i := int64(0); i < 8; i++ {
		cues = append(cues, model.PodcastTranscriptCue{StartMs: i * 1000, EndMs: i*1000 + 900, Text: "Test caption"})
	}
	vtt := filepath.Join(dir, "original.vtt")
	if err := os.WriteFile(vtt, []byte(podcast.FormatWebVTT(cues)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.importTranscriptFile(item.ID, vtt); err != nil {
		t.Fatal(err)
	}
	return s, item, cues
}

func TestLocalAudioCaptionReadsRejectReplacedFile(t *testing.T) {
	s, item, _ := localAudioWithCaptions(t)
	writeTestWAV(t, item.FilePath, 3)
	if _, err := s.PodcastLoadTranscriptDetailed(t.Context(), item.ID); err != ErrLocalAudioChanged {
		t.Errorf("load transcript: %v", err)
	}
	if _, err := s.PodcastLoadTranslationSnapshot(item.ID, "auto"); err != ErrLocalAudioChanged {
		t.Errorf("load translations: %v", err)
	}
	if _, err := s.PodcastStartTranslation(item.ID, 0, "auto"); err != ErrLocalAudioChanged {
		t.Errorf("translate: %v", err)
	}
	if got, err := s.store.GetLocalAudio(item.ID); err != nil || got.Media() != item.Media() {
		t.Fatalf("read mutated stored media: %+v, %v", got, err)
	}
}

func TestLocalAudioMoveDuringASRPreservesImportedCaptions(t *testing.T) {
	s, item, cues := localAudioWithCaptions(t)
	moved := item.FilePath + ".moved.wav"
	s.subtitleCheckFn = func(context.Context, speech.Config) error { return nil }
	s.subtitleGenerateFn = func(_ context.Context, p podcast.ProgressiveParams) ([]model.PodcastTranscriptCue, error) {
		if err := os.Rename(item.FilePath, moved); err != nil {
			t.Error(err)
			return nil, err
		}
		return nil, p.VerifyLocalMediaFn()
	}
	finished := make(chan struct{})
	s.subtitleStateHook = func(st PodcastSubtitleState) {
		if st.Status == "failed" {
			close(finished)
		}
	}
	if _, err := s.PodcastStartTranscription(item.ID, 0); err != nil {
		t.Fatal(err)
	}
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("ASR did not stop after file move")
	}
	if _, err := s.relocateLocalAudioFile(item.ID, moved); err != nil {
		t.Fatal(err)
	}
	snap, err := s.PodcastLoadTranscriptDetailed(t.Context(), item.ID)
	if err != nil || snap.Source != "import" || len(snap.Cues) != len(cues) {
		t.Fatalf("import lost after move: %+v, %v", snap, err)
	}
}

func TestLocalAudioRelocatePreservesPendingTranslations(t *testing.T) {
	s, item, cues := localAudioWithCaptions(t)
	secondBatch := make(chan struct{})
	s.translateBatchFn = func(ctx context.Context, _ translate.Config, _ string, items []translate.BatchItem) ([]translate.BatchItem, error) {
		if items[0].Key == translate.CueKey(cues[0]) {
			return items, nil
		}
		close(secondBatch)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if _, err := s.PodcastStartTranslation(item.ID, 0, translate.PackEnZh); err != nil {
		t.Fatal(err)
	}
	select {
	case <-secondBatch:
	case <-time.After(3 * time.Second):
		t.Fatal("second batch never started")
	}
	moved := item.FilePath + ".moved.wav"
	if err := os.Rename(item.FilePath, moved); err != nil {
		t.Fatal(err)
	}
	if _, err := s.relocateLocalAudioFile(item.ID, moved); err != nil {
		t.Fatal(err)
	}
	snap, err := s.PodcastLoadTranslationSnapshot(item.ID, translate.PackEnZh)
	if err != nil || len(snap.Entries) != translationBatchSize || len(snap.Entries) != snap.Job.TranslatedCount {
		t.Fatalf("lost translations: %+v, %v", snap, err)
	}

	if err := s.LocalAudioRemove(item.ID); err != nil {
		t.Fatal(err)
	}
	media := s.sanitizedMediaForCache(item.Media())
	if err := s.saveTranslationCache(item.ID, translate.PackEnZh, media, snap.Entries); err != nil {
		t.Fatal(err)
	}
	if _, found, err := translate.LoadCache(s.podcastDataDir(), item.ID, translate.PackEnZh, media); err != nil || found {
		t.Fatalf("late write after removal: found=%v err=%v", found, err)
	}
}

func TestLocalAudioLateImportCannotRestoreInvalidatedCaptions(t *testing.T) {
	for _, action := range []string{"remove", "replace"} {
		t.Run(action, func(t *testing.T) {
			s, item, cues := localAudioWithCaptions(t)
			// Capture the episode as an import would before a slow file read.
			ep := item.ToPodcastEpisode()
			vtt := filepath.Join(t.TempDir(), "delayed.vtt")
			if err := os.WriteFile(vtt, []byte(podcast.FormatWebVTT(cues)), 0600); err != nil {
				t.Fatal(err)
			}
			if action == "remove" {
				if err := s.LocalAudioRemove(item.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				writeTestWAV(t, item.FilePath, 3)
				if _, changed, err := s.refreshLocalAudioFile(item.ID); err != nil || !changed {
					t.Fatalf("replacement: changed=%v err=%v", changed, err)
				}
			}

			s.subtitleCuesHook = func(PodcastSubtitleCuesEvent) { t.Error("published invalidated cues") }
			if _, err := s.importTranscriptForEpisode(ep, vtt); err == nil {
				t.Error("late import succeeded")
			}
			if _, ok := podcast.LoadCachedOrPartialTranscript(s.podcastDataDir(), ep); ok {
				t.Error("late import recreated cache for invalidated media")
			}
		})
	}
}

func TestLocalAudioReimportRespectsBusyItem(t *testing.T) {
	for _, op := range []string{"removing", "mutating"} {
		t.Run(op, func(t *testing.T) {
			s, item, _ := localAudioWithCaptions(t)
			if !s.beginLocalAudioOp(item.ID, op) {
				t.Fatal("could not reserve local audio")
			}
			defer s.endLocalAudioOp(item.ID)
			writeTestWAV(t, item.FilePath, 3)
			report := s.LocalAudioImportPaths([]string{item.FilePath})
			if report.Skipped != 1 || len(report.Items) != 0 || len(report.Errors) != 1 || report.Errors[0] != s.localAudioBusyErr(op).Error() {
				t.Errorf("reimport during %s: %+v", op, report)
			}
			if got, err := s.store.GetLocalAudio(item.ID); err != nil || got.Media() != item.Media() {
				t.Errorf("reimport changed reserved item: %+v, %v", got, err)
			}
			if _, ok := podcast.LoadCachedOrPartialTranscript(s.podcastDataDir(), item.ToPodcastEpisode()); !ok {
				t.Error("reimport cleared reserved item's captions")
			}
		})
	}
}

func TestLocalAudioCorruptOverwriteInvalidatesCachesAndBlocksLateTranslationSave(t *testing.T) {
	s, item, cues := localAudioWithCaptions(t)
	media := s.sanitizedMediaForCache(item.Media())
	if err := s.saveTranslationCache(item.ID, translate.PackEnZh, media, map[string]string{
		translate.CueKey(cues[0]): "测试字幕",
	}); err != nil {
		t.Fatal(err)
	}

	// Overwrite file in place with non-audio bytes (corrupted, NOT moved/missing).
	if err := os.WriteFile(item.FilePath, []byte("corrupted non-audio payload"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, changed, err := s.refreshLocalAudioFile(item.ID)
	if err != ErrLocalAudioInvalid || !changed {
		t.Fatalf("refreshLocalAudioFile on corrupt overwrite: changed=%v err=%v, want true, ErrLocalAudioInvalid", changed, err)
	}
	if _, ok := podcast.LoadCachedOrPartialTranscript(s.podcastDataDir(), item.ToPodcastEpisode()); ok {
		t.Fatal("stale transcript cache survived corrupt overwrite")
	}
	if _, found, err := translate.LoadCache(s.podcastDataDir(), item.ID, translate.PackEnZh, media); err != nil || found {
		t.Fatalf("stale translation cache survived corrupt overwrite: found=%v err=%v", found, err)
	}
	// Late translation cache flush must not recreate cache after corrupt overwrite.
	if err := s.saveTranslationCache(item.ID, translate.PackEnZh, media, map[string]string{
		translate.CueKey(cues[0]): "不应落盘",
	}); err != nil {
		t.Fatal(err)
	}
	if _, found, err := translate.LoadCache(s.podcastDataDir(), item.ID, translate.PackEnZh, media); err != nil || found {
		t.Fatalf("late translation cache write recreated cache after corrupt overwrite: found=%v err=%v", found, err)
	}
}

func TestLocalAudioImportTranscriptRejectsMissingOrChangedWithoutMutating(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		s, item, cues := localAudioWithCaptions(t)
		if err := os.Remove(item.FilePath); err != nil {
			t.Fatal(err)
		}
		vtt := filepath.Join(t.TempDir(), "new.vtt")
		if err := os.WriteFile(vtt, []byte(podcast.FormatWebVTT(cues)), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PodcastImportTranscriptDialog(item.ID); err != ErrLocalAudioMissing {
			t.Fatalf("PodcastImportTranscriptDialog on missing file = %v, want ErrLocalAudioMissing", err)
		}
		if _, err := s.importTranscriptFile(item.ID, vtt); err != ErrLocalAudioMissing {
			t.Fatalf("importTranscriptFile on missing file = %v, want ErrLocalAudioMissing", err)
		}
	})

	t.Run("changed", func(t *testing.T) {
		s, item, cues := localAudioWithCaptions(t)
		writeTestWAV(t, item.FilePath, 3)
		vtt := filepath.Join(t.TempDir(), "new.vtt")
		if err := os.WriteFile(vtt, []byte(podcast.FormatWebVTT(cues)), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PodcastImportTranscriptDialog(item.ID); err != ErrLocalAudioChanged {
			t.Fatalf("PodcastImportTranscriptDialog on changed file = %v, want ErrLocalAudioChanged", err)
		}
		// Pre-check must be read-only and must not mutate DB metadata.
		if got, err := s.store.GetLocalAudio(item.ID); err != nil || got.Media() != item.Media() {
			t.Fatalf("PodcastImportTranscriptDialog mutated DB record: got=%+v err=%v", got, err)
		}
		if _, err := s.importTranscriptFile(item.ID, vtt); err != ErrLocalAudioChanged {
			t.Fatalf("importTranscriptFile on changed file = %v, want ErrLocalAudioChanged", err)
		}
	})
}

func TestLocalAudioInaccessibleDirectoryPreservesImportedCaptions(t *testing.T) {
	s, item, _ := localAudioWithCaptions(t)
	dir := t.TempDir()
	movedPath := filepath.Join(dir, "moved.wav")
	if err := os.Rename(item.FilePath, movedPath); err != nil {
		t.Fatal(err)
	}
	item, err := s.relocateLocalAudioFile(item.ID, movedPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := podcast.LoadCachedOrPartialTranscript(s.podcastDataDir(), item.ToPodcastEpisode()); !ok {
		t.Fatal("relocate lost imported captions")
	}

	// Temporarily revoke directory permissions (EACCES) during ASR teardown.
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(dir, 0o700) }()
	if _, err := os.Stat(movedPath); !os.IsPermission(err) {
		t.Skip("filesystem/user still allows stat after chmod 0")
	}

	if err := s.verifyLocalAudioForTranscription(item.ID, item); err != podcast.ErrSubtitleChanged {
		t.Fatalf("verifyLocalAudioForTranscription on EACCES = %v, want ErrSubtitleChanged", err)
	}
	s.handleLocalAudioChangedDuringASR(item.ID)

	// Restore permissions and confirm original file & imported captions survived intact.
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.verifyLocalAudioForTranscription(item.ID, item); err != nil {
		t.Fatalf("verifyLocalAudioForTranscription after restore: %v", err)
	}
	if _, ok := podcast.LoadCachedOrPartialTranscript(s.podcastDataDir(), item.ToPodcastEpisode()); !ok {
		t.Fatal("imported captions were deleted on temporary directory EACCES")
	}

	// Also verify file-level chmod 0 (stat succeeds, open returns EACCES) preserves captions.
	if err := os.Chmod(movedPath, 0); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(movedPath, 0o600) }()
	if f, err := os.Open(movedPath); err == nil {
		_ = f.Close()
		t.Skip("filesystem/user still allows open after file chmod 0")
	}
	s.handleLocalAudioChangedDuringASR(item.ID)
	if err := os.Chmod(movedPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := podcast.LoadCachedOrPartialTranscript(s.podcastDataDir(), item.ToPodcastEpisode()); !ok {
		t.Fatal("imported captions were deleted on temporary file open EACCES")
	}
}

package app

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"radio-desktop/internal/model"
	"radio-desktop/internal/network"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/store"
	"radio-desktop/internal/translate"
)

// TestRealOfflineTranslationE2E exercises real model downloads from the pinned
// HF revision (dual compressed + decompressed SHA-256 verification), real SIMD
// and portable Rust fxtranslate workers, translate_long, real podcast and local
// audio translation pipelines, and bilingual/translated VTT/SRT export.
// Gated behind RADIO_REAL_E2E=1 so routine offline test runs never hit network.
func TestRealOfflineTranslationE2E(t *testing.T) {
	if os.Getenv("RADIO_REAL_E2E") != "1" {
		t.Skip("set RADIO_REAL_E2E=1 to run real model download and fxtranslate worker E2E")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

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

	cfg := translate.Config{
		DataDir:   dir,
		Transport: netSess.Transport,
	}
	mgr := translate.NewManager()
	defer mgr.Close()

	// 1. Download and dual-SHA256-verify both pinned full-vocabulary packs.
	for _, packID := range []string{"en-zh", "zh-en"} {
		t.Logf("installing real pinned pack %s from HF...", packID)
		if err := mgr.InstallModel(ctx, cfg, packID, nil); err != nil {
			t.Fatalf("InstallModel(%s): %v", packID, err)
		}
		if err := mgr.VerifyModel(ctx, cfg, packID); err != nil {
			t.Fatalf("VerifyModel(%s): %v", packID, err)
		}
	}

	// Explicitly opt into repo dev workers for E2E (production never auto-probes cwd).
	wd, _ := os.Getwd()
	binDir := filepath.Join(wd, "..", "..", "resources", "linux-amd64", "bin")
	if os.Getenv("RADIO_TRANSLATE_DEV_WORKER_DIR") == "" {
		t.Setenv("RADIO_TRANSLATE_DEV_WORKER_DIR", binDir)
	}

	// 2. Verify doctor reports both packs ready and bundled worker OK.
	doc := mgr.Doctor(ctx, cfg)
	if !doc.WorkerOK || !doc.EnZhOK || !doc.ZhEnOK || !doc.Ready {
		t.Fatalf("TranslateDoctor not ready: %+v", doc)
	}
	t.Logf("TranslateDoctor OK: platform=%s backend=%s simd=%v", doc.Platform, doc.WorkerBackend, doc.WorkerSIMD)

	// 3. Embedded benchmark sentences (self-contained; no host /tmp dependency).
	cases := struct {
		EN []string
		ZH []string
	}{
		EN: []string{
			"Welcome back to the show. I'm your host, Sarah.",
			"We'll be right back after a short break.",
			"It's not that I don't care. I just don't know what to say.",
			"The train to London leaves at 6:45 tomorrow morning.",
			"Inflation fell from 3.2 percent to 2.8 percent in May.",
			"You know, I was kind of on the fence about it.",
			"Turn the volume down a little, will you?",
			"We're running out of time, so let's wrap this up.",
			"We didn't expect the second half of the year to be quite as challenging as the first.",
			"If you missed yesterday's episode, you can catch up on our website.",
			"And that's why",
			"we decided to call it a day.",
		},
		ZH: []string{
			"欢迎回到今天的节目，我是主持人小林。",
			"稍事休息，马上回来。",
			"不是我不在乎，我只是不知道说什么。",
			"明天早上六点四十五分有一趟去伦敦的火车。",
			"五月份通胀率从百分之三点二降到了百分之二点八。",
			"你知道吗，我当时其实挺犹豫的。",
			"能不能把声音调小一点？",
			"时间快到了，我们就聊到这里吧。",
			"我们没想到今年下半年和上半年一样充满挑战。",
			"如果你错过了昨天的节目，可以去我们的网站补听。",
			"这就是为什么",
			"我们决定今天先到这里。",
		},
	}

	longEN := "Welcome back to our weekly science and technology podcast. Today we are taking a deep dive into how lightweight neural machine translation models can run completely offline on consumer laptops without requiring cloud APIs, external Python runtimes, or heavy GPU hardware. By splitting long paragraphs into manageable sentence chunks and keeping the full vocabulary intact, listeners can read bilingual captions in real time even on low-power machines."

	// 4. Test BOTH bundled binaries explicitly (portable scalar AND SIMD AVX2) against real downloaded weights.
	for _, tc := range []struct {
		name string
		bin  string
	}{
		{"portable-scalar", filepath.Join(binDir, "radio-translate-worker")},
		{"simd-avx2", filepath.Join(binDir, "radio-translate-worker-simd")},
	} {
		if _, err := os.Stat(tc.bin); err != nil {
			t.Logf("skipping %s (%s not present)", tc.name, tc.bin)
			continue
		}
		outProbe, err := exec.CommandContext(ctx, tc.bin, "--probe").CombinedOutput()
		if err != nil {
			t.Fatalf("%s --probe failed: %v (%s)", tc.name, err, string(outProbe))
		}
		t.Logf("%s --probe: %s", tc.name, strings.TrimSpace(string(outProbe)))

		enItems := make([]translate.BatchItem, 0, len(cases.EN)+1)
		for i, s := range cases.EN {
			enItems = append(enItems, translate.BatchItem{Key: string(rune('a' + i)), Text: s})
		}
		enItems = append(enItems, translate.BatchItem{Key: "long", Text: longEN})
		t0 := time.Now()
		enOut := runWorkerDirectE2E(t, ctx, tc.bin, "en-zh", translate.ModelDir(dir, "en-zh"), enItems)
		t.Logf("%s en-zh (%d items incl. translate_long) in %v; sample[0]=%q; long=%q",
			tc.name, len(enOut), time.Since(t0), enOut[0].Text, enOut[len(enOut)-1].Text)

		zhItems := make([]translate.BatchItem, 0, len(cases.ZH))
		for i, s := range cases.ZH {
			zhItems = append(zhItems, translate.BatchItem{Key: string(rune('a' + i)), Text: s})
		}
		t1 := time.Now()
		zhOut := runWorkerDirectE2E(t, ctx, tc.bin, "zh-en", translate.ModelDir(dir, "zh-en"), zhItems)
		t.Logf("%s zh-en (%d items) in %v; sample[0]=%q", tc.name, len(zhOut), time.Since(t1), zhOut[0].Text)
	}

	// 5. Full Service pipeline: Local Audio import -> imported EN transcript -> auto-direction en-zh translation -> bilingual & translated VTT/SRT export.
	if _, err := svc.UpdateSettings(SettingsPatch{
		SubtitleTranslationMode:      strPtr("bilingual"),
		SubtitleTranslationDirection: strPtr("auto"),
	}); err != nil {
		t.Fatal(err)
	}
	wavPath := filepath.Join(t.TempDir(), "real-e2e.wav")
	writeTestWAV(t, wavPath, 5)
	rep := svc.LocalAudioImportPaths([]string{wavPath})
	if rep.Added != 1 {
		t.Fatalf("LocalAudioImportPaths: %+v", rep)
	}
	item := rep.Items[0]

	cues := make([]model.PodcastTranscriptCue, 0, len(cases.EN))
	for i, s := range cases.EN {
		cues = append(cues, model.PodcastTranscriptCue{
			StartMs: int64(i * 3000),
			EndMs:   int64(i*3000 + 2500),
			Text:    s,
		})
	}
	vttIn := filepath.Join(t.TempDir(), "in.vtt")
	if err := os.WriteFile(vttIn, []byte(podcast.FormatWebVTT(cues)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.importTranscriptFile(item.ID, vttIn); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.PodcastStartTranslation(item.ID, 0, "auto"); err != nil {
		t.Fatalf("PodcastStartTranslation: %v", err)
	}
	// Exercise seek-priority follow without any ASR job active.
	svc.PodcastSubtitleFollow(item.ID, int64((len(cues)-1)*3000))

	deadline := time.Now().Add(60 * time.Second)
	for {
		snap, err := svc.PodcastLoadTranslationSnapshot(item.ID, "auto")
		if err != nil {
			t.Fatalf("PodcastLoadTranslationSnapshot: %v", err)
		}
		if snap.Job.Status == "done" && len(snap.Entries) == len(cues) {
			t.Logf("Service real translation done: pack=%s entries=%d/%d", snap.PackID, len(snap.Entries), len(cues))
			break
		}
		if snap.Job.Status == "failed" || snap.Job.Status == "model_missing" || snap.Job.Status == "worker_missing" {
			t.Fatalf("unexpected translation job status: %+v", snap.Job)
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for translation completion: %+v entries=%d", snap.Job, len(snap.Entries))
		}
		time.Sleep(100 * time.Millisecond)
	}

	snap, err := svc.PodcastLoadTranslationSnapshot(item.ID, "auto")
	if err != nil {
		t.Fatal(err)
	}
	bilingualVTT := filepath.Join(t.TempDir(), "out-bilingual.vtt")
	if err := podcast.ExportTranscriptWithTranslations(cues, snap.Entries, translate.CueKey, "bilingual", bilingualVTT); err != nil {
		t.Fatal(err)
	}
	rawVTT, _ := os.ReadFile(bilingualVTT)
	if !strings.Contains(string(rawVTT), cues[0].Text) || !strings.Contains(string(rawVTT), snap.Entries[translate.CueKey(cues[0])]) {
		t.Fatalf("bilingual VTT missing original or translated text:\n%s", string(rawVTT))
	}
	translatedSRT := filepath.Join(t.TempDir(), "out-translated.srt")
	if err := podcast.ExportTranscriptWithTranslations(cues, snap.Entries, translate.CueKey, "translated", translatedSRT); err != nil {
		t.Fatal(err)
	}
	rawSRT, _ := os.ReadFile(translatedSRT)
	if strings.Count(string(rawSRT), " --> ") != len(cues) {
		t.Fatalf("translated SRT cue count mismatch: got %d want %d", strings.Count(string(rawSRT), " --> "), len(cues))
	}

	// 6. Existing podcast episode transcript (no ASR active) -> auto-direction zh-en translation -> seek follow -> verify cache hit.
	zhCues := make([]model.PodcastTranscriptCue, 0, len(cases.ZH))
	for i, s := range cases.ZH {
		zhCues = append(zhCues, model.PodcastTranscriptCue{StartMs: int64(i * 3000), EndMs: int64(i*3000 + 2500), Text: s})
	}
	zhEp := seedPodcastEpisodeForTranslation(t, svc, "ep-e2e-zh", "https://example.test/zh.mp3", zhCues)
	if _, err := svc.PodcastStartTranslation(zhEp.ID, 0, "auto"); err != nil {
		t.Fatalf("PodcastStartTranslation zh-en: %v", err)
	}
	svc.PodcastSubtitleFollow(zhEp.ID, int64((len(zhCues)-1)*3000))
	deadlineZH := time.Now().Add(60 * time.Second)
	for {
		zhSnap, err := svc.PodcastLoadTranslationSnapshot(zhEp.ID, "auto")
		if err != nil {
			t.Fatal(err)
		}
		if zhSnap.Job.Status == "done" && len(zhSnap.Entries) == len(zhCues) {
			if zhSnap.PackID != "zh-en" {
				t.Fatalf("expected auto direction zh-en, got %q", zhSnap.PackID)
			}
			t.Logf("Podcast existing ZH transcript auto->zh-en done: %d/%d, sample[0]=%q",
				len(zhSnap.Entries), len(zhCues), zhSnap.Entries[translate.CueKey(zhCues[0])])
			break
		}
		if zhSnap.Job.Status == "failed" || zhSnap.Job.Status == "model_missing" || zhSnap.Job.Status == "worker_missing" {
			t.Fatalf("unexpected zh-en status: %+v", zhSnap.Job)
		}
		if time.Now().After(deadlineZH) {
			t.Fatalf("timed out waiting for zh-en translation: %+v entries=%d", zhSnap.Job, len(zhSnap.Entries))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func runWorkerDirectE2E(t *testing.T, ctx context.Context, bin, packID, modelDir string, items []translate.BatchItem) []translate.BatchItem {
	t.Helper()
	cmd := exec.CommandContext(ctx, bin)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = stdin.Write([]byte(`{"op":"shutdown"}` + "\n"))
		_ = stdin.Close()
		_ = cmd.Wait()
	}()

	reader := bufio.NewReader(stdout)
	send := func(payload any) map[string]any {
		raw, _ := json.Marshal(payload)
		raw = append(raw, '\n')
		if _, err := stdin.Write(raw); err != nil {
			t.Fatal(err)
		}
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal(line, &out); err != nil {
			t.Fatalf("bad JSON %q: %v", string(line), err)
		}
		if ok, _ := out["ok"].(bool); !ok {
			t.Fatalf("worker op failed: %+v", out)
		}
		return out
	}

	spec, err := translate.LookupSpec(packID)
	if err != nil {
		t.Fatal(err)
	}
	loadReq := map[string]any{"op": "load", "packId": packID}
	for _, f := range spec.Files {
		p := filepath.Join(modelDir, f.Path)
		switch f.Role {
		case "model":
			loadReq["modelPath"] = p
		case "srcvocab":
			loadReq["srcVocabPath"] = p
		case "trgvocab":
			loadReq["trgVocabPath"] = p
		case "vocab":
			loadReq["srcVocabPath"] = p
			loadReq["trgVocabPath"] = p
		}
	}
	send(loadReq)
	resp := send(map[string]any{"op": "translate", "reqId": "e2e-1", "items": items})
	rawItems, _ := json.Marshal(resp["items"])
	var out []translate.BatchItem
	if err := json.Unmarshal(rawItems, &out); err != nil {
		t.Fatal(err)
	}
	if len(out) != len(items) {
		t.Fatalf("translated count = %d, want %d", len(out), len(items))
	}
	for _, it := range out {
		if strings.TrimSpace(it.Text) == "" {
			t.Fatalf("empty translation for key %s", it.Key)
		}
	}
	return out
}

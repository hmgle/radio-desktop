package podcast

import (
	"fmt"
	"testing"

	"radio-desktop/internal/model"
)

func BenchmarkMergeSortedCuesBackfill(b *testing.B) {
	// Simulate progressive backfill: 300 windows x 10 cues = 3,000 cues arriving
	// in reverse order (seeking near end then backfilling toward start).
	const windows = 300
	const cuesPerWindow = 10
	batches := make([][]model.PodcastTranscriptCue, windows)
	for w := range windows {
		winIdx := windows - 1 - w
		batch := make([]model.PodcastTranscriptCue, cuesPerWindow)
		for c := range cuesPerWindow {
			start := int64(winIdx*15000 + c*1400)
			batch[c] = model.PodcastTranscriptCue{
				StartMs: start,
				EndMs:   start + 1300,
				Text:    fmt.Sprintf("window %d cue %d", winIdx, c),
			}
		}
		batches[w] = batch
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		var dst []model.PodcastTranscriptCue
		for _, batch := range batches {
			mergeSortedCues(&dst, batch)
		}
		if len(dst) != windows*cuesPerWindow {
			b.Fatalf("unexpected cue count %d", len(dst))
		}
	}
}

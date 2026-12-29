package podcast

import (
	"fmt"
	"net/url"
	"strings"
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

func BenchmarkParseFeed(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:itunes="http://www.itunes.com/dtds/podcast-1.0.dtd" xmlns:content="http://purl.org/rss/1.0/modules/content/" xmlns:podcast="https://podcastindex.org/namespace/1.0" xmlns:psc="http://podlove.org/simple-chapters">
<channel>
  <title>Tech &amp; Science Weekly</title>
  <link>https://example.test/show</link>
  <description><![CDATA[<p>Weekly deep dives into <b>systems</b>, compilers, and audio engineering.</p><ul><li>Open source</li><li>Hardware</li></ul>]]></description>
  <itunes:author>Jane Doe</itunes:author>
  <itunes:image href="https://example.test/cover.jpg"/>
`)
	for i := range 200 {
		fmt.Fprintf(&sb, `  <item>
    <guid>ep-%04d</guid>
    <title>Episode %d: Performance &amp; Architecture</title>
    <pubDate>Mon, 02 Jan 2026 15:04:05 +0000</pubDate>
    <itunes:duration>01:05:30</itunes:duration>
    <link>https://example.test/episodes/%d</link>
    <enclosure url="https://example.test/audio/ep-%04d.mp3" type="audio/mpeg" length="48000000"/>
    <podcast:transcript url="https://example.test/transcripts/ep-%04d.vtt" type="text/vtt" language="en"/>
    <psc:chapters version="1.2">
      <psc:chapter start="00:00:00.000" title="Intro"/>
      <psc:chapter start="00:15:00.000" title="Deep Dive"/>
    </psc:chapters>
    <content:encoded><![CDATA[<p>In episode %d we discuss <em>streaming parsers</em> and <a href="https://example.test/notes/%d">show notes</a>.</p><script>ignore()</script><ul><li>Zero DOM allocations</li><li>Value stacks</li><li>Fast HTML stripping</li></ul>]]></content:encoded>
  </item>
`, i, i, i, i, i, i, i)
	}
	sb.WriteString(`</channel></rss>`)
	raw := []byte(sb.String())
	base, _ := url.Parse("https://example.test/feed.xml")

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		prev, err := ParseFeed(raw, base)
		if err != nil || len(prev.Episodes) != 200 {
			b.Fatalf("ParseFeed: err=%v count=%d", err, len(prev.Episodes))
		}
	}
}

func BenchmarkTranscriptParseAndFormat(b *testing.B) {
	cues := make([]model.PodcastTranscriptCue, 2000)
	for i := range cues {
		start := int64(i * 3000)
		cues[i] = model.PodcastTranscriptCue{
			StartMs: start,
			EndMs:   start + 2500,
			Text:    fmt.Sprintf("Cue number %d discussing Go & performance <fast>.", i),
		}
	}
	vttBytes := []byte(FormatWebVTT(cues))

	b.Run("Parse", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			got, err := ParseTranscript(vttBytes)
			if err != nil || len(got) != len(cues) {
				b.Fatalf("ParseTranscript: %v %d", err, len(got))
			}
		}
	})
	b.Run("FormatVTT", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			out := FormatWebVTT(cues)
			if len(out) == 0 {
				b.Fatal("empty")
			}
		}
	})
}

func BenchmarkQueryAndReadCachedTranscript(b *testing.B) {
	dir := b.TempDir()
	ep := model.PodcastEpisode{
		ID:         "bench-ep",
		URL:        "https://example.test/ep.mp3",
		DurationMs: 10_000 * 1000,
	}
	cues := make([]model.PodcastTranscriptCue, 5000)
	for i := range cues {
		start := int64(i * 2000)
		cues[i] = model.PodcastTranscriptCue{
			StartMs: start,
			EndMs:   start + 1800,
			Text:    fmt.Sprintf("Transcript cue line %d with clear words.", i),
		}
	}
	if _, err := saveCachedTranscript(dir, ep, "import", cues); err != nil {
		b.Fatal(err)
	}
	from := int64(9_500_000)
	to := int64(9_530_000)

	b.Run("ReadCachedTranscript", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			res, ok := readCachedTranscript(dir, ep)
			if !ok || len(res.Cues) != len(cues) {
				b.Fatalf("readCachedTranscript: ok=%v len=%d", ok, len(res.Cues))
			}
		}
	})
	b.Run("QueryLateWindow", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			page, err := QueryCachedTranscript(dir, ep, TranscriptQuery{FromMs: &from, ToMs: &to, Limit: 20})
			if err != nil || len(page.Items) == 0 {
				b.Fatalf("QueryCachedTranscript: %v %+v", err, page)
			}
		}
	})
}

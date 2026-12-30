package control

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

type countingBackend struct {
	*fakeBackend
	statusCalls atomic.Int64
}

func (c *countingBackend) Status(ctx context.Context) (PlaybackStatus, error) {
	c.statusCalls.Add(1)
	return c.fakeBackend.Status(ctx)
}

func TestFollowIdleAndPausedDoNotPollAt1Hz(t *testing.T) {
	tr := newTestTransport(t, "follow-idle.sock")
	fb := newFakeBackend()
	fb.state = "idle"
	cb := &countingBackend{fakeBackend: fb}
	srv := NewServer(tr, cb, nil)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c1, c2 := NewClient(tr), NewClient(tr)
	defer c1.Close()
	defer c2.Close()

	got1 := make(chan PlaybackStatus, 4)
	got2 := make(chan PlaybackStatus, 4)
	go func() { _ = c1.FollowStatus(ctx, func(st PlaybackStatus) error { got1 <- st; return nil }) }()
	go func() { _ = c2.FollowStatus(ctx, func(st PlaybackStatus) error { got2 <- st; return nil }) }()

	select {
	case st := <-got1:
		if st.State != "idle" {
			t.Fatalf("expected idle, got %s", st.State)
		}
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for initial idle status")
	}
	select {
	case <-got2:
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for second subscriber initial status")
	}

	before := cb.statusCalls.Load()
	time.Sleep(1300 * time.Millisecond)
	after := cb.statusCalls.Load()
	if after != before {
		t.Fatalf("idle follow should not poll at 1Hz: calls went from %d to %d", before, after)
	}
}

func BenchmarkRPCRoundTrip(b *testing.B) {
	dir, err := os.MkdirTemp("/tmp", "rd-b-*")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = os.RemoveAll(dir) })
	tr, err := NewUnixTransport(filepath.Join(dir, "rpc.sock"), io.Discard)
	if err != nil {
		b.Fatal(err)
	}
	srv := NewServer(tr, newFakeBackend(), nil)
	if err := srv.Start(); err != nil {
		b.Fatal(err)
	}
	defer srv.Close()
	client := NewClient(tr)
	defer client.Close()
	ctx := b.Context()
	var st PlaybackStatus
	if _, err := client.Call(ctx, "status", nil, &st); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := client.Call(ctx, "status", nil, &st); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkMCPAllTools(b *testing.B) {
	m := &mcpServer{}
	_ = m.allTools()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if len(m.allTools()) == 0 {
			b.Fatal("empty tools")
		}
	}
}

func BenchmarkDecodeParams(b *testing.B) {
	raw := json.RawMessage(`{"query":"jazz","feedId":"feed-1","view":"inbox","status":"unplayed","downloadedOnly":true,"limit":50,"offset":10}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var p EpisodeSearchParams
		if err := DecodeParams(raw, &p); err != nil {
			b.Fatal(err)
		}
	}
}

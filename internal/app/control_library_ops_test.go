package app

import (
	"encoding/json"
	"slices"
	"testing"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
)

func TestControlLibraryOpsSaveMarkInboxAndQueueClear(t *testing.T) {
	s, _, episodes := setupPodcastTestService(t, []model.PodcastEpisode{
		{GUID: "g1", Title: "One", URL: "https://example.com/1.mp3", DurationMs: 90_000},
		{GUID: "g2", Title: "Two", URL: "https://example.com/2.mp3", DurationMs: 120_000},
	})
	ep1, ep2 := episodes[0].ID, episodes[1].ID
	h := ControlExtendedHandler(s)
	ctx := t.Context()

	// Save & unsave.
	raw, handled, err := h(ctx, "episodes.save", []byte(`{"episodeId":"`+ep1+`","saved":true}`))
	if err != nil || !handled {
		t.Fatalf("save failed: handled=%v err=%v", handled, err)
	}
	sr := raw.(control.EpisodeSaveResult)
	if !sr.Saved || !sr.Changed || sr.EpisodeID != ep1 {
		t.Fatalf("unexpected save result: %+v", sr)
	}
	raw, _, err = h(ctx, "episodes.save", []byte(`{"episodeId":"`+ep1+`","saved":true}`))
	if err != nil || raw.(control.EpisodeSaveResult).Changed {
		t.Fatalf("repeat save should be unchanged: %+v err=%v", raw, err)
	}
	if _, _, err := h(ctx, "episodes.save", []byte(`{"episodeId":"no-such-ep","saved":true}`)); control.ErrorCode(err) != control.CodeNotFound {
		t.Fatalf("expected not_found, got %v", err)
	}

	// Mark batch with one missing ID.
	markBody, _ := json.Marshal(map[string]any{"episodeIds": []string{ep1, ep2, "missing"}, "played": true})
	raw, _, err = h(ctx, "episodes.mark", markBody)
	if err != nil {
		t.Fatal(err)
	}
	mr := raw.(control.EpisodeMarkResult)
	if !mr.Played || mr.Requested != 3 || mr.Updated != 2 || !mr.Changed || !slices.Equal(mr.MissingIDs, []string{"missing"}) {
		t.Fatalf("unexpected mark result: %+v", mr)
	}

	// Dismiss inbox batch (seed via store refresh/inbox or verify idempotent path).
	dismissBody, _ := json.Marshal(map[string]any{"episodeIds": []string{ep1, "missing"}})
	raw, _, err = h(ctx, "episodes.dismiss_inbox", dismissBody)
	if err != nil {
		t.Fatal(err)
	}
	dr := raw.(control.EpisodeDismissInboxResult)
	if dr.Requested != 2 || !slices.Equal(dr.MissingIDs, []string{"missing"}) {
		t.Fatalf("unexpected dismiss result: %+v", dr)
	}

	// Queue clear (backend fallback when frontend is not ready, then via frontend bridge).
	if err := s.PodcastQueueAdd(ep1); err != nil {
		t.Fatal(err)
	}
	if err := s.PodcastQueueAdd(ep2); err != nil {
		t.Fatal(err)
	}
	raw, _, err = h(ctx, "queue.clear", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	qr := raw.(control.QueueClearResult)
	if qr.Action != "clear" || qr.Cleared != 2 || !qr.Changed || qr.Total != 0 {
		t.Fatalf("unexpected queue clear result: %+v", qr)
	}

	// Queue clear routed through frontend when ready.
	if err := s.PodcastQueueAdd(ep1); err != nil {
		t.Fatal(err)
	}
	var dispatched []string
	s.ensureControl().dispatchFn = func(req ControlFrontendRequest) error {
		dispatched = append(dispatched, req.Method)
		go func() {
			_ = s.PodcastQueueClear()
			s.RespondControlRequest(ControlFrontendResponse{RequestID: req.RequestID, OK: true, Accepted: true})
		}()
		return nil
	}
	s.SetControlFrontendReady(true)
	raw, _, err = h(ctx, "queue.clear", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	qr = raw.(control.QueueClearResult)
	if qr.Cleared != 1 || !qr.Changed || !slices.Equal(dispatched, []string{"queue.clear"}) {
		t.Fatalf("unexpected frontend queue clear: qr=%+v dispatched=%v", qr, dispatched)
	}
	q, err := s.store.ListPodcastQueue()
	if err != nil || len(q) != 0 {
		t.Fatalf("expected empty queue, got %d err=%v", len(q), err)
	}
}

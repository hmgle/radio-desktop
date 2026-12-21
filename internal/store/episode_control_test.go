package store

import (
	"slices"
	"testing"

	"radio-desktop/internal/model"
)

func seedLibraryTestEpisodes(t *testing.T, st *Store) (string, string) {
	t.Helper()
	_, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://example.com/lib.xml", Title: "Lib Show"},
		Episodes: []model.PodcastEpisode{
			{GUID: "g1", Title: "Ep 1", URL: "https://example.com/ep1.mp3", DurationMs: 120_000},
			{GUID: "g2", Title: "Ep 2", URL: "https://example.com/ep2.mp3", DurationMs: 180_000},
		},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	page, err := st.QuerySubscribedEpisodes(t.Context(), model.PodcastLibraryQuery{}, nil)
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("unexpected seeded episodes: %+v err=%v", page, err)
	}
	var ep1, ep2 string
	for _, item := range page.Items {
		if item.GUID == "g1" {
			ep1 = item.ID
		} else if item.GUID == "g2" {
			ep2 = item.ID
		}
	}
	if ep1 == "" || ep2 == "" {
		t.Fatalf("missing expected guids: %+v", page.Items)
	}
	return ep1, ep2
}

func TestSetPodcastEpisodeSavedIdempotentAndNotFound(t *testing.T) {
	st := testStore(t)
	ep1, _ := seedLibraryTestEpisodes(t, st)
	ctx := t.Context()

	if _, err := st.SetPodcastEpisodeSaved(ctx, "missing", true); err != ErrPodcastNotFound {
		t.Fatalf("expected ErrPodcastNotFound, got %v", err)
	}
	changed, err := st.SetPodcastEpisodeSaved(ctx, ep1, true)
	if err != nil || !changed {
		t.Fatalf("first save: changed=%v err=%v", changed, err)
	}
	changed, err = st.SetPodcastEpisodeSaved(ctx, ep1, true)
	if err != nil || changed {
		t.Fatalf("repeat save should be noop: changed=%v err=%v", changed, err)
	}
	saved, err := st.IsPodcastSaved(ep1)
	if err != nil || !saved {
		t.Fatalf("expected saved=true, got %v err=%v", saved, err)
	}
	changed, err = st.SetPodcastEpisodeSaved(ctx, ep1, false)
	if err != nil || !changed {
		t.Fatalf("unsave: changed=%v err=%v", changed, err)
	}
	changed, err = st.SetPodcastEpisodeSaved(ctx, ep1, false)
	if err != nil || changed {
		t.Fatalf("repeat unsave should be noop: changed=%v err=%v", changed, err)
	}
}

func TestMarkPodcastEpisodesWithReportAndDismissInbox(t *testing.T) {
	st := testStore(t)
	ep1, ep2 := seedLibraryTestEpisodes(t, st)
	ctx := t.Context()

	// Duplicate IDs and missing IDs are handled cleanly.
	rep, err := st.MarkPodcastEpisodesWithReport(ctx, []string{ep1, ep1, "missing", ep2}, true)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Requested != 3 || rep.Updated != 2 || !slices.Equal(rep.MissingIDs, []string{"missing"}) {
		t.Fatalf("unexpected mark report: %+v", rep)
	}
	detail, err := st.GetPodcastEpisode(ep1)
	if err != nil || !detail.Completed || detail.PositionMs != 120_000 {
		t.Fatalf("unexpected ep1 after mark played: %+v err=%v", detail, err)
	}
	// Repeating mark played is a no-op.
	rep, err = st.MarkPodcastEpisodesWithReport(ctx, []string{ep1}, true)
	if err != nil || rep.Updated != 0 {
		t.Fatalf("repeat mark played should be noop: %+v err=%v", rep, err)
	}
	// Marking unplayed resets progress to 0.
	rep, err = st.MarkPodcastEpisodesWithReport(ctx, []string{ep1}, false)
	if err != nil || rep.Updated != 1 {
		t.Fatalf("mark unplayed: %+v err=%v", rep, err)
	}
	detail, err = st.GetPodcastEpisode(ep1)
	if err != nil || detail.Completed || detail.PositionMs != 0 {
		t.Fatalf("unexpected ep1 after mark unplayed: %+v err=%v", detail, err)
	}

	// Ensure inbox rows exist before testing dismiss batch.
	if _, err := st.db.Exec("INSERT OR IGNORE INTO podcast_inbox(episode_id) VALUES(?)", ep1); err != nil {
		t.Fatal(err)
	}
	drep, err := st.DismissPodcastInboxBatch(ctx, []string{ep1, "missing", ep1})
	if err != nil {
		t.Fatal(err)
	}
	if drep.Requested != 2 || drep.Dismissed != 1 || !slices.Equal(drep.MissingIDs, []string{"missing"}) {
		t.Fatalf("unexpected dismiss report: %+v", drep)
	}
	drep, err = st.DismissPodcastInboxBatch(ctx, []string{ep1})
	if err != nil || drep.Dismissed != 0 || len(drep.MissingIDs) != 0 {
		t.Fatalf("repeat dismiss should be noop: %+v err=%v", drep, err)
	}

	// Clear queue with count.
	if err := st.PodcastQueueAdd(ep1); err != nil {
		t.Fatal(err)
	}
	if err := st.PodcastQueueAdd(ep2); err != nil {
		t.Fatal(err)
	}
	cleared, err := st.ClearPodcastQueueWithCount(ctx)
	if err != nil || cleared != 2 {
		t.Fatalf("cleared=%d err=%v", cleared, err)
	}
	cleared, err = st.ClearPodcastQueueWithCount(ctx)
	if err != nil || cleared != 0 {
		t.Fatalf("second clear=%d err=%v", cleared, err)
	}

	// Corrupted episode JSON fails the transaction rather than reporting as missing.
	if _, err := st.db.Exec("UPDATE podcast_episodes SET json = '{bad' WHERE id = ?", ep2); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MarkPodcastEpisodesWithReport(ctx, []string{ep1, ep2}, true); err == nil {
		t.Fatal("expected error on corrupted episode JSON")
	}
	afterFail, err := st.GetPodcastEpisode(ep1)
	if err != nil || afterFail.Completed {
		t.Fatalf("expected rolled-back ep1 to remain unplayed, got %+v err=%v", afterFail, err)
	}
}

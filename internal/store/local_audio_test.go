package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"radio-desktop/internal/model"
)

func TestSchemaV5ToV6MigrationAndDowngradeRejection(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "v5.db")
	// Build a genuine v5 database by initializing, then rolling schema version
	// back to 5 and dropping the v6 table before re-opening.
	seed, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.db.Exec("DROP TABLE local_audio_items; PRAGMA user_version = 5;"); err != nil {
		seed.Close()
		t.Fatal(err)
	}
	seed.Close()

	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open v5 db for v6 migration: %v", err)
	}
	var ver int
	if err := st.db.QueryRow("PRAGMA user_version").Scan(&ver); err != nil || ver != currentSchemaVersion {
		st.Close()
		t.Fatalf("user_version = %d (want %d), err = %v", ver, currentSchemaVersion, err)
	}
	// Verify v6 table exists after v5 -> v6 migration.
	var tbl string
	if err := st.db.QueryRow("SELECT name FROM sqlite_master WHERE type='table' AND name='local_audio_items'").Scan(&tbl); err != nil || tbl != "local_audio_items" {
		st.Close()
		t.Fatalf("local_audio_items missing after migration: %q %v", tbl, err)
	}
	// Simulate an older app rejecting a newer schema version.
	if _, err := st.db.Exec(fmt.Sprintf("PRAGMA user_version = %d", currentSchemaVersion+1)); err != nil {
		st.Close()
		t.Fatal(err)
	}
	st.Close()
	if _, err := Open(dbPath); err == nil {
		t.Fatalf("expected Open to reject newer schema version")
	}
}

func TestSchemaV9WithoutManagedMigratesToV10(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy_v9.db")
	// Build a database simulating an earlier v9 DB that had `origin` but lacked `managed`.
	seed, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.db.Exec(`DROP TABLE local_audio_items;` + schemaV6 + `
		ALTER TABLE local_audio_items ADD COLUMN origin TEXT NOT NULL DEFAULT 'imported';
		CREATE INDEX IF NOT EXISTS idx_local_audio_origin_added ON local_audio_items(origin, added_at DESC, id ASC);
		INSERT INTO local_audio_items (id, file_path, file_name, title, title_lower, added_at, origin)
		VALUES ('local:legacy1', '/tmp/legacy.m4a', 'legacy.m4a', 'Legacy Recording', 'legacy recording', '2026-12-31T00:00:00Z', 'recording');
		PRAGMA user_version = 9;
	`); err != nil {
		seed.Close()
		t.Fatal(err)
	}
	seed.Close()

	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open legacy v9 db for v10 migration: %v", err)
	}
	defer st.Close()

	var ver int
	if err := st.db.QueryRow("PRAGMA user_version").Scan(&ver); err != nil || ver != currentSchemaVersion {
		t.Fatalf("user_version = %d (want %d), err = %v", ver, currentSchemaVersion, err)
	}
	got, err := st.GetLocalAudio("local:legacy1")
	if err != nil {
		t.Fatalf("GetLocalAudio after v9->v10 migration: %v", err)
	}
	if got.Origin != model.LocalAudioOriginRecording || got.Managed {
		t.Fatalf("expected migrated legacy row origin=recording managed=false, got %+v", got)
	}
	// New managed recording upsert and list must also work seamlessly.
	item, created, _, err := st.UpsertLocalAudio(model.LocalAudioItem{
		FilePath: filepath.Join(t.TempDir(), "new.m4a"),
		FileName: "new.m4a",
		Title:    "New Managed Recording",
		Origin:   model.LocalAudioOriginRecording,
		Managed:  true,
	})
	if err != nil || !created || !item.Managed {
		t.Fatalf("UpsertLocalAudio managed: item=%+v created=%v err=%v", item, created, err)
	}
}

func TestLocalAudioProgressBookmarksQueueIsolationAndCleanDelete(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Seed one subscribed podcast episode in the queue to verify ListPodcastQueue
	// and PodcastQueueCount stay strictly consistent and isolated from local audio.
	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://example.test/p.xml", Title: "Podcast"},
		Episodes: []model.PodcastEpisode{
			{GUID: "g1", Title: "Pod Ep 1", URL: "https://cdn.example.test/1.mp3", DurationMs: 60_000},
		},
	}, "https://example.test/p.xml")
	if err != nil {
		t.Fatal(err)
	}
	podPage, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID, Limit: 10})
	if err != nil || len(podPage.Items) != 1 {
		t.Fatalf("QueryPodcastLibrary: %+v %v", podPage, err)
	}
	podEp := podPage.Items[0]
	if err := st.PodcastQueueAdd(podEp.ID); err != nil {
		t.Fatal(err)
	}

	item, created, mediaChanged, err := st.UpsertLocalAudio(model.LocalAudioItem{
		FilePath:   filepath.Join(t.TempDir(), "talk.wav"),
		FileName:   "talk.wav",
		Title:      "Engineering Talk",
		Mime:       "audio/wav",
		SizeBytes:  12345,
		MtimeNs:    999,
		DurationMs: 0, // exercise player-observed duration fallback
	})
	if err != nil || !created || mediaChanged || !model.IsLocalAudioID(item.ID) {
		t.Fatalf("UpsertLocalAudio: item=%+v created=%v mediaChanged=%v err=%v", item, created, mediaChanged, err)
	}

	// Queue refuses local audio IDs so ListPodcastQueue and PodcastQueueCount never diverge.
	if err := st.PodcastQueueAdd(item.ID); err == nil {
		t.Fatalf("expected PodcastQueueAdd to reject local audio ID")
	}
	qItems, err := st.ListPodcastQueue()
	if err != nil {
		t.Fatal(err)
	}
	qCount, err := st.PodcastQueueCount()
	if err != nil {
		t.Fatal(err)
	}
	if len(qItems) != 1 || qCount != 1 {
		t.Fatalf("queue mismatch: len=%d count=%d", len(qItems), qCount)
	}

	// Save progress + observed duration for local audio item.
	if err := st.SavePodcastProgress(item.ID, item.Media(), 15_000, 90_000, false); err != nil {
		t.Fatalf("SavePodcastProgress local: %v", err)
	}
	got, err := st.GetLocalAudio(item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.PositionMs != 15_000 || got.ObservedDurationMs != 90_000 || got.EffectiveDurationMs() != 90_000 {
		t.Fatalf("progress/observed duration not persisted: %+v", got)
	}

	// Bookmarks work seamlessly against local audio and validate against ObservedDurationMs.
	if _, err := st.CreateBookmark(context.Background(), item.ID, 120_000, "too far", BookmarkOptions{}); err == nil {
		t.Fatalf("expected out-of-range bookmark to be rejected")
	}
	bm, err := st.CreateBookmark(context.Background(), item.ID, 15_000, "Key insight", BookmarkOptions{})
	if err != nil || !bm.Changed {
		t.Fatalf("CreateBookmark local: %+v %v", bm, err)
	}
	bms, total, err := st.BookmarkPage(context.Background(), item.ID, 20, 0)
	if err != nil || total != 1 || len(bms) != 1 || bms[0].Note != "Key insight" {
		t.Fatalf("BookmarkPage local: %+v total=%d err=%v", bms, total, err)
	}

	// Podcast library views (all / continue / history) must remain zero-polluted.
	contPage, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "continue", Limit: 20})
	if err != nil || contPage.Total != 0 {
		t.Fatalf("podcast continue view polluted by local audio: %+v %v", contPage, err)
	}

	// Deleting local audio removes all associated rows with zero orphan residue.
	deleted, err := st.DeleteLocalAudio(item.ID)
	if err != nil || !deleted {
		t.Fatalf("DeleteLocalAudio: deleted=%v err=%v", deleted, err)
	}
	for _, table := range []string{"local_audio_items", "podcast_progress", "podcast_bookmarks", "podcast_history", "podcast_saved"} {
		var n int
		col := "episode_id"
		if table == "local_audio_items" {
			col = "id"
		}
		if err := st.db.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE "+col+" = ?", item.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("orphan rows left in %s after DeleteLocalAudio: %d", table, n)
		}
	}
}

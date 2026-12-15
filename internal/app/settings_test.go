package app

import (
	"path/filepath"
	"radio-desktop/internal/store"
	"testing"
	"time"
)

func TestSettingsDefaultsValidationAndPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "radio.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s := New(st, nil)
	if s.GetSettings() != defaultSettings() {
		t.Fatal("unexpected defaults")
	}
	if !s.GetSettings().PlaybackAnimations {
		t.Fatal("new installations should enable playback animations")
	}
	dark, invalid := "dark", "invalid"
	next, err := s.UpdateSettings(SettingsPatch{Appearance: &dark})
	if err != nil || next.Appearance != dark || next.Language != "system" {
		t.Fatalf("patch = %+v, %v", next, err)
	}
	if _, err = s.UpdateSettings(SettingsPatch{Language: &invalid}); err == nil {
		t.Fatal("accepted invalid language")
	}
	st.Close()
	st, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s = New(st, nil)
	if s.GetSettings().Appearance != dark {
		t.Fatal("lost settings after restart")
	}
	st.Close()
	en := "en"
	if _, err = s.UpdateSettings(SettingsPatch{Language: &en}); err == nil {
		t.Fatal("accepted failed write")
	}
	if s.GetSettings().Language != "system" {
		t.Fatal("failed write changed settings")
	}
}

func TestSettingsMissingFieldsAndCorruption(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, raw := range []string{`broken`, `null`, `{"version":2}`, `{"autoSyncDays":-1}`, `{"resume":"bad"}`} {
		if err := st.SetMeta("pref_settings", raw); err != nil {
			t.Fatal(err)
		}
		if got := loadSettings(st); got != defaultSettings() {
			t.Fatalf("%s => %+v", raw, got)
		}
	}
	st.SetMeta("pref_settings", `{"version":1,"appearance":"dark"}`)
	expected := defaultSettings()
	expected.Appearance = "dark"
	if loadSettings(st) != expected {
		t.Fatal("missing fields did not retain defaults")
	}
}

func TestStorageLimitAndSubtitleStyleSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "radio.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s := New(st, nil)
	got := s.GetSettings()
	if got.PodcastMaxStorageMB != 0 || got.SubtitleFontSize != 14 || got.SubtitleFontFamily != "system" {
		t.Fatalf("unexpected defaults: %+v", got)
	}

	limit := 2048
	size := 20
	serif := "serif"
	updated, err := s.UpdateSettings(SettingsPatch{
		PodcastMaxStorageMB: &limit,
		SubtitleFontSize:    &size,
		SubtitleFontFamily:  &serif,
	})
	if err != nil {
		t.Fatalf("UpdateSettings valid patch: %v", err)
	}
	if updated.PodcastMaxStorageMB != 2048 || updated.SubtitleFontSize != 20 || updated.SubtitleFontFamily != "serif" {
		t.Fatalf("updated = %+v", updated)
	}

	neg := -1
	huge := 2_000_000
	tooSmall := 10
	tooBig := 30
	badFont := "comic-sans"
	for _, patch := range []SettingsPatch{
		{PodcastMaxStorageMB: &neg},
		{PodcastMaxStorageMB: &huge},
		{SubtitleFontSize: &tooSmall},
		{SubtitleFontSize: &tooBig},
		{SubtitleFontFamily: &badFont},
	} {
		if _, err := s.UpdateSettings(patch); err == nil {
			t.Fatalf("accepted invalid patch %+v", patch)
		}
	}

	st.Close()
	st, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s = New(st, nil)
	reloaded := s.GetSettings()
	if reloaded.PodcastMaxStorageMB != 2048 || reloaded.SubtitleFontSize != 20 || reloaded.SubtitleFontFamily != "serif" {
		t.Fatalf("lost settings after reload: %+v", reloaded)
	}
}

func TestPlaybackAnimationPreferenceUpgradeAndPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "radio.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	// Existing preferences have no animation field. Upgrades keep the
	// listener's preferences and enable low-frequency motion by default.
	if err := st.SetMeta("pref_settings", `{"version":1,"appearance":"dark","autoSyncDays":0}`); err != nil {
		t.Fatal(err)
	}
	s := New(st, nil)
	if got := s.GetSettings(); !got.PlaybackAnimations || got.Appearance != "dark" || got.AutoSyncDays != 0 {
		t.Fatalf("upgraded settings = %+v", got)
	}
	enabled := true
	if _, err := s.UpdateSettings(SettingsPatch{PlaybackAnimations: &enabled}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	st, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s = New(st, nil)
	if !s.GetSettings().PlaybackAnimations {
		t.Fatal("lost animation preference after restart")
	}
	disabled := false
	got, err := s.UpdateSettings(SettingsPatch{PlaybackAnimations: &disabled})
	if err != nil || got.PlaybackAnimations || got.Appearance != "dark" || got.AutoSyncDays != 0 {
		t.Fatalf("disable animations = %+v, %v", got, err)
	}
	if loadSettings(st).PlaybackAnimations {
		t.Fatal("explicit false patch was not persisted")
	}
	st.Close()
	if _, err := s.UpdateSettings(SettingsPatch{PlaybackAnimations: &enabled}); err == nil {
		t.Fatal("accepted a failed write")
	}
	if s.GetSettings().PlaybackAnimations {
		t.Fatal("failed write changed the active preference")
	}
}

func TestStartupSyncPolicy(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		size, days int
		last       time.Time
		want       bool
	}{
		{0, 0, now, true},
		{1, 0, time.Time{}, false},
		{1, 7, now.Add(-8 * 24 * time.Hour), true},
		{1, 7, now.Add(-6 * 24 * time.Hour), false},
	} {
		if got := shouldStartupSync(tc.size, tc.last, tc.days, now); got != tc.want {
			t.Fatalf("%+v => %v", tc, got)
		}
	}
}

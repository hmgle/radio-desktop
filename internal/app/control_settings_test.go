package app

import (
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"radio-desktop/internal/control"
)

func TestControlSettings(t *testing.T) {
	s := agentService(t)
	h := ControlExtendedHandler(s)
	old := s.GetSettings()
	for _, body := range []string{`{}`, `{"patch":null}`, `{"patch":{}}`, `{"patch":{"unknown":1}}`, `{"patch":{"language":null}}`,
		`{"patch":{"proxyMode":"manual"}}`, `{"patch":{"proxyURL":"https://private:bad"}}`, `{"patch":{"podcastDownloadDir":"bad\u0000dir"}}`,
		`{"patch":{"appearance":"dark","podcastSpeed":4}}`, `{"patch":{"playbackAnimations":1}}`, `{"patch":{"zenFontScale":20}}`} {
		if _, _, err := h(t.Context(), "settings.update", []byte(body)); control.ErrorCode(err) != control.CodeInvalidArgument || old != s.GetSettings() {
			t.Fatal(body, err)
		}
	}
	notify := 0
	s.OnSettingsChange = func(next Settings) {
		notify++
		if next != s.GetSettings() || next != loadSettings(s.store) {
			t.Error("notification before persistence")
		}
	}
	body := `{"patch":{"proxyMode":"manual","proxyURL":" http://localhost:8888 ","podcastDownloadDir":"/tmp/new","podcastCountry":"us","subtitleUvPath":"/path/to/uv","subtitleFfmpegPath":"/path/to/ffmpeg","subtitleModel":"sensevoice-small-yue-int8","playbackAnimations":false,"podcastRefreshHours":0}}`
	res, err := s.controlUpdateSettings(t.Context(), []byte(body))
	if err != nil || !res.RestartRequired || !slices.Equal(res.RestartRequiredFields, []string{"proxyMode", "proxyURL"}) || !slices.Equal(res.ChangedFields, []string{"playbackAnimations", "podcastCountry", "podcastDownloadDir", "podcastRefreshHours", "proxyMode", "proxyURL", "subtitleFfmpegPath", "subtitleLanguage", "subtitleModel", "subtitleUvPath"}) {
		t.Fatal(res, err)
	}
	if res.Settings.PodcastCountry != "US" || res.Settings.ProxyURL != "http://localhost:8888" || res.Settings.SubtitleLanguage != "yue" || res.Settings.SubtitleUvPath != "/path/to/uv" || res.Settings.SubtitleFfmpegPath != "/path/to/ffmpeg" || res.Settings.PodcastDownloadDir != "/tmp/new" {
		t.Fatal(res)
	}
	again, err := s.controlUpdateSettings(t.Context(), []byte(body))
	if err != nil || again.RestartRequired || again.ChangedFields == nil || len(again.ChangedFields) != 0 || again.RestartRequiredFields == nil || len(again.RestartRequiredFields) != 0 || notify != 1 {
		t.Fatal(again, err, notify)
	}
	out, _, err := h(t.Context(), "settings.get", nil)
	if err != nil || out != res.Settings {
		t.Fatal(out, err)
	}
	// Every field returned by get must be accepted in a round trip.
	raw, _ := json.Marshal(map[string]any{"patch": out})
	if _, _, err := h(t.Context(), "settings.update", raw); err != nil {
		t.Fatal(err)
	}
	s.OnSettingsChange = nil
	var wg sync.WaitGroup
	for k, v := range map[string]any{"language": "en", "appearance": "dark", "proxyMode": "direct", "zenKeepAwake": true} {
		wg.Go(func() {
			data, _ := json.Marshal(map[string]any{"patch": map[string]any{k: v}})
			got, err := s.controlUpdateSettings(t.Context(), data)
			if err != nil || !slices.Equal(got.ChangedFields, []string{k}) || got.RestartRequired != (k == "proxyMode") {
				t.Error(got, err)
			}
		})
	}
	wg.Wait()
}

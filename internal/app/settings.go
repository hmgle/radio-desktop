package app

import (
	"encoding/json"
	"errors"
	"log"
	"strings"

	"github.com/egoist/mygo"
	"radio-desktop/internal/liveaudio"
	"radio-desktop/internal/model"
	"radio-desktop/internal/network"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/speech"
	"radio-desktop/internal/store"
	"radio-desktop/internal/translate"
)

// Settings contains the listener's persistent preferences. Volume stays in
// its existing preference so upgrades retain the last listening level.
type Settings struct {
	Language                     string  `json:"language"`
	Appearance                   string  `json:"appearance"`
	Resume                       string  `json:"resume"`
	AutoSyncDays                 int     `json:"autoSyncDays"`
	CloseBehavior                string  `json:"closeBehavior"`
	PlaybackAnimations           bool    `json:"playbackAnimations"`
	ProxyMode                    string  `json:"proxyMode"`
	ProxyURL                     string  `json:"proxyURL"`
	PodcastCountry               string  `json:"podcastCountry"`
	PodcastRefreshHours          int     `json:"podcastRefreshHours"`
	PodcastSpeed                 float64 `json:"podcastSpeed"`
	PodcastAutoNext              bool    `json:"podcastAutoNext"`
	PodcastDownloadDir           string  `json:"podcastDownloadDir"`
	PodcastMaxStorageMB          int     `json:"podcastMaxStorageMB"`
	SubtitleModel                string  `json:"subtitleModel"`
	SubtitleLanguage             string  `json:"subtitleLanguage"`
	SubtitleThreads              int     `json:"subtitleThreads"`
	SubtitleMaxSegmentSecs       int     `json:"subtitleMaxSegmentSecs"`
	SubtitleVADProfile           string  `json:"subtitleVADProfile"`
	SubtitleModelMirror          string  `json:"subtitleModelMirror"`
	SubtitleUvPath               string  `json:"subtitleUvPath"`
	SubtitleFfmpegPath           string  `json:"subtitleFfmpegPath"`
	SubtitleShowBar              bool    `json:"subtitleShowBar"`
	SubtitleWordHighlight        bool    `json:"subtitleWordHighlight"`
	SubtitleFontSize             int     `json:"subtitleFontSize"`
	SubtitleFontFamily           string  `json:"subtitleFontFamily"`
	SubtitleTranslationMode      string  `json:"subtitleTranslationMode"`
	SubtitleTranslationDirection string  `json:"subtitleTranslationDirection"`
	TranslationModelMirror       string  `json:"translationModelMirror"`
	CaptionOverlayEnabled        bool    `json:"captionOverlayEnabled"`
	CaptionOverlayLocked         bool    `json:"captionOverlayLocked"`
	CaptionOverlayFontSize       int     `json:"captionOverlayFontSize"`
	CaptionOverlayOpacity        int     `json:"captionOverlayOpacity"`
	CaptionOverlayBackground     string  `json:"captionOverlayBackground"`
	CaptionOverlayLines          string  `json:"captionOverlayLines"`
	CaptionOverlayToggleShortcut string  `json:"captionOverlayToggleShortcut"`
	CaptionOverlayLockShortcut   string  `json:"captionOverlayLockShortcut"`
	ZenFontScale                 int     `json:"zenFontScale"`
	ZenKeepAwake                 bool    `json:"zenKeepAwake"`
	LiveSubtitleEnabled          bool    `json:"liveSubtitleEnabled"`
	LiveSubtitleDelaySecs        int     `json:"liveSubtitleDelaySecs"`
	LiveSubtitlePauseBufferSecs  int     `json:"liveSubtitlePauseBufferSecs"`
	LiveSubtitleModel            string  `json:"liveSubtitleModel"`
}

// SettingsPatch is shared by the GUI and local control clients.
type SettingsPatch = model.SettingsPatch

type savedSettings struct {
	Version int `json:"version"`
	Settings
}

var errInvalidSettings = errors.New("radio:invalidSettings")

var EventSettingsChanged = mygo.NewEvent[Settings]("settingsChanged")

func defaultSettings() Settings {
	return Settings{
		Language:                     "system",
		Appearance:                   "system",
		Resume:                       "selection",
		AutoSyncDays:                 7,
		CloseBehavior:                "hide",
		PlaybackAnimations:           true,
		ProxyMode:                    "auto",
		PodcastRefreshHours:          6,
		PodcastSpeed:                 1.0,
		SubtitleModel:                speech.DefaultModelID,
		SubtitleLanguage:             speech.DefaultLanguage,
		SubtitleThreads:              0,
		SubtitleMaxSegmentSecs:       speech.DefaultMaxSegmentSecs,
		SubtitleVADProfile:           speech.DefaultVADProfile,
		SubtitleUvPath:               "uv",
		SubtitleFfmpegPath:           "ffmpeg",
		SubtitleWordHighlight:        false,
		SubtitleFontSize:             14,
		SubtitleFontFamily:           "system",
		SubtitleTranslationMode:      translate.ModeOff,
		SubtitleTranslationDirection: translate.DirectionAuto,
		TranslationModelMirror:       "",
		CaptionOverlayEnabled:        false,
		CaptionOverlayLocked:         false,
		CaptionOverlayFontSize:       28,
		CaptionOverlayOpacity:        90,
		CaptionOverlayBackground:     "translucent",
		CaptionOverlayLines:          "currentNext",
		CaptionOverlayToggleShortcut: "",
		CaptionOverlayLockShortcut:   "",
		ZenFontScale:                 100,
		ZenKeepAwake:                 false,
		LiveSubtitleEnabled:          false,
		LiveSubtitleDelaySecs:        liveaudio.DefaultDelaySecs,
		LiveSubtitlePauseBufferSecs:  liveaudio.DefaultPauseBufferSecs,
		LiveSubtitleModel:            "",
	}
}

func loadSettings(st *store.Store) Settings {
	defaults := defaultSettings()
	if st == nil {
		return defaults
	}
	raw, ok, err := st.GetMeta("pref_settings")
	if err != nil {
		log.Printf("load settings: %v", err)
		return defaults
	}
	if !ok {
		return defaults
	}
	saved := savedSettings{Version: 1, Settings: defaults}
	if err := json.Unmarshal([]byte(raw), &saved); err != nil || saved.Version != 1 {
		log.Printf("invalid settings; using defaults")
		return defaults
	}
	// Normalize values from earlier schema revisions before validating.
	if saved.SubtitleMaxSegmentSecs > speech.MaxSegmentSecs && saved.SubtitleMaxSegmentSecs <= 20 {
		saved.SubtitleMaxSegmentSecs = speech.MaxSegmentSecs
	}
	if saved.SubtitleModel == "sensevoice-small-yue-int8" {
		saved.SubtitleModel = speech.DefaultModelID
		// Legacy Cantonese-only model always targeted Cantonese; preserve/normalize to yue.
		saved.SubtitleLanguage = "yue"
	}
	if saved.LiveSubtitleModel == "sensevoice-small-yue-int8" {
		// Migrate explicitly to default SenseVoice instead of "" so users with
		// global Qwen3 do not accidentally switch live radio onto slow Qwen3.
		saved.LiveSubtitleModel = speech.DefaultModelID
	}
	if strings.TrimSpace(saved.SubtitleVADProfile) == "" {
		saved.SubtitleVADProfile = speech.DefaultVADProfile
	}
	if saved.LiveSubtitleDelaySecs == 0 {
		saved.LiveSubtitleDelaySecs = liveaudio.DefaultDelaySecs
	}
	if saved.LiveSubtitlePauseBufferSecs == 0 {
		saved.LiveSubtitlePauseBufferSecs = liveaudio.DefaultPauseBufferSecs
	}
	if saved.validate() != nil {
		log.Printf("invalid settings; using defaults")
		return defaults
	}
	return saved.Settings
}

func inSet(v string, allowed ...string) bool {
	for _, a := range allowed {
		if v == a {
			return true
		}
	}
	return false
}

func inRange(v, lo, hi int) bool { return v >= lo && v <= hi }

func (v Settings) validate() error {
	for _, path := range []string{v.PodcastDownloadDir, v.SubtitleUvPath, v.SubtitleFfmpegPath} {
		if strings.ContainsRune(path, 0) {
			return errInvalidSettings
		}
	}
	if !inSet(v.Language, "system", "en", "zh-CN") ||
		!inSet(v.Appearance, "system", "light", "dark") ||
		!inSet(v.Resume, "off", "selection", "play") ||
		!inSet(v.CloseBehavior, "hide", "quit") ||
		!inSet(v.SubtitleFontFamily, "system", "serif", "mono") ||
		!inSet(v.CaptionOverlayBackground, "none", "translucent", "solid") ||
		!inSet(v.CaptionOverlayLines, "current", "currentNext", "prevCurrent") ||
		!inRange(v.AutoSyncDays, 0, 365) ||
		!inRange(v.PodcastRefreshHours, 0, 168) ||
		!inRange(v.PodcastMaxStorageMB, 0, 1_048_576) ||
		!inRange(v.SubtitleThreads, 0, speech.MaxThreads) ||
		!inRange(v.SubtitleMaxSegmentSecs, speech.MinSegmentSecs, speech.MaxSegmentSecs) ||
		!inRange(v.SubtitleFontSize, 12, 24) ||
		!inRange(v.CaptionOverlayFontSize, 16, 64) ||
		!inRange(v.CaptionOverlayOpacity, 20, 100) ||
		!inRange(v.ZenFontScale, 75, 200) ||
		!inRange(v.LiveSubtitleDelaySecs, liveaudio.MinDelaySecs, liveaudio.MaxDelaySecs) ||
		!inRange(v.LiveSubtitlePauseBufferSecs, liveaudio.MinPauseBufferSecs, liveaudio.MaxPauseBufferSecs) ||
		!model.ValidPodcastSpeed(v.PodcastSpeed) ||
		len(v.CaptionOverlayToggleShortcut) > 64 || len(v.CaptionOverlayLockShortcut) > 64 {
		return errInvalidSettings
	}
	if v.PodcastCountry != "" {
		if _, err := podcast.NormalizeCountry(v.PodcastCountry, ""); err != nil {
			return errInvalidSettings
		}
	}
	if speech.ValidateModel(v.SubtitleModel) != nil ||
		(v.LiveSubtitleModel != "" && speech.ValidateModel(v.LiveSubtitleModel) != nil) ||
		speech.ValidateLanguage(v.SubtitleModel, v.SubtitleLanguage) != nil ||
		v.SubtitleVADProfile == "" ||
		speech.ValidateVADProfile(v.SubtitleVADProfile) != nil ||
		speech.ValidateMirrorURL(v.SubtitleModelMirror) != nil ||
		!translate.ValidateMode(v.SubtitleTranslationMode) ||
		!translate.ValidateDirection(v.SubtitleTranslationDirection) ||
		translate.ValidateMirror(v.TranslationModelMirror) != nil {
		return errInvalidSettings
	}
	return (network.Config{Mode: v.ProxyMode, URL: v.ProxyURL}).Validate()
}

func applyPtr[T any](dst *T, src *T) {
	if src != nil {
		*dst = *src
	}
}

func applyTrim(dst *string, src *string, fallback string) {
	if src == nil {
		return
	}
	if v := strings.TrimSpace(*src); v != "" {
		*dst = v
	} else {
		*dst = fallback
	}
}

// GetSettings returns the current persisted settings.
func (s *Service) GetSettings() Settings {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	return s.settings
}

// UpdateSettings persists a validated patch before publishing it. Failed
// writes leave the previous settings active.
func (s *Service) UpdateSettings(p SettingsPatch) (Settings, error) {
	_, next, err := s.updateSettings(p)
	return next, err
}

// Capture both snapshots under the same lock so a concurrent GUI update
// cannot appear in the delta reported to a control client.
func (s *Service) updateSettings(p SettingsPatch) (Settings, Settings, error) {
	s.settingsMu.Lock()
	before := s.settings
	next, err := s.persistSettingsLocked(p)
	if err != nil || next == before {
		s.settingsMu.Unlock()
		return before, before, err
	}

	// The first writer drains notifications in commit order. A concurrent
	// or reentrant writer must never wait for a callback on the UI thread.
	s.settingsPending = append(s.settingsPending, next)
	if len(s.settingsPending) == 1 {
		prev := before
		for len(s.settingsPending) > 0 {
			current := s.settingsPending[0]
			s.settingsMu.Unlock()
			s.notifySettings(prev, current)
			s.settingsMu.Lock()
			s.settingsPending = s.settingsPending[1:]
			prev = current
		}
		s.settingsPending = nil
	}
	s.settingsMu.Unlock()
	return before, next, nil
}

func (s *Service) persistSettingsLocked(p SettingsPatch) (Settings, error) {
	before := s.settings
	next := before
	applyPtr(&next.Language, p.Language)
	applyPtr(&next.Appearance, p.Appearance)
	applyPtr(&next.Resume, p.Resume)
	applyPtr(&next.AutoSyncDays, p.AutoSyncDays)
	applyPtr(&next.CloseBehavior, p.CloseBehavior)
	applyPtr(&next.PlaybackAnimations, p.PlaybackAnimations)
	applyPtr(&next.ProxyMode, p.ProxyMode)
	applyTrim(&next.ProxyURL, p.ProxyURL, "")
	if p.PodcastCountry != nil {
		next.PodcastCountry = strings.ToUpper(strings.TrimSpace(*p.PodcastCountry))
	}
	applyPtr(&next.PodcastRefreshHours, p.PodcastRefreshHours)
	applyPtr(&next.PodcastSpeed, p.PodcastSpeed)
	applyPtr(&next.PodcastAutoNext, p.PodcastAutoNext)
	applyTrim(&next.PodcastDownloadDir, p.PodcastDownloadDir, "")
	applyPtr(&next.PodcastMaxStorageMB, p.PodcastMaxStorageMB)
	if p.SubtitleModel != nil {
		next.SubtitleModel = strings.TrimSpace(*p.SubtitleModel)
		if p.SubtitleLanguage == nil && next.SubtitleModel == "qwen3-asr-0.6b-int8" {
			next.SubtitleLanguage = "auto"
		}
	}
	applyTrim(&next.SubtitleLanguage, p.SubtitleLanguage, "")
	applyPtr(&next.SubtitleThreads, p.SubtitleThreads)
	applyPtr(&next.SubtitleMaxSegmentSecs, p.SubtitleMaxSegmentSecs)
	applyTrim(&next.SubtitleVADProfile, p.SubtitleVADProfile, speech.DefaultVADProfile)
	applyTrim(&next.SubtitleModelMirror, p.SubtitleModelMirror, "")
	applyTrim(&next.SubtitleUvPath, p.SubtitleUvPath, "uv")
	applyTrim(&next.SubtitleFfmpegPath, p.SubtitleFfmpegPath, "ffmpeg")
	applyPtr(&next.SubtitleShowBar, p.SubtitleShowBar)
	applyPtr(&next.SubtitleWordHighlight, p.SubtitleWordHighlight)
	applyPtr(&next.SubtitleFontSize, p.SubtitleFontSize)
	applyTrim(&next.SubtitleFontFamily, p.SubtitleFontFamily, "")
	applyTrim(&next.SubtitleTranslationMode, p.SubtitleTranslationMode, translate.ModeOff)
	applyTrim(&next.SubtitleTranslationDirection, p.SubtitleTranslationDirection, translate.DirectionAuto)
	applyTrim(&next.TranslationModelMirror, p.TranslationModelMirror, "")
	applyPtr(&next.CaptionOverlayEnabled, p.CaptionOverlayEnabled)
	applyPtr(&next.CaptionOverlayLocked, p.CaptionOverlayLocked)
	applyPtr(&next.CaptionOverlayFontSize, p.CaptionOverlayFontSize)
	applyPtr(&next.CaptionOverlayOpacity, p.CaptionOverlayOpacity)
	applyTrim(&next.CaptionOverlayBackground, p.CaptionOverlayBackground, "")
	applyTrim(&next.CaptionOverlayLines, p.CaptionOverlayLines, "")
	applyTrim(&next.CaptionOverlayToggleShortcut, p.CaptionOverlayToggleShortcut, "")
	applyTrim(&next.CaptionOverlayLockShortcut, p.CaptionOverlayLockShortcut, "")
	applyPtr(&next.ZenFontScale, p.ZenFontScale)
	applyPtr(&next.ZenKeepAwake, p.ZenKeepAwake)
	applyPtr(&next.LiveSubtitleEnabled, p.LiveSubtitleEnabled)
	applyPtr(&next.LiveSubtitleDelaySecs, p.LiveSubtitleDelaySecs)
	applyPtr(&next.LiveSubtitlePauseBufferSecs, p.LiveSubtitlePauseBufferSecs)
	applyTrim(&next.LiveSubtitleModel, p.LiveSubtitleModel, "")
	if err := next.validate(); err != nil {
		return before, errInvalidSettings
	}
	if next == before {
		return next, nil
	}
	raw, err := json.Marshal(savedSettings{Version: 1, Settings: next})
	if err != nil {
		return before, err
	}
	if err = s.store.SetMeta("pref_settings", string(raw)); err != nil {
		return before, err
	}
	s.settings = next
	return next, nil
}

func (s *Service) notifySettings(before, next Settings) {
	_ = EventSettingsChanged.Broadcast(next)
	if before.PodcastMaxStorageMB != next.PodcastMaxStorageMB || before.PodcastDownloadDir != next.PodcastDownloadDir {
		if s.podcastMgr != nil {
			s.podcastMgr.Wake()
		}
		_ = EventPodcastChanged.Broadcast("storage")
	}
	if before.SubtitleTranslationMode != next.SubtitleTranslationMode && next.SubtitleTranslationMode == translate.ModeOff {
		s.cancelActiveTranslation("")
		s.notifyLiveSubtitleSettings(next)
	} else if before.SubtitleTranslationMode != next.SubtitleTranslationMode || before.SubtitleTranslationDirection != next.SubtitleTranslationDirection {
		if next.SubtitleTranslationMode != translate.ModeOff {
			s.cancelActiveTranslation("")
		}
		s.notifyLiveSubtitleSettings(next)
	}
	if s.OnSettingsChange != nil {
		s.OnSettingsChange(next)
	}
}

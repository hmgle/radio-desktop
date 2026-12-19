package app

import (
	"encoding/json"
	"errors"
	"log"
	"strings"

	"github.com/egoist/mygo"
	"radio-desktop/internal/model"
	"radio-desktop/internal/network"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/speech"
	"radio-desktop/internal/store"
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
	SubtitleModelMirror          string  `json:"subtitleModelMirror"`
	SubtitleUvPath               string  `json:"subtitleUvPath"`
	SubtitleFfmpegPath           string  `json:"subtitleFfmpegPath"`
	SubtitleShowBar              bool    `json:"subtitleShowBar"`
	SubtitleFontSize             int     `json:"subtitleFontSize"`
	SubtitleFontFamily           string  `json:"subtitleFontFamily"`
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
}

// SettingsPatch changes only supplied fields, avoiding lost updates when
// different controls save in quick succession.
type SettingsPatch struct {
	Language                     *string  `json:"language,omitempty"`
	Appearance                   *string  `json:"appearance,omitempty"`
	Resume                       *string  `json:"resume,omitempty"`
	AutoSyncDays                 *int     `json:"autoSyncDays,omitempty"`
	CloseBehavior                *string  `json:"closeBehavior,omitempty"`
	PlaybackAnimations           *bool    `json:"playbackAnimations,omitempty"`
	ProxyMode                    *string  `json:"proxyMode,omitempty"`
	ProxyURL                     *string  `json:"proxyURL,omitempty"`
	PodcastCountry               *string  `json:"podcastCountry,omitempty"`
	PodcastRefreshHours          *int     `json:"podcastRefreshHours,omitempty"`
	PodcastSpeed                 *float64 `json:"podcastSpeed,omitempty"`
	PodcastAutoNext              *bool    `json:"podcastAutoNext,omitempty"`
	PodcastDownloadDir           *string  `json:"podcastDownloadDir,omitempty"`
	PodcastMaxStorageMB          *int     `json:"podcastMaxStorageMB,omitempty"`
	SubtitleModel                *string  `json:"subtitleModel,omitempty"`
	SubtitleLanguage             *string  `json:"subtitleLanguage,omitempty"`
	SubtitleThreads              *int     `json:"subtitleThreads,omitempty"`
	SubtitleMaxSegmentSecs       *int     `json:"subtitleMaxSegmentSecs,omitempty"`
	SubtitleModelMirror          *string  `json:"subtitleModelMirror,omitempty"`
	SubtitleUvPath               *string  `json:"subtitleUvPath,omitempty"`
	SubtitleFfmpegPath           *string  `json:"subtitleFfmpegPath,omitempty"`
	SubtitleShowBar              *bool    `json:"subtitleShowBar,omitempty"`
	SubtitleFontSize             *int     `json:"subtitleFontSize,omitempty"`
	SubtitleFontFamily           *string  `json:"subtitleFontFamily,omitempty"`
	CaptionOverlayEnabled        *bool    `json:"captionOverlayEnabled,omitempty"`
	CaptionOverlayLocked         *bool    `json:"captionOverlayLocked,omitempty"`
	CaptionOverlayFontSize       *int     `json:"captionOverlayFontSize,omitempty"`
	CaptionOverlayOpacity        *int     `json:"captionOverlayOpacity,omitempty"`
	CaptionOverlayBackground     *string  `json:"captionOverlayBackground,omitempty"`
	CaptionOverlayLines          *string  `json:"captionOverlayLines,omitempty"`
	CaptionOverlayToggleShortcut *string  `json:"captionOverlayToggleShortcut,omitempty"`
	CaptionOverlayLockShortcut   *string  `json:"captionOverlayLockShortcut,omitempty"`
	ZenFontScale                 *int     `json:"zenFontScale,omitempty"`
	ZenKeepAwake                 *bool    `json:"zenKeepAwake,omitempty"`
}

type savedSettings struct {
	Version int `json:"version"`
	Settings
}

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
		SubtitleUvPath:               "uv",
		SubtitleFfmpegPath:           "ffmpeg",
		SubtitleFontSize:             14,
		SubtitleFontFamily:           "system",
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
	if saved.SubtitleModel == "sensevoice-small-yue-int8" && saved.SubtitleLanguage != "yue" {
		saved.SubtitleLanguage = "yue"
	}
	if saved.validate() != nil {
		log.Printf("invalid settings; using defaults")
		return defaults
	}
	return saved.Settings
}

func (v Settings) validate() error {
	if v.Language != "system" && v.Language != "en" && v.Language != "zh-CN" {
		return errors.New("radio:invalidSettings")
	}
	if v.Appearance != "system" && v.Appearance != "light" && v.Appearance != "dark" {
		return errors.New("radio:invalidSettings")
	}
	if v.Resume != "off" && v.Resume != "selection" && v.Resume != "play" {
		return errors.New("radio:invalidSettings")
	}
	if v.CloseBehavior != "hide" && v.CloseBehavior != "quit" {
		return errors.New("radio:invalidSettings")
	}
	if v.AutoSyncDays < 0 || v.AutoSyncDays > 365 {
		return errors.New("radio:invalidSettings")
	}
	if v.PodcastCountry != "" {
		if _, err := podcast.NormalizeCountry(v.PodcastCountry, ""); err != nil {
			return errors.New("radio:invalidSettings")
		}
	}
	if v.PodcastRefreshHours < 0 || v.PodcastRefreshHours > 168 {
		return errors.New("radio:invalidSettings")
	}
	if !model.ValidPodcastSpeed(v.PodcastSpeed) {
		return errors.New("radio:invalidSettings")
	}
	if v.PodcastMaxStorageMB < 0 || v.PodcastMaxStorageMB > 1_048_576 {
		return errors.New("radio:invalidSettings")
	}
	if err := speech.ValidateModel(v.SubtitleModel); err != nil {
		return errors.New("radio:invalidSettings")
	}
	if err := speech.ValidateLanguage(v.SubtitleModel, v.SubtitleLanguage); err != nil {
		return errors.New("radio:invalidSettings")
	}
	if v.SubtitleThreads < 0 || v.SubtitleThreads > speech.MaxThreads {
		return errors.New("radio:invalidSettings")
	}
	if v.SubtitleMaxSegmentSecs < speech.MinSegmentSecs || v.SubtitleMaxSegmentSecs > speech.MaxSegmentSecs {
		return errors.New("radio:invalidSettings")
	}
	if err := speech.ValidateMirrorURL(v.SubtitleModelMirror); err != nil {
		return errors.New("radio:invalidSettings")
	}
	if v.SubtitleFontSize < 12 || v.SubtitleFontSize > 24 {
		return errors.New("radio:invalidSettings")
	}
	if v.SubtitleFontFamily != "system" && v.SubtitleFontFamily != "serif" && v.SubtitleFontFamily != "mono" {
		return errors.New("radio:invalidSettings")
	}
	if v.CaptionOverlayFontSize < 16 || v.CaptionOverlayFontSize > 64 {
		return errors.New("radio:invalidSettings")
	}
	if v.CaptionOverlayOpacity < 20 || v.CaptionOverlayOpacity > 100 {
		return errors.New("radio:invalidSettings")
	}
	if v.CaptionOverlayBackground != "none" && v.CaptionOverlayBackground != "translucent" && v.CaptionOverlayBackground != "solid" {
		return errors.New("radio:invalidSettings")
	}
	if v.CaptionOverlayLines != "current" && v.CaptionOverlayLines != "currentNext" && v.CaptionOverlayLines != "prevCurrent" {
		return errors.New("radio:invalidSettings")
	}
	if len(v.CaptionOverlayToggleShortcut) > 64 || len(v.CaptionOverlayLockShortcut) > 64 {
		return errors.New("radio:invalidSettings")
	}
	if v.ZenFontScale < 75 || v.ZenFontScale > 200 {
		return errors.New("radio:invalidSettings")
	}
	return (network.Config{Mode: v.ProxyMode, URL: v.ProxyURL}).Validate()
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
	s.settingsMu.Lock()
	locked := true
	defer func() {
		if locked {
			s.settingsMu.Unlock()
		}
	}()
	next := s.settings
	if p.Language != nil {
		next.Language = *p.Language
	}
	if p.Appearance != nil {
		next.Appearance = *p.Appearance
	}
	if p.Resume != nil {
		next.Resume = *p.Resume
	}
	if p.AutoSyncDays != nil {
		next.AutoSyncDays = *p.AutoSyncDays
	}
	if p.CloseBehavior != nil {
		next.CloseBehavior = *p.CloseBehavior
	}
	if p.PlaybackAnimations != nil {
		next.PlaybackAnimations = *p.PlaybackAnimations
	}
	if p.ProxyMode != nil {
		next.ProxyMode = *p.ProxyMode
	}
	if p.ProxyURL != nil {
		next.ProxyURL = strings.TrimSpace(*p.ProxyURL)
	}
	if p.PodcastCountry != nil {
		next.PodcastCountry = strings.ToUpper(strings.TrimSpace(*p.PodcastCountry))
	}
	if p.PodcastRefreshHours != nil {
		next.PodcastRefreshHours = *p.PodcastRefreshHours
	}
	if p.PodcastSpeed != nil {
		next.PodcastSpeed = *p.PodcastSpeed
	}
	if p.PodcastAutoNext != nil {
		next.PodcastAutoNext = *p.PodcastAutoNext
	}
	if p.PodcastDownloadDir != nil {
		next.PodcastDownloadDir = strings.TrimSpace(*p.PodcastDownloadDir)
	}
	if p.PodcastMaxStorageMB != nil {
		next.PodcastMaxStorageMB = *p.PodcastMaxStorageMB
	}
	if p.SubtitleModel != nil {
		next.SubtitleModel = strings.TrimSpace(*p.SubtitleModel)
		if p.SubtitleLanguage == nil {
			switch next.SubtitleModel {
			case "qwen3-asr-0.6b-int8":
				next.SubtitleLanguage = "auto"
			case "sensevoice-small-yue-int8":
				next.SubtitleLanguage = "yue"
			}
		}
	}
	if p.SubtitleLanguage != nil {
		next.SubtitleLanguage = strings.TrimSpace(*p.SubtitleLanguage)
	}
	if p.SubtitleThreads != nil {
		next.SubtitleThreads = *p.SubtitleThreads
	}
	if p.SubtitleMaxSegmentSecs != nil {
		next.SubtitleMaxSegmentSecs = *p.SubtitleMaxSegmentSecs
	}
	if p.SubtitleModelMirror != nil {
		next.SubtitleModelMirror = strings.TrimSpace(*p.SubtitleModelMirror)
	}
	if p.SubtitleUvPath != nil {
		v := strings.TrimSpace(*p.SubtitleUvPath)
		if v == "" {
			v = "uv"
		}
		next.SubtitleUvPath = v
	}
	if p.SubtitleFfmpegPath != nil {
		v := strings.TrimSpace(*p.SubtitleFfmpegPath)
		if v == "" {
			v = "ffmpeg"
		}
		next.SubtitleFfmpegPath = v
	}
	if p.SubtitleShowBar != nil {
		next.SubtitleShowBar = *p.SubtitleShowBar
	}
	if p.SubtitleFontSize != nil {
		next.SubtitleFontSize = *p.SubtitleFontSize
	}
	if p.SubtitleFontFamily != nil {
		next.SubtitleFontFamily = strings.TrimSpace(*p.SubtitleFontFamily)
	}
	if p.CaptionOverlayEnabled != nil {
		next.CaptionOverlayEnabled = *p.CaptionOverlayEnabled
	}
	if p.CaptionOverlayLocked != nil {
		next.CaptionOverlayLocked = *p.CaptionOverlayLocked
	}
	if p.CaptionOverlayFontSize != nil {
		next.CaptionOverlayFontSize = *p.CaptionOverlayFontSize
	}
	if p.CaptionOverlayOpacity != nil {
		next.CaptionOverlayOpacity = *p.CaptionOverlayOpacity
	}
	if p.CaptionOverlayBackground != nil {
		next.CaptionOverlayBackground = strings.TrimSpace(*p.CaptionOverlayBackground)
	}
	if p.CaptionOverlayLines != nil {
		next.CaptionOverlayLines = strings.TrimSpace(*p.CaptionOverlayLines)
	}
	if p.CaptionOverlayToggleShortcut != nil {
		next.CaptionOverlayToggleShortcut = strings.TrimSpace(*p.CaptionOverlayToggleShortcut)
	}
	if p.CaptionOverlayLockShortcut != nil {
		next.CaptionOverlayLockShortcut = strings.TrimSpace(*p.CaptionOverlayLockShortcut)
	}
	if p.ZenFontScale != nil {
		next.ZenFontScale = *p.ZenFontScale
	}
	if p.ZenKeepAwake != nil {
		next.ZenKeepAwake = *p.ZenKeepAwake
	}
	if err := next.validate(); err != nil {
		return s.settings, err
	}
	raw, err := json.Marshal(savedSettings{Version: 1, Settings: next})
	if err != nil {
		return s.settings, err
	}
	if err = s.store.SetMeta("pref_settings", string(raw)); err != nil {
		return s.settings, err
	}
	s.settings = next
	_ = EventSettingsChanged.Broadcast(next)
	s.settingsMu.Unlock()
	locked = false
	if (p.PodcastMaxStorageMB != nil || p.PodcastDownloadDir != nil) && s.podcastMgr != nil {
		s.podcastMgr.Wake()
	}
	if s.OnSettingsChange != nil {
		s.OnSettingsChange(next)
	}
	return next, nil
}

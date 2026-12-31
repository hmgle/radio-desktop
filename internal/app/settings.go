package app

import (
	"encoding/json"
	"errors"
	"log"
	"reflect"
	"slices"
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
	TimeshiftEnabled             bool    `json:"timeshiftEnabled"`
	TimeshiftBufferSecs          int     `json:"timeshiftBufferSecs"`
	RecordingDir                 string  `json:"recordingDir"`
}

type SettingsPatch = model.SettingsPatch
type savedSettings struct {
	Version int `json:"version"`
	Settings
}

var (
	errInvalidSettings   = errors.New("radio:invalidSettings")
	EventSettingsChanged = mygo.NewEvent[Settings]("settingsChanged")
)

func defaultSettings() Settings {
	return Settings{
		Language: "system", Appearance: "system", Resume: "selection", AutoSyncDays: 7, CloseBehavior: "hide",
		PlaybackAnimations: true, ProxyMode: "auto", PodcastRefreshHours: 6, PodcastSpeed: 1.0,
		SubtitleModel: speech.DefaultModelID, SubtitleLanguage: speech.DefaultLanguage,
		SubtitleMaxSegmentSecs: speech.DefaultMaxSegmentSecs, SubtitleVADProfile: speech.DefaultVADProfile,
		SubtitleUvPath: "uv", SubtitleFfmpegPath: "ffmpeg", SubtitleFontSize: 14, SubtitleFontFamily: "system",
		SubtitleTranslationMode: translate.ModeOff, SubtitleTranslationDirection: translate.DirectionAuto,
		CaptionOverlayFontSize: 28, CaptionOverlayOpacity: 90, CaptionOverlayBackground: "translucent", CaptionOverlayLines: "currentNext",
		ZenFontScale: 100, LiveSubtitleDelaySecs: liveaudio.DefaultDelaySecs, LiveSubtitlePauseBufferSecs: liveaudio.DefaultPauseBufferSecs,
		TimeshiftBufferSecs: liveaudio.DefaultTimeshiftBufferSecs,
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
	saved.TimeshiftBufferSecs = 0
	if json.Unmarshal([]byte(raw), &saved) != nil || saved.Version != 1 {
		log.Printf("invalid settings; using defaults")
		return defaults
	}
	if saved.SubtitleMaxSegmentSecs > speech.MaxSegmentSecs && saved.SubtitleMaxSegmentSecs <= 20 {
		saved.SubtitleMaxSegmentSecs = speech.MaxSegmentSecs
	}
	if saved.SubtitleModel == "sensevoice-small-yue-int8" {
		saved.SubtitleModel, saved.SubtitleLanguage = speech.DefaultModelID, "yue"
	}
	if saved.LiveSubtitleModel == "sensevoice-small-yue-int8" {
		saved.LiveSubtitleModel = speech.DefaultModelID
	}
	saved.SubtitleVADProfile = orStr(strings.TrimSpace(saved.SubtitleVADProfile), speech.DefaultVADProfile)
	if saved.LiveSubtitleDelaySecs == 0 {
		saved.LiveSubtitleDelaySecs = liveaudio.DefaultDelaySecs
	}
	if saved.LiveSubtitlePauseBufferSecs == 0 {
		saved.LiveSubtitlePauseBufferSecs = liveaudio.DefaultPauseBufferSecs
	}
	if saved.TimeshiftBufferSecs == 0 {
		if inRange(saved.LiveSubtitlePauseBufferSecs, liveaudio.MinTimeshiftBufferSecs, liveaudio.MaxTimeshiftBufferSecs) {
			saved.TimeshiftBufferSecs = saved.LiveSubtitlePauseBufferSecs
		} else {
			saved.TimeshiftBufferSecs = liveaudio.DefaultTimeshiftBufferSecs
		}
	}
	if saved.validate() != nil {
		log.Printf("invalid settings; using defaults")
		return defaults
	}
	return saved.Settings
}

func inRange(v, lo, hi int) bool { return v >= lo && v <= hi }

func (v Settings) validate() error {
	for _, path := range []string{v.PodcastDownloadDir, v.SubtitleUvPath, v.SubtitleFfmpegPath, v.RecordingDir} {
		if strings.ContainsRune(path, 0) {
			return errInvalidSettings
		}
	}
	if !slices.Contains([]string{"system", "en", "zh-CN"}, v.Language) ||
		!slices.Contains([]string{"system", "light", "dark"}, v.Appearance) ||
		!slices.Contains([]string{"off", "selection", "play"}, v.Resume) ||
		!slices.Contains([]string{"hide", "quit"}, v.CloseBehavior) ||
		!slices.Contains([]string{"system", "serif", "mono"}, v.SubtitleFontFamily) ||
		!slices.Contains([]string{"none", "translucent", "solid"}, v.CaptionOverlayBackground) ||
		!slices.Contains([]string{"current", "currentNext", "prevCurrent"}, v.CaptionOverlayLines) ||
		!inRange(v.AutoSyncDays, 0, 365) || !inRange(v.PodcastRefreshHours, 0, 168) || !inRange(v.PodcastMaxStorageMB, 0, 1_048_576) ||
		!inRange(v.SubtitleThreads, 0, speech.MaxThreads) || !inRange(v.SubtitleMaxSegmentSecs, speech.MinSegmentSecs, speech.MaxSegmentSecs) ||
		!inRange(v.SubtitleFontSize, 12, 24) || !inRange(v.CaptionOverlayFontSize, 16, 64) || !inRange(v.CaptionOverlayOpacity, 20, 100) ||
		!inRange(v.ZenFontScale, 75, 200) || !inRange(v.LiveSubtitleDelaySecs, liveaudio.MinDelaySecs, liveaudio.MaxDelaySecs) ||
		!inRange(v.LiveSubtitlePauseBufferSecs, liveaudio.MinPauseBufferSecs, liveaudio.MaxPauseBufferSecs) ||
		!inRange(v.TimeshiftBufferSecs, liveaudio.MinTimeshiftBufferSecs, liveaudio.MaxTimeshiftBufferSecs) ||
		!model.ValidPodcastSpeed(v.PodcastSpeed) || len(v.CaptionOverlayToggleShortcut) > 64 || len(v.CaptionOverlayLockShortcut) > 64 {
		return errInvalidSettings
	}
	if v.PodcastCountry != "" {
		if _, err := podcast.NormalizeCountry(v.PodcastCountry, ""); err != nil {
			return errInvalidSettings
		}
	}
	if speech.ValidateModel(v.SubtitleModel) != nil || (v.LiveSubtitleModel != "" && speech.ValidateModel(v.LiveSubtitleModel) != nil) ||
		speech.ValidateLanguage(v.SubtitleModel, v.SubtitleLanguage) != nil || v.SubtitleVADProfile == "" ||
		speech.ValidateVADProfile(v.SubtitleVADProfile) != nil || speech.ValidateMirrorURL(v.SubtitleModelMirror) != nil ||
		!translate.ValidateMode(v.SubtitleTranslationMode) || !translate.ValidateDirection(v.SubtitleTranslationDirection) ||
		translate.ValidateMirror(v.TranslationModelMirror) != nil {
		return errInvalidSettings
	}
	return (network.Config{Mode: v.ProxyMode, URL: v.ProxyURL}).Validate()
}

type settingsFieldMap struct {
	patchIdx, settingsIdx int
	trim                  bool
	fallback              string
}

var settingsPatchFields = func() []settingsFieldMap {
	pt, st := reflect.TypeFor[SettingsPatch](), reflect.TypeFor[Settings]()
	trimDefaults := map[string]string{
		"ProxyURL": "", "PodcastDownloadDir": "", "SubtitleModel": "", "SubtitleLanguage": "",
		"SubtitleVADProfile": speech.DefaultVADProfile, "SubtitleModelMirror": "", "SubtitleUvPath": "uv", "SubtitleFfmpegPath": "ffmpeg",
		"SubtitleFontFamily": "", "SubtitleTranslationMode": translate.ModeOff, "SubtitleTranslationDirection": translate.DirectionAuto,
		"TranslationModelMirror": "", "CaptionOverlayBackground": "", "CaptionOverlayLines": "",
		"CaptionOverlayToggleShortcut": "", "CaptionOverlayLockShortcut": "", "LiveSubtitleModel": "", "RecordingDir": "",
	}
	out := make([]settingsFieldMap, 0, pt.NumField())
	for i := 0; i < pt.NumField(); i++ {
		pf := pt.Field(i)
		sf, ok := st.FieldByName(pf.Name)
		if !ok {
			panic("settings patch field mismatch: " + pf.Name)
		}
		fb, trim := trimDefaults[pf.Name]
		out = append(out, settingsFieldMap{i, sf.Index[0], trim, fb})
	}
	return out
}()

func (s *Service) GetSettings() Settings {
	if p := s.settingsPtr.Load(); p != nil {
		return *p
	}
	return s.settings
}
func (s *Service) storeSettings(v Settings) {
	s.settings = v
	cp := v
	s.settingsPtr.Store(&cp)
}
func (s *Service) UpdateSettings(p SettingsPatch) (Settings, error) {
	_, next, err := s.updateSettings(p)
	return next, err
}

func (s *Service) updateSettings(p SettingsPatch) (Settings, Settings, error) {
	s.settingsMu.Lock()
	before := s.settings
	next, err := s.persistSettingsLocked(p)
	if err != nil || next == before {
		s.settingsMu.Unlock()
		return before, before, err
	}
	s.settingsPending = append(s.settingsPending, next)
	if len(s.settingsPending) == 1 {
		for prev := before; len(s.settingsPending) > 0; {
			cur := s.settingsPending[0]
			s.settingsMu.Unlock()
			s.notifySettings(prev, cur)
			s.settingsMu.Lock()
			s.settingsPending, prev = s.settingsPending[1:], cur
		}
		s.settingsPending = nil
	}
	s.settingsMu.Unlock()
	return before, next, nil
}

func (s *Service) persistSettingsLocked(p SettingsPatch) (Settings, error) {
	before, next := s.settings, s.settings
	pv, nv := reflect.ValueOf(&p).Elem(), reflect.ValueOf(&next).Elem()
	for _, fm := range settingsPatchFields {
		if src := pv.Field(fm.patchIdx); !src.IsNil() {
			dst, val := nv.Field(fm.settingsIdx), src.Elem()
			if fm.trim {
				dst.SetString(orStr(strings.TrimSpace(val.String()), fm.fallback))
			} else {
				dst.Set(val)
			}
		}
	}
	if p.PodcastCountry != nil {
		next.PodcastCountry = strings.ToUpper(strings.TrimSpace(*p.PodcastCountry))
	}
	if p.SubtitleModel != nil && p.SubtitleLanguage == nil && next.SubtitleModel == "qwen3-asr-0.6b-int8" {
		next.SubtitleLanguage = "auto"
	}
	if next.validate() != nil {
		return before, errInvalidSettings
	}
	if next == before {
		return next, nil
	}
	raw, err := json.Marshal(savedSettings{1, next})
	if err != nil {
		return before, err
	}
	if err = s.store.SetMeta("pref_settings", string(raw)); err != nil {
		return before, err
	}
	s.storeSettings(next)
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
	if before.SubtitleTranslationMode != next.SubtitleTranslationMode || before.SubtitleTranslationDirection != next.SubtitleTranslationDirection {
		s.cancelActiveTranslation("")
		s.notifyLiveSubtitleSettings(next)
	}
	if s.OnSettingsChange != nil {
		s.OnSettingsChange(next)
	}
}

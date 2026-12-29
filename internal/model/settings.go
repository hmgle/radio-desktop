package model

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
	SubtitleVADProfile           *string  `json:"subtitleVADProfile,omitempty"`
	SubtitleModelMirror          *string  `json:"subtitleModelMirror,omitempty"`
	SubtitleUvPath               *string  `json:"subtitleUvPath,omitempty"`
	SubtitleFfmpegPath           *string  `json:"subtitleFfmpegPath,omitempty"`
	SubtitleShowBar              *bool    `json:"subtitleShowBar,omitempty"`
	SubtitleWordHighlight        *bool    `json:"subtitleWordHighlight,omitempty"`
	SubtitleFontSize             *int     `json:"subtitleFontSize,omitempty"`
	SubtitleFontFamily           *string  `json:"subtitleFontFamily,omitempty"`
	SubtitleTranslationMode      *string  `json:"subtitleTranslationMode,omitempty"`
	SubtitleTranslationDirection *string  `json:"subtitleTranslationDirection,omitempty"`
	TranslationModelMirror       *string  `json:"translationModelMirror,omitempty"`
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
	LiveSubtitleEnabled          *bool    `json:"liveSubtitleEnabled,omitempty"`
	LiveSubtitleDelaySecs        *int     `json:"liveSubtitleDelaySecs,omitempty"`
	LiveSubtitlePauseBufferSecs  *int     `json:"liveSubtitlePauseBufferSecs,omitempty"`
	LiveSubtitleModel            *string  `json:"liveSubtitleModel,omitempty"`
}

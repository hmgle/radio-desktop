package control

// Diagnostic details can contain OS errors and installation paths. Expose
// only readiness flags and identifiers from the built-in model manifest.
type SpeechStatus struct {
	Platform          string `json:"platform"`
	PlatformSupported bool   `json:"platformSupported"`
	FfmpegOK          bool   `json:"ffmpegOk"`
	RuntimeOK         bool   `json:"runtimeOk"`
	RuntimeUnchecked  bool   `json:"runtimeUnchecked"`
	ModelID           string `json:"modelId"`
	ModelOK           bool   `json:"modelOk"`
	Ready             bool   `json:"ready"`
}

type SpeechModel struct {
	ID        string   `json:"id"`
	Present   bool     `json:"present"`
	Bytes     int64    `json:"bytes"`
	Languages []string `json:"languages"`
}

type SpeechModels struct {
	Items []SpeechModel `json:"items"`
}

type TranscriptAvailability struct {
	TranscriptCoverage string `json:"transcriptCoverage"` // none, partial, complete, unreadable
	TranscriptSource   string `json:"transcriptSource,omitempty"`
	HasFeedTranscript  bool   `json:"hasFeedTranscript"`
}

type TranscriptionStatus struct {
	TranscriptAvailability
	EpisodeID      string `json:"episodeId"`
	Status         string `json:"status"`
	BusyElsewhere  bool   `json:"busyElsewhere"`
	PositionMs     int64  `json:"positionMs"`
	CoveredWindows int    `json:"coveredWindows"`
	TotalWindows   int    `json:"totalWindows"`
	CueCount       int    `json:"cueCount"`
	ErrorCode      string `json:"errorCode,omitempty"`
}

type TranscriptionResult struct {
	EpisodeID string `json:"episodeId"`
	Action    string `json:"action"`
	Changed   bool   `json:"changed"`
}

package control

import (
	"encoding/json"

	"radio-desktop/internal/speech"
)

type SpeechModelParams struct {
	ModelID *string `json:"modelId,omitempty"`
}

func (p SpeechModelParams) validate(method string) error {
	if p.ModelID == nil && method == "speech.model.prepare" {
		return nil
	}
	if p.ModelID == nil || speech.ValidateModel(*p.ModelID) != nil {
		return invalidArgument("modelId must identify a selectable speech model")
	}
	return nil
}

func DecodeSpeechParams(method string, raw json.RawMessage) (SpeechModelParams, error) {
	var p SpeechModelParams
	switch method {
	case "speech.task.status", "speech.task.cancel", "speech.runtime.setup":
		return p, DecodeParams(raw, &struct{}{})
	case "speech.model.prepare", "speech.model.install", "speech.model.verify", "speech.model.remove":
		if err := DecodeParams(raw, &p); err != nil {
			return p, err
		}
		return p, p.validate(method)
	default:
		return p, NewError(CodeUnsupported, "unsupported speech method")
	}
}

// Task diagnostics may include local paths, mirror URLs and OS errors.
// Expose only task identity, progress and stable failure codes.
type SpeechTask struct {
	TaskID     uint64 `json:"taskId"`
	Revision   uint64 `json:"revision"`
	Kind       string `json:"kind"`
	ModelID    string `json:"modelId,omitempty"`
	Running    bool   `json:"running"`
	Stage      string `json:"stage"`
	DoneBytes  int64  `json:"doneBytes"`
	TotalBytes int64  `json:"totalBytes"`
	ErrorCode  string `json:"errorCode,omitempty"`
}

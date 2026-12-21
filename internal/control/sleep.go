package control

import "encoding/json"

const maxSleepTimerMinutes = 1440

// SleepTimerStatus is the normalized sleep timer state returned by CLI/MCP.
type SleepTimerStatus struct {
	Mode        string `json:"mode"` // "off" | "timer" | "end"
	DeadlineMs  *int64 `json:"deadlineMs,omitempty"`
	RemainingMs *int64 `json:"remainingMs,omitempty"`
	Generation  uint64 `json:"generation"`
	Expired     bool   `json:"expired"`
}

// SleepSetParams configures either a countdown timer or end-of-episode stop.
type SleepSetParams struct {
	Minutes           *int    `json:"minutes,omitempty"`
	EndOfEpisode      bool    `json:"endOfEpisode,omitempty"`
	ExpectedSessionID *uint64 `json:"expectedSessionId,omitempty"`
}

// SleepCancelParams cancels an active sleep timer with an optional generation guard.
type SleepCancelParams struct {
	ExpectedGeneration *uint64 `json:"expectedGeneration,omitempty"`
}

// SleepMutationResult reports the outcome of sleep.set or sleep.cancel.
type SleepMutationResult struct {
	Action  string           `json:"action"` // "set" | "canceled" | "already_off"
	Changed bool             `json:"changed"`
	Timer   SleepTimerStatus `json:"timer"`
}

func (p SleepSetParams) Validate() error {
	hasMin := p.Minutes != nil
	if hasMin == p.EndOfEpisode {
		return invalidArgument("set either minutes (1..1440) or endOfEpisode=true")
	}
	if hasMin {
		if *p.Minutes < 1 || *p.Minutes > maxSleepTimerMinutes {
			return invalidArgument("minutes must be between 1 and 1440")
		}
		if p.ExpectedSessionID != nil {
			return invalidArgument("expectedSessionId is only valid with endOfEpisode")
		}
	}
	if p.ExpectedSessionID != nil && *p.ExpectedSessionID == 0 {
		return invalidArgument("expectedSessionId must be positive")
	}
	return nil
}

// DecodeSleepRequest decodes and validates sleep.* control requests.
func DecodeSleepRequest(method string, raw json.RawMessage) (any, error) {
	switch method {
	case "sleep.get":
		var p struct{}
		if err := DecodeParams(raw, &p); err != nil {
			return nil, err
		}
		return &p, nil
	case "sleep.set":
		var p SleepSetParams
		if err := DecodeParams(raw, &p); err != nil {
			return nil, err
		}
		if err := p.Validate(); err != nil {
			return nil, err
		}
		return &p, nil
	case "sleep.cancel":
		var p SleepCancelParams
		if err := DecodeParams(raw, &p); err != nil {
			return nil, err
		}
		return &p, nil
	default:
		return nil, NewError(CodeUnsupported, "unsupported sleep method")
	}
}

package app

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"

	"radio-desktop/internal/control"
)

type settingsUpdateResult struct {
	Settings              Settings `json:"settings"`
	ChangedFields         []string `json:"changedFields"`
	RestartRequired       bool     `json:"restartRequired"`
	RestartRequiredFields []string `json:"restartRequiredFields"`
}

func (s *Service) controlUpdateSettings(ctx context.Context, raw json.RawMessage) (settingsUpdateResult, error) {
	var result settingsUpdateResult
	p, err := control.DecodeSettingsUpdate(raw)
	if err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	before, after, err := s.updateSettings(p.Patch)
	if err != nil {
		if err == errInvalidSettings {
			return result, invalid("invalid application settings")
		}
		return result, control.NewError(control.CodeInternalError, "cannot save settings")
	}
	result.Settings = after
	result.ChangedFields = []string{}
	result.RestartRequiredFields = []string{}
	prev, next := reflect.ValueOf(before), reflect.ValueOf(after)
	for i := 0; i < next.NumField(); i++ {
		if prev.Field(i).Equal(next.Field(i)) {
			continue
		}
		name := next.Type().Field(i).Tag.Get("json")
		result.ChangedFields = append(result.ChangedFields, name)
		if name == "proxyMode" || name == "proxyURL" {
			result.RestartRequiredFields = append(result.RestartRequiredFields, name)
		}
	}
	slices.Sort(result.ChangedFields)
	slices.Sort(result.RestartRequiredFields)
	result.RestartRequired = len(result.RestartRequiredFields) > 0
	return result, nil
}

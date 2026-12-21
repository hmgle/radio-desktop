package control

import (
	"encoding/json"
	"reflect"
	"strings"

	"radio-desktop/internal/model"
)

// Settings are flat scalar objects. Derive the MCP properties from the same
// types used for strict decoding so new preferences stay discoverable.
func patchSchema[T any]() map[string]any {
	t := reflect.TypeFor[T]()
	props := map[string]any{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		key, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		typ := f.Type
		if typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		kind := map[reflect.Kind]string{reflect.Bool: "boolean", reflect.Int: "integer", reflect.String: "string", reflect.Float64: "number"}[typ.Kind()]
		if kind == "" || key == "" {
			panic("unsupported setting " + f.Name)
		}
		props[key] = map[string]any{"type": kind}
	}
	return map[string]any{"type": "object", "properties": props, "additionalProperties": false, "minProperties": 1}
}

var showPatchSchema = patchSchema[model.PodcastShowSettingsPatch]()

func decodePatch(raw json.RawMessage, schema map[string]any, dst any) error {
	if err := DecodeParams(raw, dst); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || len(fields) == 0 {
		return invalidArgument("non-empty patch required")
	}
	for key := range fields {
		if _, ok := schema["properties"].(map[string]any)[key]; !ok {
			return invalidArgument("unknown setting")
		}
	}
	return nil
}

type FeedMaintenanceParams struct {
	FeedID string                          `json:"feedId,omitempty"`
	Patch  *model.PodcastShowSettingsPatch `json:"patch,omitempty"`
}

func (p *FeedMaintenanceParams) validate(method string, rawPatch json.RawMessage) error {
	if strings.TrimSpace(p.FeedID) == "" && !(method == "feeds.refresh" && p.FeedID == "") {
		return invalidArgument("feedId is required")
	}
	if method == "feeds.settings.update" {
		p.Patch = &model.PodcastShowSettingsPatch{}
		if err := decodePatch(rawPatch, showPatchSchema, p.Patch); err != nil {
			return err
		}
		var cfg model.PodcastShowSettings
		p.Patch.Apply(&cfg)
		if cfg.Validate() != nil {
			return invalidArgument("invalid show setting")
		}
	}
	return nil
}

func DecodeFeedMaintenance(method string, raw json.RawMessage) (FeedMaintenanceParams, error) {
	var p FeedMaintenanceParams
	var args struct {
		FeedParams
		Patch json.RawMessage `json:"patch"`
	}
	if method == "feeds.settings.update" {
		if err := DecodeParams(raw, &args); err != nil {
			return p, err
		}
		p.FeedID = args.FeedID
	} else {
		var id FeedParams
		if err := DecodeParams(raw, &id); err != nil {
			return p, err
		}
		p.FeedID = id.FeedID
	}
	err := p.validate(method, args.Patch)
	return p, err
}

var settingsPatchSchema = patchSchema[model.SettingsPatch]()

type SettingsParams struct {
	Patch model.SettingsPatch `json:"patch"`
}

func decodeSettingsPatch(raw json.RawMessage) (model.SettingsPatch, error) {
	var patch model.SettingsPatch
	err := decodePatch(raw, settingsPatchSchema, &patch)
	return patch, err
}

func DecodeSettingsUpdate(raw json.RawMessage) (SettingsParams, error) {
	var p struct {
		Patch json.RawMessage `json:"patch"`
	}
	if err := DecodeParams(raw, &p); err != nil {
		return SettingsParams{}, err
	}
	patch, err := decodeSettingsPatch(p.Patch)
	return SettingsParams{Patch: patch}, err
}

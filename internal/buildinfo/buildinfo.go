// Package buildinfo shares the desktop package version with the backend.
package buildinfo

import (
	_ "embed"
	"encoding/json"
)

//go:embed mygo.base.json
var config []byte

var version, userAgent string

func init() {
	var base struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(config, &base); err != nil {
		panic(err)
	}
	if base.Version == "" {
		panic("mygo.base.json version is empty")
	}
	version = base.Version
	userAgent = "radio-desktop/" + version
}

func Version() string   { return version }
func UserAgent() string { return userAgent }

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestAppVersionAndMyGoConsistency(t *testing.T) {
	var cfg struct {
		Version string `json:"version"`
	}
	rawCfg, err := os.ReadFile("mygo.base.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawCfg, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Version == "" {
		t.Fatal("mygo.base.json version is empty")
	}

	// Keep hardcoded appVersion and User-Agent strings aligned with mygo.base.json.
	versionChecks := []struct {
		path string
		re   *regexp.Regexp
	}{
		{"internal/app/service.go", regexp.MustCompile(`appVersion\s*=\s*"` + regexp.QuoteMeta(cfg.Version) + `"`)},
		{"internal/directory/directory.go", regexp.MustCompile(`"radio-desktop/` + regexp.QuoteMeta(cfg.Version) + `"`)},
		{"internal/network/resource.go", regexp.MustCompile(`"radio-desktop/` + regexp.QuoteMeta(cfg.Version) + `"`)},
		{"internal/podcast/feed.go", regexp.MustCompile(`"radio-desktop/` + regexp.QuoteMeta(cfg.Version) + `"`)},
		{"internal/control/mcp.go", regexp.MustCompile(`"version":\s*"` + regexp.QuoteMeta(cfg.Version) + `"`)},
		{"src/hls-loader.ts", regexp.MustCompile(`"radio-desktop/` + regexp.QuoteMeta(cfg.Version) + `"`)},
		{"src/stream-format.ts", regexp.MustCompile(`"radio-desktop/` + regexp.QuoteMeta(cfg.Version) + `"`)},
	}
	for _, tc := range versionChecks {
		data, err := os.ReadFile(tc.path)
		if err != nil {
			t.Fatalf("read %s: %v", tc.path, err)
		}
		if !tc.re.Match(data) {
			t.Errorf("%s does not match version %s from mygo.base.json", tc.path, cfg.Version)
		}
	}

	// Keep Go and npm MyGo package versions pinned in lockstep.
	goMod, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?m)^\s*github\.com/egoist/mygo\s+v([^\s]+)`)
	m := re.FindSubmatch(goMod)
	if m == nil {
		t.Fatal("github.com/egoist/mygo version not found in go.mod")
	}
	mygoVersion := string(m[1])

	var pkg struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	rawPkg, err := os.ReadFile("package.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawPkg, &pkg); err != nil {
		t.Fatal(err)
	}
	for _, dep := range []string{"mygo-runtime", "@mygo-plugins/fetch"} {
		if got := pkg.Dependencies[dep]; got != mygoVersion {
			t.Errorf("package.json dependency %s = %q, want %q to match go.mod", dep, got, mygoVersion)
		}
	}
}

func TestPublicDocsDoNotCiteIgnoredDocs(t *testing.T) {
	forbidden := []string{
		"docs/internal/",
		"docs/handoff-",
	}
	publicDocs := []string{
		"README.md",
		"README.zh-CN.md",
		"CONTRIBUTING.md",
		"CHANGELOG.md",
		"docs/development.md",
		"docs/user-guide.md",
		"docs/user-guide.zh-CN.md",
		"docs/images/README.md",
	}
	for _, rel := range publicDocs {
		data, err := os.ReadFile(filepath.FromSlash(rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		text := string(data)
		for _, needle := range forbidden {
			if strings.Contains(text, needle) {
				t.Errorf("public document %s references internal path %q", rel, needle)
			}
		}
	}
}

package main

import (
	"encoding/json"
	"io/fs"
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
		"AGENTS.md",
	}
	publicDocs := []string{
		"README.md",
		"README.zh-CN.md",
		"CONTRIBUTING.md",
		"CHANGELOG.md",
		"docs/agent-skills.md",
		"docs/agent-skills.zh-CN.md",
		"docs/development.md",
		"docs/user-guide.md",
		"docs/user-guide.zh-CN.md",
		"docs/images/README.md",
	}
	err := filepath.WalkDir("skills", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() && strings.HasSuffix(path, ".md") {
			publicDocs = append(publicDocs, filepath.ToSlash(path))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk skills: %v", err)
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

// parseSkillFrontmatterSubset extracts `name` and `description` from the minimal
// SKILL.md frontmatter subset used in this repo (single-line values or indented
// block scalars `>` / `>-` / `|` / `|-`), normalizing CRLF for Windows checkouts.
// It intentionally avoids adding a third-party YAML parser dependency to go.mod
// and is not a full YAML 1.2 validator.
func parseSkillFrontmatterSubset(raw string) (name, desc string, ok bool) {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "---" {
		return "", "", false
	}
	endLine := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			endLine = i
			break
		}
	}
	if endLine < 0 {
		return "", "", false
	}
	fmLines := lines[1:endLine]
	for i := 0; i < len(fmLines); i++ {
		line := fmLines[i]
		if v, found := strings.CutPrefix(line, "name:"); found {
			name = strings.Trim(strings.TrimSpace(v), `"'`)
		} else if v, found := strings.CutPrefix(line, "description:"); found {
			val := strings.TrimSpace(v)
			if val == ">" || val == ">-" || val == "|" || val == "|-" {
				var parts []string
				for i+1 < len(fmLines) && (strings.HasPrefix(fmLines[i+1], " ") || strings.HasPrefix(fmLines[i+1], "\t")) {
					i++
					parts = append(parts, strings.TrimSpace(fmLines[i]))
				}
				desc = strings.TrimSpace(strings.Join(parts, " "))
			} else {
				desc = strings.Trim(val, `"'`)
			}
		}
	}
	return name, desc, true
}

func TestParseSkillFrontmatterSubsetCRLF(t *testing.T) {
	crlf := "---\r\nname: sample-skill\r\ndescription: >-\r\n  First line\r\n  second line.\r\n---\r\n# Body\r\n"
	name, desc, ok := parseSkillFrontmatterSubset(crlf)
	if !ok || name != "sample-skill" || desc != "First line second line." {
		t.Fatalf("unexpected CRLF parse result: ok=%v name=%q desc=%q", ok, name, desc)
	}
	eofClose := "---\nname: eof-skill\ndescription: \"One line\"\n---"
	name, desc, ok = parseSkillFrontmatterSubset(eofClose)
	if !ok || name != "eof-skill" || desc != "One line" {
		t.Fatalf("unexpected EOF-closed parse result: ok=%v name=%q desc=%q", ok, name, desc)
	}
}

func TestAgentSkillsStructureAndControlCoverage(t *testing.T) {
	entries, err := os.ReadDir("skills")
	if err != nil {
		t.Fatalf("read skills directory: %v", err)
	}

	nameRe := regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	mdLinkRe := regexp.MustCompile(`\]\(([^)\s]+)\)`)

	var skillCount int
	var allSkillDocs strings.Builder

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		skillDir := entry.Name()
		skillPath := filepath.Join("skills", skillDir, "SKILL.md")
		data, err := os.ReadFile(skillPath)
		if err != nil {
			t.Fatalf("skill directory %q missing SKILL.md: %v", skillDir, err)
		}
		skillCount++

		fmName, fmDesc, ok := parseSkillFrontmatterSubset(string(data))
		if !ok {
			t.Errorf("%s must begin with a delimited frontmatter block (--- ... ---)", skillPath)
			continue
		}

		if fmName == "" {
			t.Errorf("%s frontmatter missing name", skillPath)
		} else if fmName != skillDir {
			t.Errorf("%s frontmatter name %q does not match directory %q", skillPath, fmName, skillDir)
		} else if !nameRe.MatchString(fmName) {
			t.Errorf("%s frontmatter name %q must be lowercase hyphenated", skillPath, fmName)
		}
		if fmDesc == "" {
			t.Errorf("%s frontmatter missing description", skillPath)
		}
	}

	if skillCount == 0 {
		t.Fatal("expected at least one skill directory under skills/")
	}

	// Verify all local links inside skills/**/*.md and main user docs resolve.
	docPaths := []string{
		"README.md",
		"README.zh-CN.md",
		"docs/user-guide.md",
		"docs/user-guide.zh-CN.md",
		"docs/agent-skills.md",
		"docs/agent-skills.zh-CN.md",
	}
	err = filepath.WalkDir("skills", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() && strings.HasSuffix(path, ".md") {
			docPaths = append(docPaths, path)
			content, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			allSkillDocs.Write(content)
			allSkillDocs.WriteByte('\n')
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk skills: %v", err)
	}

	for _, docPath := range docPaths {
		data, err := os.ReadFile(docPath)
		if err != nil {
			t.Fatalf("read %s: %v", docPath, err)
		}
		baseDir := filepath.Dir(docPath)
		for _, match := range mdLinkRe.FindAllStringSubmatch(string(data), -1) {
			raw := match[1]
			if strings.HasPrefix(raw, "#") || strings.Contains(raw, "://") || strings.HasPrefix(raw, "mailto:") {
				continue
			}
			cleanPath := raw
			if idx := strings.IndexByte(cleanPath, '#'); idx >= 0 {
				cleanPath = cleanPath[:idx]
			}
			if cleanPath == "" {
				continue
			}
			target := filepath.Join(baseDir, filepath.FromSlash(cleanPath))
			if _, statErr := os.Stat(target); statErr != nil {
				t.Errorf("%s has broken local link %q (resolved %s): %v", docPath, raw, target, statErr)
			}
		}
	}

	// Ensure every MCP tool defined in internal/control/mcp.go is documented in skills/.
	mcpSrc, err := os.ReadFile("internal/control/mcp.go")
	if err != nil {
		t.Fatalf("read internal/control/mcp.go: %v", err)
	}
	mcpToolRe := regexp.MustCompile(`(?m)^\s*Name:\s*"([a-z0-9_]+)",`)
	mcpMatches := mcpToolRe.FindAllStringSubmatch(string(mcpSrc), -1)
	if len(mcpMatches) == 0 {
		t.Fatal("no MCP tools found in internal/control/mcp.go")
	}
	skillCorpus := allSkillDocs.String()
	for _, m := range mcpMatches {
		toolName := m[1]
		if !strings.Contains(skillCorpus, "`"+toolName+"`") {
			t.Errorf("MCP tool %q from internal/control/mcp.go is not documented in skills/", toolName)
		}
	}

	// Ensure every stable protocol error code is documented in skills/radio-desktop-control/references/protocol-and-errors.md.
	protoSrc, err := os.ReadFile("internal/control/protocol.go")
	if err != nil {
		t.Fatalf("read internal/control/protocol.go: %v", err)
	}
	protoErrRe := regexp.MustCompile(`(?m)^\s*Code[A-Za-z]+\s*=\s*"([a-z0-9_]+)"`)
	protoMatches := protoErrRe.FindAllStringSubmatch(string(protoSrc), -1)
	if len(protoMatches) == 0 {
		t.Fatal("no error codes found in internal/control/protocol.go")
	}
	errRef, err := os.ReadFile("skills/radio-desktop-control/references/protocol-and-errors.md")
	if err != nil {
		t.Fatalf("read protocol-and-errors.md: %v", err)
	}
	for _, m := range protoMatches {
		code := m[1]
		if !strings.Contains(string(errRef), "`"+code+"`") {
			t.Errorf("protocol error code %q from internal/control/protocol.go is not documented in protocol-and-errors.md", code)
		}
	}
}

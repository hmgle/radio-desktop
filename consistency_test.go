package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode"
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

func isInternalDocPath(rel string) bool {
	rel = filepath.ToSlash(rel)
	return rel == "AGENTS.md" ||
		rel == ".agents" ||
		strings.HasPrefix(rel, ".agents/") ||
		rel == "docs/internal" ||
		strings.HasPrefix(rel, "docs/internal/") ||
		(strings.HasPrefix(rel, "docs/handoff-") && strings.HasSuffix(rel, ".md"))
}

func TestInternalDocsNotTrackedInGit(t *testing.T) {
	if _, err := os.Stat(".git"); err != nil {
		t.Skip("no .git metadata in checkout")
	}
	out, err := exec.Command("git", "ls-files", "-z").Output()
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}
	for _, entry := range strings.Split(string(out), "\x00") {
		if entry == "" {
			continue
		}
		if isInternalDocPath(entry) {
			t.Errorf("internal doc %q must never be tracked in git", entry)
		}
	}
}

func TestPublicDocsDoNotCiteIgnoredDocs(t *testing.T) {
	forbidden := []struct {
		label string
		re    *regexp.Regexp
	}{
		{"docs/internal/", regexp.MustCompile(`docs/internal/`)},
		{"docs/handoff-", regexp.MustCompile(`docs/handoff-`)},
		{"AGENTS.md", regexp.MustCompile(`AGENTS\.md`)},
		// Match repo-local `.agents/` while allowing user home `~/.agents/skills/`.
		{".agents/", regexp.MustCompile(`(^|[^~/A-Za-z0-9_])\.agents/`)},
	}
	publicDocs := []string{
		"README.md",
		"README.zh-CN.md",
		"CONTRIBUTING.md",
		"CHANGELOG.md",
	}
	for _, root := range []string{"docs", "skills", ".github"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel := filepath.ToSlash(path)
			if d.IsDir() {
				if isInternalDocPath(rel) {
					return filepath.SkipDir
				}
				return nil
			}
			if isInternalDocPath(rel) {
				return nil
			}
			ext := strings.ToLower(filepath.Ext(rel))
			if ext == ".md" || ext == ".yml" || ext == ".yaml" {
				publicDocs = append(publicDocs, rel)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	for _, rel := range publicDocs {
		data, err := os.ReadFile(filepath.FromSlash(rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		text := string(data)
		for _, needle := range forbidden {
			if needle.re.MatchString(text) {
				t.Errorf("public document %s references internal path %q", rel, needle.label)
			}
		}
	}
}

func TestBuildBoundaryLicenseAndSourceMapConsistency(t *testing.T) {
	// Normal builds must exclude the MyGo automation plugin import.
	const autoImport = "github.com/egoist/mygo/plugins/automation"
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "dist", "build", ".mygo":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text := string(data)
		if !strings.Contains(text, autoImport) {
			return nil
		}
		if filepath.ToSlash(path) != "automation_e2e.go" || !strings.HasPrefix(strings.ReplaceAll(text, "\r\n", "\n"), "//go:build radio_e2e\n") {
			t.Errorf("%s imports %s without the radio_e2e build tag", path, autoImport)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk go files: %v", err)
	}

	// Generated frontend API must not expose Service.Close.
	mygoTS, err := os.ReadFile("src/mygo.ts")
	if err != nil {
		t.Fatalf("read src/mygo.ts: %v", err)
	}
	if regexp.MustCompile(`\bClose\s*\(`).Match(mygoTS) {
		t.Errorf("src/mygo.ts unexpectedly exposes Close()")
	}

	// Package license and notice files required for GPL-3.0 binary distribution.
	var pkg struct {
		License string `json:"license"`
	}
	rawPkg, err := os.ReadFile("package.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawPkg, &pkg); err != nil {
		t.Fatal(err)
	}
	if pkg.License != "GPL-3.0-only" {
		t.Errorf("package.json license = %q, want GPL-3.0-only", pkg.License)
	}
	for _, notice := range []string{"LICENSE", "THIRD_PARTY_NOTICES.md", "public/third-party-notices.txt"} {
		if info, statErr := os.Stat(notice); statErr != nil || info.Size() == 0 {
			t.Errorf("required license/notice file %s missing or empty", notice)
		}
	}

	// Keep every Source map path in docs/development.md valid and every internal/* package listed.
	devDoc, err := os.ReadFile("docs/development.md")
	if err != nil {
		t.Fatal(err)
	}
	_, afterMap, found := strings.Cut(strings.ReplaceAll(string(devDoc), "\r\n", "\n"), "\n## Source map\n")
	if !found {
		t.Fatal("docs/development.md missing ## Source map section")
	}
	mapSection, _, _ := strings.Cut(afterMap, "\n## ")
	rowRe := regexp.MustCompile("(?m)^\\|\\s*`([^`]+)`\\s*\\|")
	mapped := make(map[string]bool)
	for _, m := range rowRe.FindAllStringSubmatch(mapSection, -1) {
		p := strings.TrimSuffix(m[1], "/")
		mapped[p] = true
		if _, statErr := os.Stat(filepath.FromSlash(p)); statErr != nil {
			t.Errorf("docs/development.md Source map path %q does not exist: %v", m[1], statErr)
		}
	}
	entries, err := os.ReadDir("internal")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		p := "internal/" + entry.Name()
		if !mapped[p] {
			t.Errorf("docs/development.md Source map missing package %q", p)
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

	var skillCount int
	var allSkillDocs strings.Builder

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		skillDir := entry.Name()
		skillRoot := filepath.Join("skills", skillDir)
		skillPath := filepath.Join(skillRoot, "SKILL.md")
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

		// Collect Markdown docs inside each skill directory (excluding skills/README.md)
		// so MCP tool coverage guarantees every tool is documented in an actual skill.
		err = filepath.WalkDir(skillRoot, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !d.IsDir() && strings.HasSuffix(path, ".md") {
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
			t.Fatalf("walk %s: %v", skillRoot, err)
		}
	}

	if skillCount == 0 {
		t.Fatal("expected at least one skill directory under skills/")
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
	// Podcast tools use a shared schema builder in a separate file.
	podcastSrc, err := os.ReadFile("internal/control/podcasts.go")
	if err != nil {
		t.Fatal(err)
	}
	podcastMatches := regexp.MustCompile(`(?m)^\s*tool\("([a-z0-9_]+)",`).FindAllStringSubmatch(string(podcastSrc), -1)
	if len(podcastMatches) == 0 {
		t.Fatal("no podcast tools found")
	}
	mcpMatches = append(mcpMatches, podcastMatches...)
	skillCorpus := allSkillDocs.String()
	for _, m := range mcpMatches {
		toolName := m[1]
		if !strings.Contains(skillCorpus, "`"+toolName+"`") {
			t.Errorf("MCP tool %q from internal/control is not documented in skills/", toolName)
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

var (
	mdInlineLinkRe       = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	mdHTMLTagRe          = regexp.MustCompile(`<[^>]+>`)
	mdHeadingRe          = regexp.MustCompile(`^#{1,6}\s+(.*)$`)
	mdHTMLRefRe          = regexp.MustCompile(`(?:href|src)="([^"]+)"`)
	devStoreMapRowRe     = regexp.MustCompile("(?m)^\\|\\s*`internal/store`\\s*\\|([^|\\n]+)\\|")
	schemaVersionTokenRe = regexp.MustCompile(`(?i)\b(?:sqlite|schema)\s+v(\d+)\b`)
	radioDBLineRe        = regexp.MustCompile("(?m)^-\\s*`radio\\.db`[^\\n]+$")
)

func checkDevelopmentSchemaVersion(devDoc, wantVersion string) error {
	row := devStoreMapRowRe.FindStringSubmatch(devDoc)
	if row == nil {
		return fmt.Errorf("docs/development.md missing `internal/store` row in Source map")
	}
	rowTokens := schemaVersionTokenRe.FindAllStringSubmatch(row[1], -1)
	if len(rowTokens) == 0 {
		return fmt.Errorf("docs/development.md `internal/store` row must declare `schema v%s`", wantVersion)
	}
	for _, m := range rowTokens {
		if m[1] != wantVersion {
			return fmt.Errorf("docs/development.md `internal/store` row declares v%s, want v%s", m[1], wantVersion)
		}
	}
	for _, m := range schemaVersionTokenRe.FindAllStringSubmatch(devDoc, -1) {
		if m[1] != wantVersion {
			return fmt.Errorf("docs/development.md contains stale/mismatched schema reference %q, want v%s", m[0], wantVersion)
		}
	}
	return nil
}

func checkUserGuideRadioDBSchemaVersion(guidePath, guideDoc, wantVersion string) error {
	line := radioDBLineRe.FindString(guideDoc)
	if line == "" {
		return fmt.Errorf("%s missing `- `radio.db` ...` description line", guidePath)
	}
	tokens := schemaVersionTokenRe.FindAllStringSubmatch(line, -1)
	if len(tokens) == 0 {
		return fmt.Errorf("%s `radio.db` line must declare `schema v%s`", guidePath, wantVersion)
	}
	for _, m := range tokens {
		if m[1] != wantVersion {
			return fmt.Errorf("%s `radio.db` line declares %q, want v%s", guidePath, m[0], wantVersion)
		}
	}
	return nil
}

func TestSchemaVersionCheckRejectsStaleAndPrefixMismatch(t *testing.T) {
	valid := "| `internal/store` | SQLite (`schema v5`) catalog |\n"
	if err := checkDevelopmentSchemaVersion(valid, "5"); err != nil {
		t.Fatalf("expected valid doc to pass, got: %v", err)
	}
	for name, sample := range map[string]string{
		"prefix_v50":  "| `internal/store` | SQLite (`schema v50`) catalog |\n",
		"stale_v4":    "| `internal/store` | SQLite v4 catalog |\n",
		"mixed_v4_v5": "Uses SQLite v4 elsewhere.\n| `internal/store` | SQLite (`schema v5`) catalog |\n",
		"missing_row": "SQLite schema v5\n",
		"missing_ver": "| `internal/store` | SQLite catalog |\n",
	} {
		if err := checkDevelopmentSchemaVersion(sample, "5"); err == nil {
			t.Errorf("case %s: expected error, got nil", name)
		}
	}
	if err := checkUserGuideRadioDBSchemaVersion("guide.md", "- `radio.db`: SQLite **schema v5** database\n", "5"); err != nil {
		t.Fatalf("expected valid guide line to pass, got: %v", err)
	}
	if err := checkUserGuideRadioDBSchemaVersion("guide.md", "- `radio.db`: SQLite **schema v50** database\n", "5"); err == nil {
		t.Errorf("expected prefix mismatch v50 in guide line to fail")
	}
}

// githubHeadingSlugs extracts GitHub-style heading anchors from a Markdown file,
// skipping fenced code blocks and tracking duplicate heading suffixes (-1, -2, ...).
func githubHeadingSlugs(markdown string) map[string]bool {
	slugs := make(map[string]bool)
	counts := make(map[string]int)
	inFence := false
	fenceChar := byte(0)

	for _, rawLine := range strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			ch := trimmed[0]
			if !inFence {
				inFence = true
				fenceChar = ch
			} else if ch == fenceChar {
				inFence = false
				fenceChar = 0
			}
			continue
		}
		if inFence {
			continue
		}
		m := mdHeadingRe.FindStringSubmatch(trimmed)
		if m == nil {
			continue
		}
		heading := strings.TrimSpace(strings.TrimRight(m[1], "# \t"))
		heading = mdInlineLinkRe.ReplaceAllString(heading, "$1")
		heading = mdHTMLTagRe.ReplaceAllString(heading, "")
		heading = strings.ReplaceAll(heading, "`", "")

		var b strings.Builder
		for _, r := range strings.ToLower(heading) {
			switch {
			case unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsNumber(r) || r == '-' || r == '_':
				b.WriteRune(r)
			case r == ' ':
				b.WriteByte('-')
			}
		}
		base := b.String()
		if base == "" {
			continue
		}
		if n := counts[base]; n > 0 {
			slugs[fmt.Sprintf("%s-%d", base, n)] = true
		} else {
			slugs[base] = true
		}
		counts[base]++
	}
	return slugs
}

// stripMarkdownFencedCodeBlocks removes fenced code blocks (``` or ~~~)
// so link/anchor checks ignore example snippets inside code fences.
func stripMarkdownFencedCodeBlocks(markdown string) string {
	var out strings.Builder
	inFence := false
	fenceChar := byte(0)

	for _, rawLine := range strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			ch := trimmed[0]
			if !inFence {
				inFence = true
				fenceChar = ch
			} else if ch == fenceChar {
				inFence = false
				fenceChar = 0
			}
			continue
		}
		if inFence {
			continue
		}
		out.WriteString(rawLine)
		out.WriteByte('\n')
	}
	return out.String()
}

func TestStripMarkdownFencedCodeBlocks(t *testing.T) {
	md := "Real [link](README.md)\n```md\nFake [broken](does-not-exist.md)\n<img src=\"missing.png\">\n```\nAfter [ok](LICENSE)\n"
	stripped := stripMarkdownFencedCodeBlocks(md)
	if strings.Contains(stripped, "does-not-exist.md") || strings.Contains(stripped, "missing.png") {
		t.Fatalf("fenced block content was not stripped: %q", stripped)
	}
	if !strings.Contains(stripped, "README.md") || !strings.Contains(stripped, "LICENSE") {
		t.Fatalf("prose links were stripped unexpectedly: %q", stripped)
	}
}

func TestPublicDocsLinksAnchorsAndSchemaVersion(t *testing.T) {
	docPaths := []string{
		"README.md",
		"README.zh-CN.md",
		"CONTRIBUTING.md",
		"docs/development.md",
		"docs/user-guide.md",
		"docs/user-guide.zh-CN.md",
		"docs/agent-skills.md",
		"docs/agent-skills.zh-CN.md",
		"docs/images/README.md",
	}
	err := filepath.WalkDir("skills", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() && strings.HasSuffix(path, ".md") {
			docPaths = append(docPaths, filepath.ToSlash(path))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk skills: %v", err)
	}

	mdLinkRe := regexp.MustCompile(`\]\(([^)\s]+)\)`)
	slugCache := make(map[string]map[string]bool)
	loadSlugs := func(path string) (map[string]bool, error) {
		if s, ok := slugCache[path]; ok {
			return s, nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		s := githubHeadingSlugs(string(data))
		slugCache[path] = s
		return s, nil
	}

	for _, docPath := range docPaths {
		data, err := os.ReadFile(filepath.FromSlash(docPath))
		if err != nil {
			t.Fatalf("read %s: %v", docPath, err)
		}
		content := stripMarkdownFencedCodeBlocks(string(data))
		baseDir := filepath.Dir(filepath.FromSlash(docPath))

		var refs []string
		for _, m := range mdLinkRe.FindAllStringSubmatch(content, -1) {
			refs = append(refs, m[1])
		}
		for _, m := range mdHTMLRefRe.FindAllStringSubmatch(content, -1) {
			refs = append(refs, m[1])
		}

		for _, raw := range refs {
			if strings.Contains(raw, "://") || strings.HasPrefix(raw, "mailto:") {
				continue
			}
			filePart, frag, hasFrag := strings.Cut(raw, "#")
			target := filepath.FromSlash(docPath)
			if filePart != "" {
				target = filepath.Join(baseDir, filepath.FromSlash(filePart))
				if _, statErr := os.Stat(target); statErr != nil {
					t.Errorf("%s has broken local link %q (resolved %s): %v", docPath, raw, target, statErr)
					continue
				}
			}
			if hasFrag && frag != "" && strings.HasSuffix(target, ".md") {
				decoded, decErr := url.PathUnescape(frag)
				if decErr == nil {
					frag = decoded
				}
				slugs, slugErr := loadSlugs(target)
				if slugErr != nil {
					t.Errorf("%s failed reading link target %s: %v", docPath, target, slugErr)
					continue
				}
				if !slugs[strings.ToLower(frag)] {
					t.Errorf("%s has broken heading anchor %q (target %s)", docPath, raw, target)
				}
			}
		}
	}

	// Keep current SQLite schema version aligned with internal/store/store.go.
	storeSrc, err := os.ReadFile("internal/store/store.go")
	if err != nil {
		t.Fatalf("read internal/store/store.go: %v", err)
	}
	schemaRe := regexp.MustCompile(`(?m)^\s*const\s+currentSchemaVersion\s*=\s*(\d+)`)
	sm := schemaRe.FindSubmatch(storeSrc)
	if sm == nil {
		t.Fatal("currentSchemaVersion not found in internal/store/store.go")
	}
	wantVersion := string(sm[1])
	devDoc, err := os.ReadFile("docs/development.md")
	if err != nil {
		t.Fatalf("read docs/development.md: %v", err)
	}
	if err := checkDevelopmentSchemaVersion(string(devDoc), wantVersion); err != nil {
		t.Error(err)
	}
	for _, guidePath := range []string{"docs/user-guide.md", "docs/user-guide.zh-CN.md"} {
		guideDoc, err := os.ReadFile(guidePath)
		if err != nil {
			t.Fatalf("read %s: %v", guidePath, err)
		}
		if err := checkUserGuideRadioDBSchemaVersion(guidePath, string(guideDoc), wantVersion); err != nil {
			t.Error(err)
		}
	}
}

func TestStandaloneSkillsResolveCLI(t *testing.T) {
	var shared string
	for _, name := range []string{"control", "library", "transcript"} {
		path := "skills/radio-desktop-" + name + "/SKILL.md"
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		_, after, found := strings.Cut(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n## CLI fallback\n")
		if !found {
			t.Errorf("%s lacks inline CLI fallback", path)
			continue
		}
		section, _, _ := strings.Cut(after, "\n## ")
		rule := strings.Join(strings.Fields(section), " ")
		if shared != "" && rule != shared {
			t.Errorf("%s CLI fallback differs from the other skills", path)
		}
		shared = rule
		for _, constraint := range []string{
			"All MCP tools are enabled by default",
			"unable to start", "absolute `command` path", "The OS user and host control access",
			"one shell call", "run the requested command once", "`-f` and `-x`",
			"Reject relative paths and current-directory PATH hits", "ask for the install path",
			"`\"$bin\" ctl`", "for `radioctl`, `\"$bin\"` alone", "symlink name in `argv[0]`",
			"Never chain clients with `||`", "scan disks", "inspect processes", "launch the GUI",
		} {
			if !strings.Contains(rule, constraint) {
				t.Errorf("%s missing %q", path, constraint)
			}
		}
		for _, candidate := range []string{
			"user-specified trusted absolute path", "command -v radio-desktop", "command -v radioctl",
			"`/Applications/radio-desktop.app/Contents/MacOS/radio-desktop`",
			"`$HOME/Applications/radio-desktop.app/Contents/MacOS/radio-desktop`",
			"`$HOME/.local/radio-desktop.app/radio-desktop`", "`/opt/radio-desktop/radio-desktop`",
		} {
			_, rule, found = strings.Cut(rule, candidate)
			if !found {
				t.Errorf("%s missing or out of order: %s", path, candidate)
				break
			}
		}
	}
}

func TestMaintenanceGuideCoverage(t *testing.T) {
	for _, lang := range []string{"", ".zh-CN"} {
		for _, guide := range []string{"user-guide", "agent-skills"} {
			path := "docs/" + guide + lang + ".md"
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			required := []string{"refresh_feeds", "unsubscribe_feed", "get_feed_settings", "update_feed_settings", "get_download_stats", "download_remove", "get_settings", "update_settings", "changedFields", "restartRequired", "restartRequiredFields"}
			required = append(required, "get_speech_task", "cancel_speech_task", "setup_speech_runtime", "prepare_speech_model", "install_speech_model", "verify_speech_model", "remove_speech_model", "taskId", "errorCode")
			for _, pair := range []struct{ rpc, tool string }{
				{"catalog.status", "get_catalog_status"},
				{"catalog.sync", "sync_catalog"},
				{"stations.get", "get_station"},
				{"stations.countries", "list_station_countries"},
				{"stations.languages", "list_station_languages"},
				{"stations.tags", "list_station_tags"},
				{"stations.custom.add", "add_custom_station"},
				{"stations.custom.remove", "remove_custom_station"},
				{"history.remove", "remove_station_history"},
				{"history.clear", "clear_station_history"},
				{"podcasts.categories", "list_podcast_categories"},
				{"podcasts.charts", "get_podcast_charts"},
				{"podcasts.channel_shows", "list_channel_shows"},
				{"podcasts.discover", "discover_podcast"},
				{"stations.play_url", "play_url"},
				{"episodes.play_transient", "play_transient_episode"},
			} {
				required = append(required, pair.tool)
				if guide == "user-guide" {
					cmd := strings.ReplaceAll(strings.ReplaceAll(pair.rpc, ".", " "), "_", "-")
					required = append(required, "radio-desktop ctl "+cmd, pair.rpc)
				}
			}
			required = append(required, "playbackId", "candidateId", "artistId")
			if guide == "user-guide" {
				for _, cmd := range []string{"feeds refresh", "feeds unsubscribe", "feeds settings get", "feeds settings update", "downloads stats", "downloads remove", "settings get", "settings update", "speech task status", "speech task cancel", "speech runtime setup", "speech model prepare", "speech model install", "speech model verify", "speech model remove"} {
					required = append(required, "radio-desktop ctl "+cmd)
				}
			}
			for _, token := range required {
				if !strings.Contains(string(raw), token) {
					t.Errorf("%s missing %q", path, token)
				}
			}
		}
	}
}

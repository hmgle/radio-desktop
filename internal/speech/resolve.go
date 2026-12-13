package speech

import (
	"os"
	"os/exec"
	"path"
	"runtime"
	"strings"
)

// resolveToolPath resolves an executable setting for uv or ffmpeg.
//
// Explicit paths (including leading "~/" home-relative paths) are honored
// without falling back to other directories. Bare executable names (such as
// "uv" or "ffmpeg") check $PATH first and then common per-platform install
// directories so GUI app launches with a minimal PATH (notably macOS launchd)
// still locate user-installed tools.
func resolveToolPath(bin string) string {
	home, _ := os.UserHomeDir()
	return resolveToolPathWith(bin, runtime.GOOS, home, os.Getenv, exec.LookPath, isExecutableFile)
}

func resolveToolPathWith(
	bin string,
	goos string,
	home string,
	getenv func(string) string,
	lookPath func(string) (string, error),
	isExec func(string) bool,
) string {
	bin = strings.TrimSpace(bin)
	if bin == "" {
		return ""
	}
	bin = expandHomePath(bin, goos, home)
	if hasPathSeparator(bin, goos) {
		return bin
	}
	if resolved, err := lookPath(bin); err == nil && resolved != "" {
		return resolved
	}
	for _, dir := range commonToolDirs(goos, home, getenv) {
		for _, candidate := range candidateExecutables(dir, bin, goos, getenv) {
			if isExec(candidate) {
				return candidate
			}
		}
	}
	return bin
}

func expandHomePath(p, goos, home string) string {
	if home == "" {
		return p
	}
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") || (goos == "windows" && strings.HasPrefix(p, `~\`)) {
		return joinForOS(goos, home, p[2:])
	}
	return p
}

func hasPathSeparator(p, goos string) bool {
	if strings.ContainsRune(p, '/') {
		return true
	}
	if goos == "windows" {
		if strings.ContainsRune(p, '\\') {
			return true
		}
		if len(p) >= 2 && p[1] == ':' && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) {
			return true
		}
	}
	return false
}

func isAbsForOS(p, goos string) bool {
	if p == "" {
		return false
	}
	if goos == "windows" {
		if strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, `//`) {
			return true
		}
		return len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') &&
			((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z'))
	}
	return strings.HasPrefix(p, "/")
}

func joinForOS(goos string, parts ...string) string {
	if goos == "windows" {
		cleaned := make([]string, 0, len(parts))
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			part = strings.ReplaceAll(part, "/", `\`)
			if len(cleaned) == 0 {
				cleaned = append(cleaned, strings.TrimRight(part, `\`))
			} else {
				cleaned = append(cleaned, strings.Trim(part, `\`))
			}
		}
		return strings.Join(cleaned, `\`)
	}
	return path.Join(parts...)
}

// hasWindowsExt mirrors os/exec's hasExt helper for Windows executables.
func hasWindowsExt(name string) bool {
	i := strings.LastIndex(name, ".")
	if i < 0 {
		return false
	}
	return strings.LastIndexAny(name, `:\/`) < i
}

// windowsPathExts mirrors os/exec's pathExt helper on Windows.
func windowsPathExts(getenv func(string) string) []string {
	var raw string
	if getenv != nil {
		raw = getenv("PATHEXT")
	}
	if raw == "" {
		return []string{".com", ".exe", ".bat", ".cmd"}
	}
	var exts []string
	for _, e := range strings.Split(strings.ToLower(raw), ";") {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		if e[0] != '.' {
			e = "." + e
		}
		exts = append(exts, e)
	}
	return exts
}

func candidateExecutables(dir, bin, goos string, getenv func(string) string) []string {
	primary := joinForOS(goos, dir, bin)
	if goos != "windows" {
		return []string{primary}
	}
	exts := windowsPathExts(getenv)
	if len(exts) == 0 {
		return []string{primary}
	}
	out := make([]string, 0, len(exts)+1)
	if hasWindowsExt(bin) {
		out = append(out, primary)
	}
	for _, ext := range exts {
		out = append(out, primary+ext)
	}
	return out
}

func commonToolDirs(goos, home string, getenv func(string) string) []string {
	var raw []string
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if !isAbsForOS(dir, goos) {
			return
		}
		raw = append(raw, dir)
	}
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	home = strings.TrimSpace(home)
	if !isAbsForOS(home, goos) {
		home = ""
	}

	switch goos {
	case "darwin":
		add(getenv("XDG_BIN_HOME"))
		if home != "" {
			add(joinForOS(goos, home, ".local", "bin"))
		}
		if cargoHome := strings.TrimSpace(getenv("CARGO_HOME")); isAbsForOS(cargoHome, goos) {
			add(joinForOS(goos, cargoHome, "bin"))
		}
		if home != "" {
			add(joinForOS(goos, home, ".cargo", "bin"))
			add(joinForOS(goos, home, "bin"))
		}
		add("/opt/homebrew/bin")
		add("/opt/homebrew/sbin")
		add("/usr/local/bin")
		add("/usr/local/sbin")
		add("/opt/local/bin")
		add("/opt/local/sbin")
		if home != "" {
			add(joinForOS(goos, home, ".nix-profile", "bin"))
		}
		add("/nix/var/nix/profiles/default/bin")
		add("/run/current-system/sw/bin")
		add("/usr/bin")
		add("/bin")
		add("/usr/sbin")
		add("/sbin")
	case "windows":
		if home != "" {
			add(joinForOS(goos, home, ".local", "bin"))
		}
		if cargoHome := strings.TrimSpace(getenv("CARGO_HOME")); isAbsForOS(cargoHome, goos) {
			add(joinForOS(goos, cargoHome, "bin"))
		}
		if home != "" {
			add(joinForOS(goos, home, ".cargo", "bin"))
		}
		if localAppData := strings.TrimSpace(getenv("LOCALAPPDATA")); isAbsForOS(localAppData, goos) {
			add(joinForOS(goos, localAppData, "Microsoft", "WinGet", "Links"))
		}
		if programData := strings.TrimSpace(getenv("ProgramData")); isAbsForOS(programData, goos) {
			add(joinForOS(goos, programData, "chocolatey", "bin"))
		}
		if home != "" {
			add(joinForOS(goos, home, "scoop", "shims"))
		}
	default:
		add(getenv("XDG_BIN_HOME"))
		if home != "" {
			add(joinForOS(goos, home, ".local", "bin"))
		}
		if cargoHome := strings.TrimSpace(getenv("CARGO_HOME")); isAbsForOS(cargoHome, goos) {
			add(joinForOS(goos, cargoHome, "bin"))
		}
		if home != "" {
			add(joinForOS(goos, home, ".cargo", "bin"))
			add(joinForOS(goos, home, "bin"))
		}
		add("/usr/local/bin")
		add("/usr/local/sbin")
		add("/home/linuxbrew/.linuxbrew/bin")
		add("/snap/bin")
		if home != "" {
			add(joinForOS(goos, home, ".nix-profile", "bin"))
		}
		add("/nix/var/nix/profiles/default/bin")
		add("/usr/bin")
		add("/bin")
		add("/usr/sbin")
		add("/sbin")
	}

	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, dir := range raw {
		key := dir
		if goos == "windows" {
			dir = strings.ReplaceAll(dir, "/", `\`)
			key = strings.ToLower(strings.TrimRight(dir, `\`))
		} else {
			dir = path.Clean(dir)
			key = dir
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, dir)
	}
	return out
}

func formatToolDetail(version, resolved string) string {
	version = strings.TrimSpace(version)
	resolved = strings.TrimSpace(resolved)
	switch {
	case version != "" && resolved != "":
		return version + " (" + resolved + ")"
	case version != "":
		return version
	default:
		return resolved
	}
}

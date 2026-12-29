package speech

import (
	"os"
	"os/exec"
	"path"
	"runtime"
	"strings"
)

// ResolvedFFmpegPath returns the executable to run for decoding and diagnostics.
// A blank setting uses the default command name "ffmpeg".
func (c Config) ResolvedFFmpegPath() string {
	bin := strings.TrimSpace(c.FfmpegPath)
	if bin == "" {
		bin = "ffmpeg"
	}
	return resolveToolPath(bin)
}

func resolveToolPath(bin string) string {
	home, _ := os.UserHomeDir()
	return resolveToolPathWith(bin, runtime.GOOS, home, os.Getenv, exec.LookPath)
}

func resolveToolPathWith(bin, goos, home string, getenv func(string) string, lookPath func(string) (string, error)) string {
	bin = strings.TrimSpace(bin)
	if bin == "" {
		return ""
	}
	explicit := hasPathSeparator(bin, goos)
	home = strings.TrimSpace(home)
	if isAbsForOS(home, goos) {
		if bin == "~" {
			bin = home
		} else if strings.HasPrefix(bin, "~/") || (goos == "windows" && strings.HasPrefix(bin, `~\`)) {
			bin = joinForOS(goos, home, bin[2:])
		}
	}
	if explicit || hasPathSeparator(bin, goos) {
		return bin
	}
	if resolved, err := lookPath(bin); err == nil && resolved != "" {
		return resolved
	}
	for _, dir := range commonToolDirs(goos, home, getenv) {
		if resolved, err := lookPath(joinForOS(goos, dir, bin)); err == nil && resolved != "" {
			return resolved
		}
	}
	return bin
}

func hasPathSeparator(p, goos string) bool {
	return strings.ContainsRune(p, '/') || (goos == "windows" && (strings.ContainsRune(p, '\\') ||
		(len(p) >= 2 && p[1] == ':' && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')))))
}

func isAbsForOS(p, goos string) bool {
	if goos == "windows" {
		return strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, `//`) ||
			(len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') &&
				((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')))
	}
	return strings.HasPrefix(p, "/")
}

func joinForOS(goos string, parts ...string) string {
	if goos != "windows" {
		return path.Join(parts...)
	}
	var out string
	for _, p := range parts {
		if p = strings.ReplaceAll(strings.TrimSpace(p), "/", `\`); p == "" {
			continue
		}
		if out == "" {
			out = strings.TrimRight(p, `\`)
		} else {
			out += `\` + strings.Trim(p, `\`)
		}
	}
	return out
}

func commonToolDirs(goos, home string, getenv func(string) string) []string {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	if !isAbsForOS(home, goos) {
		home = ""
	}
	var out []string
	seen := map[string]struct{}{}
	add := func(base string, parts ...string) {
		if base = strings.TrimSpace(base); !isAbsForOS(base, goos) {
			return
		}
		dir := joinForOS(goos, append([]string{base}, parts...)...)
		key := dir
		if goos == "windows" {
			key = strings.ToLower(strings.TrimRight(dir, `\`))
		} else {
			dir = path.Clean(dir)
			key = dir
		}
		if _, dup := seen[key]; !dup {
			seen[key] = struct{}{}
			out = append(out, dir)
		}
	}

	if goos == "windows" {
		add(home, ".local", "bin")
		add(getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links")
		add(getenv("ProgramData"), "chocolatey", "bin")
		add(home, "scoop", "shims")
		return out
	}
	add(getenv("XDG_BIN_HOME"))
	add(home, ".local", "bin")
	add(home, "bin")
	if goos == "darwin" {
		for _, d := range []string{"/opt/homebrew/bin", "/opt/homebrew/sbin", "/usr/local/bin", "/usr/local/sbin", "/opt/local/bin", "/opt/local/sbin", "/run/current-system/sw/bin"} {
			add(d)
		}
	} else {
		for _, d := range []string{"/usr/local/bin", "/usr/local/sbin", "/home/linuxbrew/.linuxbrew/bin", "/snap/bin"} {
			add(d)
		}
	}
	add(home, ".nix-profile", "bin")
	for _, d := range []string{"/nix/var/nix/profiles/default/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"} {
		add(d)
	}
	return out
}

func formatToolDetail(version, resolved string) string {
	version, resolved = strings.TrimSpace(version), strings.TrimSpace(resolved)
	if version != "" && resolved != "" {
		return version + " (" + resolved + ")"
	}
	if version != "" {
		return version
	}
	return resolved
}

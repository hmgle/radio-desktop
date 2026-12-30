package speech

import (
	"os"
	"os/exec"
	"path"
	"runtime"
	"strings"
)

func (c Config) ResolvedFFmpegPath() string {
	bin := strings.TrimSpace(c.FfmpegPath)
	if bin == "" {
		bin = "ffmpeg"
	}
	home, _ := os.UserHomeDir()
	return resolveToolPathWith(bin, runtime.GOOS, home, os.Getenv, exec.LookPath)
}

func resolveToolPathWith(bin, goos, home string, getenv func(string) string, lookPath func(string) (string, error)) string {
	bin, home = strings.TrimSpace(bin), strings.TrimSpace(home)
	if bin == "" {
		return ""
	}
	explicit := hasPathSeparator(bin, goos)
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

func isASCIILetter(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') }

func hasPathSeparator(p, goos string) bool {
	return strings.ContainsRune(p, '/') || (goos == "windows" && (strings.ContainsRune(p, '\\') || (len(p) >= 2 && p[1] == ':' && isASCIILetter(p[0]))))
}

func isAbsForOS(p, goos string) bool {
	if goos != "windows" {
		return strings.HasPrefix(p, "/")
	}
	return strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, `//`) ||
		(len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') && isASCIILetter(p[0]))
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
	extra := []string{"/usr/local/bin", "/usr/local/sbin", "/home/linuxbrew/.linuxbrew/bin", "/snap/bin"}
	if goos == "darwin" {
		extra = []string{"/opt/homebrew/bin", "/opt/homebrew/sbin", "/usr/local/bin", "/usr/local/sbin", "/opt/local/bin", "/opt/local/sbin", "/run/current-system/sw/bin"}
	}
	for _, d := range extra {
		add(d)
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

package app

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestLocalControlSetupPlatform(t *testing.T) {
	setup, err := (&Service{}).GetLocalControlSetup()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		if setup != nil {
			t.Fatal("unexpected setup on unsupported platform")
		}
		return
	}
	path, err := os.Executable()
	if err != nil || setup == nil || !strings.Contains(setup.CLICommand, " ctl status --json") {
		t.Fatalf("missing setup for current executable: %v", err)
	}
	checkMCPConfig(t, setup.MCPConfig, path)
}

func checkMCPConfig(t *testing.T, config, path string) {
	t.Helper()
	var got any
	if err := json.Unmarshal([]byte(config), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"mcpServers": map[string]any{
			"radio-desktop": map[string]any{"command": path, "args": []any{"mcp"}},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected MCP config: %s", config)
	}
	if strings.Index(config, `"command":`) > strings.Index(config, `"args":`) {
		t.Errorf("expected command before args: %s", config)
	}
	if strings.HasSuffix(config, "\n") {
		t.Error("unexpected trailing newline in MCP config")
	}
}

func TestLocalControlSetupQuoting(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell examples")
	}
	t.Setenv("RADIO_DESKTOP_CONTROL_SOCKET", "/private/test.sock")
	dir := t.TempDir()
	for _, name := range []string{`播客 ' "$HOME" $(echo oops); <Tools & Apps> \ radio-desktop`, "radioctl"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, nil, 0700); err != nil {
			t.Fatal(err)
		}
		setup, err := localControlSetup(path, nil)
		if err != nil {
			t.Fatal(err)
		}
		checkMCPConfig(t, setup.MCPConfig, path)
		if strings.Contains(name, "&") && !strings.Contains(setup.MCPConfig, "<Tools & Apps>") {
			t.Errorf("HTML-escaped executable path: %s", setup.MCPConfig)
		}
		// Parse the command with a real shell without launching the application.
		out, err := exec.Command("sh", "-c", "set -- "+setup.CLICommand+`; printf '%s\n' "$@"`).Output()
		want := path + "\nctl\nstatus\n--json\n"
		if name == "radioctl" {
			want = path + "\nstatus\n--json\n"
		}
		if err != nil || string(out) != want {
			t.Fatalf("shell arguments %q, want %q (err %v)", out, want, err)
		}
	}
}

func TestLocalControlSetupRejectsUnavailablePaths(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", "./radio-desktop", dir, file, file + "-missing"} {
		if setup, err := localControlSetup(path, nil); err == nil || setup != nil {
			t.Errorf("accepted %q", path)
		}
	}
	if runtime.GOOS == "windows" {
		return
	}
	for _, path := range []string{file + "\n", file + "\xff"} {
		if err := os.WriteFile(path, nil, 0700); err != nil {
			if runtime.GOOS == "darwin" && strings.HasSuffix(path, "\xff") {
				continue // Some macOS volumes require valid UTF-8.
			}
			t.Fatal(err)
		}
		if setup, err := localControlSetup(path, nil); err == nil || setup != nil {
			t.Errorf("accepted unsafe clipboard path %q", path)
		}
	}
	if err := os.Chmod(file, 0700); err != nil {
		t.Fatal(err)
	}
	if setup, err := localControlSetup(file, errors.New("lookup failed")); err == nil || setup != nil {
		t.Error("ignored executable lookup failure")
	}
}

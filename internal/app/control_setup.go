package app

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"

	"radio-desktop/internal/control"
)

// LocalControlSetup contains copyable examples for this installation.
type LocalControlSetup struct {
	CLICommand string `json:"cliCommand"`
	MCPConfig  string `json:"mcpConfig"`
}

// GetLocalControlSetup returns nil on platforms without local control.
func (s *Service) GetLocalControlSetup() (*LocalControlSetup, error) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return nil, nil
	}
	return localControlSetup(os.Executable())
}

func localControlSetup(path string, lookupErr error) (*LocalControlSetup, error) {
	// Avoid pasting line breaks or silently replacing invalid bytes in JSON.
	if lookupErr != nil || !filepath.IsAbs(path) || !utf8.ValidString(path) || strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return nil, errors.New("cannot determine the executable path for local control")
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return nil, errors.New("local control executable unavailable")
	}

	// Quote only the POSIX shell argument. MCP starts the executable directly.
	command := "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
	if mode, _ := control.ShouldDispatch([]string{path}); mode != control.DispatchCTL {
		command += " ctl"
	}

	type mcpServer struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}
	var config strings.Builder
	enc := json.NewEncoder(&config)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(map[string]map[string]mcpServer{
		"mcpServers": {
			"radio-desktop": {Command: path, Args: []string{"mcp"}},
		},
	}); err != nil {
		return nil, err
	}
	return &LocalControlSetup{
		CLICommand: command + " status --json",
		MCPConfig:  strings.TrimSuffix(config.String(), "\n"),
	}, nil
}

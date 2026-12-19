package control

import (
	"path/filepath"
	"strings"
)

// DispatchMode identifies an early non-GUI entry point handled before
// single-instance lock acquisition, audio setup, SQLite open, or WebView init.
type DispatchMode string

const (
	DispatchNone DispatchMode = ""
	DispatchCTL  DispatchMode = "ctl"
	DispatchMCP  DispatchMode = "mcp"
)

// ShouldDispatch inspects argv (including argv[0] for radioctl symlinks) and
// returns whether main() should run the local CLI or MCP stdio bridge instead
// of launching the GUI or touching the single-instance lock.
func ShouldDispatch(args []string) (DispatchMode, []string) {
	if len(args) == 0 {
		return DispatchNone, nil
	}
	base := strings.ToLower(filepath.Base(args[0]))
	base = strings.TrimSuffix(base, ".exe")
	if base == "radioctl" {
		if len(args) >= 2 && args[1] == "mcp" {
			return DispatchMCP, args[2:]
		}
		return DispatchCTL, args[1:]
	}
	if len(args) >= 2 {
		switch args[1] {
		case "ctl":
			return DispatchCTL, args[2:]
		case "mcp":
			return DispatchMCP, args[2:]
		}
	}
	return DispatchNone, nil
}

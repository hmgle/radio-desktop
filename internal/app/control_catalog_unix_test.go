//go:build unix

package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"radio-desktop/internal/control"
	"radio-desktop/internal/directory"
	"radio-desktop/internal/model"
	"strings"
	"testing"
	"time"
)

type catalogClients struct {
	t  *testing.T
	tr control.Transport
}

func (c catalogClients) cli(args ...string) string {
	c.t.Helper()
	var buf bytes.Buffer
	if code := control.RunCLI(append(args, "--json"), control.CLIOptions{Transport: c.tr, Stdout: &buf, Stderr: &buf}); code != 0 || !json.Valid(buf.Bytes()) {
		c.t.Fatal(args, code, buf.String())
	}
	return buf.String()
}
func (c catalogClients) mcp(name string, args any) string {
	c.t.Helper()
	var in, out bytes.Buffer
	type obj = map[string]any
	if err := json.NewEncoder(&in).Encode(obj{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": obj{"name": name, "arguments": args}}); err != nil {
		c.t.Fatal(err)
	}
	if code := control.RunMCP(nil, control.MCPOptions{Transport: c.tr, Stdin: &in, Stdout: &out, Stderr: &out}); code != 0 || !strings.Contains(out.String(), `"isError":false`) {
		c.t.Fatal(name, code, out.String())
	}
	return out.String()
}
func (c catalogClients) check(out string, want ...string) {
	c.t.Helper()
	for _, s := range want {
		if !strings.Contains(out, s) {
			c.t.Fatal(s, out)
		}
	}
}

func TestRadioCatalogIPC(t *testing.T) {
	s := agentService(t)
	c := catalogClients{t, serveTestDesktop(t, s)}
	if err := s.store.PublishCatalog([]model.Station{{StationUUID: "a", Tags: "rock,roots,row", CountryCode: "DE", Language: "German", Name: "Foo"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddFavorite("a"); err != nil {
		t.Fatal(err)
	}
	c.check(c.cli("stations", "tags", "--prefix=ro", "--source", "favorites", "--limit", "1", "--offset=1"), `"value":"roots"`, `"has_more":true`)
	c.check(c.mcp("list_station_languages", map[string]any{"source": "all"}), "german")
	c.check(c.cli("stations", "countries", "--prefix", "de"), `"value":"DE"`)
	c.check(c.mcp("get_catalog_status", struct{}{}), `"catalogSize":1`, `"lastStationUUID"`)
	out := c.cli("stations", "custom", "add", "Local FM", "http://localhost:9000", "--homepage=https://example.org")
	var st control.StationSummary
	if err := json.Unmarshal([]byte(out), &st); err != nil || !st.Custom || st.StationUUID == "" {
		t.Fatal(out)
	}
	id := map[string]any{"stationUuid": st.StationUUID}
	c.check(c.mcp("get_station", id), "Local FM", "https://example.org")
	for _, uuid := range []string{"a", st.StationUUID, st.StationUUID} {
		if err := s.ReportStarted(uuid); err != nil {
			t.Fatal(err)
		}
	}
	c.check(c.mcp("remove_station_history", id), `"removed":2`)
	c.check(c.cli("history", "remove", st.StationUUID), `"changed":false`)
	c.check(c.cli("history", "clear"), `"removed":1`)
	c.check(c.mcp("clear_station_history", struct{}{}), `"changed":false`)
	c.check(c.mcp("remove_custom_station", id), `"changed":true`)
	if _, ok, err := s.store.GetStation(st.StationUUID); err != nil || ok {
		t.Fatal(ok, err)
	}
}

func TestCatalogSyncIPC(t *testing.T) {
	s := agentService(t)
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	defer close(release)
	s.dir = directory.New(directory.Options{APIURL: srv.URL})
	c := catalogClients{t, serveTestDesktop(t, s)}
	c.check(c.cli("catalog", "sync"), `"started":true`, `"syncing":true`)
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("sync did not reach directory")
	}
	c.check(c.mcp("sync_catalog", struct{}{}), `"started":false`, `"syncing":true`)
	c.check(c.cli("catalog", "status"), `"syncing":true`)
}

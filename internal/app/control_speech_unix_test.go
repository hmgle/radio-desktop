//go:build unix

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"radio-desktop/internal/control"
	"radio-desktop/internal/network"
	"radio-desktop/internal/speech"
)

func TestSpeechMaintenanceOverIPC(t *testing.T) {
	// Run real manager downloads against a stalled mirror. Canonical fallback
	// must never leave the test process, even when an assertion fails.
	started := make(chan struct{}, 1)
	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	t.Cleanup(mirror.Close)
	s := agentService(t)
	s.network = &network.Session{Transport: &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != mirror.Listener.Addr().String() {
			return nil, errors.New("unexpected fallback")
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}}
	if _, err := s.UpdateSettings(SettingsPatch{SubtitleModelMirror: &mirror.URL}); err != nil {
		t.Fatal(err)
	}
	tr := serveTestDesktop(t, s)
	type obj = map[string]any
	check := func(raw []byte, want string) {
		t.Helper()
		if !json.Valid(raw) || !bytes.Contains(raw, []byte(want)) || bytes.Contains(raw, []byte(s.dataDir)) || bytes.Contains(raw, []byte(mirror.URL)) {
			t.Fatalf("want %s in safe result, got %s", want, raw)
		}
	}
	cli := func(want string, args ...string) {
		t.Helper()
		var out bytes.Buffer
		code := control.RunCLI(append(args, "--json"), control.CLIOptions{Transport: tr, Stdout: &out, Stderr: &out})
		if code != 0 {
			t.Fatal(args, code, out.String())
		}
		check(out.Bytes(), want)
	}
	mcp := func(want, name string, args obj) {
		t.Helper()
		var in, out bytes.Buffer
		if err := json.NewEncoder(&in).Encode(obj{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": obj{"name": name, "arguments": args}}); err != nil {
			t.Fatal(err)
		}
		if code := control.RunMCP(nil, control.MCPOptions{Transport: tr, Stdin: &in, Stdout: &out, Stderr: &out}); code != 0 {
			t.Fatal(code, out.String())
		}
		var envelope struct {
			Result struct {
				IsError bool
				Content []struct{ Text string }
			}
		}
		if json.Unmarshal(out.Bytes(), &envelope) != nil || len(envelope.Result.Content) != 1 || envelope.Result.IsError != strings.HasPrefix(want, `"code":`) {
			t.Fatal(out.String())
		}
		check([]byte(envelope.Result.Content[0].Text), want)
	}
	id := speech.DefaultModelID
	model := obj{"modelId": id}
	cli(`"stage":"idle"`, "speech", "task", "status")
	mcp(`"changed":false`, "cancel_speech_task", obj{})
	var prev uint64
	for _, op := range []string{"setup", "prepare", "install"} {
		switch op {
		case "setup":
			mcp(`"stage":"starting"`, "setup_speech_runtime", obj{})
		case "prepare":
			cli(`"modelId":"`+id+`"`, "speech", "model", "prepare")
		case "install":
			mcp(`"stage":"starting"`, "install_speech_model", model)
		}
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			if s.SpeechGetTaskProgress().Stage == "failed" && strings.Contains(s.SpeechGetTaskProgress().Error, speech.ErrPlatform.Error()) {
				t.Skip("no native runtime for platform")
			}
			t.Fatal(s.SpeechGetTaskProgress())
		}
		p := s.SpeechGetTaskProgress()
		if !p.Running || p.TaskID <= prev || p.TotalBytes == 0 {
			t.Fatal(p)
		}
		prev = p.TaskID
		mcp(`"stage":"downloading"`, "get_speech_task", obj{})
		mcp(`"code":"busy_speech"`, "prepare_speech_model", obj{})
		mcp(`"code":"busy_speech"`, "remove_speech_model", model)
		mcp(`"code":"busy_speech"`, "verify_speech_model", model)
		if op == "setup" {
			mcp(`"changed":true`, "cancel_speech_task", obj{})
		} else {
			cli(`"changed":true`, "speech", "task", "cancel")
		}
		deadline := time.Now().Add(5 * time.Second)
		for s.SpeechGetTaskProgress().Running && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		cli(`"stage":"cancelled"`, "speech", "task", "status")
	}
	mcp(`"code":"integrity_failed"`, "verify_speech_model", model)
	for _, modelID := range []string{id, speech.VADModelID} {
		dir := speech.ModelDir(s.dataDir, modelID)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "file.part"), []byte("partial"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cli(`"changed":true`, "speech", "model", "remove", id)
	mcp(`"changed":false`, "remove_speech_model", model)
	if _, err := os.Stat(speech.ModelDir(s.dataDir, id)); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(speech.ModelDir(s.dataDir, speech.VADModelID), "file.part")); err != nil || s.GetSettings().SubtitleModel != id {
		t.Fatal(err)
	}
}

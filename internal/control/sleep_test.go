package control

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestDecodeSleepRequestValidation(t *testing.T) {
	if _, err := DecodeSleepRequest("sleep.set", []byte(`{}`)); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected invalid_argument for empty sleep.set, got %v", err)
	}
	if _, err := DecodeSleepRequest("sleep.set", []byte(`{"minutes":15,"endOfEpisode":true}`)); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected invalid_argument for both minutes and endOfEpisode, got %v", err)
	}
	if _, err := DecodeSleepRequest("sleep.set", []byte(`{"minutes":0}`)); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected invalid_argument for minutes=0, got %v", err)
	}
	if _, err := DecodeSleepRequest("sleep.set", []byte(`{"minutes":1441}`)); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected invalid_argument for minutes=1441, got %v", err)
	}
	if _, err := DecodeSleepRequest("sleep.set", []byte(`{"minutes":15,"expectedSessionId":1}`)); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected invalid_argument for expectedSessionId with minutes, got %v", err)
	}
	if _, err := DecodeSleepRequest("sleep.set", []byte(`{"endOfEpisode":true,"expectedSessionId":0}`)); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected invalid_argument for expectedSessionId=0, got %v", err)
	}
	got, err := DecodeSleepRequest("sleep.set", []byte(`{"minutes":45}`))
	if err != nil {
		t.Fatal(err)
	}
	if p := got.(*SleepSetParams); p.Minutes == nil || *p.Minutes != 45 {
		t.Fatalf("unexpected sleep.set params: %+v", p)
	}
	got, err = DecodeSleepRequest("sleep.cancel", []byte(`{"expectedGeneration":3}`))
	if err != nil {
		t.Fatal(err)
	}
	if p := got.(*SleepCancelParams); p.ExpectedGeneration == nil || *p.ExpectedGeneration != 3 {
		t.Fatalf("unexpected sleep.cancel params: %+v", p)
	}
}

func TestStrictVolumeMuteAndDuplicateCLIFlags(t *testing.T) {
	tr := newTestTransport(t, "strict.sock")
	srv := NewServer(tr, newFakeBackend(), nil)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// Strict decoding rejects null guards and unknown keys on both IPC and MCP.
	for _, tc := range []struct {
		method string
		tool   string
		raw    string
	}{
		{"playback.volume", "set_volume", `{"volume":35,"expectedSessionId":null}`},
		{"playback.volume", "set_volume", `{"volume":35,"extra":1}`},
		{"playback.mute", "set_muted", `{"muted":true,"expectedSessionId":null}`},
		{"playback.mute", "set_muted", `{"muted":true,"unexpected":123}`},
	} {
		resp := srv.dispatch(t.Context(), rawRequest{ID: "1", Method: tc.method, Params: json.RawMessage(tc.raw)})
		if resp.OK || resp.Error == nil || resp.Error.Code != CodeInvalidArgument {
			t.Fatalf("IPC %s %s expected invalid_argument, got %+v", tc.method, tc.raw, resp)
		}
		m := mcpServer{client: NewClient(tr)}
		res := m.invokeTool(t.Context(), tc.tool, []byte(tc.raw))
		if res["isError"] != true {
			t.Fatalf("MCP %s %s expected error, got %+v", tc.tool, tc.raw, res)
		}
	}

	// Duplicate CLI flags are rejected with usage exit code 2.
	for _, args := range [][]string{
		{"sleep", "set", "--minutes", "-1", "--minutes", "25"},
		{"sleep", "cancel", "--generation", "3", "--generation", "4"},
		{"volume", "30", "--session-id", "7", "--session-id", "8"},
		{"episodes", "mark", "--played", "--played", "ep1"},
	} {
		var buf bytes.Buffer
		if code := RunCLI(args, CLIOptions{Transport: tr, Stdout: &buf, Stderr: &buf}); code != 2 {
			t.Fatalf("CLI %v expected exit 2, got %d (%s)", args, code, buf.String())
		}
	}
}

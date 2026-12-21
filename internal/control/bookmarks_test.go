package control

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestBookmarkCLILiteralNotes(t *testing.T) {
	for _, note := range []string{"--json", "--foo", "两行 \"' 🐬\n第二行", "", strings.Repeat("字", 2048)} {
		for _, verb := range []string{"add", "edit"} {
			tr := methodProbe{calls: make(chan Request, 1)}
			args := []string{"bookmarks", verb, "id"}
			if verb == "add" {
				args = append(args, "--at", "01:23", "--allow-duplicate")
			}
			args = append(args, "--note", note, "--json")
			var buf bytes.Buffer
			if code := RunCLI(args, CLIOptions{Transport: tr, Stdout: &buf, Stderr: &buf}); code != 0 || !json.Valid(buf.Bytes()) {
				t.Fatal(code, buf.String())
			}
			req := <-tr.calls
			fields := req.Params.(map[string]any)
			if verb == "add" && (fields["positionMs"] != float64(83000) || fields["allowDuplicate"] != true) {
				t.Fatal(fields)
			}
			if val, ok := fields["note"].(string); val != note || verb == "edit" && !ok {
				t.Fatal(verb, fields)
			}
		}
	}
	for _, line := range []string{"add id", "add id --at -1", "add id --at 525601:00", "add id --at 0 --at 1", "edit id", "edit id --note", "edit id --note a --note b", "delete id --note a", "list id --limit 0", "list id --offset -1", "list id extra"} {
		if _, _, err := parsePodcastArgs(strings.Fields("bookmarks " + line)); err == nil || ErrorCode(err) != CodeInvalidArgument {
			t.Error(line, err)
		}
	}
}

func TestBookmarkSchemaAndValidation(t *testing.T) {
	m := mcpServer{allowLibraryWrites: true}
	required := map[string][]string{"list_bookmarks": {"episodeId"}, "add_bookmark": {"episodeId", "positionMs"}, "edit_bookmark": {"bookmarkId", "note"}, "delete_bookmark": {"bookmarkId"}}
	for _, tool := range m.visibleTools() {
		want, ok := required[tool.Name]
		if !ok {
			continue
		}
		schema := tool.InputSchema
		if schema["additionalProperties"] != false || !slices.Equal(schema["required"].([]string), want) {
			t.Fatal(tool)
		}
		props := schema["properties"].(map[string]any)
		for _, key := range want {
			if props[key] == nil {
				t.Fatal(tool)
			}
		}
		if n, ok := props["note"].(map[string]any); ok && (n["maxLength"] != 2048 || n["minLength"] != nil) {
			t.Fatal(tool)
		}
		if tool.Name == "add_bookmark" && (props["allowDuplicate"].(map[string]any)["type"] != "boolean" || props["positionMs"].(map[string]any)["minimum"] != 0) {
			t.Fatal(tool)
		}
		delete(required, tool.Name)
	}
	if len(required) != 0 {
		t.Fatal(required)
	}
	for name, cases := range map[string][]string{
		"list_bookmarks":  {`{"episodeId":"id","limit":41}`, `{"episodeId":"id","offset":-1}`, `{"episodeId":"id","limit":null}`},
		"add_bookmark":    {`{"episodeId":"id"}`, `{"episodeId":"id","positionMs":null}`, `{"episodeId":"id","positionMs":-1}`, `{"episodeId":"id","positionMs":31536000001}`, `{"episodeId":"id","positionMs":1,"note":null}`, `{"episodeId":"id","positionMs":1,"allowDuplicate":1}`, `{"episodeId":"id","positionMs":1,"note":"` + strings.Repeat("字", 2049) + `"}`},
		"edit_bookmark":   {`{"bookmarkId":"id"}`, `{"bookmarkId":"id","note":null}`, `{"bookmarkId":"id","note":"` + strings.Repeat("a", 2049) + `"}`},
		"delete_bookmark": {`{"bookmarkId":" "}`, `{"bookmarkId":"id","episodeId":"id"}`},
	} {
		for _, args := range append(cases, "{}", "null", "[]") {
			result := m.invokeTool(t.Context(), name, json.RawMessage(args))
			raw, _ := json.Marshal(result)
			if result["isError"] != true || !bytes.Contains(raw, []byte(CodeInvalidArgument)) {
				t.Fatal(name, result)
			}
		}
	}
}

package tools

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestM34StrictSchemaConstraints(t *testing.T) {
	schema := json.RawMessage(`{
		"type":"object",
		"properties":{
			"path":{"type":"string","minLength":2,"pattern":"^[a-z/]+\\.go$"},
			"count":{"type":"integer","minimum":1,"maximum":10},
			"mode":{"type":"string"},
			"single":{"oneOf":[
				{"type":"object","properties":{"name":{"type":"string","minLength":1}},"required":["name"],"additionalProperties":false},
				{"type":"object","properties":{"id":{"type":"integer","minimum":1}},"required":["id"],"additionalProperties":false}
			]}
		},
		"required":["path"],
		"additionalProperties":false
	}`)

	invalid := map[string]map[string]any{
		"unknown field": {"path": "a.go", "file_path": "typo.go"},
		"minLength":     {"path": "x"},
		"pattern":       {"path": "README.txt"},
		"minimum":       {"path": "a.go", "count": 0},
		"maximum":       {"path": "a.go", "count": 99},
		"oneOf none":    {"path": "a.go", "single": "nope"},
		"oneOf bad":     {"path": "a.go", "single": map[string]any{"name": ""}},
	}
	for name, args := range invalid {
		msg := validateToolArguments("demo", schema, args)
		if msg == "" {
			t.Errorf("%s: expected validation error for %+v", name, args)
		}
		if name == "unknown field" && !strings.Contains(msg, "file_path") {
			t.Errorf("unknown field error should name offending field: %s", msg)
		}
	}
	valid := map[string]any{"path": "internal/a.go", "count": 10, "single": map[string]any{"name": "x"}}
	if msg := validateToolArguments("demo", schema, valid); msg != "" {
		t.Fatalf("valid args rejected: %s", msg)
	}
}

func TestM34CoreToolSchemasRejectMisspelledParameters(t *testing.T) {
	cases := []struct {
		tool string
		args map[string]any
		bad  string
	}{
		{"edit_file", map[string]any{"path": "a.go", "file_path": "a.go", "new_str": "x"}, "file_path"},
		{"edit_file", map[string]any{"path": "a.go", "new_str": "x", "old_str": "y", "replaceAll": true}, "replaceAll"},
		{"multi_edit", map[string]any{"path": "a.go", "edits": []any{map[string]any{"new_str": "x"}}, "replaceAll": true}, "replaceAll"},
		{"glob", map[string]any{"pattern": "*.go", "patternn": "x"}, "patternn"},
		{"grep", map[string]any{"pattern": "x", "head_limit": 0, "context": -1}, "context"},
		{"repo_map", map[string]any{"max_line": 10}, "max_line"},
		{"read_file", map[string]any{"path": "a.go", "limitt": 5}, "limitt"},
	}
	for _, tc := range cases {
		var tool *simpleTool
		root := t.TempDir()
		switch tc.tool {
		case "edit_file":
			tool = newEditFileTool(root, nil)
		case "multi_edit":
			tool = newMultiEditTool(root, nil)
		case "glob":
			tool = newGlobTool(root)
		case "grep":
			tool = newGrepTool(root, nil)
		case "repo_map":
			tool = newRepoMapTool(root)
		case "read_file":
			tool = newReadFileTool(root, nil)
		}
		msg := validateToolArguments(tc.tool, tool.Parameters(), tc.args)
		if msg == "" || !strings.Contains(msg, tc.bad) {
			t.Errorf("%s args=%v: expected error mentioning %q, got %q", tc.tool, tc.args, tc.bad, msg)
		}
	}
}

package session

import (
	"encoding/json"
	"strings"
	"testing"
)

func testExportTree() *Tree {
	return &Tree{
		ID:            "sess-1",
		Title:         "Fix the widget",
		Cwd:           "/repo",
		CurrentBranch: "main",
		HeadID:        "n3",
		Branches:      map[string]string{"main": "n3", "side": "n2"},
		Nodes: map[string]*Node{
			"n1": {ID: "n1", Role: "user", Content: "please inspect api key sk-abcdefghijklmnopqrstuvwxyz012345", CreatedAt: 1},
			"n2": {ID: "n2", ParentID: "n1", Role: "assistant", Content: "side branch", CreatedAt: 2},
			"n3": {ID: "n3", ParentID: "n1", Role: "assistant", Content: "done", Reasoning: "think", CreatedAt: 3},
		},
		UsageInput: 10, UsageOutput: 20, CostUSD: 0.01,
	}
}

func TestExportJSONUsesCurrentBranchAndRedacts(t *testing.T) {
	raw, err := ExportJSON(testExportTree())
	if err != nil {
		t.Fatal(err)
	}
	var doc exportDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Nodes) != 2 {
		t.Fatalf("expected 2 nodes on the current branch, got %d", len(doc.Nodes))
	}
	if doc.Nodes[0].Role != "user" || doc.Nodes[1].ID != "n3" {
		t.Fatalf("unexpected export ordering: %+v", doc.Nodes)
	}
	if strings.Contains(string(raw), "sk-abcdefghijklmnopqrstuvwxyz012345") {
		t.Fatal("JSON export leaked an API key")
	}
	if doc.RedactedCount == 0 {
		t.Fatal("expected at least one redaction")
	}
	for _, n := range doc.Nodes {
		if n.ID == "n2" {
			t.Fatal("export included a node from another branch")
		}
	}
}

func TestExportMarkdownReadableAndRedacted(t *testing.T) {
	md := ExportMarkdown(testExportTree())
	for _, want := range []string{"# Fix the widget", "## USER", "## ASSISTANT", "done", "<details><summary>Reasoning</summary>"} {
		if !strings.Contains(md, want) {
			t.Fatalf("markdown export is missing %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "sk-abcdefghijklmnopqrstuvwxyz012345") {
		t.Fatal("markdown export leaked an API key")
	}
	if strings.Contains(md, "side branch") {
		t.Fatal("markdown export included another branch")
	}
	if !strings.Contains(md, "redacted") {
		t.Fatal("markdown export should mention redactions")
	}
}

func TestParseExportFormat(t *testing.T) {
	for _, raw := range []string{"", "md", "markdown", "MD"} {
		if f, ok := ParseExportFormat(raw); !ok || f != FormatMarkdown {
			t.Fatalf("ParseExportFormat(%q) = %q/%v", raw, f, ok)
		}
	}
	if f, ok := ParseExportFormat("json"); !ok || f != FormatJSON {
		t.Fatalf("json format not recognized: %q/%v", f, ok)
	}
	if _, ok := ParseExportFormat("pdf"); ok {
		t.Fatal("unknown export format should be rejected")
	}
}

func TestH05ExportRedactsTitleAndCwd(t *testing.T) {
	secret := "sk-abcdefghijklmnopqrstuvwxyz012345"
	tree := &Tree{
		ID: "s1", Title: "Fix key " + secret, Cwd: "/home/user/" + secret, CurrentBranch: "main",
		Nodes: map[string]*Node{"n1": {ID: "n1", Role: "user", Content: "hello", CreatedAt: 1}},
		HeadID: "n1",
	}
	raw, err := ExportJSON(tree)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("JSON export leaked title/cwd secret: %s", raw)
	}
	md := ExportMarkdown(tree)
	if strings.Contains(md, secret) {
		t.Fatalf("Markdown export leaked title/cwd secret:\n%s", md)
	}
}

package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func mcpTestEngine(t *testing.T) *Engine {
	t.Helper()
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "hello.txt"), []byte("hello-mcp"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { eng.Close() })
	return eng
}

func TestMCPServerInitializeListAndCall(t *testing.T) {
	eng := mcpTestEngine(t)
	reqs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"read_file","arguments":{"path":"hello.txt"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"does/not/exist"}`,
	}
	var out bytes.Buffer
	if err := ServeMCPStream(context.Background(), eng, strings.NewReader(strings.Join(reqs, "\n")+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 responses (notification must not reply), got %d:\n%s", len(lines), out.String())
	}
	var initResp struct {
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
			ServerInfo      struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &initResp); err != nil {
		t.Fatal(err)
	}
	if initResp.Result.ProtocolVersion != MCPProtocolVersion || initResp.Result.ServerInfo.Name != "forge" {
		t.Fatalf("unexpected initialize response: %s", lines[0])
	}

	var listResp struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				InputSchema any    `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &listResp); err != nil {
		t.Fatal(err)
	}
	var hasRead bool
	for _, tool := range listResp.Result.Tools {
		if tool.Name == "read_file" {
			hasRead = true
			if tool.InputSchema == nil {
				t.Fatal("read_file inputSchema is missing")
			}
		}
	}
	if !hasRead {
		t.Fatalf("tools/list is missing read_file: %s", lines[1])
	}

	var callResp struct {
		Result struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[2]), &callResp); err != nil {
		t.Fatal(err)
	}
	if callResp.Result.IsError || len(callResp.Result.Content) != 1 || !strings.Contains(callResp.Result.Content[0].Text, "hello-mcp") {
		t.Fatalf("unexpected tools/call response: %s", lines[2])
	}

	var errResp struct {
		Error struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(lines[3]), &errResp); err != nil {
		t.Fatal(err)
	}
	if errResp.Error.Code != -32601 {
		t.Fatalf("unknown method should return -32601, got %s", lines[3])
	}
}

func TestMCPServerDeniesWriteWithoutApproval(t *testing.T) {
	eng := mcpTestEngine(t)
	req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_file","arguments":{"path":"new.txt","content":"x"}}}`
	var out bytes.Buffer
	if err := ServeMCPStream(context.Background(), eng, strings.NewReader(req+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Result struct {
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Result.IsError {
		t.Fatalf("write_file must be denied without approval: %s", out.String())
	}
	if _, err := os.Stat(filepath.Join(eng.Cfg.Cwd, "new.txt")); !os.IsNotExist(err) {
		t.Fatal("denied write_file still created a file")
	}
}

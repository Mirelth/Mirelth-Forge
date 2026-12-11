package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	forgeversion "github.com/Mirelth/Mirelth-Forge/internal/version"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// MCPProtocolVersion is the Model Context Protocol revision served over stdio.
const MCPProtocolVersion = "2024-11-05"

type mcpServerRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpServerError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpServerResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpServerError `json:"error,omitempty"`
}

// ServeMCP runs Forge as an MCP stdio server. With allowAll=false, tools that
// require approval are denied (the client sees a clear error), so a read-only
// editor integration works without an interactive prompt.
func ServeMCP(ctx context.Context, cfg config.Config, allowAll bool) int {
	confirm := tools.ConfirmFunc(func(tools.ApprovalPrompt) tools.ApprovalChoice {
		if allowAll {
			return tools.ChoiceYes
		}
		return tools.ChoiceNo
	})
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm:           confirm,
		AllowUnconfigured: true,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "MCP 服务初始化失败：%v\n", err)
		return 1
	}
	defer eng.Close()
	if err := ServeMCPStream(ctx, eng, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "MCP 服务错误：%v\n", err)
		return 1
	}
	return 0
}

// ServeMCPStream handles newline-delimited JSON-RPC 2.0 (MCP stdio transport).
func ServeMCPStream(ctx context.Context, eng *Engine, r io.Reader, w io.Writer) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 8<<20)
	enc := json.NewEncoder(w)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req mcpServerRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = enc.Encode(mcpServerResponse{JSONRPC: "2.0", Error: &mcpServerError{Code: -32700, Message: "parse error"}})
			continue
		}
		resp, respond := handleMCPRequest(ctx, eng, req)
		if !respond {
			continue
		}
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
	return sc.Err()
}

func handleMCPRequest(ctx context.Context, eng *Engine, req mcpServerRequest) (mcpServerResponse, bool) {
	// Notifications carry no id and must not receive a response.
	if len(req.ID) == 0 {
		return mcpServerResponse{}, false
	}
	ok := func(result any) (mcpServerResponse, bool) {
		return mcpServerResponse{JSONRPC: "2.0", ID: req.ID, Result: result}, true
	}
	fail := func(code int, msg string) (mcpServerResponse, bool) {
		return mcpServerResponse{JSONRPC: "2.0", ID: req.ID, Error: &mcpServerError{Code: code, Message: msg}}, true
	}

	switch req.Method {
	case "initialize":
		return ok(map[string]any{
			"protocolVersion": MCPProtocolVersion,
			"capabilities": map[string]any{
				"tools": map[string]any{"listChanged": false},
			},
			"serverInfo": map[string]any{
				"name":    "forge",
				"version": forgeversion.Get(),
			},
		})
	case "ping":
		return ok(map[string]any{})
	case "tools/list":
		return ok(map[string]any{"tools": mcpToolList(eng)})
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || strings.TrimSpace(p.Name) == "" {
			return fail(-32602, "invalid params: name is required")
		}
		tool, exists := eng.Registry.Get(p.Name)
		if !exists {
			return fail(-32602, "unknown tool: "+p.Name)
		}
		args := p.Arguments
		if len(args) == 0 || string(args) == "null" {
			args = json.RawMessage(`{}`)
		}
		res, err := tool.Execute(ctx, args)
		if err != nil {
			return ok(map[string]any{
				"content": []map[string]any{{"type": "text", "text": "tool execution failed: " + err.Error()}},
				"isError": true,
			})
		}
		if res == nil {
			res = synth.NewToolResult("")
		}
		return ok(map[string]any{
			"content": []map[string]any{{"type": "text", "text": res.Content}},
			"isError": res.IsError,
		})
	case "resources/list":
		return ok(map[string]any{"resources": []any{}})
	case "prompts/list":
		return ok(map[string]any{"prompts": []any{}})
	default:
		return fail(-32601, "method not found: "+req.Method)
	}
}

func mcpToolList(eng *Engine) []map[string]any {
	defs := eng.Registry.Definitions()
	out := make([]map[string]any, 0, len(defs))
	for _, def := range defs {
		fn, _ := def["function"].(map[string]any)
		if fn == nil {
			continue
		}
		name, _ := fn["name"].(string)
		if name == "" {
			continue
		}
		desc, _ := fn["description"].(string)
		out = append(out, map[string]any{
			"name":        name,
			"description": desc,
			"inputSchema": fn["parameters"],
		})
	}
	return out
}

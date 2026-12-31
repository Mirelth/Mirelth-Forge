package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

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

// MCPStreamOptions adds optional fine-grained tool authorization and
// request-level hooks for the MCP stdio server. Guard still enforces the
// normal approval/taint/sandbox policies underneath.
type MCPStreamOptions struct {
	AllowTools map[string]bool
	DenyTools  map[string]bool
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
	stopCron := startHeadlessCronTicker(ctx, eng, nil)
	defer stopCron()
	opts := parseMCPStreamOptionsFromEnv()
	if err := ServeMCPStreamWithOptions(ctx, eng, os.Stdin, os.Stdout, opts); err != nil {
		fmt.Fprintf(os.Stderr, "MCP 服务错误：%v\n", err)
		return 1
	}
	return 0
}

func parseMCPStreamOptionsFromEnv() MCPStreamOptions {
	parseSet := func(envKey string) map[string]bool {
		raw := strings.TrimSpace(os.Getenv(envKey))
		if raw == "" {
			return nil
		}
		out := map[string]bool{}
		for _, part := range strings.Split(raw, ",") {
			if name := strings.TrimSpace(part); name != "" {
				out[name] = true
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
	return MCPStreamOptions{
		AllowTools: parseSet("FORGE_MCP_ALLOW_TOOLS"),
		DenyTools:  parseSet("FORGE_MCP_DENY_TOOLS"),
	}
}

// ServeMCPStream handles newline-delimited JSON-RPC 2.0 (MCP stdio transport).
// Requests are executed concurrently on per-request contexts while responses
// are emitted in arrival order so clients that correlate by position still see
// a stable stream. notifications/cancelled cancels the matching in-flight
// request.
func ServeMCPStream(ctx context.Context, eng *Engine, r io.Reader, w io.Writer) error {
	return ServeMCPStreamWithOptions(ctx, eng, r, w, MCPStreamOptions{})
}

// ServeMCPStreamWithOptions is ServeMCPStream with fine-grained tool policy.
func ServeMCPStreamWithOptions(ctx context.Context, eng *Engine, r io.Reader, w io.Writer, opts MCPStreamOptions) error {
	type orderedResult struct {
		seq     int
		resp    mcpServerResponse
		respond bool
	}
	results := make(chan orderedResult, 64)
	collectorErr := make(chan error, 1)
	go func() {
		enc := json.NewEncoder(w)
		pending := map[int]orderedResult{}
		next := 0
		encode := func(res mcpServerResponse) error {
			return enc.Encode(res)
		}
		var writeErr error
		for res := range results {
			if writeErr != nil {
				continue
			}
			pending[res.seq] = res
			for {
				cur, ok := pending[next]
				if !ok {
					break
				}
				delete(pending, next)
				next++
				if cur.respond {
					if err := encode(cur.resp); err != nil {
						writeErr = err
					}
				}
			}
		}
		collectorErr <- writeErr
	}()

	var activeMu sync.Mutex
	active := map[string]context.CancelFunc{}
	var wg sync.WaitGroup
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 8<<20)
	seq := 0
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req mcpServerRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			mySeq := seq
			seq++
			wg.Add(1)
			go func() {
				defer wg.Done()
				results <- orderedResult{seq: mySeq, resp: mcpServerResponse{JSONRPC: "2.0", Error: &mcpServerError{Code: -32700, Message: "parse error"}}, respond: true}
			}()
			continue
		}
		// notifications/cancelled: cancel the matching in-flight request.
		if req.Method == "notifications/cancelled" || req.Method == "notifications/canceled" {
			var p struct {
				RequestID json.RawMessage `json:"requestId"`
			}
			_ = json.Unmarshal(req.Params, &p)
			key := mcpIDKey(p.RequestID)
			activeMu.Lock()
			cancel := active[key]
			activeMu.Unlock()
			if cancel != nil {
				cancel()
			}
			continue
		}
		mySeq := seq
		seq++
		if len(req.ID) == 0 {
			// Other notifications carry no id and need no response.
			wg.Add(1)
			go func() {
				defer wg.Done()
				results <- orderedResult{seq: mySeq, respond: false}
			}()
			continue
		}
		idKey := mcpIDKey(req.ID)
		reqCtx, cancel := context.WithCancel(ctx)
		activeMu.Lock()
		active[idKey] = cancel
		activeMu.Unlock()
		wg.Add(1)
		go func(req mcpServerRequest, reqCtx context.Context, cancel context.CancelFunc, idKey string, mySeq int) {
			defer wg.Done()
			defer cancel()
			resp, respond := handleMCPRequestWithOptions(reqCtx, eng, req, opts)
			activeMu.Lock()
			delete(active, idKey)
			activeMu.Unlock()
			results <- orderedResult{seq: mySeq, resp: resp, respond: respond}
		}(req, reqCtx, cancel, idKey, mySeq)
	}
	wg.Wait()
	close(results)
	writeErr := <-collectorErr
	if writeErr != nil {
		return writeErr
	}
	return sc.Err()
}

// mcpIDKey normalizes numeric or string JSON-RPC ids for cancellation lookup.
func mcpIDKey(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var v any
	if json.Unmarshal(raw, &v) == nil {
		switch x := v.(type) {
		case string:
			return x
		case float64:
			if x == float64(int64(x)) {
				return fmt.Sprintf("%d", int64(x))
			}
			return fmt.Sprintf("%v", x)
		}
	}
	return strings.Trim(trimmed, `"`)
}

func handleMCPRequest(ctx context.Context, eng *Engine, req mcpServerRequest) (mcpServerResponse, bool) {
	return handleMCPRequestWithOptions(ctx, eng, req, MCPStreamOptions{})
}

func handleMCPRequestWithOptions(ctx context.Context, eng *Engine, req mcpServerRequest, opts MCPStreamOptions) (mcpServerResponse, bool) {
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
	if err := ctx.Err(); err != nil {
		return fail(-32800, "request cancelled")
	}

	switch req.Method {
	case "initialize":
		return ok(map[string]any{
			"protocolVersion": MCPProtocolVersion,
			"capabilities": map[string]any{
				"tools":     map[string]any{"listChanged": false},
				"resources": map[string]any{"subscribe": false, "listChanged": false},
				"prompts":   map[string]any{"listChanged": false},
			},
			"serverInfo": map[string]any{
				"name":    "forge",
				"version": forgeversion.Get(),
			},
		})
	case "ping":
		return ok(map[string]any{})
	case "tools/list":
		return ok(map[string]any{"tools": mcpToolListWithOptions(eng, opts)})
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || strings.TrimSpace(p.Name) == "" {
			return fail(-32602, "invalid params: name is required")
		}
		if opts.DenyTools != nil && opts.DenyTools[p.Name] {
			return fail(-32003, "tool denied by MCP policy: "+p.Name)
		}
		if len(opts.AllowTools) > 0 && !opts.AllowTools[p.Name] {
			return fail(-32003, "tool not allowed by MCP policy: "+p.Name)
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
		if ctx.Err() != nil {
			return fail(-32800, "request cancelled")
		}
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
			"content": mcpToolResultContent(res.Content),
			"isError": res.IsError,
		})
	case "resources/list":
		return ok(map[string]any{"resources": []any{}})
	case "resources/read":
		return fail(-32602, "resource not found")
	case "prompts/list":
		return ok(map[string]any{"prompts": []any{}})
	case "prompts/get":
		return fail(-32602, "prompt not found")
	default:
		return fail(-32601, "method not found: "+req.Method)
	}
}

// mcpToolResultContent converts tool output into MCP content blocks, including
// image blocks for data:image/...;base64,... payloads and structured resource
// links alongside plain text.
func mcpToolResultContent(content string) []map[string]any {
	// Extract Forge HMAC-signed [forge-tool-image:...] sidecar markers emitted
	// by screenshot/image tools alongside data:image/...;base64,... payloads.
	var blocks []map[string]any
	cleanText, payloads, _ := config.ToolMessageWireContent(content)
	if len(payloads) > 0 {
		for _, img := range payloads {
			blocks = append(blocks, map[string]any{"type": "image", "mimeType": img.MIME, "data": img.Base64})
		}
		if strings.TrimSpace(cleanText) != "" {
			blocks = append([]map[string]any{{"type": "text", "text": cleanText}}, blocks...)
		}
		if len(blocks) > 0 {
			return blocks
		}
	}
	trimmed := strings.TrimSpace(content)
	if strings.HasPrefix(trimmed, "data:image/") {
		rest := strings.TrimPrefix(trimmed, "data:")
		if semi := strings.Index(rest, ";base64,"); semi > 0 {
			mime := rest[:semi]
			data := rest[semi+len(";base64,"):]
			if data != "" {
				return []map[string]any{{"type": "image", "mimeType": mime, "data": data}}
			}
		}
	}
	// Multi-line output that embeds image data URIs is split into text and
	// image blocks so non-text payloads survive without corrupting text.
	var textBuf []string
	flushText := func() {
		if len(textBuf) == 0 {
			return
		}
		blocks = append(blocks, map[string]any{"type": "text", "text": strings.Join(textBuf, "\n")})
		textBuf = nil
	}
	for _, line := range strings.Split(content, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "data:image/") {
			if semi := strings.Index(t, ";base64,"); semi > 0 {
				flushText()
				mime := strings.TrimPrefix(t[:semi], "data:")
				blocks = append(blocks, map[string]any{"type": "image", "mimeType": mime, "data": t[semi+len(";base64,"):]})
				continue
			}
		}
		textBuf = append(textBuf, line)
	}
	flushText()
	if len(blocks) == 0 {
		return []map[string]any{{"type": "text", "text": content}}
	}
	return blocks
}

func mcpToolList(eng *Engine) []map[string]any {
	return mcpToolListWithOptions(eng, MCPStreamOptions{})
}

func mcpToolListWithOptions(eng *Engine, opts MCPStreamOptions) []map[string]any {
	defs := eng.Registry.Definitions()
	out := make([]map[string]any, 0, len(defs))
	for _, def := range defs {
		fn, _ := def["function"].(map[string]any)
		if name, _ := fn["name"].(string); name != "" {
			if opts.DenyTools != nil && opts.DenyTools[name] {
				continue
			}
			if len(opts.AllowTools) > 0 && !opts.AllowTools[name] {
				continue
			}
		}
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

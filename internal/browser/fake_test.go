package browser

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
)

// fakeNode is one element of the scripted page. The fake CDP transport below
// renders it as both a DOM tree and an accessibility tree so observe/ref and
// program behaviour can be tested without launching Chrome or touching the
// network.
type fakeNode struct {
	Backend  int
	Tag      string
	Role     string
	Name     string
	Type     string
	Value    string
	Text     string
	Attrs    map[string]string
	Disabled bool
	Password bool
	Checked  bool

	Clicked   bool
	FillCount int
}

// fakeCDP implements cdpConn with deterministic answers. document token changes
// on Page.navigate, which is how navigation invalidation is exercised.
type fakeCDP struct {
	mu          sync.Mutex
	token       int
	title       string
	nodes       []*fakeNode
	handlers    map[string][]func(json.RawMessage)
	methods     []string
	dialogCalls []map[string]any
	closed      bool
}

func newFakeCDP(nodes ...*fakeNode) *fakeCDP {
	return &fakeCDP{token: 1, nodes: nodes, handlers: map[string][]func(json.RawMessage){}}
}

func (f *fakeCDP) setNodes(nodes ...*fakeNode) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nodes = nodes
}

func (f *fakeCDP) nodeByBackend(id int) *fakeNode {
	for _, n := range f.nodes {
		if n.Backend == id {
			return n
		}
	}
	return nil
}

func (f *fakeCDP) nodeByObjectID(objectID string) *fakeNode {
	var id int
	if _, err := fmt.Sscanf(objectID, "obj-%d", &id); err != nil {
		return nil
	}
	return f.nodeByBackend(id)
}

func (f *fakeCDP) on(method string, fn func(json.RawMessage)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers[method] = append(f.handlers[method], fn)
}

func (f *fakeCDP) emit(method string, raw json.RawMessage) {
	f.mu.Lock()
	hs := append([]func(json.RawMessage){}, f.handlers[method]...)
	f.mu.Unlock()
	for _, h := range hs {
		h(raw)
	}
}

func (f *fakeCDP) waitEvent(context.Context, string) <-chan struct{} {
	ch := make(chan struct{}, 1)
	ch <- struct{}{}
	return ch
}

func (f *fakeCDP) close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
}

func (f *fakeCDP) call(_ context.Context, method string, params any) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.methods = append(f.methods, method)
	p, _ := params.(map[string]any)

	switch method {
	case "Page.enable", "Runtime.enable", "Network.enable", "Fetch.enable", "Accessibility.enable":
		return json.RawMessage(`{}`), nil
	case "Page.handleJavaScriptDialog":
		f.dialogCalls = append(f.dialogCalls, p)
		return json.RawMessage(`{}`), nil
	case "Page.navigate":
		f.token++
		f.title = "Fake Page"
		return json.RawMessage(`{"frameId":"F1"}`), nil
	case "Page.captureScreenshot":
		png := []byte("\x89PNG\r\n\x1a\nfake")
		return mustJSON(map[string]any{"data": base64.StdEncoding.EncodeToString(png)}), nil
	case "Input.insertText", "Input.dispatchKeyEvent":
		return json.RawMessage(`{}`), nil
	case "DOM.getDocument":
		return f.getDocument(p), nil
	case "Accessibility.getFullAXTree":
		return f.getAXTree(), nil
	case "DOM.resolveNode":
		id := intParam(p["backendNodeId"])
		node := f.nodeByBackend(id)
		if node == nil {
			return nil, fmt.Errorf("CDP DOM.resolveNode: no node %d", id)
		}
		return mustJSON(map[string]any{"object": map[string]any{"objectId": fmt.Sprintf("obj-%d", id)}}), nil
	case "Runtime.evaluate":
		expr, _ := p["expression"].(string)
		return f.evaluate(expr), nil
	case "Runtime.callFunctionOn":
		return f.callFunction(p)
	default:
		return nil, fmt.Errorf("fake CDP: unsupported method %s", method)
	}
}

func (f *fakeCDP) getDocument(p map[string]any) json.RawMessage {
	depth := -1
	if p != nil {
		depth = intParam(p["depth"])
	}
	root := map[string]any{
		"nodeId":        1,
		"backendNodeId": f.token,
		"nodeType":      9,
		"nodeName":      "#document",
	}
	if depth != 0 {
		children := make([]any, 0, len(f.nodes))
		for i, n := range f.nodes {
			attrs := []string{}
			for k, v := range n.Attrs {
				attrs = append(attrs, k, v)
			}
			if n.Type != "" {
				attrs = append(attrs, "type", n.Type)
			}
			if n.Password {
				attrs = append(attrs, "type", "password")
			}
			if n.Disabled {
				attrs = append(attrs, "disabled", "")
			}
			if n.Checked {
				attrs = append(attrs, "checked", "")
			}
			children = append(children, map[string]any{
				"nodeId":        i + 2,
				"backendNodeId": n.Backend,
				"nodeType":      1,
				"nodeName":      strings.ToUpper(n.Tag),
				"attributes":    attrs,
			})
		}
		root["children"] = children
	}
	return mustJSON(map[string]any{"root": root})
}

func (f *fakeCDP) getAXTree() json.RawMessage {
	nodes := make([]any, 0, len(f.nodes)+2)
	nodes = append(nodes, map[string]any{
		"nodeId":   "ignored-root",
		"ignored":  true,
		"role":     map[string]any{"type": "role", "value": "none"},
		"name":     map[string]any{"type": "computedString", "value": ""},
		"childIds": []string{},
	})
	for i, n := range f.nodes {
		role := n.Role
		if role == "" {
			role = defaultRole(n)
		}
		name := n.Name
		if name == "" {
			name = n.Text
		}
		props := []any{}
		if n.Password {
			props = append(props, map[string]any{
				"name":  "protected",
				"value": map[string]any{"type": "boolean", "value": true},
			})
		}
		if n.Checked {
			props = append(props, map[string]any{
				"name":  "checked",
				"value": map[string]any{"type": "booleanOrUndefined", "value": true},
			})
		}
		nodes = append(nodes, map[string]any{
			"nodeId":           fmt.Sprintf("ax-%d", i),
			"ignored":          false,
			"role":             map[string]any{"type": "role", "value": role},
			"name":             map[string]any{"type": "computedString", "value": name},
			"properties":       props,
			"backendDOMNodeId": n.Backend,
		})
	}
	return mustJSON(map[string]any{"nodes": nodes})
}

func defaultRole(n *fakeNode) string {
	switch n.Tag {
	case "a":
		return "link"
	case "button":
		return "button"
	case "select":
		return "combobox"
	case "textarea":
		return "textbox"
	case "input":
		switch n.Type {
		case "checkbox":
			return "checkbox"
		case "radio":
			return "radio"
		}
		return "textbox"
	default:
		return "generic"
	}
}

func (f *fakeCDP) evaluate(expr string) json.RawMessage {
	switch {
	case strings.Contains(expr, "forge:eval:locate-text"):
		for _, n := range f.nodes {
			if n.Text != "" {
				return mustJSON(map[string]any{"result": map[string]any{
					"type": "object", "objectId": fmt.Sprintf("obj-%d", n.Backend),
				}})
			}
		}
		return mustJSON(map[string]any{"result": map[string]any{"type": "object", "subtype": "null"}})
	case strings.Contains(expr, "forge:eval:text-extract"):
		for _, n := range f.nodes {
			if n.Text != "" {
				return mustJSON(map[string]any{"result": map[string]any{"type": "string", "value": n.Text}})
			}
		}
		return mustJSON(map[string]any{"result": map[string]any{"type": "string", "value": ""}})
	case strings.Contains(expr, "forge:eval:query"):
		for _, n := range f.nodes {
			id := n.Attrs["id"]
			if id != "" && strings.Contains(expr, "#"+id) {
				return mustJSON(map[string]any{"result": map[string]any{
					"type": "object", "objectId": fmt.Sprintf("obj-%d", n.Backend),
				}})
			}
		}
		return mustJSON(map[string]any{"result": map[string]any{"type": "object", "subtype": "null"}})
	case strings.Contains(expr, "forge:eval:wait-selector"):
		for _, n := range f.nodes {
			id := n.Attrs["id"]
			if id != "" && strings.Contains(expr, "#"+id) {
				return mustJSON(map[string]any{"result": map[string]any{"type": "boolean", "value": true}})
			}
		}
		return mustJSON(map[string]any{"result": map[string]any{"type": "boolean", "value": false}})
	case strings.Contains(expr, "forge:eval:wait-text"):
		for _, n := range f.nodes {
			if n.Text != "" && strings.Contains(expr, jsString(n.Text)) {
				return mustJSON(map[string]any{"result": map[string]any{"type": "boolean", "value": true}})
			}
		}
		return mustJSON(map[string]any{"result": map[string]any{"type": "boolean", "value": false}})
	case strings.Contains(expr, "document.title"):
		return mustJSON(map[string]any{"result": map[string]any{"type": "string", "value": f.title}})
	default:
		return mustJSON(map[string]any{"result": map[string]any{"type": "undefined"}})
	}
}

func (f *fakeCDP) callFunction(p map[string]any) (json.RawMessage, error) {
	objectID, _ := p["objectId"].(string)
	fn, _ := p["functionDeclaration"].(string)
	node := f.nodeByObjectID(objectID)
	if node == nil {
		return nil, fmt.Errorf("fake CDP: unknown object %q", objectID)
	}
	switch {
	case strings.Contains(fn, "forge:meta"):
		return mustJSON(map[string]any{"result": map[string]any{"type": "object", "value": map[string]any{
			"password": node.Password,
			"tag":      node.Tag,
			"disabled": node.Disabled,
		}}}), nil
	case strings.Contains(fn, "forge:click"):
		if node.Disabled {
			return mustJSON(map[string]any{"result": map[string]any{"type": "string", "value": "forge:disabled"}}), nil
		}
		node.Clicked = true
		return mustJSON(map[string]any{"result": map[string]any{"type": "string", "value": "OK"}}), nil
	case strings.Contains(fn, "forge:fill"):
		text := ""
		if args, ok := p["arguments"].([]any); ok && len(args) > 0 {
			if m, ok := args[0].(map[string]any); ok {
				text, _ = m["value"].(string)
			}
		}
		node.Value = text
		node.FillCount++
		return mustJSON(map[string]any{"result": map[string]any{"type": "string", "value": "OK"}}), nil
	case strings.Contains(fn, "forge:submit"):
		return mustJSON(map[string]any{"result": map[string]any{"type": "string", "value": "OK"}}), nil
	case strings.Contains(fn, "forge:extract"):
		value := node.Value
		if node.Password {
			value = Redacted
		} else if value == "" {
			value = node.Text
		}
		return mustJSON(map[string]any{"result": map[string]any{"type": "string", "value": value}}), nil
	}
	return nil, fmt.Errorf("fake CDP: unsupported function")
}

func mustJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}

func intParam(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	}
	return 0
}

package lsp

import (
	"strings"
	"testing"
)

func TestHandleFramePropagatesJSONRPCError(t *testing.T) {
	c := &Client{pending: map[int]chan lspResponse{}}
	ch := make(chan lspResponse, 1)
	c.pending[7] = ch
	c.handleFrame([]byte(`{"jsonrpc":"2.0","id":7,"error":{"code":-32601,"message":"method not found"}}`))
	res := <-ch
	if res.Error == nil || res.Error.Code != -32601 || !strings.Contains(res.Error.Message, "method not found") {
		t.Fatalf("JSON-RPC error not propagated: %+v", res)
	}
}

func TestReadLoopRejectsOversizedContentLength(t *testing.T) {
	c := &Client{
		pending: map[int]chan lspResponse{},
		waiters: map[string][]chan struct{}{},
	}
	c.readLoop(strings.NewReader("Content-Length: 999999999\r\n\r\n{}"))
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if !closed {
		t.Fatal("oversized Content-Length should close the client")
	}
}

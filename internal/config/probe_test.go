package config

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProbeModelContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("auth = %q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"other-model","context_length":8192},{"id":"openkodo/test-model","context_length":1000000}]}`))
	}))
	defer srv.Close()
	n, err := ProbeModelContext(context.Background(), Config{Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "k", Model: "test-model"})
	if err != nil || n != 1000000 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if _, err := ProbeModelContext(context.Background(), Config{Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "k", Model: "missing"}); err == nil {
		t.Fatal("expected error for unknown model")
	}
}

package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func captureStdout(t *testing.T, fn func() int) (int, string) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	code := fn()
	_ = w.Close()
	os.Stdout = old
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()
	return code, buf.String()
}

func TestRunReplayDiffCLI(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.jsonl")
	b := filepath.Join(dir, "b.jsonl")
	_ = os.WriteFile(a, []byte(`{"seq":1,"type":"node","data":{"id":"n","role":"assistant","toolCalls":[{"id":"1","name":"read_file","arguments":{"path":"a.go"}}]}}`+"\n"), 0o600)
	_ = os.WriteFile(b, []byte(`{"seq":1,"type":"node","data":{"id":"n","role":"assistant","toolCalls":[{"id":"1","name":"read_file","arguments":{"path":"b.go"}}]}}`+"\n"), 0o600)
	code, out := captureStdout(t, func() int { return runReplayDiff([]string{a, b}, false) })
	if code != 0 || !strings.Contains(out, "arguments changed") {
		t.Fatalf("code=%d out=\n%s", code, out)
	}
	code, out = captureStdout(t, func() int { return runReplayDiff([]string{a, b, "--json"}, false) })
	if code != 0 || !strings.Contains(out, `"firstFork"`) {
		t.Fatalf("json code=%d out=\n%s", code, out)
	}
	if code, _ := captureStdout(t, func() int { return runReplayDiff([]string{a}, false) }); code != 2 {
		t.Fatalf("usage code = %d, want 2", code)
	}
}

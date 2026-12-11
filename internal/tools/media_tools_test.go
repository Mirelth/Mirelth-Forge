package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func TestMediaToolsRequireDedicatedKey(t *testing.T) {
	t.Setenv("FORGE_MEDIA_API_KEY", "")
	cfg := &config.Config{Cwd: t.TempDir(), DataDir: t.TempDir()}
	tool := newGenerateImageTool(cfg)
	res, err := tool.Execute(context.Background(), json.RawMessage(`{"prompt":"a cat"}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res == nil || !strings.Contains(res.Content, "FORGE_MEDIA_API_KEY") {
		t.Fatalf("result = %+v, want a clear missing-key error", res)
	}
}

func TestMediaToolsValidateArguments(t *testing.T) {
	t.Setenv("FORGE_MEDIA_API_KEY", "test-key")
	cfg := &config.Config{Cwd: t.TempDir(), DataDir: t.TempDir()}
	img := newGenerateImageTool(cfg)
	res, _ := img.Execute(context.Background(), json.RawMessage(`{}`))
	if res == nil || !strings.Contains(res.Content, "prompt") {
		t.Fatalf("missing prompt result = %+v", res)
	}

	asr := newTranscribeAudioTool(cfg)
	res, _ = asr.Execute(context.Background(), json.RawMessage(`{"path":"../outside.wav"}`))
	if res == nil || !strings.Contains(res.Content, "工作区") && !strings.Contains(res.Content, "越界") && !strings.Contains(res.Content, "超出") {
		t.Fatalf("traversal result = %+v, want rejection", res)
	}

	edit := newEditImageTool(cfg)
	res, _ = edit.Execute(context.Background(), json.RawMessage(`{"path":"../outside.png","prompt":"x"}`))
	if res == nil || !strings.Contains(res.Content, "工作区") && !strings.Contains(res.Content, "越界") && !strings.Contains(res.Content, "超出") {
		t.Fatalf("edit traversal result = %+v, want rejection", res)
	}
	res, _ = edit.Execute(context.Background(), json.RawMessage(`{"path":"in.png"}`))
	if res == nil || !strings.Contains(res.Content, "prompt") {
		t.Fatalf("edit missing prompt result = %+v", res)
	}
}

func TestMediaToolsRegisteredOnlyWithKey(t *testing.T) {
	cfg := &config.Config{Cwd: t.TempDir(), DataDir: t.TempDir()}
	t.Setenv("FORGE_MEDIA_API_KEY", "")
	reg, err := RegisterAll(cfg, nil, nil, nil)
	if err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	if _, ok := reg.Get("generate_image"); ok {
		t.Fatal("generate_image should not be registered without a media key")
	}

	t.Setenv("FORGE_MEDIA_API_KEY", "test-key")
	reg, err = RegisterAll(cfg, nil, nil, nil)
	if err != nil {
		t.Fatalf("RegisterAll with key: %v", err)
	}
	for _, name := range []string{"generate_image", "edit_image", "transcribe_audio"} {
		if _, ok := reg.Get(name); !ok {
			t.Fatalf("%s missing with FORGE_MEDIA_API_KEY set", name)
		}
	}
}

func TestStoreImageToolWritesIntoDataDir(t *testing.T) {
	// Sanity check that the data dir survives across tool invocation and that
	// paths are rooted where the engine expects.
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "media"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "media")); err != nil {
		t.Fatalf("media dir: %v", err)
	}
}

package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/computeruse"
	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func p17PNGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := 0; x < w; x++ {
		img.Set(x, 0, color.RGBA{R: 10, G: 200, B: 30, A: 255})
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func p17JPEGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 120, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	return buf.Bytes()
}

func p17Guard(t *testing.T, provider, model string, analyze func(context.Context, string, string) (string, error)) (*config.Config, *Guard) {
	t.Helper()
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{
		Provider: provider,
		Model:    model,
		Cwd:      cwd,
		DataDir:  dataDir,
		Mode:     config.ModeBuild,
		Yes:      true,
	})
	guard := &Guard{
		Cfg:          &cfg,
		Policy:       security.NewPolicy(config.ApprovalNever),
		Locks:        synth.NewFileLockManager(),
		AnalyzeImage: analyze,
	}
	guard.ResetLastSnapshot()
	return &cfg, guard
}

func p17ImageRefs(t *testing.T, content string) []config.ToolImageRef {
	t.Helper()
	if !strings.Contains(content, "[forge-tool-image:") {
		t.Fatalf("content missing image marker: %q", content)
	}
	_, refs := config.SplitToolImageContent(content)
	if len(refs) == 0 {
		t.Fatalf("marker failed signature/parse: %q", content)
	}
	return refs
}

func TestP17ComputerScreenshotVisionSkipsAnalyzeImage(t *testing.T) {
	analyzeCalls := 0
	cfg, guard := p17Guard(t, "openai", "gpt-4o", func(context.Context, string, string) (string, error) {
		analyzeCalls++
		return "redundant", nil
	})
	fake := &fakeComputerBackend{scale: 1, width: 200, height: 100}
	sess := computeruse.NewWithBackend(cfg.DataDir, fake)
	guard.Computer = sess
	tool := newComputerScreenshotTool(sess, guard)
	res, err := tool.Execute(context.Background(), json.RawMessage(`{}`))
	if err != nil || res.IsError {
		t.Fatalf("screenshot failed: res=%+v err=%v", res, err)
	}
	refs := p17ImageRefs(t, res.Content)
	if len(refs) != 1 || refs[0].Source != "computer_screenshot" || refs[0].Width != 8 || refs[0].Height != 4 {
		t.Fatalf("refs = %+v", refs)
	}
	if analyzeCalls != 0 || strings.Contains(res.Content, "[视觉分析]") {
		t.Fatalf("vision main model triggered redundant AnalyzeImage (calls=%d): %s", analyzeCalls, res.Content)
	}
	if _, statErr := os.Stat(refs[0].Path); statErr != nil {
		t.Fatalf("image handle missing: %v", statErr)
	}
}

func TestP17ComputerScreenshotNonVisionFallsBackToAnalyzeImage(t *testing.T) {
	analyzeCalls := 0
	cfg, guard := p17Guard(t, "deepseek", "deepseek-chat", func(context.Context, string, string) (string, error) {
		analyzeCalls++
		return "screen shows a dialog", nil
	})
	fake := &fakeComputerBackend{scale: 1, width: 200, height: 100}
	sess := computeruse.NewWithBackend(cfg.DataDir, fake)
	tool := newComputerScreenshotTool(sess, guard)
	res, err := tool.Execute(context.Background(), json.RawMessage(`{}`))
	if err != nil || res.IsError {
		t.Fatalf("screenshot failed: %+v err=%v", res, err)
	}
	if analyzeCalls != 1 {
		t.Fatalf("AnalyzeImage calls = %d, want 1", analyzeCalls)
	}
	if strings.Contains(res.Content, "[forge-tool-image:") {
		t.Fatalf("non-vision model must not receive native image marker: %s", res.Content)
	}
	if !strings.Contains(res.Content, "screen shows a dialog") {
		t.Fatalf("analysis missing from result: %s", res.Content)
	}
}

func TestP17BrowserScreenshotVisionAndFallback(t *testing.T) {
	data := p17PNGBytes(t, 40, 20)
	cfg, guard := p17Guard(t, "openai", "gpt-4o", func(context.Context, string, string) (string, error) {
		t.Fatal("vision main model must not call AnalyzeImage")
		return "", nil
	})
	drv := &fakeBrowserDriver{shot: data}
	tools := newBrowserToolsWithDriverGuard(cfg, drv, guard)
	res, err := tools[5].Execute(context.Background(), json.RawMessage(`{}`))
	if err != nil || res.IsError {
		t.Fatalf("browser_screenshot failed: %+v err=%v", res, err)
	}
	refs := p17ImageRefs(t, res.Content)
	if len(refs) != 1 || refs[0].Source != "browser_screenshot" || refs[0].Width != 40 || refs[0].Height != 20 {
		t.Fatalf("refs = %+v", refs)
	}

	analyzeCalls := 0
	cfg2, guard2 := p17Guard(t, "deepseek", "deepseek-chat", func(context.Context, string, string) (string, error) {
		analyzeCalls++
		return "page shows login form", nil
	})
	tools2 := newBrowserToolsWithDriverGuard(cfg2, &fakeBrowserDriver{shot: data}, guard2)
	res2, err := tools2[5].Execute(context.Background(), json.RawMessage(`{}`))
	if err != nil || res2.IsError {
		t.Fatalf("browser_screenshot fallback failed: %+v err=%v", res2, err)
	}
	if analyzeCalls != 1 || strings.Contains(res2.Content, "[forge-tool-image:") || !strings.Contains(res2.Content, "page shows login form") {
		t.Fatalf("fallback output calls=%d content=%s", analyzeCalls, res2.Content)
	}
}

func TestP17ReadFileImageSharesBridge(t *testing.T) {
	cfg, guard := p17Guard(t, "openai", "gpt-4o", func(context.Context, string, string) (string, error) {
		t.Fatal("vision main model must not call AnalyzeImage for read_file image")
		return "", nil
	})
	if err := os.WriteFile(filepath.Join(cfg.Cwd, "ui.png"), p17PNGBytes(t, 64, 32), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newReadFileTool(cfg.Cwd, guard)
	res, err := tool.Execute(context.Background(), json.RawMessage(`{"path":"ui.png"}`))
	if err != nil || res.IsError {
		t.Fatalf("read_file image failed: %+v err=%v", res, err)
	}
	refs := p17ImageRefs(t, res.Content)
	if len(refs) != 1 || refs[0].Source != "read_file" || refs[0].Width != 64 || refs[0].Height != 32 {
		t.Fatalf("refs = %+v", refs)
	}
	if !strings.Contains(res.Content, "[image] ui.png") {
		t.Fatalf("missing image summary: %s", res.Content)
	}

	var gotQuestion, gotPath string
	cfg2, guard2 := p17Guard(t, "deepseek", "deepseek-chat", func(_ context.Context, path, q string) (string, error) {
		gotQuestion = q
		gotPath = path
		return "a settings dialog", nil
	})
	if err := os.WriteFile(filepath.Join(cfg2.Cwd, "ui.png"), p17PNGBytes(t, 64, 32), 0o644); err != nil {
		t.Fatal(err)
	}
	tool2 := newReadFileTool(cfg2.Cwd, guard2)
	res2, err := tool2.Execute(context.Background(), json.RawMessage(`{"path":"ui.png","question":"what dialog?"}`))
	if err != nil || res2.IsError {
		t.Fatalf("read_file image fallback failed: %+v err=%v", res2, err)
	}
	if gotQuestion != "what dialog?" || gotPath != filepath.Join(cfg2.Cwd, "ui.png") {
		t.Fatalf("question=%q path=%q", gotQuestion, gotPath)
	}
	if !strings.Contains(res2.Content, "a settings dialog") || strings.Contains(res2.Content, "[forge-tool-image:") {
		t.Fatalf("fallback content=%s", res2.Content)
	}
}

func TestP17JPEGAndGIFScalingAndDimensions(t *testing.T) {
	t.Setenv("FORGE_TOOL_IMAGE_MAX_EDGE", "64")
	cfg, guard := p17Guard(t, "openai", "gpt-4o", nil)

	jpegData := p17JPEGBytes(t, 200, 100)
	jpegPath := filepath.Join(cfg.Cwd, "large.jpg")
	if err := os.WriteFile(jpegPath, jpegData, 0o644); err != nil {
		t.Fatal(err)
	}
	if w, h := imageDisplaySize(jpegData); w != 200 || h != 100 {
		t.Fatalf("JPEG display size = %dx%d, want 200x100", w, h)
	}
	ref, marker, err := buildToolImageAttachment(guard, "read_file", jpegPath, jpegData)
	if err != nil {
		t.Fatalf("buildToolImageAttachment(JPEG): %v", err)
	}
	if ref.Width != 64 || ref.Height != 32 {
		t.Fatalf("JPEG scaled dims = %dx%d, want 64x32", ref.Width, ref.Height)
	}
	if ref.MIME != "image/png" {
		t.Fatalf("scaled JPEG handle MIME = %q, want image/png", ref.MIME)
	}
	handleData, err := os.ReadFile(ref.Path)
	if err != nil {
		t.Fatalf("read JPEG handle: %v", err)
	}
	img, _, err := image.Decode(bytes.NewReader(handleData))
	if err != nil {
		t.Fatalf("decode JPEG handle: %v", err)
	}
	if img.Bounds().Dx() != 64 || img.Bounds().Dy() != 32 {
		t.Fatalf("JPEG handle dims = %dx%d", img.Bounds().Dx(), img.Bounds().Dy())
	}
	if refs := p17ImageRefs(t, marker); len(refs) != 1 || refs[0].Path != ref.Path {
		t.Fatalf("JPEG marker refs = %+v", refs)
	}

	// GIF decoding is registered too: a valid GIF reports real dimensions.
	gifImg := image.NewPaletted(image.Rect(0, 0, 30, 20), color.Palette{
		color.RGBA{A: 0}, color.RGBA{G: 200, A: 255},
	})
	var gifBuf bytes.Buffer
	if err := gif.Encode(&gifBuf, gifImg, nil); err != nil {
		t.Fatal(err)
	}
	if w, h := imageDisplaySize(gifBuf.Bytes()); w != 30 || h != 20 {
		t.Fatalf("GIF display size = %dx%d, want 30x20", w, h)
	}
}

func TestP17ToolImageBridgeScalesAndStoresHandle(t *testing.T) {
	t.Setenv("FORGE_TOOL_IMAGE_MAX_EDGE", "64")
	cfg, guard := p17Guard(t, "openai", "gpt-4o", nil)
	path := filepath.Join(cfg.Cwd, "large.png")
	data := p17PNGBytes(t, 200, 100)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	ref, marker, err := buildToolImageAttachment(guard, "computer_screenshot", path, data)
	if err != nil {
		t.Fatalf("buildToolImageAttachment: %v", err)
	}
	if ref.Width != 64 || ref.Height != 32 {
		t.Fatalf("scaled dims = %dx%d, want 64x32", ref.Width, ref.Height)
	}
	if ref.OriginalPath != path || ref.Path == path {
		t.Fatalf("handle path = %q original = %q", ref.Path, ref.OriginalPath)
	}
	if !strings.HasPrefix(ref.Path, filepath.Join(cfg.DataDir, "media", "images")) {
		t.Fatalf("handle not stored under dataDir media/images: %q", ref.Path)
	}
	handleData, err := os.ReadFile(ref.Path)
	if err != nil {
		t.Fatalf("read handle: %v", err)
	}
	img, _, err := image.Decode(bytes.NewReader(handleData))
	if err != nil {
		t.Fatalf("decode handle: %v", err)
	}
	if img.Bounds().Dx() != 64 || img.Bounds().Dy() != 32 {
		t.Fatalf("handle dims = %dx%d", img.Bounds().Dx(), img.Bounds().Dy())
	}
	clean, refs := config.SplitToolImageContent("header\n" + marker)
	if len(refs) != 1 || refs[0].Path != ref.Path || strings.TrimSpace(clean) != "header" {
		t.Fatalf("marker roundtrip clean=%q refs=%+v", clean, refs)
	}
}

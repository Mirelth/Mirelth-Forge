package media

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewRequiresKeyAndHTTPS(t *testing.T) {
	if _, err := New(Config{BaseURL: "https://api.example.com"}); err == nil {
		t.Fatal("missing API key should fail")
	}
	if _, err := New(Config{BaseURL: "http://api.example.com", APIKey: "k"}); err == nil {
		t.Fatal("non-loopback plain HTTP should fail")
	}
	if _, err := New(Config{BaseURL: "http://127.0.0.1:1234", APIKey: "k"}); err != nil {
		t.Fatalf("loopback HTTP should be allowed: %v", err)
	}
}

func TestGenerateImageB64AndURL(t *testing.T) {
	payload := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nfake"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/images/generations" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("missing auth header")
		}
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if req["prompt"] != "a cat" || req["model"] != "img-model" {
			t.Errorf("unexpected request: %+v", req)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]string{
				{"b64_json": payload},
				{"url": "https://cdn.example.com/2.png"},
			},
		})
	}))
	defer srv.Close()

	c, err := New(Config{BaseURL: srv.URL, APIKey: "test-key", Model: "img-model", Client: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	results, err := c.GenerateImage(context.Background(), "a cat", "", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}
	if string(results[0].Data[:4]) != "\x89PNG" || ExtensionForImage(results[0].Data) != ".png" {
		t.Fatalf("unexpected image bytes: %q", results[0].Data)
	}
	if results[1].URL != "https://cdn.example.com/2.png" {
		t.Fatalf("unexpected URL result: %+v", results[1])
	}
}

func TestGenerateImageErrorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad prompt", http.StatusBadRequest)
	}))
	defer srv.Close()
	c, _ := New(Config{BaseURL: srv.URL, APIKey: "k", Client: srv.Client()})
	if _, err := c.GenerateImage(context.Background(), "x", "", 1); err == nil || !strings.Contains(err.Error(), "bad prompt") {
		t.Fatalf("expected API error to surface, got %v", err)
	}
}

func TestTranscribeMultipart(t *testing.T) {
	dir := t.TempDir()
	audio := filepath.Join(dir, "note.wav")
	if err := os.WriteFile(audio, []byte("RIFFfake"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/audio/transcriptions" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
			return
		}
		file, hdr, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			return
		}
		defer file.Close()
		body, _ := io.ReadAll(file)
		if hdr.Filename != "note.wav" || string(body) != "RIFFfake" {
			t.Errorf("unexpected file %s %q", hdr.Filename, body)
		}
		if r.FormValue("model") != "audio-model" {
			t.Errorf("unexpected model %q", r.FormValue("model"))
		}
		if r.FormValue("language") != "zh" {
			t.Errorf("unexpected language %q", r.FormValue("language"))
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"text": "你好世界"})
	}))
	defer srv.Close()

	c, err := New(Config{BaseURL: srv.URL, APIKey: "k", AudioModel: "audio-model", Client: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	text, err := c.Transcribe(context.Background(), audio, "zh")
	if err != nil {
		t.Fatal(err)
	}
	if text != "你好世界" {
		t.Fatalf("unexpected transcript %q", text)
	}
}

func TestEditImageMultipart(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.png")
	mask := filepath.Join(dir, "mask.png")
	if err := os.WriteFile(src, []byte("\x89PNG\r\n\x1a\nsource"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mask, []byte("\x89PNG\r\n\x1a\nmask"), 0o644); err != nil {
		t.Fatal(err)
	}
	outB64 := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\ndited"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/images/edits" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			t.Error(err)
			return
		}
		img, hdr, err := r.FormFile("image")
		if err != nil {
			t.Error(err)
			return
		}
		defer img.Close()
		body, _ := io.ReadAll(img)
		if hdr.Filename != "src.png" || !strings.Contains(string(body), "source") {
			t.Errorf("unexpected image %s %q", hdr.Filename, body)
		}
		if m, _, err := r.FormFile("mask"); err == nil {
			m.Close()
		} else {
			t.Error("missing mask file")
		}
		if r.FormValue("prompt") != "add a hat" || r.FormValue("size") != "512x512" || r.FormValue("n") != "2" {
			t.Errorf("unexpected fields: %+v", r.MultipartForm.Value)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]string{{"b64_json": outB64}},
		})
	}))
	defer srv.Close()

	c, err := New(Config{BaseURL: srv.URL, APIKey: "k", Model: "img-model", Client: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	results, err := c.EditImage(context.Background(), src, mask, "add a hat", "512x512", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || string(results[0].Data) != "\x89PNG\r\n\x1a\ndited" {
		t.Fatalf("unexpected results: %+v", results)
	}
	if _, err := c.EditImage(context.Background(), src, "", " ", "", 1); err == nil {
		t.Fatal("empty prompt should fail")
	}
}

func TestEstimateImageCostUSD(t *testing.T) {
	if got := EstimateImageCostUSD("gpt-image-1", "1024x1024", 2); got != 0.08 {
		t.Errorf("gpt-image-1 cost = %f, want 0.08", got)
	}
	if got := EstimateImageCostUSD("DALL-E-3", "1024x1024", 1); got != 0.04 {
		t.Errorf("dall-e-3 cost = %f, want 0.04", got)
	}
	if got := EstimateImageCostUSD("unknown-model", "1024x1024", 1); got != 0 {
		t.Errorf("unknown model cost = %f, want 0", got)
	}
	if got := EstimateImageCostUSD("gpt-image-1", "999x999", 1); got != 0 {
		t.Errorf("unknown size cost = %f, want 0", got)
	}
}

func TestStoreImageContentAddressed(t *testing.T) {
	dataDir := t.TempDir()
	png := []byte("\x89PNG\r\n\x1a\ncontent-addressed-test")
	path, sum, err := StoreImage(dataDir, png)
	if err != nil {
		t.Fatalf("StoreImage: %v", err)
	}
	if len(sum) != 64 {
		t.Fatalf("sha = %q, want 64 hex chars", sum)
	}
	if filepath.Ext(path) != ".png" {
		t.Errorf("path = %q, want .png", path)
	}
	if !strings.Contains(filepath.ToSlash(path), "/media/images/"+sum[:2]+"/") {
		t.Errorf("path = %q, want two-level content-addressed layout", path)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(png) {
		t.Fatalf("stored bytes mismatch: %v", err)
	}
	// Storing identical bytes is idempotent and returns the same path.
	again, sum2, err := StoreImage(dataDir, png)
	if err != nil || again != path || sum2 != sum {
		t.Fatalf("second store = (%q,%q,%v), want (%q,%q,nil)", again, sum2, err, path, sum)
	}
	// Different bytes get a different object.
	other, sum3, err := StoreImage(dataDir, []byte("different"))
	if err != nil || sum3 == sum || other == path {
		t.Fatalf("different content collided: %q %q %v", other, sum3, err)
	}
	if _, _, err := StoreImage("", png); err == nil {
		t.Fatal("empty dataDir should fail")
	}
}

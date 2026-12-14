package media

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenerateMusicAudioAndURLForms(t *testing.T) {
	mode := "audio"
	var endpoints []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		endpoints = append(endpoints, r.URL.Path)
		if mode == "audio" {
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write([]byte("ID3music"))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"url":"` + "http://" + r.Host + `/files/song.mp3"}]}`))
	}))
	defer srv.Close()
	client, err := New(Config{BaseURL: srv.URL, APIKey: "k", Client: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FORGE_MUSIC_ENDPOINT", "")
	res, err := client.GenerateMusic(context.Background(), "lofi", "30", "mp3")
	if err != nil || string(res.Data) != "ID3music" {
		t.Fatalf("audio form: %+v %v", res, err)
	}
	mode = "url"
	res, err = client.GenerateMusic(context.Background(), "lofi", "30", "mp3")
	if err != nil || res.URL == "" {
		t.Fatalf("url form: %+v %v", res, err)
	}
	if len(endpoints) != 2 || endpoints[0] != "/audio/music" {
		t.Fatalf("endpoints = %v", endpoints)
	}
}

func TestUnderstandImageAndAudioPayload(t *testing.T) {
	var seen []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(raw, &payload)
		seen = append(seen, payload)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"described"}}]}`))
	}))
	defer srv.Close()
	client, err := New(Config{BaseURL: srv.URL, APIKey: "k", Client: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	img := filepath.Join(dir, "x.png")
	_ = os.WriteFile(img, []byte("\x89PNG\r\n\x1a\nfake"), 0o644)
	if text, err := client.UnderstandImage(context.Background(), "what is this", img); err != nil || text != "described" {
		t.Fatalf("image: %q %v", text, err)
	}
	audio := filepath.Join(dir, "x.wav")
	_ = os.WriteFile(audio, []byte("RIFFfake"), 0o644)
	if text, err := client.UnderstandAudio(context.Background(), "", audio); err != nil || text != "described" {
		t.Fatalf("audio: %q %v", text, err)
	}
	if len(seen) != 2 {
		t.Fatalf("requests = %d", len(seen))
	}
	// First request must carry image_url; second input_audio.
	if got := seen[0]["messages"].([]any)[0].(map[string]any)["content"].([]any)[1].(map[string]any)["type"]; got != "image_url" {
		t.Fatalf("image content type = %v", got)
	}
	if got := seen[1]["messages"].([]any)[0].(map[string]any)["content"].([]any)[1].(map[string]any)["type"]; got != "input_audio" {
		t.Fatalf("audio content type = %v", got)
	}
}

func TestVisualSearchParsesHits(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Ocp-Apim-Subscription-Key") != "bingkey" {
			t.Errorf("missing bing key header")
		}
		_, _ = w.Write([]byte(`{"tags":[{"displayName":"similar","actions":[
			{"actionType":"PagesIncluding","data":{"value":[
				{"name":"Page A","hostPageUrl":"https://a.example/x","contentUrl":"https://a.example/i.png"},
				{"name":"Page B","hostPageUrl":"https://b.example/y","contentUrl":"https://b.example/j.png"}]}}]}]}`))
	}))
	defer srv.Close()
	t.Setenv("BING_VISUAL_SEARCH_KEY", "bingkey")
	t.Setenv("FORGE_BING_VISUAL_URL", srv.URL)
	dir := t.TempDir()
	img := filepath.Join(dir, "x.png")
	_ = os.WriteFile(img, []byte("\x89PNG\r\n\x1a\nfake"), 0o644)
	hits, err := VisualSearch(context.Background(), img, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 || hits[0].PageURL != "https://a.example/x" || hits[1].Title != "Page B" {
		t.Fatalf("hits = %+v", hits)
	}
}

func TestMusicEndpointRejectsPlaintextNonLoopback(t *testing.T) {
	c, err := New(Config{APIKey: "k-test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FORGE_MUSIC_ENDPOINT", "http://music.example.com/v1/audio/music")
	if _, err := c.GenerateMusic(context.Background(), "ambient", "", ""); err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Fatalf("expected HTTPS rejection for non-loopback music endpoint, got %v", err)
	}
}

func TestGetVideoEscapesID(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.EscapedPath()
		_, _ = w.Write([]byte(`{"id":"ok","status":"completed"}`))
	}))
	defer srv.Close()
	c, err := New(Config{BaseURL: srv.URL, APIKey: "k-test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetVideo(context.Background(), "vid/1?x=2"); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/videos/vid%2F1%3Fx=2" {
		t.Fatalf("escaped path = %q, want /videos/vid%%2F1%%3Fx=2", gotPath)
	}
}

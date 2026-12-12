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
	"sync/atomic"
	"testing"
)

func TestSpeechAndVideo(t *testing.T) {
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/audio/speech":
			body, _ := io.ReadAll(r.Body)
			var payload map[string]any
			_ = json.Unmarshal(body, &payload)
			if payload["input"] != "hello" || payload["voice"] != "nova" {
				t.Errorf("unexpected speech payload: %s", body)
			}
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write([]byte("ID3fakeaudio"))
		case r.URL.Path == "/videos" && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"id":"vid1","status":"queued"}`))
		case r.URL.Path == "/videos/vid1":
			if polls.Add(1) < 2 {
				_, _ = w.Write([]byte(`{"id":"vid1","status":"in_progress"}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"vid1","status":"completed","url":"` + "http://" + r.Host + `/files/vid1.mp4"}`))
		case r.URL.Path == "/files/vid1.mp4":
			_, _ = w.Write([]byte("fake-mp4-bytes"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := New(Config{BaseURL: srv.URL, APIKey: "k", Client: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	speech, err := client.Speech(context.Background(), "hello", "nova", "mp3")
	if err != nil {
		t.Fatal(err)
	}
	if string(speech.Data) != "ID3fakeaudio" {
		t.Fatalf("speech data = %q", speech.Data)
	}

	job, err := client.CreateVideo(context.Background(), "a cat", "1280x720", "4")
	if err != nil || job.ID != "vid1" {
		t.Fatalf("create video: %+v %v", job, err)
	}
	done, err := client.WaitVideo(context.Background(), job.ID, 10_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if done.URL == "" {
		t.Fatal("completed video has no URL")
	}
	data, err := client.DownloadLimited(context.Background(), done.URL, 1<<20)
	if err != nil || string(data) != "fake-mp4-bytes" {
		t.Fatalf("download: %q %v", data, err)
	}

	dir := t.TempDir()
	path, sum, err := StoreGeneratedFile(dir, "video", "mp4", data)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(filepath.Base(path), sum) {
		t.Fatalf("path %q not content addressed by %q", path, sum)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "fake-mp4-bytes" {
		t.Fatalf("stored file: %v", err)
	}
}

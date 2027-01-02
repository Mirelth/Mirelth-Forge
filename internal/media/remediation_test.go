package media

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestMediaURLAllowedPolicy(t *testing.T) {
	cases := map[string]bool{
		"https://example.com/a.png": true,
		"http://example.com/a.png":  false,
		"http://127.0.0.1:8080/a":   true,
		"http://localhost:8080/a":   true,
		"file:///etc/passwd":        false,
	}
	for raw, want := range cases {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := mediaURLAllowed(u); got != want {
			t.Fatalf("mediaURLAllowed(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestSafeMediaDialRejectsMetadataIP(t *testing.T) {
	if _, err := safeMediaDialContext(context.Background(), "tcp", "169.254.169.254:80"); err == nil || !strings.Contains(err.Error(), "拒绝") {
		t.Fatalf("metadata dial error = %v, want rejection", err)
	}
}

func TestDownloadImageRejectsRedirectToMetadata(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data", http.StatusFound)
	}))
	defer srv.Close()
	c := &Client{http: newMediaHTTPClient(5 * 1000 * 1000 * 1000)}
	if _, err := c.DownloadImage(context.Background(), srv.URL+"/image.png"); err == nil {
		t.Fatal("redirect to metadata IP was allowed")
	}
}

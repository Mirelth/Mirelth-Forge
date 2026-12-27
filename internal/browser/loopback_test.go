package browser

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestLoopbackBlockedByDefault(t *testing.T) {
	s := &Session{hostCache: map[string]bool{}}
	for _, raw := range []string{
		"http://127.0.0.1:3000/",
		"http://127.1.2.3/",
		"http://localhost:8080/",
		"http://app.localhost/",
		"http://[::1]:8000/",
		"http://[::ffff:127.0.0.1]/",
	} {
		if s.urlAllowed(raw, true) {
			t.Errorf("urlAllowed(%q) = true before loopback opt-in", raw)
		}
		if err := CheckOpenURL(raw, false); err == nil || !strings.Contains(err.Error(), "--browser-allow-loopback") {
			t.Errorf("CheckOpenURL(%q, false) = %v, want loopback rejection hint", raw, err)
		}
	}
	if s.AllowLoopback() {
		t.Fatal("fresh session must default to loopback disabled")
	}
}

func TestLoopbackOptInAllowsOnlyLoopback(t *testing.T) {
	s := &Session{hostCache: map[string]bool{}}
	s.SetAllowLoopback(true)
	if !s.AllowLoopback() {
		t.Fatal("SetAllowLoopback(true) did not stick")
	}
	allowed := []string{
		"http://127.0.0.1:3000/",
		"http://127.1.2.3/",
		"http://localhost:8080/",
		"http://app.localhost/",
		"http://[::1]:8000/",
		"https://localhost/",
		"https://8.8.8.8/",
	}
	for _, raw := range allowed {
		if !s.urlAllowed(raw, true) {
			t.Errorf("urlAllowed(%q) = false with loopback enabled", raw)
		}
		if err := CheckOpenURL(raw, true); err != nil {
			t.Errorf("CheckOpenURL(%q, true) = %v, want allowed", raw, err)
		}
	}
	// Private, link-local, cloud metadata and reserved ranges stay blocked even
	// when loopback is explicitly authorized.
	blocked := []string{
		"http://169.254.169.254/latest/meta-data",
		"http://[fd00:ec2::254]/latest/meta-data",
		"http://10.0.0.1/",
		"http://172.16.0.1/",
		"http://192.168.1.1/",
		"http://100.64.0.1/",
		"http://198.18.0.1/",
		"http://0.0.0.0/",
		"http://224.0.0.1/",
		"http://[fe80::1]/",
		"http://[fc00::1]/",
		"http://[fd12:3456::1]/",
	}
	for _, raw := range blocked {
		if s.urlAllowed(raw, true) {
			t.Errorf("urlAllowed(%q) = true with loopback enabled; internal ranges must stay blocked", raw)
		}
		err := CheckOpenURL(raw, true)
		if err == nil {
			t.Errorf("CheckOpenURL(%q, true) = nil; internal ranges must stay blocked", raw)
			continue
		}
		if !strings.Contains(err.Error(), "永久拦截") {
			t.Errorf("CheckOpenURL(%q, true) = %v, want permanent-block message", raw, err)
		}
	}
}

func TestCheckOpenURLRejectsNonHTTPAndMetadata(t *testing.T) {
	cases := []struct {
		raw     string
		allow   bool
		wantSub string
	}{
		{"file:///etc/passwd", true, "http/https"},
		{"javascript:alert(1)", true, "http/https"},
		{"ftp://example.com/x", false, "http/https"},
		{"http://169.254.169.254/latest/meta-data/", true, "云元数据"},
		{"http://169.254.169.254/latest/meta-data/", false, "云元数据"},
		{"http://169.254.10.10/", true, "永久拦截"},
		{"http://10.1.2.3/", true, "永久拦截"},
		{"http://192.168.0.10/", true, "永久拦截"},
		{"http://localhost:5173/", false, "--browser-allow-loopback"},
		{"not a url", false, "无效的 URL"},
	}
	for _, tc := range cases {
		err := CheckOpenURL(tc.raw, tc.allow)
		if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
			t.Errorf("CheckOpenURL(%q, %v) = %v, want substring %q", tc.raw, tc.allow, err, tc.wantSub)
		}
	}
	if err := CheckOpenURL("https://example.com/", false); err != nil {
		t.Errorf("public URL rejected: %v", err)
	}
}

func TestSetAllowLoopbackClearsHostCacheAndToggles(t *testing.T) {
	s := &Session{hostCache: map[string]bool{"8.8.8.8": true, "localhost": false}}
	if !s.urlAllowed("http://8.8.8.8/", true) {
		t.Fatal("public cached host should be allowed")
	}
	if s.urlAllowed("http://localhost:3000/", true) {
		t.Fatal("loopback should be blocked before opt-in")
	}
	s.SetAllowLoopback(true)
	if len(s.hostCache) != 0 {
		t.Fatalf("SetAllowLoopback did not clear host cache: %+v", s.hostCache)
	}
	if !s.urlAllowed("http://localhost:3000/", true) {
		t.Fatal("loopback should be allowed after opt-in")
	}
	if !s.urlAllowed("http://127.0.0.1:3000/", false) {
		t.Fatal("loopback subresource should be allowed after opt-in")
	}
	if s.urlAllowed("http://169.254.169.254/", false) {
		t.Fatal("metadata subresource must stay blocked after opt-in")
	}
	s.SetAllowLoopback(false)
	if s.urlAllowed("http://localhost:3000/", true) {
		t.Fatal("loopback should be blocked again after opt-out")
	}
}

func TestNavigateStillRejectsInternalWhenLoopbackEnabled(t *testing.T) {
	s := &Session{hostCache: map[string]bool{}}
	s.SetAllowLoopback(true)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for _, raw := range []string{
		"http://169.254.169.254/latest/meta-data",
		"http://10.0.0.1/",
		"http://192.168.1.1/",
		"http://[fe80::1]/",
	} {
		err := s.Navigate(ctx, raw)
		if err == nil || !strings.Contains(err.Error(), "拒绝访问") {
			t.Errorf("Navigate(%q) error = %v, want rejection", raw, err)
		}
	}
	if err := s.Navigate(ctx, "http://169.254.169.254/"); err == nil || !strings.Contains(err.Error(), "永久拦截") {
		t.Errorf("metadata Navigate error = %v, want permanent-block message", err)
	}
}

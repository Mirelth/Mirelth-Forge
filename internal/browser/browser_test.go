package browser

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"
)

func TestIsPublicIP(t *testing.T) {
	cases := []struct {
		ip   string
		want bool
	}{
		{"8.8.8.8", true},
		{"1.1.1.1", true},
		{"127.0.0.1", false},
		{"10.0.0.1", false},
		{"172.16.0.1", false},
		{"192.168.1.1", false},
		{"169.254.169.254", false},
		{"100.64.0.1", false},
		{"0.0.0.0", false},
		{"224.0.0.1", false},
		{"::1", false},
		{"fc00::1", false},
		{"fe80::1", false},
		{"64:ff9b::7f00:1", false},
		{"2002:7f00:1::", false},
		{"2001::1", false},
		{"2001:4860:4860::8888", true},
	}
	for _, tc := range cases {
		ip := net.ParseIP(tc.ip)
		if ip == nil {
			t.Fatalf("bad test IP %s", tc.ip)
		}
		if got := isPublicIP(ip); got != tc.want {
			t.Errorf("isPublicIP(%s) = %v, want %v", tc.ip, got, tc.want)
		}
	}
}

func TestURLAllowedPolicy(t *testing.T) {
	s := &Session{hostCache: map[string]bool{}}
	cases := []struct {
		raw  string
		nav  bool
		want bool
	}{
		{"https://8.8.8.8/", true, true},
		{"http://1.1.1.1/", true, true},
		{"http://127.0.0.1:8080/", true, false},
		{"http://localhost/", true, false},
		{"http://[::1]/", true, false},
		{"http://169.254.169.254/latest/meta-data", true, false},
		{"file:///etc/passwd", true, false},
		{"javascript:alert(1)", true, false},
		{"data:text/html,<h1>x</h1>", true, false},
		{"data:image/png;base64,AAAA", false, true},
		{"about:blank", true, false},
		{"about:blank", false, true},
		{"blob:https://example.com/x", false, true},
		{"ftp://example.com/file", true, false},
	}
	for _, tc := range cases {
		if got := s.urlAllowed(tc.raw, tc.nav); got != tc.want {
			t.Errorf("urlAllowed(%q, nav=%v) = %v, want %v", tc.raw, tc.nav, got, tc.want)
		}
	}
}

func TestNavigateRejectsPrivateHosts(t *testing.T) {
	s := &Session{hostCache: map[string]bool{}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for _, u := range []string{"http://127.0.0.1/", "http://localhost:3000/", "http://[::1]/", "file:///C:/Windows/win.ini"} {
		if err := s.Navigate(ctx, u); err == nil || !strings.Contains(err.Error(), "拒绝访问") {
			t.Errorf("Navigate(%q) error = %v, want rejection", u, err)
		}
	}
}

func TestHeadlessChromeCDP(t *testing.T) {
	if !Available() {
		t.Skip("Chrome/Edge not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	s, err := New(ctx)
	if err != nil {
		t.Skipf("headless browser unavailable in this environment: %v", err)
	}
	defer s.Close()

	got, err := s.Evaluate(ctx, "1 + 2")
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if got != "3" {
		t.Fatalf("Evaluate 1+2 = %q, want 3", got)
	}
	title, err := s.Evaluate(ctx, "document.title")
	if err != nil {
		t.Fatalf("title: %v", err)
	}
	if title != "" {
		t.Fatalf("about:blank title = %q", title)
	}
	png, err := s.Screenshot(ctx)
	if err != nil {
		t.Fatalf("Screenshot: %v", err)
	}
	if len(png) < 8 || string(png[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Fatalf("screenshot is not a PNG (%d bytes)", len(png))
	}
	if err := s.Navigate(ctx, "http://127.0.0.1/"); err == nil {
		t.Fatal("Navigate to loopback should be rejected")
	}
}

// TestHeadlessChromeObserveAndProgram exercises observe, refs, redaction and a
// multi-step program against real Chrome without any network access: the page
// is built with document.body.innerHTML on about:blank. It skips when no
// browser is installed.
func TestHeadlessChromeObserveAndProgram(t *testing.T) {
	if !Available() {
		t.Skip("Chrome/Edge not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	s, err := New(ctx)
	if err != nil {
		t.Skipf("headless browser unavailable in this environment: %v", err)
	}
	defer s.Close()

	const html = `document.body.innerHTML = '<button id="go">Submit</button>' +
  '<input id="email" type="email">' +
  '<input id="pw" type="password" value="hunter2">' +
  '<div id="status">Ready</div>';`
	if _, err := s.Evaluate(ctx, html); err != nil {
		t.Fatalf("seed DOM: %v", err)
	}
	elements, err := s.Observe(ctx)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if len(elements) != 3 {
		t.Fatalf("Observe returned %d elements: %+v", len(elements), elements)
	}
	var buttonRef, pwRef string
	for _, e := range elements {
		switch {
		case e.Role == "button" && e.Name == "Submit":
			buttonRef = e.Ref
		case e.Sensitive:
			pwRef = e.Ref
			if e.Value != Redacted {
				t.Fatalf("password element = %+v, want redacted", e)
			}
		}
	}
	if buttonRef == "" || pwRef == "" {
		t.Fatalf("missing refs in %+v", elements)
	}
	if err := s.ClickTarget(ctx, Target{Role: "button", Name: "Submit"}); err != nil {
		t.Fatalf("click by role+name: %v", err)
	}
	if _, err := s.FillTarget(ctx, Target{Ref: pwRef}, "typed-secret", false); err != nil {
		t.Fatalf("fill password: %v", err)
	}
	got, err := s.ExtractTarget(ctx, Target{Ref: pwRef})
	if err != nil || got != Redacted {
		t.Fatalf("extract password = %q, err=%v", got, err)
	}
	if text, err := s.ExtractTarget(ctx, Target{Text: "Ready"}); err != nil || !strings.Contains(text, "Ready") {
		t.Fatalf("extract by text = %q, err=%v", text, err)
	}

	res, err := s.RunProgram(ctx, `
page.click({ref: "`+buttonRef+`"});
page.waitFor({text: "Ready"}, {timeout: 3000});
page.observe().length;
`, ProgramOptions{Timeout: 20 * time.Second, MaxOps: 20})
	if err != nil {
		t.Fatalf("RunProgram: %v", err)
	}
	if res.Operations < 3 {
		t.Fatalf("operations = %d, want at least 3", res.Operations)
	}
	if strings.Contains(res.Output, "typed-secret") {
		t.Fatalf("program output leaked a password: %q", res.Output)
	}
}

func TestCDPWaitEventUnsubscribesOnFireAndCancel(t *testing.T) {
	c := &cdpClient{
		pending:  map[int64]chan cdpMessage{},
		handlers: map[string][]cdpHandlerEntry{},
	}
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	ch1 := c.waitEvent(ctx1, "Page.loadEventFired")
	c.mu.Lock()
	hs := append([]cdpHandlerEntry{}, c.handlers["Page.loadEventFired"]...)
	c.mu.Unlock()
	if len(hs) != 1 {
		t.Fatalf("expected 1 handler before fire, got %d", len(hs))
	}
	hs[0].fn(nil)
	<-ch1
	c.mu.Lock()
	afterFire := len(c.handlers["Page.loadEventFired"])
	c.mu.Unlock()
	if afterFire != 0 {
		t.Fatalf("expected 0 handlers after fire, got %d", afterFire)
	}

	ctx2, cancel2 := context.WithCancel(context.Background())
	_ = c.waitEvent(ctx2, "Page.domContentEventFired")
	cancel2()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		n := len(c.handlers["Page.domContentEventFired"])
		c.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("handler was not unsubscribed after context cancellation")
}

func TestBrowserDialogsConsoleErrorsAndIframeDOM(t *testing.T) {
	fc := newFakeCDP()
	s := &Session{cdp: fc, hostCache: map[string]bool{}}
	s.attachEventHandlers()

	fc.emit("Page.javascriptDialogOpening", json.RawMessage(`{"type":"confirm","message":"Delete?","url":"https://example.com"}`))
	fc.emit("Page.javascriptDialogOpening", json.RawMessage(`{"type":"alert","message":"Saved","url":"https://example.com"}`))

	fc.mu.Lock()
	if len(fc.dialogCalls) != 2 {
		fc.mu.Unlock()
		t.Fatalf("expected 2 dialog replies, got %d", len(fc.dialogCalls))
	}
	firstAccept, _ := fc.dialogCalls[0]["accept"].(bool)
	secondAccept, _ := fc.dialogCalls[1]["accept"].(bool)
	fc.mu.Unlock()
	if firstAccept || !secondAccept {
		t.Fatalf("dialog accepts = (%v, %v), want (false, true)", firstAccept, secondAccept)
	}
	dialogs := s.TakeDialogs()
	if len(dialogs) != 2 || dialogs[0].Message != "Delete?" || dialogs[1].Message != "Saved" {
		t.Fatalf("unexpected TakeDialogs: %+v", dialogs)
	}
	if len(s.RecentDialogs()) != 0 {
		t.Fatal("TakeDialogs should clear recorded dialogs")
	}

	fc.emit("Runtime.consoleAPICalled", json.RawMessage(`{"type":"error","args":[{"value":"boom"}]}`))
	fc.emit("Runtime.exceptionThrown", json.RawMessage(`{"exceptionDetails":{"text":"Uncaught TypeError","exception":{"description":"TypeError: x is null"}}}`))
	errs := s.RecentErrors()
	if len(errs) != 2 || !strings.Contains(errs[0], "boom") || !strings.Contains(errs[1], "TypeError: x is null") {
		t.Fatalf("unexpected RecentErrors: %+v", errs)
	}

	// Verify ClickTarget attaches page error diagnostics when target is missing.
	err := s.ClickTarget(context.Background(), Target{Selector: "#missing"})
	if err == nil || !strings.Contains(err.Error(), "boom") || !strings.Contains(err.Error(), "TypeError: x is null") {
		t.Fatalf("expected click error with page diagnostics, got: %v", err)
	}

	// Verify indexDOM traverses same-origin iframe contentDocument.
	root := domNode{
		NodeID: 1,
		Children: []domNode{{
			NodeID:   2,
			NodeName: "IFRAME",
			ContentDocument: &domNode{
				NodeID: 3,
				Children: []domNode{{
					NodeID:        4,
					BackendNodeID: 42,
					NodeName:      "BUTTON",
				}},
			},
		}},
	}
	idx := map[int]domNode{}
	indexDOM(root, idx)
	if _, ok := idx[42]; !ok {
		t.Fatal("indexDOM did not traverse iframe contentDocument")
	}
}

package ternui

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	"github.com/stencil-hq/tern/sdk/go/tern"
	"github.com/stencil-hq/tern/sdk/go/tern/ui"
)

type askUserResult struct {
	resp tools.AskUserResponse
	err  error
}

// startAsk runs askUser in the background and waits until the question is
// pending, mirroring a suspended tool call.
func startAsk(t *testing.T, a *chatApp, ctx context.Context, req tools.AskUserRequest) <-chan askUserResult {
	t.Helper()
	ch := make(chan askUserResult, 1)
	go func() {
		resp, err := a.askUser(ctx, req)
		ch <- askUserResult{resp: resp, err: err}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		a.mu.Lock()
		ask := a.ask
		a.mu.Unlock()
		if ask != nil {
			return ch
		}
		if time.Now().After(deadline) {
			t.Fatal("ask_user never became pending")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func recvAsk(t *testing.T, ch <-chan askUserResult) askUserResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(2 * time.Second):
		t.Fatal("askUser did not return")
		return askUserResult{}
	}
}

func TestAskUserClosedSurface(t *testing.T) {
	a := &chatApp{ctx: context.Background(), oscOut: &bytes.Buffer{}, closed: true}
	resp, err := a.askUser(context.Background(), tools.AskUserRequest{Question: "q"})
	if resp.SelectedIndex != -1 || err == nil {
		t.Fatalf("closed surface ask = (%+v, %v), want SelectedIndex -1 with error", resp, err)
	}
}

// TestAskUserEscapeCancels pins the cancellation contract shared with
// internal/tui: Esc resolves the suspended tool with SelectedIndex -1 and the
// "用户取消了提问" error from tools.AskUserSession.Cancel.
func TestAskUserEscapeCancels(t *testing.T) {
	a := &chatApp{ctx: context.Background(), oscOut: &bytes.Buffer{}}
	req := tools.AskUserRequest{
		Question: "pick one",
		Options:  []tools.AskUserOption{{Label: "A", Description: "first"}},
	}
	ch := startAsk(t, a, context.Background(), req)
	if !a.handleKey(tern.Key{Name: "escape"}) {
		t.Fatal("escape key not handled")
	}
	r := recvAsk(t, ch)
	if r.resp.SelectedIndex != -1 {
		t.Fatalf("cancel response = %+v, want SelectedIndex -1", r.resp)
	}
	if r.err == nil || r.err.Error() != "用户取消了提问" {
		t.Fatalf("cancel error = %v, want 用户取消了提问", r.err)
	}
	a.mu.Lock()
	still := a.ask != nil
	a.mu.Unlock()
	if still {
		t.Fatal("pending question not cleared after cancel")
	}
}

func TestAskUserFreeTextEnter(t *testing.T) {
	a := &chatApp{ctx: context.Background(), oscOut: &bytes.Buffer{}}
	ch := startAsk(t, a, context.Background(), tools.AskUserRequest{Question: "why?"})
	a.mu.Lock()
	a.draft = []rune("because reasons")
	a.cursor = len(a.draft)
	a.mu.Unlock()
	if !a.handleKey(tern.Key{Name: "enter"}) {
		t.Fatal("enter key not handled")
	}
	r := recvAsk(t, ch)
	if r.resp.Answer != "because reasons" || !r.resp.FreeText || r.resp.SelectedIndex != -1 {
		t.Fatalf("free-text response = %+v", r.resp)
	}
	if r.err != nil {
		t.Fatalf("free-text error = %v, want nil", r.err)
	}
	a.mu.Lock()
	draft := string(a.draft)
	a.mu.Unlock()
	if draft != "" {
		t.Fatalf("draft not cleared after send, got %q", draft)
	}
}

func TestAskUserOptionChoice(t *testing.T) {
	a := &chatApp{ctx: context.Background(), oscOut: &bytes.Buffer{}}
	req := tools.AskUserRequest{
		Question: "A or B?",
		Options:  []tools.AskUserOption{{Label: "A"}, {Label: "B"}},
	}
	ch := startAsk(t, a, context.Background(), req)
	a.resolveAsk(askUserReply{resp: tools.AskUserResponse{Answer: "B", SelectedIndex: 1}})
	r := recvAsk(t, ch)
	if r.resp.Answer != "B" || r.resp.SelectedIndex != 1 || r.err != nil {
		t.Fatalf("option response = (%+v, %v)", r.resp, r.err)
	}
}

func TestAskUserContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &chatApp{ctx: ctx, oscOut: &bytes.Buffer{}}
	ch := startAsk(t, a, ctx, tools.AskUserRequest{Question: "q"})
	cancel()
	r := recvAsk(t, ch)
	if r.resp.SelectedIndex != -1 {
		t.Fatalf("cancelled response = %+v, want SelectedIndex -1", r.resp)
	}
	if !errors.Is(r.err, context.Canceled) {
		t.Fatalf("cancelled error = %v, want context.Canceled", r.err)
	}
}

func TestCompletionGhostSlash(t *testing.T) {
	if got := completionGhost("/mo", ""); got != "de" {
		t.Fatalf("/mo ghost = %q, want %q", got, "de")
	}
	if got := completionGhost("explain /tr", ""); got != "ee" {
		t.Fatalf("mid-line /tr ghost = %q, want %q", got, "ee")
	}
	if got := completionGhost("/tree", ""); got != "" {
		t.Fatalf("exact command should not ghost, got %q", got)
	}
	if got := completionGhost("plain text", ""); got != "" {
		t.Fatalf("no token ghost expected, got %q", got)
	}
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "readme.txt"))
	if got := completionGhost("@readme", dir); got != ".txt" {
		t.Fatalf("@readme ghost = %q, want %q", got, ".txt")
	}
}

func TestCompletionGhostFile(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "main.go"))
	writeTestFile(t, filepath.Join(dir, "main_test.go"))
	if err := os.MkdirAll(filepath.Join(dir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, "docs", "readme.md"))
	writeTestFile(t, filepath.Join(dir, ".hidden"))

	if got := completionGhost("@mai", dir); got != "n.go" {
		t.Fatalf("@mai ghost = %q, want %q", got, "n.go")
	}
	if got := completionGhost("@docs/re", dir); got != "adme.md" {
		t.Fatalf("@docs/re ghost = %q, want %q", got, "adme.md")
	}
	if got := completionGhost("@.hid", dir); got != "den" {
		t.Fatalf("dot fragment should complete hidden files, got %q", got)
	}
	if got := completionGhost("@../", dir); got != "" {
		t.Fatalf("path escape should yield no ghost, got %q", got)
	}
	if got := completionGhost("@", dir); got != "" {
		t.Fatalf("bare @ should yield no ghost, got %q", got)
	}
	if got := completionGhost("@missing", dir); got != "" {
		t.Fatalf("no match should yield no ghost, got %q", got)
	}
}

func writeTestFile(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestToolBodyDiffRendering(t *testing.T) {
	diff := "diff --git a/f.go b/f.go\n--- a/f.go\n+++ b/f.go\n@@ -1 +1 @@\n-x\n+y"
	if !looksLikeDiff(diff) {
		t.Fatal("unified diff not detected")
	}
	if looksLikeDiff("build output\nall good") {
		t.Fatal("plain output detected as diff")
	}
	body := toolBody(diff)
	if d := findFirstIn[ui.Diff](body); d == nil || d.Text != diff {
		t.Fatalf("diff body = %+v, want ui.Diff carrying the output", body)
	}
	plain := toolBody("hello\nworld")
	if d := findFirstIn[ui.Diff](plain); d != nil {
		t.Fatal("plain output rendered as diff")
	}
	if txt := findFirstIn[ui.Text](plain); txt == nil || txt.Text != "hello\nworld" {
		t.Fatalf("plain body = %+v", plain)
	}
	if got := toolBody("   "); len(got) != 0 {
		t.Fatalf("blank output body = %+v, want empty", got)
	}
}

func TestAgentRowStatsAndBadges(t *testing.T) {
	start := time.Now().Add(-2 * time.Second)
	running := team.WorkerState{ID: "w1", Status: team.StatusRunning, StartedAt: start}
	stats := agentStats(running, ui.AgentRunning)
	if stats == nil || stats.Age == nil || *stats.Age < 1000 {
		t.Fatalf("running worker stats = %+v, want live age >= 1000ms", stats)
	}

	finished := team.WorkerState{
		Status:     team.StatusCompleted,
		StartedAt:  time.Now().Add(-5 * time.Second),
		FinishedAt: time.Now().Add(-2 * time.Second),
		Duration:   3 * time.Second,
	}
	stats = agentStats(finished, ui.AgentDone)
	if stats == nil || stats.Took == nil || *stats.Took != 3000 {
		t.Fatalf("finished worker stats = %+v, want frozen took 3000ms", stats)
	}
	if stats = agentStats(team.WorkerState{Status: team.StatusQueued}, ui.AgentPending); stats != nil {
		t.Fatalf("queued worker should draw no timer, got %+v", stats)
	}

	w := team.WorkerState{
		Branch:       "feat-x",
		WorktreePath: "/tmp/worktrees/forge-default",
		ReviewStatus: "pending",
		MergeStatus:  "merged",
	}
	badges := agentBadges(w)
	if len(badges) != 4 {
		t.Fatalf("badges = %+v, want 4 chips", badges)
	}
	if badges[1].Text != "forge-default" || badges[1].Title != "/tmp/worktrees/forge-default" {
		t.Fatalf("worktree chip = %+v", badges[1])
	}
	if badges[2].Text != "review pending" || badges[3].Text != "merge merged" {
		t.Fatalf("review/merge chips = %+v", badges[2:])
	}
	if got := agentBadges(team.WorkerState{}); len(got) != 0 {
		t.Fatalf("empty worker should have no badges, got %+v", got)
	}
}

func TestRunChatSessionOpensWithChatTrue(t *testing.T) {
	for _, k := range []string{"TERN_TSP", "TMUX", "TMUX_PANE", "STY", "ZELLIJ", "TERN_TSP_RECORD"} {
		t.Setenv(k, "")
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	defer inW.Close()
	defer outR.Close()

	type tspMsg struct {
		verb string
		body map[string]any
	}
	msgs := make(chan tspMsg, 64)
	go func() {
		defer close(msgs)
		var buf []byte
		chunk := make([]byte, 4096)
		for {
			n, err := outR.Read(chunk)
			buf = append(buf, chunk[:n]...)
			for {
				i := bytes.Index(buf, []byte("\x1b_tsp;"))
				if i < 0 {
					if len(buf) > 16 {
						buf = buf[len(buf)-16:]
					}
					break
				}
				end := bytes.Index(buf[i:], []byte("\x1b\\"))
				if end < 0 {
					buf = buf[i:]
					break
				}
				m, _ := tern.SplitMessage(buf[i+6 : i+end])
				var body map[string]any
				_ = json.Unmarshal(m.Body, &body)
				msgs <- tspMsg{verb: m.Verb, body: body}
				buf = buf[i+end+2:]
			}
			if err != nil {
				return
			}
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sessCh := make(chan *tern.Session, 1)
	errCh := make(chan error, 1)
	go func() {
		s, err := ConnectWithOptions(ctx, tern.Options{
			Version:  "test",
			Features: []string{tern.FeatureSend},
			In:       inR,
			Out:      outW,
			Timeout:  5 * time.Second,
			MakeRaw:  func() (func() error, error) { return func() error { return nil }, nil },
		})
		if err != nil {
			errCh <- err
			return
		}
		sessCh <- s
	}()

	waitVerb := func(want string) map[string]any {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			select {
			case m, ok := <-msgs:
				if !ok {
					t.Fatalf("output closed waiting for %s", want)
				}
				if m.verb == want {
					return m.body
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %s", want)
			}
		}
	}

	hello := waitVerb(tern.VerbQuery)
	if hello["app"] != "forge" {
		t.Fatalf("hello app = %v, want forge", hello["app"])
	}
	const reply = "\x1b_tsp;r;{\"r\":\"hello\",\"v\":1,\"term\":\"tern\",\"ver\":\"0.4.3\",\"kinds\":[\"col\",\"text\",\"md\",\"editor\",\"status\",\"seg\",\"empty\"],\"features\":[\"send\"],\"apc\":65536,\"credits\":4,\"cols\":120,\"cell\":{\"w\":8,\"h\":17},\"dark\":true,\"reduceMotion\":false}\x1b\\\x1b[?62;52;c"
	if _, err := inW.Write([]byte(reply)); err != nil {
		t.Fatal(err)
	}

	var sess *tern.Session
	select {
	case err := <-errCh:
		t.Fatal(err)
	case sess = <-sessCh:
	case <-time.After(5 * time.Second):
		t.Fatal("ConnectWithOptions timed out")
	}

	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp})
	done := make(chan int, 1)
	go func() {
		done <- runChatSession(ctx, sess, &bytes.Buffer{}, cfg, "", nil, "test", false, "")
	}()

	openBody := waitVerb(tern.VerbOpen)
	if openBody["chat"] != true {
		t.Fatalf("open message chat = %v, want true (full: %+v)", openBody["chat"], openBody)
	}
	cancel()
	<-done
	_ = sess.Close()
}

func TestApplyUTF16EditAndUndo(t *testing.T) {
	// Surrogate pair (😀 takes 2 UTF-16 code units, 1 rune).
	got, cur := applyUTF16Edit([]rune("a😀b"), 1, 3, "你好", 3)
	if string(got) != "a你好b" || cur != 3 {
		t.Fatalf("applyUTF16Edit = (%q, %d), want (%q, 3)", string(got), cur, "a你好b")
	}
	// Replace tail and clamp cursor.
	got, cur = applyUTF16Edit([]rune("hello"), 2, 100, "!", 99)
	if string(got) != "he!" || cur != 3 {
		t.Fatalf("clamped applyUTF16Edit = (%q, %d), want (%q, 3)", string(got), cur, "he!")
	}
}

func TestClipboardDecoderImageAndURIList(t *testing.T) {
	dec := newClipboardDecoder()
	pw := base64.StdEncoding.EncodeToString([]byte("secret"))
	mimes := base64.StdEncoding.EncodeToString([]byte("text/plain image/png"))

	if seq, item := dec.feed(tern.Clipboard("type=read:status=OK:pw=" + pw)); seq != "" || item != nil {
		t.Fatalf("OK packet unexpected (%q, %+v)", seq, item)
	}
	if seq, item := dec.feed(tern.Clipboard("type=read:status=DATA:mime=Lg==:pw=" + pw + ";" + mimes)); seq != "" || item != nil {
		t.Fatalf("DATA mime packet unexpected (%q, %+v)", seq, item)
	}
	seq, item := dec.feed(tern.Clipboard("type=read:status=DONE:pw=" + pw))
	if item != nil || !strings.Contains(seq, "type=read:id=frg1:pw="+pw) {
		t.Fatalf("DONE packet did not issue read request: (%q, %+v)", seq, item)
	}
	if !strings.Contains(seq, base64.StdEncoding.EncodeToString([]byte("image/png"))) {
		t.Fatalf("read request should prefer image/png, got %q", seq)
	}

	pngHead := []byte{0x89, 'P', 'N', 'G'}
	pngTail := []byte{'\r', '\n', 0x1a, '\n'}
	mimePNG := base64.StdEncoding.EncodeToString([]byte("image/png"))
	dec.feed(tern.Clipboard("type=read:status=OK:id=frg1"))
	dec.feed(tern.Clipboard("type=read:status=DATA:id=frg1:mime=" + mimePNG + ";" + base64.StdEncoding.EncodeToString(pngHead)))
	dec.feed(tern.Clipboard("type=read:status=DATA:id=frg1:mime=" + mimePNG + ";" + base64.StdEncoding.EncodeToString(pngTail)))
	_, item = dec.feed(tern.Clipboard("type=read:status=DONE:id=frg1"))
	if item == nil || item.MIME != "image/png" || !bytes.Equal(item.Data, append(pngHead, pngTail...)) {
		t.Fatalf("decoded image item = %+v", item)
	}

	uris := parseURIList("# comment\r\nfile:///C:/tmp/a.png\r\n")
	if len(uris) != 1 || !strings.HasSuffix(filepath.ToSlash(uris[0]), "C:/tmp/a.png") {
		t.Fatalf("parseURIList = %+v", uris)
	}
}

func TestChatViewUpgradedComponents(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp})
	eng, err := runtime.NewEngine(context.Background(), cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	a := &chatApp{
		ctx:     context.Background(),
		oscOut:  &bytes.Buffer{},
		eng:     eng,
		version: "1.1.1",
		clip:    newClipboardDecoder(),
	}

	// Empty state renders a single omp.welcome card (with forge builtin logo
	// and starter suggestions nested inside) + effort control + git branch.
	v := a.view()
	mainNodes, ok := v.Main.(tern.Nodes)
	if !ok || len(mainNodes) != 1 {
		t.Fatalf("expected 1 top-level welcome card in empty state, got %T (%d nodes)", v.Main, len(mainNodes))
	}
	if card := findFirst[ui.Card](v.Main); card == nil || card.Role != "omp.welcome" {
		t.Fatalf("expected omp.welcome card, got %+v", card)
	}
	if img := findFirst[ui.Image](v.Main); img == nil || img.Builtin != "forge" || img.Role != "omp.welcome.logo" {
		t.Fatalf("expected forge builtin welcome logo, got %+v", img)
	}
	if s := findFirst[ui.Suggestions](v.Main); s == nil || len(s.Items) != 3 {
		t.Fatalf("expected 3 starter suggestions inside welcome card, got %+v", s)
	}
	if e := findFirst[ui.Effort](v.Dock); e == nil {
		t.Fatal("expected ui.Effort in dock status bar")
	}
	var segs []ui.Seg
	findAll[ui.Seg](v.Dock, &segs)
	hasBranch := false
	for _, s := range segs {
		if s.Icon == ui.IconBranch {
			hasBranch = true
		}
	}
	if !hasBranch {
		t.Fatal("expected branch segment when hostShowsCheckout is false")
	}

	// Checkout shown by host hides duplicate branch segment.
	a.hostShowsCheckout = true
	v = a.view()
	segs = nil
	findAll[ui.Seg](v.Dock, &segs)
	for _, s := range segs {
		if s.Icon == ui.IconBranch {
			t.Fatal("duplicate branch segment shown when hostShowsCheckout is true")
		}
	}

	// Messages, Checklist, Questions, Attachments, and Picker render cleanly.
	a.messages = []chatMessage{
		{key: "m1", user: true, text: "hi"},
		{key: "m2", user: false, text: "hello", reasoning: "thought"},
	}
	a.showThinking = true
	a.todos = []tools.TodoItem{{ID: "t1", Content: "step 1", Status: "in_progress"}}
	a.ask = &pendingQuestion{req: tools.AskUserRequest{Question: "pick", Options: []tools.AskUserOption{{Label: "A"}}}, answers: map[string]any{}, reply: make(chan askUserReply, 1)}
	a.attachments = []chatAttachment{{id: "att-1", name: "shot.png", mime: "image/png", size: 12}}
	a.activePicker = "model"
	v = a.view()

	if msg := findFirst[ui.Message](v.Main); msg == nil || msg.Side != ui.MessageEnd {
		t.Fatalf("expected user ui.Message end-aligned, got %+v", msg)
	}
	if tr := findFirst[ui.Trace](v.Main); tr == nil {
		t.Fatal("expected thinking ui.Trace inside assistant message")
	}
	if cl := findFirst[ui.Checklist](v.Main); cl == nil || len(cl.Phases) != 1 || cl.Phases[0].Items[0].Status != ui.TodoActive {
		t.Fatalf("expected active ui.Checklist, got %+v", cl)
	}
	if qs := findFirst[ui.Questions](v.Main); qs == nil || qs.Variant != ui.QuestionsInline {
		t.Fatalf("expected inline ui.Questions, got %+v", qs)
	}
	if att := findFirst[ui.Attachment](v.Dock); att == nil || att.Name != "shot.png" {
		t.Fatalf("expected ui.Attachment chip in dock, got %+v", att)
	}
	if pk := findFirst[ui.Picker](v.Dock); pk == nil || pk.Anchor != ui.AnchorComposer {
		t.Fatalf("expected composer-anchored ui.Picker, got %+v", pk)
	}

	// Effort cycling updates config.
	a.eng.Cfg.ThinkingEffort = config.ThinkingOff
	a.cycleThinkingEffort()
	if a.eng.Cfg.ThinkingEffort != config.ThinkingLow {
		t.Fatalf("cycleThinkingEffort = %s, want low", a.eng.Cfg.ThinkingEffort)
	}
}

func TestExitSlashQuitsSession(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &chatApp{ctx: ctx, runCancel: cancel, oscOut: &bytes.Buffer{}}
	a.handleSlash("/exit")
	if !a.quitRequested {
		t.Fatal("/exit did not set quitRequested")
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("/exit did not cancel session context")
	}
}

func TestParseHoldEvent(t *testing.T) {
	decoded, ok := tern.DecodeEvent([]byte(`{"ev":"hold","key":"space","on":true}`))
	if !ok {
		t.Fatal("DecodeEvent failed for hold event")
	}
	ev, ok := decoded.(*tern.UnknownEvent)
	if !ok {
		t.Fatalf("DecodeEvent type = %T, want *tern.UnknownEvent", decoded)
	}
	key, on, ok := parseHoldEvent(ev)
	if !ok || key != "space" || !on {
		t.Fatalf("parseHoldEvent = (%q, %v, %v), want (space, true, true)", key, on, ok)
	}
}

func TestMultiTurnToolOrdering(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp})
	eng, err := runtime.NewEngine(context.Background(), cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	a := &chatApp{
		ctx:    context.Background(),
		oscOut: &bytes.Buffer{},
		eng:    eng,
		clip:   newClipboardDecoder(),
	}

	// Simulate two turns: turn 1 runs a tool and finishes; turn 2 runs a
	// second tool while streaming.
	a.mu.Lock()
	a.messages = []chatMessage{
		{key: "m1", user: true, text: "first question"},
		{key: "m2", user: false, text: "first answer"},
	}
	a.handleToolEventLocked(1, "m2", "call", "read")
	if rt := a.findRunningToolLocked("read"); rt != nil {
		rt.target = "main.go"
	}
	a.handleToolEventLocked(1, "m2", "result", "file contents")

	a.messages = append(a.messages,
		chatMessage{key: "m3", user: true, text: "second question"},
		chatMessage{key: "m4", user: false, streaming: true},
	)
	a.handleToolEventLocked(3, "m4", "call", "bash")
	if rt := a.findRunningToolLocked(""); rt != nil {
		rt.output = "running tests..."
	}
	a.mu.Unlock()

	v := a.view()
	mainNodes, ok := v.Main.(tern.Nodes)
	if !ok {
		t.Fatalf("v.Main = %T, want tern.Nodes", v.Main)
	}

	// Expected timeline order:
	// 0: m1 (turn 1 user)
	// 1: t1 (turn 1 tool: read)
	// 2: m2 (turn 1 assistant)
	// 3: m3 (turn 2 user)
	// 4: t2 (turn 2 active tool: bash)
	// 5: m4 (turn 2 assistant streaming)
	if len(mainNodes) != 6 {
		t.Fatalf("len(mainNodes) = %d, want 6: %#v", len(mainNodes), mainNodes)
	}

	m1, ok := mainNodes[0].(ui.Message)
	if !ok || m1.Key != "m1" || m1.Side != ui.MessageEnd {
		t.Fatalf("node[0] = %#v, want user message m1", mainNodes[0])
	}
	t1, ok := mainNodes[1].(ui.Tool)
	if !ok || t1.Name != "read" || t1.Status != ui.Done {
		t.Fatalf("node[1] = %#v, want done read tool before turn 1 reply and turn 2 user message", mainNodes[1])
	}
	if raw, err := json.Marshal(t1.Target); err != nil || string(raw) != `"main.go"` {
		t.Fatalf("node[1].Target = %s (err=%v), want %q", raw, err, "main.go")
	}
	m2, ok := mainNodes[2].(ui.Message)
	if !ok || m2.Key != "m2" || m2.Side != ui.MessageStart {
		t.Fatalf("node[2] = %#v, want assistant message m2", mainNodes[2])
	}
	m3, ok := mainNodes[3].(ui.Message)
	if !ok || m3.Key != "m3" || m3.Side != ui.MessageEnd {
		t.Fatalf("node[3] = %#v, want user message m3", mainNodes[3])
	}
	t2, ok := mainNodes[4].(ui.Tool)
	if !ok || t2.Name != "bash" || t2.Status != ui.Running {
		t.Fatalf("node[4] = %#v, want running bash tool for turn 2", mainNodes[4])
	}
	m4, ok := mainNodes[5].(ui.Message)
	if !ok || m4.Key != "m4" || m4.Side != ui.MessageStart {
		t.Fatalf("node[5] = %#v, want streaming assistant message m4", mainNodes[5])
	}
}

func TestVoiceCommandByOS(t *testing.T) {
	ctx := context.Background()

	win := voiceCommand(ctx, "windows", "echo hello")
	if len(win.Args) != 3 || !strings.EqualFold(strings.TrimSuffix(filepath.Base(win.Args[0]), ".exe"), "cmd") || win.Args[1] != "/C" || win.Args[2] != "echo hello" {
		t.Fatalf("windows voiceCommand args = %#v, want [cmd /C echo hello]", win.Args)
	}

	unix := voiceCommand(ctx, "linux", "echo hello")
	if len(unix.Args) != 3 || filepath.Base(unix.Args[0]) != "sh" || unix.Args[1] != "-c" || unix.Args[2] != "echo hello" {
		t.Fatalf("unix voiceCommand args = %#v, want [sh -c echo hello]", unix.Args)
	}

	out, err := voiceCommand(ctx, goruntime.GOOS, "echo forge-voice").Output()
	if err != nil {
		t.Fatalf("host voiceCommand(%s) failed: %v", goruntime.GOOS, err)
	}
	if strings.TrimSpace(string(out)) != "forge-voice" {
		t.Fatalf("host voiceCommand output = %q, want %q", strings.TrimSpace(string(out)), "forge-voice")
	}
}

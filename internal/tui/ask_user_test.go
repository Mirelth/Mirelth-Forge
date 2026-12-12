package tui

import (
	"context"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

func setupAskUserPrompt(t *testing.T, req tools.AskUserRequest) (*Model, chan askUserReply) {
	t.Helper()
	m := NewModel(100, 30)
	p := newAskUserPicker(req)
	reply := make(chan askUserReply, 1)
	askUserPending.Store(p, &pendingAskUser{
		msg: askUserReqMsg{req: req, reply: reply},
		ui:  tools.NewAskUserSession(req),
	})
	m.Picker = p
	t.Cleanup(func() {
		askUserPending.Delete(p)
	})
	return m, reply
}

func pressAskUserKey(t *testing.T, m *Model, k KeyEvent) {
	t.Helper()
	handleKeyEvent(context.Background(), nil, m, k, nil, nil, nil, nil, nil)
}

func receiveAskUserReply(t *testing.T, ch chan askUserReply) askUserReply {
	t.Helper()
	select {
	case r := <-ch:
		return r
	default:
		t.Fatal("ask_user reply was not delivered to the suspended tool")
		return askUserReply{}
	}
}

func TestTUIAskUserOptionSelection(t *testing.T) {
	m, reply := setupAskUserPrompt(t, tools.AskUserRequest{
		Question: "走哪条路线？",
		Options: []tools.AskUserOption{
			{Label: "方案 A", Description: "快"},
			{Label: "方案 B", Description: "稳"},
		},
		AllowFreeText: false,
	})
	if m.Picker.Kind != "ask_user" || m.Picker.Title != "走哪条路线？" || len(m.Picker.Items) != 2 {
		t.Fatalf("picker = %+v", m.Picker)
	}
	pressAskUserKey(t, m, KeyEvent{Kind: KeyDown})
	pressAskUserKey(t, m, KeyEvent{Kind: KeyEnter})
	if m.Picker != nil {
		t.Fatal("picker should close after Enter")
	}
	got := receiveAskUserReply(t, reply)
	if got.err != nil {
		t.Fatalf("err = %v", got.err)
	}
	if got.resp.SelectedIndex != 1 || got.resp.Answer != "方案 B" || got.resp.FreeText {
		t.Fatalf("response = %+v", got.resp)
	}
}

func TestTUIAskUserFreeTextTypingAndPaste(t *testing.T) {
	m, reply := setupAskUserPrompt(t, tools.AskUserRequest{
		Question:      "有什么补充？",
		Options:       []tools.AskUserOption{{Label: "无"}},
		AllowFreeText: true,
	})
	for _, r := range "先补测试" {
		pressAskUserKey(t, m, KeyEvent{Kind: KeyRune, Rune: r})
	}
	if m.Picker.Filter != "先补测试" {
		t.Fatalf("typed text = %q", m.Picker.Filter)
	}
	pressAskUserKey(t, m, KeyEvent{Kind: KeyBackspace})
	if m.Picker.Filter != "先补测" {
		t.Fatalf("after backspace = %q", m.Picker.Filter)
	}
	pressAskUserKey(t, m, KeyEvent{Kind: KeyPaste, Text: "试再改实现\n"})
	if m.Picker.Filter != "先补测试再改实现" {
		t.Fatalf("after paste = %q", m.Picker.Filter)
	}
	pressAskUserKey(t, m, KeyEvent{Kind: KeyEnter})
	got := receiveAskUserReply(t, reply)
	if got.err != nil {
		t.Fatalf("err = %v", got.err)
	}
	if !got.resp.FreeText || got.resp.SelectedIndex != -1 || got.resp.Answer != "先补测试再改实现" {
		t.Fatalf("response = %+v", got.resp)
	}
}

func TestTUIAskUserRejectsFreeTextWhenDisabled(t *testing.T) {
	m, reply := setupAskUserPrompt(t, tools.AskUserRequest{
		Question:      "只能选",
		Options:       []tools.AskUserOption{{Label: "A"}, {Label: "B"}},
		AllowFreeText: false,
	})
	pressAskUserKey(t, m, KeyEvent{Kind: KeyRune, Rune: 'x'})
	if m.Picker.Filter != "" {
		t.Fatalf("free text must be ignored, got %q", m.Picker.Filter)
	}
	pressAskUserKey(t, m, KeyEvent{Kind: KeyEnter})
	got := receiveAskUserReply(t, reply)
	if got.err != nil || got.resp.SelectedIndex != 0 || got.resp.Answer != "A" {
		t.Fatalf("reply = %+v err=%v", got.resp, got.err)
	}
}

func TestTUIAskUserEscCancels(t *testing.T) {
	m, reply := setupAskUserPrompt(t, tools.AskUserRequest{
		Question:      "取消吗？",
		Options:       []tools.AskUserOption{{Label: "A"}},
		AllowFreeText: true,
	})
	pressAskUserKey(t, m, KeyEvent{Kind: KeyEsc})
	if m.Picker != nil {
		t.Fatal("picker should close on Esc")
	}
	got := receiveAskUserReply(t, reply)
	if got.err == nil || !strings.Contains(got.err.Error(), "取消") {
		t.Fatalf("err = %v", got.err)
	}
}

func TestTUIAskUserEmptyFreeTextRequiresAnswer(t *testing.T) {
	m, reply := setupAskUserPrompt(t, tools.AskUserRequest{
		Question:      "请回答",
		AllowFreeText: true,
	})
	pressAskUserKey(t, m, KeyEvent{Kind: KeyEnter})
	if m.Picker == nil {
		t.Fatal("empty answer must not close the prompt")
	}
	select {
	case r := <-reply:
		t.Fatalf("unexpected reply: %+v", r)
	default:
	}
	pressAskUserKey(t, m, KeyEvent{Kind: KeyRune, Rune: '好'})
	pressAskUserKey(t, m, KeyEvent{Kind: KeyEnter})
	if got := receiveAskUserReply(t, reply); got.err != nil || got.resp.Answer != "好" {
		t.Fatalf("reply = %+v err=%v", got.resp, got.err)
	}
}

func TestRenderPickerAskUserShowsAnswerNotFilter(t *testing.T) {
	m, _ := setupAskUserPrompt(t, tools.AskUserRequest{
		Question:      "自由回答",
		AllowFreeText: true,
	})
	m.Picker.Filter = "我的回答"
	frame := StripANSI(strings.Join(renderPickerModal(m.Picker, 100), "\n"))
	if !strings.Contains(frame, "回答: 我的回答") {
		t.Fatalf("ask_user free text should render as an answer:\n%s", frame)
	}
	if strings.Contains(frame, "筛选:") {
		t.Fatalf("ask_user free text must not render as a filter:\n%s", frame)
	}

	modelPicker := &PickerState{Kind: "model", Title: "模型", Items: []PickerItem{{Label: "m"}}, Filter: "go"}
	if frame := StripANSI(strings.Join(renderPickerModal(modelPicker, 100), "\n")); !strings.Contains(frame, "筛选: go") {
		t.Fatalf("model picker should keep the filter label:\n%s", frame)
	}
}

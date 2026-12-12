package tools

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestAskUserToolFailsClearlyWithoutCallback(t *testing.T) {
	res := runTool(t, newAskUserTool(&Guard{}), map[string]any{
		"question": "选哪个方案？",
		"options": []any{
			map[string]any{"label": "A"},
			map[string]any{"label": "B"},
		},
	})
	if !res.isError || !strings.Contains(res.content, "ask_user 不可用") {
		t.Fatalf("expected explicit non-interactive failure, got %+v", res)
	}
}

func TestAskUserToolPassesStructuredRequest(t *testing.T) {
	var got AskUserRequest
	guard := &Guard{AskUser: func(_ context.Context, req AskUserRequest) (AskUserResponse, error) {
		got = req
		return AskUserResponse{Answer: "方案 B", SelectedIndex: 1}, nil
	}}
	res := runTool(t, newAskUserTool(guard), map[string]any{
		"question": "走哪条路线？",
		"options": []any{
			map[string]any{"label": "方案 A", "description": "快但粗糙"},
			map[string]any{"label": "方案 B", "description": "稳但慢"},
		},
		"allow_free_text": false,
	})
	if res.isError {
		t.Fatalf("unexpected error: %s", res.content)
	}
	if got.Question != "走哪条路线？" || got.AllowFreeText || len(got.Options) != 2 {
		t.Fatalf("request = %+v", got)
	}
	if got.Options[1].Label != "方案 B" || got.Options[1].Description != "稳但慢" {
		t.Fatalf("options = %+v", got.Options)
	}
	if !strings.Contains(res.content, "方案 B") || !strings.Contains(res.content, "选择了") {
		t.Fatalf("result = %q", res.content)
	}
}

func TestAskUserToolFreeText(t *testing.T) {
	guard := &Guard{AskUser: func(_ context.Context, _ AskUserRequest) (AskUserResponse, error) {
		return AskUserResponse{Answer: "先补测试再改实现", SelectedIndex: -1, FreeText: true}, nil
	}}
	res := runTool(t, newAskUserTool(guard), map[string]any{"question": "有什么补充要求？"})
	if res.isError || !strings.Contains(res.content, "先补测试再改实现") {
		t.Fatalf("result = %+v", res)
	}
}

func TestAskUserToolRejectsUnanswerableRequest(t *testing.T) {
	called := false
	guard := &Guard{AskUser: func(_ context.Context, _ AskUserRequest) (AskUserResponse, error) {
		called = true
		return AskUserResponse{}, nil
	}}
	res := runTool(t, newAskUserTool(guard), map[string]any{
		"question":        "无选项且禁止自由文本？",
		"allow_free_text": false,
	})
	if !res.isError || called {
		t.Fatalf("expected validation error before callback, got %+v called=%v", res, called)
	}
	res = runTool(t, newAskUserTool(&Guard{}), map[string]any{"question": ""})
	if !res.isError {
		t.Fatalf("empty question should fail: %+v", res)
	}
}

func TestAskUserToolRejectsTooManyOptions(t *testing.T) {
	opts := make([]any, 0, maxAskUserOptions+1)
	for i := 0; i <= maxAskUserOptions; i++ {
		opts = append(opts, map[string]any{"label": string(rune('A' + i))})
	}
	res := runTool(t, newAskUserTool(&Guard{}), map[string]any{"question": "太多了？", "options": opts})
	if !res.isError || !strings.Contains(res.content, "最多") {
		t.Fatalf("expected option count error, got %+v", res)
	}
}

func TestPromptAskUserNumberedSelection(t *testing.T) {
	var out bytes.Buffer
	ask := PromptAskUser(strings.NewReader("2\n"), &out)
	resp, err := ask(context.Background(), AskUserRequest{
		Question:      "选择部署方式",
		Options:       []AskUserOption{{Label: "蓝绿", Description: "零停机"}, {Label: "滚动", Description: "资源省"}},
		AllowFreeText: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.SelectedIndex != 1 || resp.Answer != "滚动" || resp.FreeText {
		t.Fatalf("response = %+v", resp)
	}
	if !strings.Contains(out.String(), "1) 蓝绿") || !strings.Contains(out.String(), "2) 滚动") {
		t.Fatalf("prompt output = %q", out.String())
	}
}

func TestPromptAskUserFreeText(t *testing.T) {
	var out bytes.Buffer
	ask := PromptAskUser(strings.NewReader("保留现有 API 兼容\n"), &out)
	resp, err := ask(context.Background(), AskUserRequest{Question: "约束？", AllowFreeText: true})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.FreeText || resp.Answer != "保留现有 API 兼容" || resp.SelectedIndex != -1 {
		t.Fatalf("response = %+v", resp)
	}
}

func TestPromptAskUserRetriesInvalidInput(t *testing.T) {
	var out bytes.Buffer
	ask := PromptAskUser(strings.NewReader("9\n不是编号\n1\n"), &out)
	resp, err := ask(context.Background(), AskUserRequest{
		Question:      "选一个",
		Options:       []AskUserOption{{Label: "A"}, {Label: "B"}},
		AllowFreeText: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.SelectedIndex != 0 || resp.Answer != "A" {
		t.Fatalf("response = %+v", resp)
	}
	if !strings.Contains(out.String(), "无效选项") || !strings.Contains(out.String(), "请从 1-2") {
		t.Fatalf("expected retry hints, output = %q", out.String())
	}
}

func TestPromptAskUserEOF(t *testing.T) {
	ask := PromptAskUser(strings.NewReader(""), &bytes.Buffer{})
	_, err := ask(context.Background(), AskUserRequest{Question: "q", Options: []AskUserOption{{Label: "A"}}})
	if err == nil || !strings.Contains(err.Error(), "输入已结束") {
		t.Fatalf("err = %v", err)
	}
}

func TestAskUserSessionStateMachine(t *testing.T) {
	req := AskUserRequest{
		Question:      "走哪条路线？",
		Options:       []AskUserOption{{Label: "A"}, {Label: "B"}},
		AllowFreeText: true,
	}
	s := NewAskUserSession(req)
	if s.Index() != 0 {
		t.Fatalf("initial index = %d", s.Index())
	}
	s.Next()
	if s.Index() != 1 {
		t.Fatalf("next index = %d", s.Index())
	}
	s.Next()
	if s.Index() != 0 {
		t.Fatalf("next should wrap, index = %d", s.Index())
	}
	s.Prev()
	if s.Index() != 1 {
		t.Fatalf("prev should wrap, index = %d", s.Index())
	}
	for _, r := range "自定义路线" {
		if !s.TypeRune(r) {
			t.Fatal("free text should be accepted")
		}
	}
	if s.Text() != "自定义路线" {
		t.Fatalf("text = %q", s.Text())
	}
	resp, err := s.Confirm()
	if err != nil || !resp.FreeText || resp.SelectedIndex != -1 || resp.Answer != "自定义路线" {
		t.Fatalf("free-text confirm = %+v err=%v", resp, err)
	}

	// Clear the text and confirm the highlighted option.
	for i := 0; i < 5; i++ {
		s.Backspace()
	}
	resp, err = s.Confirm()
	if err != nil || resp.FreeText || resp.SelectedIndex != 1 || resp.Answer != "B" {
		t.Fatalf("option confirm = %+v err=%v", resp, err)
	}
	if err := s.Cancel(); err == nil || !strings.Contains(err.Error(), "取消") {
		t.Fatalf("cancel err = %v", err)
	}
}

func TestAskUserSessionRejectsFreeText(t *testing.T) {
	s := NewAskUserSession(AskUserRequest{Question: "q", Options: []AskUserOption{{Label: "A"}}})
	if s.TypeRune('x') {
		t.Fatal("free text must be rejected when allow_free_text=false")
	}
	if _, err := s.Confirm(); err != nil {
		t.Fatalf("option confirm: %v", err)
	}
	empty := NewAskUserSession(AskUserRequest{Question: "q", AllowFreeText: true})
	if _, err := empty.Confirm(); err == nil || !strings.Contains(err.Error(), "输入") {
		t.Fatalf("empty confirm err = %v", err)
	}
}

func TestPromptAskUserHonorsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ask := PromptAskUser(strings.NewReader("1\n"), &bytes.Buffer{})
	if _, err := ask(ctx, AskUserRequest{Question: "q", Options: []AskUserOption{{Label: "A"}}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

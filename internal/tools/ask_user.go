package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// maxAskUserOptions keeps the interactive prompt readable in a terminal and
// bounded when a model tries to enumerate a huge decision tree.
const maxAskUserOptions = 8

// ErrAskUserUnavailable is returned when the running surface has no way to ask
// a human. Callers must surface it instead of silently picking a default.
var ErrAskUserUnavailable = errors.New("ask_user 不可用：当前运行环境没有交互式用户回调（非交互模式，或该前端未声明支持）；请说明你的假设并继续，或让用户以交互模式重试")

// AskUserOption is one selectable answer. Description is optional context shown
// next to the label.
type AskUserOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// AskUserRequest is the structured question handed to a frontend (TUI, CLI,
// RPC). Frontends must suspend the turn until a response arrives.
type AskUserRequest struct {
	Question      string          `json:"question"`
	Options       []AskUserOption `json:"options,omitempty"`
	AllowFreeText bool            `json:"allowFreeText"`
}

// AskUserResponse is the structured answer. SelectedIndex is the chosen option
// (0-based) or -1 for a free-text / cancelled answer.
type AskUserResponse struct {
	Answer        string `json:"answer"`
	SelectedIndex int    `json:"selectedIndex"`
	FreeText      bool   `json:"freeText"`
}

// AskUserFunc is injected through Guard by interactive frontends.
type AskUserFunc func(ctx context.Context, req AskUserRequest) (AskUserResponse, error)

// AskUserQuestion asks the user through the injected callback. A nil callback is
// a hard error so non-interactive runs fail clearly instead of guessing.
func (g *Guard) AskUserQuestion(ctx context.Context, req AskUserRequest) (AskUserResponse, error) {
	if g == nil || g.AskUser == nil {
		return AskUserResponse{}, ErrAskUserUnavailable
	}
	req.Question = strings.TrimSpace(req.Question)
	if req.Question == "" {
		return AskUserResponse{}, errors.New("ask_user 缺少 question")
	}
	return g.AskUser(ctx, req)
}

// newAskUserTool exposes structured alignment questions to the agent. The turn
// is suspended by the frontend callback and resumes with the user's answer as
// the tool result.
func newAskUserTool(guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "ask_user",
		desc:     "Ask the user a structured clarifying question with optional choices (label + description) and optional free text; blocks until answered or returns an error in non-interactive environments.",
		readOnly: true,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"question":{"type":"string","description":"要问用户的问题，说明为什么需要这个答案"},
				"options":{
					"type":"array",
					"description":"可选答案列表（最多 8 个）",
					"items":{
						"type":"object",
						"properties":{
							"label":{"type":"string","description":"选项标题"},
							"description":{"type":"string","description":"选项说明或影响"}
						},
						"required":["label"]
					}
				},
				"allow_free_text":{"type":"boolean","description":"是否允许用户直接输入自由文本（默认 true）"}
			},
			"required":["question"]
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			question, _ := strArg(args, "question")
			if strings.TrimSpace(question) == "" {
				return synth.NewToolErrorResult("ask_user 需要 question 参数"), nil
			}
			options, err := parseAskUserOptions(args["options"])
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			allowFreeText := true
			if _, present := args["allow_free_text"]; present {
				allowFreeText = boolArg(args, "allow_free_text")
			}
			if len(options) == 0 && !allowFreeText {
				return synth.NewToolErrorResult("ask_user 需要至少一个 option，或允许自由文本"), nil
			}
			resp, err := guard.AskUserQuestion(ctx, AskUserRequest{
				Question:      strings.TrimSpace(question),
				Options:       options,
				AllowFreeText: allowFreeText,
			})
			if err != nil {
				return synth.NewToolErrorResult("ask_user 失败：" + err.Error()), nil
			}
			answer := strings.TrimSpace(resp.Answer)
			if answer == "" {
				answer = "(用户未填写具体内容)"
			}
			resp.Answer = answer
			return synth.NewToolResult(FormatAskUserResult(AskUserRequest{Options: options}, resp)), nil
		},
	}
}

func parseAskUserOptions(raw any) ([]AskUserOption, error) {
	if raw == nil {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, errors.New("ask_user 的 options 必须是数组")
	}
	if len(list) > maxAskUserOptions {
		return nil, fmt.Errorf("ask_user 的 options 最多 %d 个，当前 %d 个", maxAskUserOptions, len(list))
	}
	out := make([]AskUserOption, 0, len(list))
	for i, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("ask_user 的 options[%d] 必须是对象", i)
		}
		label, _ := m["label"].(string)
		if strings.TrimSpace(label) == "" {
			return nil, fmt.Errorf("ask_user 的 options[%d].label 不能为空", i)
		}
		desc, _ := m["description"].(string)
		out = append(out, AskUserOption{Label: strings.TrimSpace(label), Description: strings.TrimSpace(desc)})
	}
	return out, nil
}

// PromptAskUser returns an AskUserFunc for line-oriented terminals: numbered
// option selection plus optional free text. It never auto-selects; invalid
// input is retried a bounded number of times before failing.
func PromptAskUser(in io.Reader, out io.Writer) AskUserFunc {
	br := bufio.NewReader(in)
	return func(ctx context.Context, req AskUserRequest) (AskUserResponse, error) {
		select {
		case <-ctx.Done():
			return AskUserResponse{SelectedIndex: -1}, ctx.Err()
		default:
		}
		fmt.Fprintln(out)
		fmt.Fprintf(out, "问题：%s\n", req.Question)
		for i, opt := range req.Options {
			line := fmt.Sprintf("  %d) %s", i+1, opt.Label)
			if opt.Description != "" {
				line += " — " + opt.Description
			}
			fmt.Fprintln(out, line)
		}
		for attempt := 0; attempt < 3; attempt++ {
			switch {
			case len(req.Options) > 0 && req.AllowFreeText:
				fmt.Fprintf(out, "请选择 1-%d，或直接输入文字作为自由回答：", len(req.Options))
			case len(req.Options) > 0:
				fmt.Fprintf(out, "请选择 1-%d：", len(req.Options))
			default:
				fmt.Fprint(out, "请直接输入回答：")
			}
			line, err := br.ReadString('\n')
			text := strings.TrimSpace(line)
			if err != nil && text == "" {
				if err == io.EOF {
					return AskUserResponse{SelectedIndex: -1}, errors.New("输入已结束，未收到用户回答")
				}
				return AskUserResponse{SelectedIndex: -1}, err
			}
			if text == "" {
				fmt.Fprintln(out, "回答不能为空。")
				continue
			}
			if n, convErr := strconv.Atoi(text); convErr == nil {
				if n >= 1 && n <= len(req.Options) {
					opt := req.Options[n-1]
					return AskUserResponse{Answer: opt.Label, SelectedIndex: n - 1}, nil
				}
				fmt.Fprintf(out, "无效选项：%s（有效范围 1-%d）。\n", text, len(req.Options))
				continue
			}
			if req.AllowFreeText {
				return AskUserResponse{Answer: text, SelectedIndex: -1, FreeText: true}, nil
			}
			fmt.Fprintf(out, "请从 1-%d 中选择一个编号。\n", len(req.Options))
		}
		return AskUserResponse{SelectedIndex: -1}, errors.New("未收到有效回答（已重试 3 次）")
	}
}

// AskUserSession is the UI-agnostic state machine behind a suspended ask_user
// prompt: it tracks the highlighted option and optional free text. TUI, CLI and
// RPC frontends can drive it with the same semantics.
type AskUserSession struct {
	req  AskUserRequest
	idx  int
	text []rune
}

// NewAskUserSession starts a session at the first option.
func NewAskUserSession(req AskUserRequest) *AskUserSession {
	return &AskUserSession{req: req}
}

// Request returns the original structured request.
func (s *AskUserSession) Request() AskUserRequest { return s.req }

// Index returns the currently highlighted option (0 when there are none).
func (s *AskUserSession) Index() int { return s.idx }

// Text returns the free-text buffer.
func (s *AskUserSession) Text() string { return string(s.text) }

// Next moves the highlight down, wrapping around.
func (s *AskUserSession) Next() {
	if n := len(s.req.Options); n > 0 {
		s.idx = (s.idx + 1) % n
	}
}

// Prev moves the highlight up, wrapping around.
func (s *AskUserSession) Prev() {
	if n := len(s.req.Options); n > 0 {
		s.idx = (s.idx - 1 + n) % n
	}
}

// TypeRune appends free text when the request allows it.
func (s *AskUserSession) TypeRune(r rune) bool {
	if !s.req.AllowFreeText {
		return false
	}
	s.text = append(s.text, r)
	return true
}

// Backspace removes the last free-text rune.
func (s *AskUserSession) Backspace() bool {
	if len(s.text) == 0 {
		return false
	}
	s.text = s.text[:len(s.text)-1]
	return true
}

// Confirm turns the session state into a response. Free text wins over the
// highlighted option; an empty session returns a clear error.
func (s *AskUserSession) Confirm() (AskUserResponse, error) {
	if text := strings.TrimSpace(string(s.text)); text != "" {
		if !s.req.AllowFreeText {
			return AskUserResponse{SelectedIndex: -1}, errors.New("当前问题不允许自由文本回答")
		}
		return AskUserResponse{Answer: text, SelectedIndex: -1, FreeText: true}, nil
	}
	if len(s.req.Options) == 0 {
		return AskUserResponse{SelectedIndex: -1}, errors.New("请先输入回答")
	}
	opt := s.req.Options[s.idx]
	return AskUserResponse{Answer: opt.Label, SelectedIndex: s.idx}, nil
}

// Cancel produces the error reported to the suspended tool call.
func (s *AskUserSession) Cancel() error {
	return errors.New("用户取消了提问")
}

// FormatAskUserResult renders a response consistently for frontends/tests.
func FormatAskUserResult(req AskUserRequest, resp AskUserResponse) string {
	answer := strings.TrimSpace(resp.Answer)
	if answer == "" {
		answer = "(空回答)"
	}
	if !resp.FreeText && resp.SelectedIndex >= 0 && resp.SelectedIndex < len(req.Options) {
		return fmt.Sprintf("用户选择了「%s」：%s", req.Options[resp.SelectedIndex].Label, answer)
	}
	return "用户回答：" + answer
}

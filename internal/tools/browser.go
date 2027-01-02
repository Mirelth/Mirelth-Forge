package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/browser"
	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/media"
	"github.com/Mirelth/Mirelth-Forge/internal/ptc"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// browserDriver is the browser capability the tool layer needs. *browser.Session
// implements it; tests inject a fake to exercise argument handling, output
// framing and error mapping without a browser or network.
type browserDriver interface {
	Open(ctx context.Context, rawURL string, maxChars int) (string, error)
	ExtractText(ctx context.Context, selector string, all bool) (string, error)
	ExtractTarget(ctx context.Context, t browser.Target) (string, error)
	ClickTarget(ctx context.Context, t browser.Target) error
	FillTarget(ctx context.Context, t browser.Target, text string, submit bool) (bool, error)
	Observe(ctx context.Context) ([]browser.Element, error)
	RunProgram(ctx context.Context, source string, opts browser.ProgramOptions) (*ptc.Result, error)
	Screenshot(ctx context.Context) ([]byte, error)
}

// targetParams is the shared addressing schema for click/fill/extract.
const targetParams = `"ref":{"type":"string","description":"observe 返回的元素 ref，如 @e1"},
"selector":{"type":"string","description":"CSS 选择器"},
"role":{"type":"string","description":"无障碍角色，如 button/link/textbox"},
"name":{"type":"string","description":"无障碍名称（包含匹配）"},
"text":{"type":"string","description":"元素可见文本（包含匹配）"}`

// newBrowserTools returns the browser_* tool set backed by one headless Chrome
// session. Network requests are filtered inside the browser package.
func newBrowserTools(cfg *config.Config, guard *Guard) []*simpleTool {
	if guard == nil || guard.Browser == nil {
		return nil
	}
	// The config is authoritative: opt-in loopback navigation only when the
	// user explicitly enabled --browser-allow-loopback / config.
	guard.Browser.SetAllowLoopback(cfg != nil && cfg.BrowserAllowLoopback)
	return newBrowserToolsWithDriverGuard(cfg, guard.Browser, guard)
}

func newBrowserToolsWithDriver(cfg *config.Config, drv browserDriver) []*simpleTool {
	return newBrowserToolsWithDriverGuard(cfg, drv, nil)
}

func newBrowserToolsWithDriverGuard(cfg *config.Config, drv browserDriver, guard *Guard) []*simpleTool {
	open := &simpleTool{
		name:     "browser_open",
		desc:     "Open a public http/https URL in the headless browser and return its title and visible text (private networks and cloud metadata are blocked; loopback requires --browser-allow-loopback).",
		readOnly: true,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"url":{"type":"string","description":"要打开的页面 URL"},
				"max_chars":{"type":"integer","description":"最多返回字符数（默认 12000）"}
			},
			"required":["url"]
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			rawURL, _ := strArg(args, "url")
			if strings.TrimSpace(rawURL) == "" {
				return synth.NewToolErrorResult("缺少 url 参数"), nil
			}
			allowLoopback := cfg != nil && cfg.BrowserAllowLoopback
			if err := browser.CheckOpenURL(rawURL, allowLoopback); err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			text, err := drv.Open(ctx, rawURL, intArg(args, "max_chars", 12000))
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult(security.WrapUntrustedData("browser_open:"+rawURL, text)), nil
		},
	}
	observe := &simpleTool{
		name:     "browser_observe",
		desc:     "List interactive elements on the current page with stable refs (@e1…) for click/type/extract (refs reset on navigation; password values are [REDACTED]).",
		readOnly: true,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{"max":{"type":"integer","description":"最多返回元素数（默认 80）"}}
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			elements, err := drv.Observe(ctx)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			max := intArg(args, "max", 80)
			if max <= 0 || max > len(elements) {
				max = len(elements)
			}
			text := formatElements(elements[:max])
			if len(elements) > max {
				text += fmt.Sprintf("\n…（共 %d 个可交互元素，已截断）", len(elements))
			}
			if text == "" {
				text = "（当前页面没有可交互元素）"
			}
			return synth.NewToolResult(security.WrapUntrustedData("browser_observe", text)), nil
		},
	}
	extract := &simpleTool{
		name:     "browser_extract",
		desc:     "Extract text or input value by ref, CSS selector, role+name, or text (password fields return [REDACTED]; all=true returns all matching texts).",
		readOnly: true,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{` + targetParams + `,
				"all":{"type":"boolean","description":"是否返回所有匹配 CSS 选择器的元素文本（默认 false）"}
			}
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			if boolArg(args, "all") {
				selector, _ := strArg(args, "selector")
				if strings.TrimSpace(selector) == "" {
					return synth.NewToolErrorResult("all=true 需要 selector 参数"), nil
				}
				text, err := drv.ExtractText(ctx, selector, true)
				if err != nil {
					return synth.NewToolErrorResult(err.Error()), nil
				}
				return synth.NewToolResult(security.WrapUntrustedData("browser_extract", text)), nil
			}
			target := targetFromArgs(args)
			if target.Empty() {
				return synth.NewToolErrorResult("缺少定位参数：ref、selector、role/name 或 text 之一"), nil
			}
			text, err := drv.ExtractTarget(ctx, target)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult(security.WrapUntrustedData("browser_extract:"+describeTarget(target), text)), nil
		},
	}
	click := &simpleTool{
		name:     "browser_click",
		desc:     "Click an element located by ref (@e1), CSS selector, role+name, or visible text (prefer refs from browser_observe).",
		readOnly: false,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{` + targetParams + `}
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			target := targetFromArgs(args)
			if target.Empty() {
				return synth.NewToolErrorResult("缺少定位参数：ref、selector、role/name 或 text 之一"), nil
			}
			if err := drv.ClickTarget(ctx, target); err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult("✓ 已点击 " + describeTarget(target)), nil
		},
	}
	typeTool := &simpleTool{
		name:     "browser_type",
		desc:     "Type text into an input or editable element located by ref, CSS selector, role+name, or text, optionally submitting its form (password values are not echoed).",
		readOnly: false,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{` + targetParams + `,
				"text":{"type":"string","description":"要输入的文本"},
				"submit":{"type":"boolean","description":"输入后是否提交表单（默认 false）"}
			},
			"required":["text"]
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			target := targetFromArgs(args)
			if target.Empty() {
				return synth.NewToolErrorResult("缺少定位参数：ref、selector、role/name 或 text 之一"), nil
			}
			text, _ := strArg(args, "text")
			sensitive, err := drv.FillTarget(ctx, target, text, boolArg(args, "submit"))
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			if sensitive {
				return synth.NewToolResult("✓ 已在密码字段输入（内容不回显，已脱敏）"), nil
			}
			return synth.NewToolResult(fmt.Sprintf("✓ 已在 %s 输入 %d 个字符", describeTarget(target), len([]rune(text)))), nil
		},
	}
	shot := &simpleTool{
		name:     "browser_screenshot",
		desc:     "Capture the current browser viewport to the Forge data dir; attaches directly for vision models or falls back to AnalyzeImage.",
		readOnly: true,
		params: json.RawMessage(`{"type":"object","properties":{
			"analyze":{"type":"boolean","description":"是否强制调用多模态视觉模型描述截图；默认在视觉主模型可用时直接附带图像，非视觉模型自动分析"},
			"question":{"type":"string","description":"analyze 时希望视觉模型回答的问题"}
		}}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			data, err := drv.Screenshot(ctx)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			path, sum, err := media.StoreImage(cfg.DataDir, data)
			if err != nil {
				return synth.NewToolErrorResult("保存截图失败：" + err.Error()), nil
			}
			summary := fmt.Sprintf("%s (%d bytes, sha256=%s)", path, len(data), sum)
			if w, h := imageDisplaySize(data); w > 0 && h > 0 {
				summary += fmt.Sprintf(" | %dx%d px", w, h)
			}
			visionMain := toolVisionMain(guard)
			explicitAnalyze, hasAnalyzeArg := args["analyze"].(bool)
			attach := visionMain
			analyze := false
			if hasAnalyzeArg {
				analyze = explicitAnalyze
				if explicitAnalyze {
					attach = false
				}
			} else {
				analyze = !visionMain && guard != nil && guard.AnalyzeImage != nil
			}
			if attach {
				ref, marker, aerr := buildToolImageAttachment(guard, "browser_screenshot", path, data)
				if aerr == nil {
					summary += fmt.Sprintf("\n[图像已附带] %dx%d px，由视觉主模型直接读取。\n%s", ref.Width, ref.Height, marker)
				} else {
					summary += "\n[图像附件生成失败] " + aerr.Error()
					if guard != nil && guard.AnalyzeImage != nil && !hasAnalyzeArg {
						analyze = true
					}
				}
			}
			if analyze {
				if guard == nil || guard.AnalyzeImage == nil {
					summary += "\n\n[视觉分析不可用] 当前服务商未启用多模态视觉模型；可改为让用户查看截图路径。"
				} else {
					question, _ := strArg(args, "question")
					analysis, aerr := guard.AnalyzeImage(ctx, path, question)
					if aerr != nil {
						summary += "\n\n[视觉分析失败] " + aerr.Error()
					} else {
						summary += "\n\n[视觉分析]\n" + security.WrapUntrustedData("browser_screenshot", analysis)
					}
				}
			}
			return synth.NewToolResult(summary), nil
		},
	}
	program := &simpleTool{
		name: "browser_program",
		desc: "Run a multi-step browser script in a sandboxed goja JS runtime (no fs/net/process): page.goto/waitFor/click/fill/press/observe/extract/screenshot. " +
			"Locators accept {ref}, {selector}, {role,name}, or {text}; bounded by max_ops (default 200) and timeout (default 120s, max 300s). Passwords return [REDACTED].",
		readOnly: false,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"code":{"type":"string","description":"要执行的 JS 程序，可使用 page.* API"},
				"timeout":{"type":"integer","description":"墙钟超时秒数（默认 120，上限 300）"},
				"max_ops":{"type":"integer","description":"浏览器操作次数上限（默认 200）"}
			},
			"required":["code"]
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			code, _ := strArg(args, "code")
			if strings.TrimSpace(code) == "" {
				return synth.NewToolErrorResult("缺少 code 参数"), nil
			}
			timeout := intArg(args, "timeout", 120)
			if timeout < 1 {
				timeout = 1
			} else if timeout > 300 {
				timeout = 300
			}
			maxOps := intArg(args, "max_ops", browser.DefaultProgramOps)
			if maxOps < 1 {
				maxOps = browser.DefaultProgramOps
			} else if maxOps > browser.MaxProgramOps {
				maxOps = browser.MaxProgramOps
			}
			opts := browser.ProgramOptions{
				Timeout: time.Duration(timeout) * time.Second,
				MaxOps:  maxOps,
				SaveScreenshot: func(png []byte) (string, string, error) {
					return media.StoreImage(cfg.DataDir, png)
				},
			}
			res, err := drv.RunProgram(ctx, code, opts)
			if err != nil {
				return synth.NewToolErrorResult(browserProgramError(err, opts)), nil
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "[browser_program] 操作 %d 次，耗时 %s", res.Operations, res.Duration.Round(time.Millisecond))
			if res.Output != "" {
				sb.WriteString("\n" + res.Output)
			}
			return synth.NewToolResult(security.WrapUntrustedData("browser_program", sb.String())), nil
		},
	}
	return []*simpleTool{open, observe, extract, click, typeTool, shot, program}
}

func targetFromArgs(args map[string]any) browser.Target {
	ref, _ := strArg(args, "ref")
	selector, _ := strArg(args, "selector")
	role, _ := strArg(args, "role")
	name, _ := strArg(args, "name")
	text, _ := strArg(args, "text")
	return browser.Target{
		Ref:      strings.TrimSpace(ref),
		Selector: strings.TrimSpace(selector),
		Role:     strings.TrimSpace(role),
		Name:     strings.TrimSpace(name),
		Text:     strings.TrimSpace(text),
	}
}

func describeTarget(t browser.Target) string {
	switch {
	case t.Ref != "":
		return t.Ref
	case t.Selector != "":
		return t.Selector
	case t.Role != "" || t.Name != "":
		return fmt.Sprintf("role=%q name=%q", t.Role, t.Name)
	default:
		return fmt.Sprintf("text=%q", t.Text)
	}
}

func formatElements(elements []browser.Element) string {
	var sb strings.Builder
	for _, e := range elements {
		fmt.Fprintf(&sb, "%s [%s]", e.Ref, e.Role)
		if e.Name != "" {
			fmt.Fprintf(&sb, " name=%q", e.Name)
		}
		if e.Tag != "" {
			fmt.Fprintf(&sb, " tag=%s", e.Tag)
		}
		if e.Type != "" {
			fmt.Fprintf(&sb, " type=%s", e.Type)
		}
		if e.Href != "" {
			fmt.Fprintf(&sb, " href=%q", e.Href)
		}
		if e.Disabled {
			sb.WriteString(" disabled")
		}
		if e.Checked != nil && *e.Checked {
			sb.WriteString(" checked")
		}
		if e.Sensitive {
			sb.WriteString(" value=[REDACTED]")
		}
		sb.WriteByte('\n')
	}
	return strings.TrimRight(sb.String(), "\n")
}

// browserProgramError renders a program failure. Limits get an explicit marker
// so the model never assumes a partially-run program finished.
func browserProgramError(err error, opts browser.ProgramOptions) string {
	if le, ok := ptc.IsLimit(err); ok {
		label := "[已终止]"
		switch le.Kind {
		case ptc.LimitTimeout:
			label = fmt.Sprintf("[超时 %s，已终止]", opts.Timeout)
		case ptc.LimitCanceled:
			label = "[已取消，已终止]"
		case ptc.LimitCPU:
			label = "[CPU 时间片配额耗尽，已终止 VM]"
		case ptc.LimitMemory:
			label = "[内存超限，已终止 VM]"
		case ptc.LimitOperations:
			label = fmt.Sprintf("[浏览器操作超过配额 %d 次，已终止]", opts.MaxOps)
		case ptc.LimitSource:
			label = "[程序过大，未执行]"
		}
		return fmt.Sprintf("[browser_program] %s %s\n请勿假定程序已完整执行。", label, le.Detail)
	}
	msg := "[browser_program] [程序出错] " + err.Error()
	if trunc, cut := textutil.TruncateBytes(msg, 16000); cut {
		return trunc + "\n…(错误信息已截断)"
	}
	return msg
}

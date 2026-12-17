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
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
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
		desc:     "用无头浏览器打开公网 http/https 页面，返回标题与可见文本（内网/云元数据/回环地址默认拦截；回环 localhost/127.0.0.1/::1 仅在显式启用 --browser-allow-loopback 后允许本地 Web 自验，私有网段与 169.254.169.254 永不解禁）。",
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
		desc:     "列出当前页面的可交互元素（按钮/链接/输入框/select 等）及其稳定 ref（@e1…），后续 click/type/extract 可直接用 ref 定位。ref 在同一文档内保持稳定，导航后失效并重新分配。密码输入框的值始终显示为 [REDACTED]。",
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
		desc:     "按 ref（如 @e1）、CSS 选择器、role+name 或可见文本提取元素内容；输入框返回 value，密码字段返回 [REDACTED]。all=true 时按选择器返回所有匹配元素的文本数组。",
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
		desc:     "点击由 ref（如 @e1）、CSS 选择器、role+name 或可见文本定位的元素。先用 browser_observe 获取 ref 更稳定。",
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
		desc:     "在由 ref、CSS 选择器、role+name 或文本定位的输入框/可编辑元素中输入文本，可选提交其表单。密码字段的值不会回显。",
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
		desc:     "截取当前浏览器视口，按内容寻址保存到 Forge 数据目录并返回文件路径。视觉主模型可用时直接把截图作为图像负载发送，非视觉模型默认降级调用 AnalyzeImage 分析画面。",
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
		desc: "在一次调用中运行多步浏览器程序（goja JS 沙箱，无文件/网络/进程权限）：page.goto(url) → page.waitFor(...) 等待异步渲染 → page.click/fill/press → page.observe/extract/screenshot 提取结构化数据。" +
			"定位可用 {ref:\"@e1\"}（先 observe）、{selector}、{role,name} 或 {text}；page.waitFor 支持毫秒数、CSS 选择器、\"text=...\"、{selector|text,timeout} 或返回真值的函数。" +
			"每次 page 操作计数，超过 max_ops（默认 200）会终止程序；总墙钟默认 120s（上限 300s）。密码字段的值始终返回 [REDACTED]，输入内容不回显。" +
			"用 page.screenshot() 存图；返回值是最终表达式的 JSON（console.log 输出一并返回）。",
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

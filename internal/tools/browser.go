package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/media"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// newBrowserTools returns the browser_* tool set backed by one headless Chrome
// session. Network requests are filtered inside the browser package.
func newBrowserTools(cfg *config.Config, guard *Guard) []*simpleTool {
	sess := guard.Browser
	open := &simpleTool{
		name:     "browser_open",
		desc:     "用无头浏览器打开公网 http/https 页面，返回标题与可见文本（内网/回环地址一律拦截）。",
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
			text, err := sess.Open(ctx, rawURL, intArg(args, "max_chars", 12000))
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult(security.WrapUntrustedData("browser_open:"+rawURL, text)), nil
		},
	}
	extract := &simpleTool{
		name:     "browser_extract",
		desc:     "在当前浏览器页面中按 CSS 选择器提取文本；all=true 时返回所有匹配元素的文本数组。",
		readOnly: true,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"selector":{"type":"string","description":"CSS 选择器"},
				"all":{"type":"boolean","description":"是否返回所有匹配元素（默认 false）"}
			},
			"required":["selector"]
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			selector, _ := strArg(args, "selector")
			if strings.TrimSpace(selector) == "" {
				return synth.NewToolErrorResult("缺少 selector 参数"), nil
			}
			all := boolArg(args, "all")
			text, err := sess.ExtractText(ctx, selector, all)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			if text == "NOT_FOUND" {
				return synth.NewToolErrorResult("未找到匹配元素：" + selector), nil
			}
			return synth.NewToolResult(security.WrapUntrustedData("browser_extract", text)), nil
		},
	}
	click := &simpleTool{
		name:     "browser_click",
		desc:     "在当前浏览器页面点击第一个匹配 CSS 选择器的元素。",
		readOnly: false,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{"selector":{"type":"string","description":"CSS 选择器"}},
			"required":["selector"]
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			selector, _ := strArg(args, "selector")
			if strings.TrimSpace(selector) == "" {
				return synth.NewToolErrorResult("缺少 selector 参数"), nil
			}
			if err := sess.Click(ctx, selector); err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult("✓ 已点击 " + selector), nil
		},
	}
	typeTool := &simpleTool{
		name:     "browser_type",
		desc:     "在当前浏览器页面聚焦输入框并输入文本，可选提交其表单。",
		readOnly: false,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"selector":{"type":"string","description":"输入框 CSS 选择器"},
				"text":{"type":"string","description":"要输入的文本"},
				"submit":{"type":"boolean","description":"输入后是否提交表单（默认 false）"}
			},
			"required":["selector","text"]
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			selector, _ := strArg(args, "selector")
			text, _ := strArg(args, "text")
			if strings.TrimSpace(selector) == "" {
				return synth.NewToolErrorResult("缺少 selector 参数"), nil
			}
			if err := sess.Type(ctx, selector, text, boolArg(args, "submit")); err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult(fmt.Sprintf("✓ 已在 %s 输入 %d 个字符", selector, len([]rune(text)))), nil
		},
	}
	shot := &simpleTool{
		name:     "browser_screenshot",
		desc:     "截取当前浏览器视口，按内容寻址保存到 Forge 数据目录并返回文件路径。",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{}}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			data, err := sess.Screenshot(ctx)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			path, sum, err := media.StoreImage(cfg.DataDir, data)
			if err != nil {
				return synth.NewToolErrorResult("保存截图失败：" + err.Error()), nil
			}
			return synth.NewToolResult(fmt.Sprintf("%s (%d bytes, sha256=%s)", path, len(data), sum)), nil
		},
	}
	return []*simpleTool{open, extract, click, typeTool, shot}
}

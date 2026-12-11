package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/media"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// mediaClientFromEnv builds an OpenAI-compatible media client from explicit
// media env vars. It never falls back to the chat provider key so a coding
// session does not silently spend money on image/audio endpoints.
func mediaClientFromEnv() (*media.Client, error) {
	key := strings.TrimSpace(os.Getenv("FORGE_MEDIA_API_KEY"))
	if key == "" {
		return nil, fmt.Errorf("未配置 FORGE_MEDIA_API_KEY，媒体工具不可用")
	}
	return media.New(media.Config{
		BaseURL:    firstNonEmptyEnv("FORGE_MEDIA_BASE_URL", media.DefaultBaseURL),
		APIKey:     key,
		Model:      os.Getenv("FORGE_MEDIA_MODEL"),
		AudioModel: os.Getenv("FORGE_MEDIA_AUDIO_MODEL"),
	})
}

func firstNonEmptyEnv(name, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return fallback
}

func newGenerateImageTool(cfg *config.Config) *simpleTool {
	return &simpleTool{
		name:     "generate_image",
		desc:     "调用 OpenAI 兼容图片接口生成图片，并按 SHA-256 内容寻址保存到 Forge 数据目录。属于付费外部调用，需要用户批准。",
		readOnly: false,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"prompt":{"type":"string","description":"图片提示词"},
				"size":{"type":"string","description":"尺寸，如 1024x1024（默认）"},
				"count":{"type":"integer","description":"生成张数（1-4，默认 1）"}
			},
			"required":["prompt"]
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			prompt, _ := strArg(args, "prompt")
			if strings.TrimSpace(prompt) == "" {
				return synth.NewToolErrorResult("缺少 prompt 参数"), nil
			}
			size, _ := strArg(args, "size")
			count := intArg(args, "count", 1)
			client, err := mediaClientFromEnv()
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			results, err := client.GenerateImage(ctx, prompt, size, count)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			var sb strings.Builder
			for _, res := range results {
				data := res.Data
				if len(data) == 0 && res.URL != "" {
					data, err = client.DownloadImage(ctx, res.URL)
					if err != nil {
						return synth.NewToolErrorResult(err.Error()), nil
					}
				}
				path, sum, err := media.StoreImage(cfg.DataDir, data)
				if err != nil {
					return synth.NewToolErrorResult("保存图片失败：" + err.Error()), nil
				}
				fmt.Fprintf(&sb, "%s (%d bytes, sha256=%s)\n", path, len(data), sum)
			}
			if est := media.EstimateImageCostUSD(client.ImageModel(), size, len(results)); est > 0 {
				fmt.Fprintf(&sb, "估算费用：$%.3f（以服务商账单为准）\n", est)
			}
			return synth.NewToolResult(strings.TrimSpace(sb.String())), nil
		},
	}
}

func newEditImageTool(cfg *config.Config) *simpleTool {
	return &simpleTool{
		name:     "edit_image",
		desc:     "基于工作区内图片和提示词调用 OpenAI 兼容图片编辑接口，并按 SHA-256 内容寻址保存结果。属于付费外部调用，需要用户批准。",
		readOnly: false,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"path":{"type":"string","description":"工作区内源图片路径（PNG/JPEG/WebP）"},
				"prompt":{"type":"string","description":"编辑要求，例如“把背景换成海边”"},
				"mask":{"type":"string","description":"可选，工作区内 PNG 蒙版路径；透明区域会被编辑"},
				"size":{"type":"string","description":"输出尺寸，如 1024x1024（默认）"},
				"count":{"type":"integer","description":"生成张数（1-4，默认 1）"}
			},
			"required":["path","prompt"]
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			target, _ := strArg(args, "path")
			prompt, _ := strArg(args, "prompt")
			if strings.TrimSpace(target) == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			if strings.TrimSpace(prompt) == "" {
				return synth.NewToolErrorResult("缺少 prompt 参数"), nil
			}
			abs, err := security.ResolveWithin(cfg.Cwd, target)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			mask, _ := strArg(args, "mask")
			if strings.TrimSpace(mask) != "" {
				mask, err = security.ResolveWithin(cfg.Cwd, mask)
				if err != nil {
					return synth.NewToolErrorResult(err.Error()), nil
				}
			}
			size, _ := strArg(args, "size")
			count := intArg(args, "count", 1)
			client, err := mediaClientFromEnv()
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			results, err := client.EditImage(ctx, abs, mask, prompt, size, count)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			var sb strings.Builder
			for _, res := range results {
				data := res.Data
				if len(data) == 0 && res.URL != "" {
					data, err = client.DownloadImage(ctx, res.URL)
					if err != nil {
						return synth.NewToolErrorResult(err.Error()), nil
					}
				}
				path, sum, err := media.StoreImage(cfg.DataDir, data)
				if err != nil {
					return synth.NewToolErrorResult("保存图片失败：" + err.Error()), nil
				}
				fmt.Fprintf(&sb, "%s (%d bytes, sha256=%s)\n", path, len(data), sum)
			}
			if est := media.EstimateImageCostUSD(client.ImageModel(), size, len(results)); est > 0 {
				fmt.Fprintf(&sb, "估算费用：$%.3f（以服务商账单为准）\n", est)
			}
			return synth.NewToolResult(strings.TrimSpace(sb.String())), nil
		},
	}
}

func newTranscribeAudioTool(cfg *config.Config) *simpleTool {
	return &simpleTool{
		name:     "transcribe_audio",
		desc:     "调用 OpenAI 兼容语音转写接口将工作区内音频文件转为文字。属于付费外部调用，需要用户批准。",
		readOnly: false,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"path":{"type":"string","description":"工作区内音频文件路径"},
				"language":{"type":"string","description":"可选语言代码，如 zh、en"}
			},
			"required":["path"]
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			target, _ := strArg(args, "path")
			if strings.TrimSpace(target) == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			abs, err := security.ResolveWithin(cfg.Cwd, target)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			language, _ := strArg(args, "language")
			client, err := mediaClientFromEnv()
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			text, err := client.Transcribe(ctx, abs, language)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult(text), nil
		},
	}
}

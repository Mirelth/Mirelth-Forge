package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/media"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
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
		desc:     "Generate an image via an OpenAI-compatible API and save it content-addressed in the Forge data dir (paid external call; requires approval).",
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
		desc:     "Edit a workspace image via an OpenAI-compatible API and save the result content-addressed (paid external call; requires approval).",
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
		desc:     "Transcribe a workspace audio file to text via an OpenAI-compatible API (paid external call; requires approval).",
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

func newTextToSpeechTool(cfg *config.Config) *simpleTool {
	return &simpleTool{
		name:     "text_to_speech",
		desc:     "Synthesize speech via an OpenAI-compatible /audio/speech endpoint and save it content-addressed (paid external call; requires approval).",
		readOnly: false,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"text":{"type":"string","description":"要朗读的文本（≤8000 字符）"},
				"voice":{"type":"string","description":"音色，如 alloy / nova / shimmer（默认 alloy）"},
				"format":{"type":"string","enum":["mp3","wav","opus","aac","flac","pcm"],"description":"输出格式，默认 mp3"}
			},
			"required":["text"]
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			text, _ := strArg(args, "text")
			if strings.TrimSpace(text) == "" {
				return synth.NewToolErrorResult("缺少 text 参数"), nil
			}
			voice, _ := strArg(args, "voice")
			format, _ := strArg(args, "format")
			client, err := mediaClientFromEnv()
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			res, err := client.Speech(ctx, text, voice, format)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			ext := strings.ToLower(strings.TrimSpace(format))
			if ext == "" {
				ext = "mp3"
			}
			path, sum, err := media.StoreGeneratedFile(cfg.DataDir, "audio", ext, res.Data)
			if err != nil {
				return synth.NewToolErrorResult("保存音频失败：" + err.Error()), nil
			}
			return synth.NewToolResult(fmt.Sprintf("%s (%d bytes, sha256=%s)", path, len(res.Data), sum)), nil
		},
	}
}

func newGenerateVideoTool(cfg *config.Config) *simpleTool {
	return &simpleTool{
		name:     "generate_video",
		desc:     "Generate a video via an OpenAI-compatible /videos endpoint, poll until done, and save content-addressed (paid external call; requires approval).",
		readOnly: false,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"prompt":{"type":"string","description":"视频提示词"},
				"size":{"type":"string","description":"分辨率，如 1280x720（默认）"},
				"seconds":{"type":"string","description":"时长（秒），例如 4 / 8"},
				"timeout":{"type":"integer","description":"最长等待秒数（默认 300，上限 600）"}
			},
			"required":["prompt"]
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			prompt, _ := strArg(args, "prompt")
			if strings.TrimSpace(prompt) == "" {
				return synth.NewToolErrorResult("缺少 prompt 参数"), nil
			}
			size, _ := strArg(args, "size")
			seconds, _ := strArg(args, "seconds")
			timeout := intArg(args, "timeout", 300)
			if timeout < 30 {
				timeout = 30
			} else if timeout > 600 {
				timeout = 600
			}
			client, err := mediaClientFromEnv()
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			job, err := client.CreateVideo(ctx, prompt, size, seconds)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			pollCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
			defer cancel()
			job, err = client.WaitVideo(pollCtx, job.ID, 10*time.Second)
			if err != nil {
				return synth.NewToolErrorResult(fmt.Sprintf("视频任务 %s：%v", job.ID, err)), nil
			}
			if job.URL == "" {
				return synth.NewToolErrorResult("视频任务完成但未返回下载地址"), nil
			}
			data, err := client.DownloadLimited(context.Background(), job.URL, 256<<20)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			path, sum, err := media.StoreGeneratedFile(cfg.DataDir, "video", "mp4", data)
			if err != nil {
				return synth.NewToolErrorResult("保存视频失败：" + err.Error()), nil
			}
			return synth.NewToolResult(fmt.Sprintf("%s (%d bytes, sha256=%s)", path, len(data), sum)), nil
		},
	}
}

func newGenerateMusicTool(cfg *config.Config) *simpleTool {
	return &simpleTool{
		name:     "generate_music",
		desc:     "Generate music via an OpenAI-compatible music endpoint (default /audio/music, override with FORGE_MUSIC_ENDPOINT) and save content-addressed (paid external call; requires approval).",
		readOnly: false,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"prompt":{"type":"string","description":"音乐描述（风格、乐器、情绪）"},
				"duration":{"type":"string","description":"时长（秒），例如 30"},
				"format":{"type":"string","description":"输出格式，默认 mp3"}
			},
			"required":["prompt"]
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			prompt, _ := strArg(args, "prompt")
			if strings.TrimSpace(prompt) == "" {
				return synth.NewToolErrorResult("缺少 prompt 参数"), nil
			}
			duration, _ := strArg(args, "duration")
			format, _ := strArg(args, "format")
			client, err := mediaClientFromEnv()
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			res, err := client.GenerateMusic(ctx, prompt, duration, format)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			data := res.Data
			if len(data) == 0 && res.URL != "" {
				data, err = client.DownloadLimited(ctx, res.URL, 256<<20)
				if err != nil {
					return synth.NewToolErrorResult(err.Error()), nil
				}
			}
			ext := strings.TrimSpace(format)
			if ext == "" {
				ext = "mp3"
			}
			path, sum, err := media.StoreGeneratedFile(cfg.DataDir, "music", ext, data)
			if err != nil {
				return synth.NewToolErrorResult("保存音乐失败：" + err.Error()), nil
			}
			return synth.NewToolResult(fmt.Sprintf("%s (%d bytes, sha256=%s)", path, len(data), sum)), nil
		},
	}
}

func newImagesUnderstandTool(cfg *config.Config) *simpleTool {
	return &simpleTool{
		name:     "images_understand",
		desc:     "Describe a local image using a dedicated vision model (FORGE_MEDIA_VISION_MODEL, default gpt-4o-mini) to keep the main context slim (paid external call).",
		readOnly: false,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"path":{"type":"string","description":"工作区内图片路径"},
				"prompt":{"type":"string","description":"想了解什么（可选）"}
			},
			"required":["path"]
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			path, _ := strArg(args, "path")
			if strings.TrimSpace(path) == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			prompt, _ := strArg(args, "prompt")
			client, err := mediaClientFromEnv()
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			text, err := client.UnderstandImage(ctx, prompt, path)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult(text), nil
		},
	}
}

func newAudiosUnderstandTool(cfg *config.Config) *simpleTool {
	return &simpleTool{
		name:     "audios_understand",
		desc:     "Transcribe and summarize a local audio file using a dedicated audio model (FORGE_MEDIA_AUDIO_UNDERSTAND_MODEL, default gpt-4o-audio-preview; paid external call).",
		readOnly: false,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"path":{"type":"string","description":"工作区内音频路径"},
				"prompt":{"type":"string","description":"关注点（可选）"}
			},
			"required":["path"]
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			path, _ := strArg(args, "path")
			if strings.TrimSpace(path) == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			prompt, _ := strArg(args, "prompt")
			client, err := mediaClientFromEnv()
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			text, err := client.UnderstandAudio(ctx, prompt, path)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult(text), nil
		},
	}
}

func newVideosUnderstandTool(cfg *config.Config) *simpleTool {
	return &simpleTool{
		name:     "videos_understand",
		desc:     "Extract keyframes from a local video with ffmpeg and summarize them using a dedicated vision model (requires local ffmpeg; paid external call).",
		readOnly: false,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"path":{"type":"string","description":"工作区内视频路径"},
				"prompt":{"type":"string","description":"关注点（可选）"},
				"frames":{"type":"integer","description":"抽取帧数，默认 4，上限 8"}
			},
			"required":["path"]
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			path, _ := strArg(args, "path")
			if strings.TrimSpace(path) == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			ffmpeg, err := exec.LookPath("ffmpeg")
			if err != nil {
				return synth.NewToolErrorResult("未找到 ffmpeg，无法抽帧；可先安装 ffmpeg 或用 generate_video 的输出直接交付"), nil
			}
			frames := intArg(args, "frames", 4)
			if frames < 1 {
				frames = 1
			} else if frames > 8 {
				frames = 8
			}
			abs, err := security.ResolveWithin(cfg.Cwd, path)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			dir, err := os.MkdirTemp("", "forge-video-frames-*")
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			defer os.RemoveAll(dir)
			pattern := filepath.Join(dir, "frame-%03d.jpg")
			cmd := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-loglevel", "error", "-i", abs,
				"-vf", fmt.Sprintf("fps=1/2,scale='min(1280,iw)':-2"), "-frames:v", fmt.Sprintf("%d", frames), pattern)
			if out, err := cmd.CombinedOutput(); err != nil {
				return synth.NewToolErrorResult("ffmpeg 抽帧失败：" + textutil.DecodeConsoleOutput(out)), nil
			}
			entries, _ := filepath.Glob(pattern)
			if len(entries) == 0 {
				return synth.NewToolErrorResult("视频未抽到任何帧（可能太短或编码不支持）"), nil
			}
			client, err := mediaClientFromEnv()
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			prompt, _ := strArg(args, "prompt")
			var sb strings.Builder
			for i, frame := range entries {
				q := prompt
				if strings.TrimSpace(q) == "" {
					q = fmt.Sprintf("Describe frame %d of %d of a screen recording. Include visible UI text, actions, and outcomes.", i+1, len(entries))
				}
				text, ierr := client.UnderstandImage(ctx, q, frame)
				if ierr != nil {
					return synth.NewToolErrorResult(fmt.Sprintf("第 %d 帧理解失败：%v", i+1, ierr)), nil
				}
				fmt.Fprintf(&sb, "frame %d: %s\n", i+1, strings.TrimSpace(text))
			}
			return synth.NewToolResult(strings.TrimSpace(sb.String())), nil
		},
	}
}

func newImageReverseSearchTool(cfg *config.Config) *simpleTool {
	return &simpleTool{
		name:     "image_reverse_search",
		desc:     "Reverse-search a local image with Bing Visual Search (uploads image externally; requires BING_VISUAL_SEARCH_KEY and approval).",
		readOnly: false,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"path":{"type":"string","description":"工作区内图片路径"},
				"limit":{"type":"integer","description":"返回条数，默认 10，上限 20"}
			},
			"required":["path"]
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			path, _ := strArg(args, "path")
			if strings.TrimSpace(path) == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			abs, err := security.ResolveWithin(cfg.Cwd, path)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			hits, err := media.VisualSearch(ctx, abs, intArg(args, "limit", 10))
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			if len(hits) == 0 {
				return synth.NewToolResult("未找到视觉相似的页面"), nil
			}
			var sb strings.Builder
			for i, h := range hits {
				fmt.Fprintf(&sb, "%d. %s\\n   %s\\n", i+1, h.Title, h.PageURL)
			}
			return synth.NewToolResult(strings.TrimSpace(sb.String())), nil
		},
	}
}

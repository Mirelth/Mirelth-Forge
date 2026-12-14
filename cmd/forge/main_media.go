package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/media"
)

// runMedia implements `forge media image|transcribe`.
func runMedia(ctx context.Context, args []string, outPath, size, language string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "用法：forge media image <提示词> | forge media transcribe <音频文件>")
		return 1
	}
	sub := strings.ToLower(args[0])
	baseURL := firstEnv("FORGE_MEDIA_BASE_URL")
	if baseURL == "" {
		baseURL = media.DefaultBaseURL
	}
	apiKey := firstEnv("FORGE_MEDIA_API_KEY", "OPENAI_API_KEY")
	client, err := media.New(media.Config{
		BaseURL:    baseURL,
		APIKey:     apiKey,
		Model:      os.Getenv("FORGE_MEDIA_MODEL"),
		AudioModel: os.Getenv("FORGE_MEDIA_AUDIO_MODEL"),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}

	switch sub {
	case "image", "img":
		prompt := strings.TrimSpace(strings.Join(args[1:], " "))
		if prompt == "" {
			fmt.Fprintln(os.Stderr, "用法：forge media image <提示词> [--size 1024x1024] [--out 文件]")
			return 1
		}
		results, err := client.GenerateImage(ctx, prompt, size, 1)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			return 1
		}
		for i, res := range results {
			data := res.Data
			if len(data) == 0 && res.URL != "" {
				data, err = downloadMedia(ctx, res.URL)
				if err != nil {
					fmt.Fprintf(os.Stderr, "下载图片失败：%v\n", err)
					return 1
				}
			}
			if outPath == "" {
				path, sum, serr := media.StoreImage(mediaDataDir(), data)
				if serr != nil {
					fmt.Fprintf(os.Stderr, "保存图片失败：%v\n", serr)
					return 1
				}
				fmt.Printf("✓ 已生成图片：%s（%d 字节；sha256=%s）\n", path, len(data), sum)
				continue
			}
			target := outPath
			if len(results) > 1 {
				ext := filepath.Ext(target)
				target = strings.TrimSuffix(target, ext) + fmt.Sprintf("-%d", i+1) + ext
			}
			if err := writeMediaFile(target, data); err != nil {
				fmt.Fprintf(os.Stderr, "%v\n", err)
				return 1
			}
			fmt.Printf("✓ 已生成图片：%s（%d 字节）\n", target, len(data))
		}
		if est := media.EstimateImageCostUSD(client.ImageModel(), size, len(results)); est > 0 {
			fmt.Printf("估算费用：$%.3f（按 %s %s × %d 估算，以服务商账单为准）\n", est, client.ImageModel(), size, len(results))
		}
		return 0
	case "transcribe", "asr":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "用法：forge media transcribe <音频文件> [--language zh] [--out 文件]")
			return 1
		}
		text, err := client.Transcribe(ctx, args[1], language)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			return 1
		}
		if outPath != "" {
			if err := writeMediaFile(outPath, []byte(text+"\n")); err != nil {
				fmt.Fprintf(os.Stderr, "%v\n", err)
				return 1
			}
			fmt.Printf("✓ 转写结果已写入 %s\n", outPath)
			return 0
		}
		fmt.Println(text)
		return 0
	default:
		fmt.Fprintln(os.Stderr, "用法：forge media image <提示词> | forge media transcribe <音频文件>")
		return 1
	}
}

func mediaDataDir() string {
	if v := strings.TrimSpace(os.Getenv("FORGE_HOME")); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".forge")
}

func firstEnv(names ...string) string {
	for i, name := range names {
		if i == 0 {
			if v := strings.TrimSpace(os.Getenv(name)); v != "" {
				return v
			}
			continue
		}
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v
		}
	}
	return ""
}

func writeMediaFile(path string, data []byte) error {
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("创建输出目录失败：%w", err)
		}
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("写入文件失败：%w", err)
	}
	return nil
}

func downloadMedia(ctx context.Context, rawURL string) ([]byte, error) {
	if !strings.HasPrefix(rawURL, "https://") {
		return nil, fmt.Errorf("拒绝非 HTTPS 图片地址：%s", rawURL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Timeout: 120 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载失败：%s", resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 64<<20))
}

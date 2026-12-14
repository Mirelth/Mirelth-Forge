package media

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// musicEndpoint is configurable because music generation is provider-specific;
// FORGE_MUSIC_ENDPOINT may be a full URL or a path under the media base URL.
func (c *Client) musicEndpoint() (string, error) {
	raw := strings.TrimSpace(os.Getenv("FORGE_MUSIC_ENDPOINT"))
	if raw == "" {
		return c.baseURL + "/audio/music", nil
	}
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return "", fmt.Errorf("无效的音乐服务地址：%s", raw)
		}
		if u.Scheme != "https" && !isLoopbackHost(u.Hostname()) {
			return "", fmt.Errorf("音乐服务必须使用 HTTPS（本机回环地址除外）：%s", raw)
		}
		return raw, nil
	}
	return c.baseURL + "/" + strings.TrimLeft(raw, "/"), nil
}

// MusicResult carries generated audio bytes.
type MusicResult struct {
	Data []byte
	URL  string
}

// GenerateMusic creates one music track. It accepts either raw audio or a JSON
// body with a hosted URL / base64 payload.
func (c *Client) GenerateMusic(ctx context.Context, prompt, duration, format string) (MusicResult, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return MusicResult{}, fmt.Errorf("音乐提示词不能为空")
	}
	model := strings.TrimSpace(os.Getenv("FORGE_MEDIA_MUSIC_MODEL"))
	if model == "" {
		model = "music-1"
	}
	if strings.TrimSpace(format) == "" {
		format = "mp3"
	}
	payload := map[string]any{"model": model, "prompt": prompt, "response_format": format}
	if d := strings.TrimSpace(duration); d != "" {
		payload["duration"] = d
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return MusicResult{}, err
	}
	endpoint, err := c.musicEndpoint()
	if err != nil {
		return MusicResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return MusicResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return MusicResult{}, fmt.Errorf("音乐生成请求失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 128<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return MusicResult{}, fmt.Errorf("音乐生成失败：%s：%s", resp.Status, strings.TrimSpace(string(raw)))
	}
	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "audio/") || ct == "application/octet-stream" {
		if len(raw) == 0 {
			return MusicResult{}, fmt.Errorf("音乐生成返回空音频")
		}
		return MusicResult{Data: raw}, nil
	}
	var parsed struct {
		Data []struct {
			URL     string `json:"url"`
			B64JSON string `json:"b64_json"`
			Audio   string `json:"audio"`
		} `json:"data"`
		URL     string `json:"url"`
		Audio   string `json:"audio"`
		B64JSON string `json:"b64_json"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return MusicResult{}, fmt.Errorf("解析音乐响应失败：%w", err)
	}
	url, audio, b64 := parsed.URL, parsed.Audio, parsed.B64JSON
	if len(parsed.Data) > 0 {
		url, audio, b64 = parsed.Data[0].URL, parsed.Data[0].Audio, parsed.Data[0].B64JSON
	}
	if b64 == "" && audio != "" {
		b64 = audio
	}
	if b64 != "" {
		data, derr := base64.StdEncoding.DecodeString(b64)
		if derr != nil {
			return MusicResult{}, fmt.Errorf("音乐 base64 解码失败：%w", derr)
		}
		return MusicResult{Data: data}, nil
	}
	if url != "" {
		return MusicResult{URL: url}, nil
	}
	return MusicResult{}, fmt.Errorf("音乐响应既没有 URL 也没有音频数据")
}

// UnderstandImage asks a separate vision model to describe an image file. This
// keeps the main coding model's context small and works with models that lack
// image input.
func (c *Client) UnderstandImage(ctx context.Context, prompt, imagePath string) (string, error) {
	abs, err := filepath.Abs(imagePath)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("读取图片失败：%w", err)
	}
	if info.Size() > maxImageBytes {
		return "", fmt.Errorf("图片超过 64 MB 限制")
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	mimeType := http.DetectContentType(data)
	if !strings.HasPrefix(mimeType, "image/") {
		return "", fmt.Errorf("不是受支持的图片文件：%s", mimeType)
	}
	dataURL := "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data)
	return c.chatWithContent(ctx, "vision", []map[string]any{
		{"type": "text", "text": defaultPrompt(prompt, "Describe this image precisely for a coding agent. Mention UI text, layout, and any visible errors.")},
		{"type": "image_url", "image_url": map[string]any{"url": dataURL}},
	})
}

// UnderstandAudio asks an audio-capable chat model to describe an audio file.
func (c *Client) UnderstandAudio(ctx context.Context, prompt, audioPath string) (string, error) {
	abs, err := filepath.Abs(audioPath)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("读取音频失败：%w", err)
	}
	if info.Size() > maxAudioBytes {
		return "", fmt.Errorf("音频超过 25 MB 限制")
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	format := strings.TrimPrefix(strings.ToLower(filepath.Ext(abs)), ".")
	if format == "" {
		format = "wav"
	}
	return c.chatWithContent(ctx, "audio-understand", []map[string]any{
		{"type": "text", "text": defaultPrompt(prompt, "Transcribe and summarize this audio for a coding agent.")},
		{"type": "input_audio", "input_audio": map[string]any{"data": base64.StdEncoding.EncodeToString(data), "format": format}},
	})
}

func defaultPrompt(prompt, fallback string) string {
	if strings.TrimSpace(prompt) == "" {
		return fallback
	}
	return prompt
}

func (c *Client) chatWithContent(ctx context.Context, kind string, content []map[string]any) (string, error) {
	var model string
	switch kind {
	case "vision":
		model = strings.TrimSpace(os.Getenv("FORGE_MEDIA_VISION_MODEL"))
		if model == "" {
			model = "gpt-4o-mini"
		}
	case "audio-understand":
		model = strings.TrimSpace(os.Getenv("FORGE_MEDIA_AUDIO_UNDERSTAND_MODEL"))
		if model == "" {
			model = "gpt-4o-audio-preview"
		}
	}
	payload := map[string]any{
		"model":      model,
		"messages":   []map[string]any{{"role": "user", "content": content}},
		"max_tokens": 800,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("理解请求失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("理解请求失败：%s：%s", resp.Status, strings.TrimSpace(string(raw)))
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", fmt.Errorf("解析理解响应失败：%w", err)
	}
	if len(parsed.Choices) == 0 {
		return "", fmt.Errorf("理解响应为空")
	}
	return strings.TrimSpace(parsed.Choices[0].Message.Content), nil
}

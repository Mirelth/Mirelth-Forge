package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DefaultSpeechModel is used when no speech model is configured.
const DefaultSpeechModel = "gpt-4o-mini-tts"

// DefaultVideoModel is used when no video model is configured.
const DefaultVideoModel = "sora-2"

// SpeechResult carries generated audio bytes.
type SpeechResult struct {
	Data        []byte
	ContentType string
}

// Speech converts text to speech through the OpenAI-compatible /audio/speech
// endpoint. format is one of mp3, wav, opus, aac, flac, pcm.
func (c *Client) Speech(ctx context.Context, text, voice, format string) (SpeechResult, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return SpeechResult{}, fmt.Errorf("语音合成文本不能为空")
	}
	if len(text) > 8000 {
		return SpeechResult{}, fmt.Errorf("语音合成文本超过 8000 字符限制")
	}
	if strings.TrimSpace(voice) == "" {
		voice = "alloy"
	}
	if strings.TrimSpace(format) == "" {
		format = "mp3"
	}
	model := strings.TrimSpace(os.Getenv("FORGE_MEDIA_SPEECH_MODEL"))
	if model == "" {
		model = DefaultSpeechModel
	}
	payload := map[string]any{
		"model":           model,
		"input":           text,
		"voice":           voice,
		"response_format": format,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return SpeechResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/audio/speech", bytes.NewReader(body))
	if err != nil {
		return SpeechResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return SpeechResult{}, fmt.Errorf("语音合成请求失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if resp.StatusCode != http.StatusOK {
		return SpeechResult{}, fmt.Errorf("语音合成失败：%s：%s", resp.Status, strings.TrimSpace(string(raw)))
	}
	if len(raw) == 0 {
		return SpeechResult{}, fmt.Errorf("语音合成返回空音频")
	}
	return SpeechResult{Data: raw, ContentType: resp.Header.Get("Content-Type")}, nil
}

// VideoJob is one async video generation task.
type VideoJob struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	URL      string `json:"url,omitempty"`
	Error    string `json:"error,omitempty"`
	Progress int    `json:"progress,omitempty"`
}

// CreateVideo submits a text-to-video job via the OpenAI-compatible /videos API.
func (c *Client) CreateVideo(ctx context.Context, prompt, size, seconds string) (VideoJob, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return VideoJob{}, fmt.Errorf("视频提示词不能为空")
	}
	model := strings.TrimSpace(os.Getenv("FORGE_MEDIA_VIDEO_MODEL"))
	if model == "" {
		model = DefaultVideoModel
	}
	if strings.TrimSpace(size) == "" {
		size = "1280x720"
	}
	payload := map[string]any{"model": model, "prompt": prompt, "size": size}
	if s := strings.TrimSpace(seconds); s != "" {
		payload["seconds"] = s
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return VideoJob{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/videos", bytes.NewReader(body))
	if err != nil {
		return VideoJob{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return VideoJob{}, fmt.Errorf("视频任务提交失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return VideoJob{}, fmt.Errorf("视频任务提交失败：%s：%s", resp.Status, strings.TrimSpace(string(raw)))
	}
	var job VideoJob
	if err := json.Unmarshal(raw, &job); err != nil {
		return VideoJob{}, fmt.Errorf("解析视频任务响应失败：%w", err)
	}
	if job.ID == "" {
		return VideoJob{}, fmt.Errorf("视频任务响应缺少 id")
	}
	return job, nil
}

// GetVideo polls one video job.
func (c *Client) GetVideo(ctx context.Context, id string) (VideoJob, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/videos/"+url.PathEscape(id), nil)
	if err != nil {
		return VideoJob{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	resp, err := c.http.Do(req)
	if err != nil {
		return VideoJob{}, fmt.Errorf("查询视频任务失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return VideoJob{}, fmt.Errorf("查询视频任务失败：%s：%s", resp.Status, strings.TrimSpace(string(raw)))
	}
	var job VideoJob
	if err := json.Unmarshal(raw, &job); err != nil {
		return VideoJob{}, fmt.Errorf("解析视频任务响应失败：%w", err)
	}
	return job, nil
}

// WaitVideo polls until the job finishes or ctx ends. Returned URL is the
// provider-hosted download address.
func (c *Client) WaitVideo(ctx context.Context, id string, interval time.Duration) (VideoJob, error) {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	for {
		job, err := c.GetVideo(ctx, id)
		if err != nil {
			return job, err
		}
		switch strings.ToLower(job.Status) {
		case "completed", "succeeded", "done":
			return job, nil
		case "failed", "error", "cancelled", "canceled":
			msg := job.Error
			if msg == "" {
				msg = job.Status
			}
			return job, fmt.Errorf("视频生成失败：%s", msg)
		}
		select {
		case <-ctx.Done():
			return job, ctx.Err()
		case <-time.After(interval):
		}
	}
}

// DownloadLimited fetches a provider media URL with the same HTTPS-only policy
// as image downloads and a caller-supplied byte limit.
func (c *Client) DownloadLimited(ctx context.Context, rawURL string, limit int64) ([]byte, error) {
	if limit <= 0 {
		limit = 256 << 20
	}
	return c.download(ctx, rawURL, limit)
}

// StoreGeneratedFile writes generated media under <dataDir>/media/<kind>/ using
// a content-addressed name and returns the path and SHA-256.
func StoreGeneratedFile(dataDir, kind, ext string, data []byte) (string, string, error) {
	if len(data) == 0 {
		return "", "", fmt.Errorf("空媒体内容")
	}
	sum := sha256.Sum256(data)
	hexSum := hex.EncodeToString(sum[:])
	dir := filepath.Join(dataDir, "media", kind, hexSum[:2])
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	path := filepath.Join(dir, hexSum+ext)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", "", err
	}
	return path, hexSum, nil
}

func (c *Client) download(ctx context.Context, rawURL string, limit int64) ([]byte, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("无效的媒体地址")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && isLoopbackHost(u.Hostname())) {
		return nil, fmt.Errorf("媒体地址必须使用 HTTPS（本机回环地址除外）")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("下载媒体失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载媒体失败：%s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) >= limit {
		return nil, fmt.Errorf("媒体文件超过 %d MB 限制", limit>>20)
	}
	return data, nil
}

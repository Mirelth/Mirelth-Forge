// Package media provides thin provider adapters for image generation and
// audio transcription. It deliberately does not bundle models: callers supply
// an OpenAI-compatible endpoint and credentials.
package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
)

const (
	DefaultBaseURL    = "https://api.openai.com/v1"
	DefaultImageModel = "gpt-image-1"
	DefaultAudioModel = "whisper-1"
	maxAudioBytes     = 25 << 20
	maxImageBytes     = 64 << 20
)

// Config configures an OpenAI-compatible media adapter.
type Config struct {
	BaseURL    string
	APIKey     string
	Model      string // image model
	AudioModel string
	Client     *http.Client
}

// ImageResult is one generated image, either inline or as a hosted URL.
type ImageResult struct {
	Data []byte
	URL  string
}

// Client talks to an OpenAI-compatible media API.
type Client struct {
	baseURL    string
	apiKey     string
	imageModel string
	audioModel string
	http       *http.Client
}

// New validates config and returns a client.
func New(cfg Config) (*Client, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		base = DefaultBaseURL
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("无效的媒体服务地址：%s", base)
	}
	if u.Scheme != "https" && !isLoopbackHost(u.Hostname()) {
		return nil, fmt.Errorf("媒体服务必须使用 HTTPS（本机回环地址除外）：%s", base)
	}
	key := strings.TrimSpace(cfg.APIKey)
	if key == "" {
		return nil, fmt.Errorf("缺少媒体服务 API Key（设置 FORGE_MEDIA_API_KEY）")
	}
	im := strings.TrimSpace(cfg.Model)
	if im == "" {
		im = DefaultImageModel
	}
	am := strings.TrimSpace(cfg.AudioModel)
	if am == "" {
		am = DefaultAudioModel
	}
	client := cfg.Client
	if client == nil {
		client = newMediaHTTPClient(120 * time.Second)
	}
	return &Client{baseURL: base, apiKey: key, imageModel: im, audioModel: am, http: client}, nil
}

// mediaURLAllowed enforces the media transport policy: HTTPS everywhere, plus
// plain HTTP only for explicit loopback hosts.
func mediaURLAllowed(u *url.URL) bool {
	if u == nil || u.Hostname() == "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	return u.Scheme == "http" && isLoopbackHost(u.Hostname())
}

// safeMediaDialContext resolves the host once, rejects any non-public address
// via the shared SSRF classifier (loopback remains allowed only when the host
// itself is loopback), and dials the validated IP directly so DNS rebinding
// cannot swap in an internal address after the check.
func safeMediaDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	if ip := net.ParseIP(host); ip != nil {
		if security.IsBlockedSSRFIP(ip) && !(isLoopbackHost(host) && ip.IsLoopback()) {
			return nil, fmt.Errorf("拒绝连接非公网地址 %s", host)
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	loopbackHost := isLoopbackHost(host)
	for _, ip := range ips {
		if security.IsBlockedSSRFIP(ip) && !(loopbackHost && ip.IsLoopback()) {
			return nil, fmt.Errorf("拒绝连接非公网地址 %s (%s)", host, ip)
		}
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("无法解析主机 %s", host)
	}
	return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].String(), port))
}

func newMediaHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           safeMediaDialContext,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 60 * time.Second,
			IdleConnTimeout:       90 * time.Second,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("重定向次数过多")
			}
			if !mediaURLAllowed(req.URL) {
				return fmt.Errorf("拒绝重定向到不允许的地址 %s", req.URL.Redacted())
			}
			return nil
		},
	}
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// ImageModel reports the configured image model name.
func (c *Client) ImageModel() string { return c.imageModel }

// AudioModel reports the configured transcription model name.
func (c *Client) AudioModel() string { return c.audioModel }

// imageCosts lists approximate USD prices per generated image. Providers change
// pricing frequently, so callers present these as estimates, not billing.
var imageCosts = map[string]map[string]float64{
	"gpt-image-1": {
		"1024x1024": 0.04,
		"1024x1536": 0.06,
		"1536x1024": 0.06,
	},
	"dall-e-3": {
		"1024x1024": 0.04,
		"1024x1792": 0.08,
		"1792x1024": 0.08,
	},
	"dall-e-2": {
		"256x256":   0.016,
		"512x512":   0.018,
		"1024x1024": 0.02,
	},
}

// EstimateImageCostUSD returns an approximate USD price for n images of the
// given model and size. Unknown models/sizes return 0 rather than guessing.
func EstimateImageCostUSD(model, size string, n int) float64 {
	if n <= 0 {
		n = 1
	}
	prices, ok := imageCosts[strings.ToLower(strings.TrimSpace(model))]
	if !ok {
		return 0
	}
	if strings.TrimSpace(size) == "" {
		size = "1024x1024"
	}
	unit, ok := prices[strings.ToLower(strings.TrimSpace(size))]
	if !ok {
		return 0
	}
	return unit * float64(n)
}

// StoreImage writes data content-addressed under
// <dataDir>/media/images/<sha[:2]>/<sha><ext> and returns the absolute path and
// hex digest. Existing identical content is reused without rewriting.
func StoreImage(dataDir string, data []byte) (path, sum string, err error) {
	if len(data) == 0 {
		return "", "", fmt.Errorf("图片数据为空")
	}
	if strings.TrimSpace(dataDir) == "" {
		return "", "", fmt.Errorf("未设置 DataDir，无法保存图片")
	}
	digest := sha256.Sum256(data)
	sum = hex.EncodeToString(digest[:])
	ext := ExtensionForImage(data)
	dir := filepath.Join(dataDir, "media", "images", sum[:2])
	path = filepath.Join(dir, sum+ext)
	if _, err := os.Stat(path); err == nil {
		return path, sum, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	tmp, err := os.CreateTemp(dir, sum+".*.tmp")
	if err != nil {
		return "", "", err
	}
	tmpName := tmp.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err = tmp.Write(data); err != nil {
		_ = tmp.Close()
		return "", "", err
	}
	if err = tmp.Close(); err != nil {
		return "", "", err
	}
	if err = os.Rename(tmpName, path); err != nil {
		return "", "", err
	}
	return path, sum, nil
}

// DownloadImage fetches a hosted image URL. Only HTTPS (or loopback HTTP) is
// allowed and the body is capped at maxImageBytes.
func (c *Client) DownloadImage(ctx context.Context, rawURL string) ([]byte, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("无效的图片地址")
	}
	if !mediaURLAllowed(u) {
		return nil, fmt.Errorf("图片地址必须使用 HTTPS（本机回环地址除外）")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("下载图片失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载图片失败：%s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageBytes))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) >= maxImageBytes {
		return nil, fmt.Errorf("图片超过 64 MB 限制")
	}
	return data, nil
}

// GenerateImage requests n images for prompt. It accepts either b64_json or
// URL responses and never writes to disk itself.
func (c *Client) GenerateImage(ctx context.Context, prompt, size string, n int) ([]ImageResult, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return nil, fmt.Errorf("图片提示词不能为空")
	}
	if n <= 0 {
		n = 1
	}
	if n > 4 {
		n = 4
	}
	if strings.TrimSpace(size) == "" {
		size = "1024x1024"
	}
	body := map[string]any{
		"model":  c.imageModel,
		"prompt": prompt,
		"n":      n,
		"size":   size,
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/images/generations", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("图片生成请求失败：%w", err)
	}
	defer resp.Body.Close()
	limited := io.LimitReader(resp.Body, maxImageBytes)
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(limited, 8<<10))
		return nil, fmt.Errorf("图片生成失败：%s：%s", resp.Status, strings.TrimSpace(string(msg)))
	}
	var out struct {
		Data []struct {
			B64 string `json:"b64_json"`
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.NewDecoder(limited).Decode(&out); err != nil {
		return nil, fmt.Errorf("解析图片响应失败：%w", err)
	}
	results := make([]ImageResult, 0, len(out.Data))
	for _, d := range out.Data {
		if d.B64 != "" {
			b, err := base64.StdEncoding.DecodeString(d.B64)
			if err != nil {
				return nil, fmt.Errorf("解码图片数据失败：%w", err)
			}
			results = append(results, ImageResult{Data: b})
			continue
		}
		if d.URL != "" {
			results = append(results, ImageResult{URL: d.URL})
		}
	}
	if len(results) == 0 {
		return nil, fmt.Errorf("图片服务返回了空结果")
	}
	return results, nil
}

// EditImage sends a source image (and optional mask) to /images/edits.
// Paths must already be resolved by the caller; files are capped at 64 MB.
func (c *Client) EditImage(ctx context.Context, imagePath, maskPath, prompt, size string, n int) ([]ImageResult, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return nil, fmt.Errorf("图片编辑提示词不能为空")
	}
	if n <= 0 {
		n = 1
	}
	if n > 4 {
		n = 4
	}
	if strings.TrimSpace(size) == "" {
		size = "1024x1024"
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	addFile := func(field, path string) error {
		f, err := os.Open(path)
		if err != nil {
			return fmt.Errorf("读取图片失败：%w", err)
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		if info.IsDir() {
			return fmt.Errorf("图片路径是目录：%s", path)
		}
		if info.Size() > maxImageBytes {
			return fmt.Errorf("图片文件超过 64 MB 限制")
		}
		part, err := mw.CreateFormFile(field, filepath.Base(path))
		if err != nil {
			return err
		}
		_, err = io.Copy(part, io.LimitReader(f, maxImageBytes))
		return err
	}
	if err := addFile("image", imagePath); err != nil {
		return nil, err
	}
	if strings.TrimSpace(maskPath) != "" {
		if err := addFile("mask", maskPath); err != nil {
			return nil, err
		}
	}
	_ = mw.WriteField("model", c.imageModel)
	_ = mw.WriteField("prompt", prompt)
	_ = mw.WriteField("n", fmt.Sprintf("%d", n))
	_ = mw.WriteField("size", size)
	if err := mw.Close(); err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/images/edits", &buf)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("图片编辑请求失败：%w", err)
	}
	defer resp.Body.Close()
	limited := io.LimitReader(resp.Body, maxImageBytes)
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(limited, 8<<10))
		return nil, fmt.Errorf("图片编辑失败：%s：%s", resp.Status, strings.TrimSpace(string(msg)))
	}
	var out struct {
		Data []struct {
			B64 string `json:"b64_json"`
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.NewDecoder(limited).Decode(&out); err != nil {
		return nil, fmt.Errorf("解析图片响应失败：%w", err)
	}
	results := make([]ImageResult, 0, len(out.Data))
	for _, d := range out.Data {
		if d.B64 != "" {
			b, err := base64.StdEncoding.DecodeString(d.B64)
			if err != nil {
				return nil, fmt.Errorf("解码图片数据失败：%w", err)
			}
			results = append(results, ImageResult{Data: b})
			continue
		}
		if d.URL != "" {
			results = append(results, ImageResult{URL: d.URL})
		}
	}
	if len(results) == 0 {
		return nil, fmt.Errorf("图片服务返回了空结果")
	}
	return results, nil
}

// Transcribe sends a local audio file to /audio/transcriptions.
func (c *Client) Transcribe(ctx context.Context, audioPath, language string) (string, error) {
	abs, err := filepath.Abs(audioPath)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("读取音频文件失败：%w", err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("音频路径是目录：%s", audioPath)
	}
	if info.Size() > maxAudioBytes {
		return "", fmt.Errorf("音频文件超过 25 MB 限制")
	}
	f, err := os.Open(abs)
	if err != nil {
		return "", err
	}
	defer f.Close()

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("file", filepath.Base(abs))
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(part, io.LimitReader(f, maxAudioBytes)); err != nil {
		return "", err
	}
	_ = mw.WriteField("model", c.audioModel)
	if strings.TrimSpace(language) != "" {
		_ = mw.WriteField("language", strings.TrimSpace(language))
	}
	if err := mw.Close(); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/audio/transcriptions", &buf)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("转写请求失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("转写失败：%s：%s", resp.Status, strings.TrimSpace(string(raw)))
	}
	var out struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("解析转写响应失败：%w", err)
	}
	return strings.TrimSpace(out.Text), nil
}

// ExtensionForImage guesses a file extension from magic bytes.
func ExtensionForImage(data []byte) string {
	switch {
	case len(data) >= 8 && bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return ".png"
	case len(data) >= 2 && data[0] == 0xFF && data[1] == 0xD8:
		return ".jpg"
	case len(data) >= 4 && string(data[:4]) == "GIF8":
		return ".gif"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return ".webp"
	}
	return ".bin"
}

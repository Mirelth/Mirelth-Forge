package media

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// VisualHit is one visually-similar page or image returned by a visual search.
type VisualHit struct {
	Title     string `json:"title"`
	PageURL   string `json:"pageUrl"`
	ImageURL  string `json:"imageUrl"`
	Thumbnail string `json:"thumbnail"`
}

func visualSearchEndpoint() (string, error) {
	raw := strings.TrimSpace(os.Getenv("FORGE_BING_VISUAL_URL"))
	if raw == "" {
		raw = "https://api.bing.microsoft.com/v7.0/images/visualsearch"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("无效的视觉搜索地址：%s", raw)
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && isLoopbackHost(u.Hostname())) {
		return "", fmt.Errorf("视觉搜索必须使用 HTTPS（本机回环地址除外）")
	}
	return u.String(), nil
}

// VisualSearch uploads a local image to Bing Visual Search and returns the
// visually-similar pages/images. The image leaves the machine, so callers must
// treat this as an external call and require approval.
func VisualSearch(ctx context.Context, imagePath string, limit int) ([]VisualHit, error) {
	key := strings.TrimSpace(os.Getenv("BING_VISUAL_SEARCH_KEY"))
	if key == "" {
		return nil, fmt.Errorf("缺少 BING_VISUAL_SEARCH_KEY")
	}
	if limit <= 0 {
		limit = 10
	} else if limit > 20 {
		limit = 20
	}
	abs, err := filepath.Abs(imagePath)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("读取图片失败：%w", err)
	}
	if info.Size() > maxImageBytes {
		return nil, fmt.Errorf("图片超过 64 MB 限制")
	}
	endpoint, err := visualSearchEndpoint()
	if err != nil {
		return nil, err
	}
	f, err := os.Open(abs)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("image", filepath.Base(abs))
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(part, io.LimitReader(f, maxImageBytes)); err != nil {
		return nil, err
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &buf)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Ocp-Apim-Subscription-Key", key)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("视觉搜索请求失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("视觉搜索失败：%s：%s", resp.Status, strings.TrimSpace(string(raw)))
	}
	var parsed struct {
		Tags []struct {
			DisplayName string
			Actions     []struct {
				ActionType string
				Data       struct {
					Value []struct {
						Name         string `json:"name"`
						HostPageURL  string `json:"hostPageUrl"`
						ContentURL   string `json:"contentUrl"`
						ThumbnailURL string `json:"thumbnailUrl"`
					} `json:"value"`
				} `json:"data"`
			} `json:"actions"`
		} `json:"tags"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("解析视觉搜索结果失败：%w", err)
	}
	seen := map[string]bool{}
	var hits []VisualHit
	for _, tag := range parsed.Tags {
		for _, action := range tag.Actions {
			for _, v := range action.Data.Value {
				key := v.HostPageURL + "|" + v.ContentURL
				if key == "|" || seen[key] {
					continue
				}
				seen[key] = true
				title := strings.TrimSpace(v.Name)
				if title == "" {
					title = strings.TrimSpace(tag.DisplayName)
				}
				hits = append(hits, VisualHit{
					Title: title, PageURL: v.HostPageURL, ImageURL: v.ContentURL, Thumbnail: v.ThumbnailURL,
				})
				if len(hits) >= limit {
					return hits, nil
				}
			}
		}
	}
	return hits, nil
}

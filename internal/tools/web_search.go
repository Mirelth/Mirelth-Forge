package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	forgeversion "github.com/Mirelth/Mirelth-Forge/internal/version"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

const (
	searchTimeout    = 15 * time.Second
	searchMaxResults = 8
	searchMaxBytes   = 300_000
)

type SearchHit struct {
	Title   string
	URL     string
	Snippet string
}

var (
	ddgLinkRe    = regexp.MustCompile(`(?is)<a[^>]+class="[^"]*result__a[^"]*"[^>]*href="([^"]+)"[^>]*>([\s\S]*?)</a>`)
	ddgSnippetRe = regexp.MustCompile(`(?is)class="[^"]*result__snippet[^"]*"[^>]*>([\s\S]*?)</(?:a|div|span)>`)
	ddgUddgRe    = regexp.MustCompile(`[?&]uddg=([^&]+)`)
)

func stripHTMLInline(s string) string {
	clean := anyTagRe.ReplaceAllString(s, "")
	clean = html.UnescapeString(clean)
	return strings.TrimSpace(strings.Join(strings.Fields(clean), " "))
}

// ParseDuckDuckGo extracts search hits from DuckDuckGo's HTML results page.
func ParseDuckDuckGo(rawHTML string) []SearchHit {
	linkMatches := ddgLinkRe.FindAllStringSubmatch(rawHTML, -1)
	snipMatches := ddgSnippetRe.FindAllStringSubmatch(rawHTML, -1)
	snippets := make([]string, 0, len(snipMatches))
	for _, sm := range snipMatches {
		snippets = append(snippets, stripHTMLInline(sm[1]))
	}
	var hits []SearchHit
	for i, m := range linkMatches {
		if len(hits) >= searchMaxResults {
			break
		}
		target := html.UnescapeString(m[1])
		if um := ddgUddgRe.FindStringSubmatch(target); um != nil {
			if dec, err := url.QueryUnescape(um[1]); err == nil {
				target = dec
			}
		}
		if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
			continue
		}
		snip := ""
		if i < len(snippets) {
			snip = snippets[i]
		}
		hits = append(hits, SearchHit{
			Title:   stripHTMLInline(m[2]),
			URL:     target,
			Snippet: snip,
		})
	}
	return hits
}

func guardedSearchHTTP(ctx context.Context, targetURL string, headers map[string]string) ([]byte, error) {
	u, err := url.Parse(strings.TrimSpace(targetURL))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("无效的搜索 URL：%s", targetURL)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("只支持 http/https")
	}
	if IsBlockedHost(u.Hostname()) {
		return nil, fmt.Errorf("拒绝访问内网地址：%s", u.Hostname())
	}
	checkDNS := func(host string) error {
		if net.ParseIP(strings.Trim(host, "[]")) != nil {
			return nil
		}
		ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
		if err != nil {
			return fmt.Errorf("域名解析失败：%w", err)
		}
		for _, ip := range ips {
			if IsBlockedIP(ip) {
				return fmt.Errorf("域名 %s 解析到内网地址 %s，已拒绝", host, ip.String())
			}
		}
		return nil
	}
	if err := checkDNS(u.Hostname()); err != nil {
		return nil, err
	}
	client := &http.Client{
		Timeout: searchTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= webMaxRedirects {
				return fmt.Errorf("重定向次数过多")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("拒绝重定向到非 http/https")
			}
			if IsBlockedHost(req.URL.Hostname()) {
				return fmt.Errorf("拒绝重定向到内网地址：%s", req.URL.Hostname())
			}
			return checkDNS(req.URL.Hostname())
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; forge-go/"+forgeversion.Get()+")")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d %s", resp.StatusCode, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, searchMaxBytes))
}

func runBraveSearch(ctx context.Context, query, apiKey string, maxN int) ([]SearchHit, error) {
	u := fmt.Sprintf("https://api.search.brave.com/res/v1/web/search?q=%s&count=%d", url.QueryEscape(query), maxN)
	raw, err := guardedSearchHTTP(ctx, u, map[string]string{
		"X-Subscription-Token": apiKey,
		"Accept":               "application/json",
	})
	if err != nil {
		return nil, err
	}
	var payload struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	var hits []SearchHit
	for _, r := range payload.Web.Results {
		if len(hits) >= maxN {
			break
		}
		hits = append(hits, SearchHit{
			Title:   stripHTMLInline(r.Title),
			URL:     r.URL,
			Snippet: stripHTMLInline(r.Description),
		})
	}
	return hits, nil
}

func runBingSearch(ctx context.Context, query, apiKey string, maxN int) ([]SearchHit, error) {
	u := fmt.Sprintf("https://api.bing.microsoft.com/v7.0/search?q=%s&count=%d", url.QueryEscape(query), maxN)
	raw, err := guardedSearchHTTP(ctx, u, map[string]string{
		"Ocp-Apim-Subscription-Key": apiKey,
		"Accept":                    "application/json",
	})
	if err != nil {
		return nil, err
	}
	var payload struct {
		WebPages struct {
			Value []struct {
				Name    string `json:"name"`
				URL     string `json:"url"`
				Snippet string `json:"snippet"`
			} `json:"value"`
		} `json:"webPages"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	var hits []SearchHit
	for _, r := range payload.WebPages.Value {
		if len(hits) >= maxN {
			break
		}
		hits = append(hits, SearchHit{
			Title:   stripHTMLInline(r.Name),
			URL:     r.URL,
			Snippet: stripHTMLInline(r.Snippet),
		})
	}
	return hits, nil
}

func runDuckSearch(ctx context.Context, query string, maxN int) ([]SearchHit, error) {
	u := fmt.Sprintf("https://html.duckduckgo.com/html/?q=%s", url.QueryEscape(query))
	raw, err := guardedSearchHTTP(ctx, u, map[string]string{"Accept": "text/html"})
	if err != nil {
		return nil, err
	}
	hits := ParseDuckDuckGo(string(raw))
	if len(hits) > maxN {
		hits = hits[:maxN]
	}
	return hits, nil
}

func formatSearchHits(backend, query string, hits []SearchHit) string {
	if len(hits) == 0 {
		return fmt.Sprintf("未找到与 %q 相关的网页结果（backend=%s）", query, backend)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "# Web Search (%s): %s\n", backend, query)
	for i, h := range hits {
		fmt.Fprintf(&sb, "\n%d. %s\n   %s", i+1, h.Title, h.URL)
		if h.Snippet != "" {
			fmt.Fprintf(&sb, "\n   %s", h.Snippet)
		}
	}
	return sb.String()
}

func newWebSearchTool() *simpleTool {
	return &simpleTool{
		name:     "web_search",
		desc:     "搜索最新网页文档与技术资料（优先 BRAVE_API_KEY / BING_API_KEY，否则自动使用免密钥 DuckDuckGo）。",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"limit":{"type":"integer"}},"required":["query"]}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			query, _ := strArg(args, "query")
			query = strings.TrimSpace(query)
			if query == "" {
				return synth.NewToolErrorResult("缺少 query 参数"), nil
			}
			limit := intArg(args, "limit", searchMaxResults)
			if limit < 1 {
				limit = 1
			} else if limit > 12 {
				limit = 12
			}
			if key := strings.TrimSpace(os.Getenv("BRAVE_API_KEY")); key != "" {
				hits, err := runBraveSearch(ctx, query, key, limit)
				if err != nil {
					return synth.NewToolErrorResult("Brave 搜索失败：" + err.Error()), nil
				}
				return synth.NewToolResult(formatSearchHits("brave", query, hits)), nil
			}
			if key := strings.TrimSpace(os.Getenv("BING_API_KEY")); key != "" {
				hits, err := runBingSearch(ctx, query, key, limit)
				if err != nil {
					return synth.NewToolErrorResult("Bing 搜索失败：" + err.Error()), nil
				}
				return synth.NewToolResult(formatSearchHits("bing", query, hits)), nil
			}
			hits, err := runDuckSearch(ctx, query, limit)
			if err != nil {
				return synth.NewToolErrorResult("网页搜索失败：" + err.Error()), nil
			}
			return synth.NewToolResult(formatSearchHits("duckduckgo", query, hits)), nil
		},
	}
}

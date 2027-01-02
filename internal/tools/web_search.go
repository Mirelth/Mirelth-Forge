package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	forgeversion "github.com/Mirelth/Mirelth-Forge/internal/version"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

const (
	searchTimeout      = 15 * time.Second
	searchChainTimeout = 45 * time.Second
	searchMaxResults   = 8
	searchMaxBytes     = 300_000
	tavilySearchURL    = "https://api.tavily.com/search"
	braveSearchURL     = "https://api.search.brave.com/res/v1/web/search"
	bingSearchURL      = "https://api.bing.microsoft.com/v7.0/search"
	duckDuckGoHTMLURL  = "https://html.duckduckgo.com/html/"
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

// searchRequest describes one guarded search backend request. Tavily needs a
// POST body; the other backends are GETs.
type searchRequest struct {
	Method  string
	URL     string
	Headers map[string]string
	Body    []byte
	// AllowPrivateOrigin is an operator-configured origin (scheme://host:port)
	// whose private or loopback addresses are permitted for this request. It is
	// only set for an explicitly configured SearXNG base URL with opt-in; it
	// never applies to redirects or other backends.
	AllowPrivateOrigin string
}

// searchHTTP is the guard-protected fetch used by every search backend. It is
// a variable so tests can route requests to httptest servers; production code
// always keeps the guarded implementation.
var searchHTTP = guardedSearchRequest

// normalizedOrigin returns scheme://host:port with the default port filled in,
// so "https://host" and "https://host:443" compare equal. It returns "" for
// URLs without an http(s) scheme and host.
func normalizedOrigin(u *url.URL) string {
	if u == nil {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

func guardedSearchRequest(ctx context.Context, sr searchRequest) ([]byte, error) {
	targetURL := strings.TrimSpace(sr.URL)
	u, err := url.Parse(targetURL)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("无效的搜索 URL：%s", targetURL)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("只支持 http/https")
	}
	privateOriginAllowed := false
	if allowed := strings.TrimSpace(sr.AllowPrivateOrigin); allowed != "" {
		if allowedURL, parseErr := url.Parse(allowed); parseErr == nil {
			privateOriginAllowed = normalizedOrigin(allowedURL) != "" && normalizedOrigin(allowedURL) == normalizedOrigin(u)
		}
	}
	if !privateOriginAllowed && IsBlockedHost(u.Hostname()) {
		return nil, fmt.Errorf("拒绝访问内网地址：%s", u.Hostname())
	}
	checkDNS := func(host string, allowPrivate bool) error {
		if net.ParseIP(strings.Trim(host, "[]")) != nil {
			return nil
		}
		ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
		if err != nil {
			return fmt.Errorf("域名解析失败：%w", err)
		}
		if allowPrivate {
			return nil
		}
		for _, ip := range ips {
			if IsBlockedIP(ip) {
				return fmt.Errorf("域名 %s 解析到内网地址 %s，已拒绝", host, ip.String())
			}
		}
		return nil
	}
	if err := checkDNS(u.Hostname(), privateOriginAllowed); err != nil {
		return nil, err
	}
	initialOrigin := normalizedOrigin(u)
	var redirected atomic.Bool
	dialContext := func(dctx context.Context, network, addr string) (net.Conn, error) {
		if privateOriginAllowed && !redirected.Load() {
			host, port, serr := net.SplitHostPort(addr)
			if serr == nil {
				probe := &url.URL{Scheme: u.Scheme, Host: net.JoinHostPort(host, port)}
				if normalizedOrigin(probe) == initialOrigin {
					dialer := &net.Dialer{Timeout: 5 * time.Second}
					return dialer.DialContext(dctx, network, addr)
				}
			}
		}
		return SafeDialContext(dctx, network, addr)
	}
	tr := &http.Transport{
		DialContext:     dialContext,
		MaxIdleConns:    4,
		IdleConnTimeout: 15 * time.Second,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Timeout:   searchTimeout,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			redirected.Store(true)
			if len(via) >= webMaxRedirects {
				return fmt.Errorf("重定向次数过多")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("拒绝重定向到非 http/https")
			}
			if IsBlockedHost(req.URL.Hostname()) {
				return fmt.Errorf("拒绝重定向到内网地址：%s", req.URL.Hostname())
			}
			return checkDNS(req.URL.Hostname(), false)
		},
	}
	method := sr.Method
	if method == "" {
		method = http.MethodGet
	}
	var body io.Reader
	if len(sr.Body) > 0 {
		body = bytes.NewReader(sr.Body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; forge-go/"+forgeversion.Get()+")")
	for k, v := range sr.Headers {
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

// appendStructuredHit normalizes a structured backend result and drops entries
// without an http(s) URL.
func appendStructuredHit(hits []SearchHit, maxN int, title, rawURL, snippet string) []SearchHit {
	if len(hits) >= maxN {
		return hits
	}
	target := strings.TrimSpace(rawURL)
	if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
		return hits
	}
	return append(hits, SearchHit{
		Title:   stripHTMLInline(title),
		URL:     target,
		Snippet: stripHTMLInline(snippet),
	})
}

func runSearXNGSearch(ctx context.Context, query, baseURL, apiKey string, allowPrivate bool, maxN int) ([]SearchHit, error) {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		return nil, fmt.Errorf("缺少 SEARXNG_URL")
	}
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("无效的 SEARXNG_URL：%s", baseURL)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/search"
	params := u.Query()
	params.Set("q", query)
	params.Set("format", "json")
	u.RawQuery = params.Encode()

	headers := map[string]string{"Accept": "application/json"}
	if key := strings.TrimSpace(apiKey); key != "" {
		headers["X-API-Key"] = key
	}
	request := searchRequest{Method: http.MethodGet, URL: u.String(), Headers: headers}
	if allowPrivate {
		request.AllowPrivateOrigin = baseURL
	}
	raw, err := searchHTTP(ctx, request)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("解析 SearXNG 响应失败：%w", err)
	}
	var hits []SearchHit
	for _, r := range payload.Results {
		hits = appendStructuredHit(hits, maxN, r.Title, r.URL, r.Content)
	}
	return hits, nil
}

func runTavilySearch(ctx context.Context, query, apiKey string, maxN int) ([]SearchHit, error) {
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return nil, fmt.Errorf("缺少 TAVILY_API_KEY")
	}
	body, err := json.Marshal(map[string]any{
		"query":        query,
		"max_results":  maxN,
		"search_depth": "basic",
	})
	if err != nil {
		return nil, err
	}
	raw, err := searchHTTP(ctx, searchRequest{
		Method: http.MethodPost,
		URL:    tavilySearchURL,
		Headers: map[string]string{
			"Authorization": "Bearer " + apiKey,
			"Content-Type":  "application/json",
			"Accept":        "application/json",
		},
		Body: body,
	})
	if err != nil {
		return nil, err
	}
	var payload struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("解析 Tavily 响应失败：%w", err)
	}
	var hits []SearchHit
	for _, r := range payload.Results {
		hits = appendStructuredHit(hits, maxN, r.Title, r.URL, r.Content)
	}
	return hits, nil
}

func runBraveSearch(ctx context.Context, query, apiKey string, maxN int) ([]SearchHit, error) {
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return nil, fmt.Errorf("缺少 BRAVE_API_KEY")
	}
	u := fmt.Sprintf("%s?q=%s&count=%d", braveSearchURL, url.QueryEscape(query), maxN)
	raw, err := searchHTTP(ctx, searchRequest{
		Method: http.MethodGet,
		URL:    u,
		Headers: map[string]string{
			"X-Subscription-Token": apiKey,
			"Accept":               "application/json",
		},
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
		return nil, fmt.Errorf("解析 Brave 响应失败：%w", err)
	}
	var hits []SearchHit
	for _, r := range payload.Web.Results {
		hits = appendStructuredHit(hits, maxN, r.Title, r.URL, r.Description)
	}
	return hits, nil
}

func runBingSearch(ctx context.Context, query, apiKey string, maxN int) ([]SearchHit, error) {
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return nil, fmt.Errorf("缺少 BING_API_KEY")
	}
	u := fmt.Sprintf("%s?q=%s&count=%d", bingSearchURL, url.QueryEscape(query), maxN)
	raw, err := searchHTTP(ctx, searchRequest{
		Method: http.MethodGet,
		URL:    u,
		Headers: map[string]string{
			"Ocp-Apim-Subscription-Key": apiKey,
			"Accept":                    "application/json",
		},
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
		return nil, fmt.Errorf("解析 Bing 响应失败：%w", err)
	}
	var hits []SearchHit
	for _, r := range payload.WebPages.Value {
		hits = appendStructuredHit(hits, maxN, r.Name, r.URL, r.Snippet)
	}
	return hits, nil
}

func runDuckSearch(ctx context.Context, query string, maxN int) ([]SearchHit, error) {
	u := fmt.Sprintf("%s?q=%s", duckDuckGoHTMLURL, url.QueryEscape(query))
	raw, err := searchHTTP(ctx, searchRequest{
		Method:  http.MethodGet,
		URL:     u,
		Headers: map[string]string{"Accept": "text/html"},
	})
	if err != nil {
		return nil, err
	}
	hits := ParseDuckDuckGo(string(raw))
	if len(hits) > maxN {
		hits = hits[:maxN]
	}
	return hits, nil
}

// searchBackend is one step of the fallback chain.
type searchBackend struct {
	name string
	run  func(context.Context) ([]SearchHit, error)
}

func removeBackend(order []string, name string) []string {
	out := make([]string, 0, len(order))
	for _, candidate := range order {
		if candidate != name {
			out = append(out, candidate)
		}
	}
	return out
}

// buildSearchChain orders the backends: the explicitly configured backend is
// tried first, then any other configured backend, and DuckDuckGo last as the
// zero-config fallback. An explicitly requested backend stays in the chain
// even when its credentials are missing so the error explains why.
func buildSearchChain(query string, maxN int, opts config.WebSearchOptions) []searchBackend {
	preferred := config.NormalizeWebSearchBackend(opts.Backend)
	if preferred == "" {
		preferred = config.WebSearchAuto
	}

	runners := map[string]func(context.Context) ([]SearchHit, error){
		config.WebSearchSearXNG: func(ctx context.Context) ([]SearchHit, error) {
			return runSearXNGSearch(ctx, query, opts.SearXNGURL, opts.SearXNGAPIKey, opts.SearXNGAllowPrivate, maxN)
		},
		config.WebSearchTavily: func(ctx context.Context) ([]SearchHit, error) {
			return runTavilySearch(ctx, query, opts.TavilyAPIKey, maxN)
		},
		config.WebSearchBrave: func(ctx context.Context) ([]SearchHit, error) {
			return runBraveSearch(ctx, query, opts.BraveAPIKey, maxN)
		},
		config.WebSearchBing: func(ctx context.Context) ([]SearchHit, error) {
			return runBingSearch(ctx, query, opts.BingAPIKey, maxN)
		},
	}
	configured := map[string]bool{
		config.WebSearchSearXNG: strings.TrimSpace(opts.SearXNGURL) != "",
		config.WebSearchTavily:  strings.TrimSpace(opts.TavilyAPIKey) != "",
		config.WebSearchBrave:   strings.TrimSpace(opts.BraveAPIKey) != "",
		config.WebSearchBing:    strings.TrimSpace(opts.BingAPIKey) != "",
	}

	order := []string{
		config.WebSearchSearXNG,
		config.WebSearchTavily,
		config.WebSearchBrave,
		config.WebSearchBing,
	}
	switch preferred {
	case config.WebSearchDuckDuckGo:
		order = nil
	case config.WebSearchAuto:
	default:
		order = append([]string{preferred}, removeBackend(order, preferred)...)
		configured[preferred] = true
	}

	chain := make([]searchBackend, 0, len(order)+1)
	for _, name := range order {
		if !configured[name] {
			continue
		}
		chain = append(chain, searchBackend{name: name, run: runners[name]})
	}
	chain = append(chain, searchBackend{
		name: config.WebSearchDuckDuckGo,
		run: func(ctx context.Context) ([]SearchHit, error) {
			return runDuckSearch(ctx, query, maxN)
		},
	})
	return chain
}

type searchOutcome struct {
	Backend  string
	Hits     []SearchHit
	Degraded []string
}

// runSearchChain tries every backend in order. A backend that errors or
// returns no hits is skipped and recorded in Degraded. A successful empty
// response still yields a successful outcome, attributed to that backend; only
// when every backend errors does it return an error listing every failure.
func runSearchChain(ctx context.Context, chain []searchBackend) (searchOutcome, error) {
	var degraded []string
	emptyBackend := ""
	for _, backend := range chain {
		hits, err := backend.run(ctx)
		if err != nil {
			degraded = append(degraded, fmt.Sprintf("%s（%v）", backend.name, err))
			continue
		}
		if len(hits) == 0 {
			degraded = append(degraded, fmt.Sprintf("%s（未返回结果）", backend.name))
			emptyBackend = backend.name
			continue
		}
		return searchOutcome{Backend: backend.name, Hits: hits, Degraded: degraded}, nil
	}
	if emptyBackend != "" {
		return searchOutcome{Backend: emptyBackend, Degraded: degraded}, nil
	}
	names := make([]string, 0, len(chain))
	for _, backend := range chain {
		names = append(names, backend.name)
	}
	return searchOutcome{}, fmt.Errorf("全部搜索后端失败，后端链 %s：%s", strings.Join(names, " → "), strings.Join(degraded, "；"))
}

func formatSearchHits(backend, query string, hits []SearchHit, degraded []string) string {
	var sb strings.Builder
	if len(hits) == 0 {
		fmt.Fprintf(&sb, "未找到与 %q 相关的网页结果（backend=%s）", query, backend)
		if len(degraded) > 0 {
			fmt.Fprintf(&sb, "\n\n> 已跳过：%s", strings.Join(degraded, "；"))
		}
		return sb.String()
	}
	fmt.Fprintf(&sb, "# Web Search (%s): %s\n", backend, query)
	for i, h := range hits {
		fmt.Fprintf(&sb, "\n%d. %s\n   %s", i+1, h.Title, h.URL)
		if h.Snippet != "" {
			fmt.Fprintf(&sb, "\n   %s", h.Snippet)
		}
	}
	if len(degraded) > 0 {
		fmt.Fprintf(&sb, "\n\n> 已跳过：%s", strings.Join(degraded, "；"))
	}
	return sb.String()
}

func newWebSearchTool(cfg *config.Config) *simpleTool {
	opts := config.WebSearchOptions{}
	if cfg != nil {
		opts = config.WebSearchOptionsFromConfig(*cfg)
	}
	return &simpleTool{
		name:     "web_search",
		desc:     "Search web documentation and technical references (fallback chain: webSearchBackend, SearXNG, Tavily, Brave, Bing, DuckDuckGo).",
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
			ctx, cancel := context.WithTimeout(ctx, searchChainTimeout)
			defer cancel()
			outcome, err := runSearchChain(ctx, buildSearchChain(query, limit, opts))
			if err != nil {
				return synth.NewToolErrorResult("网页搜索失败：" + err.Error()), nil
			}
			return synth.NewToolResult(formatSearchHits(outcome.Backend, query, outcome.Hits, outcome.Degraded)), nil
		},
	}
}

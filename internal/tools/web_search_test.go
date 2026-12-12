package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

// isolateSearchConfig points FORGE_HOME at a temp dir and clears every search
// backend variable so the user's real config cannot leak into a test.
func isolateSearchConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("FORGE_HOME", dir)
	for _, key := range []string{
		"FORGE_WEB_SEARCH_BACKEND",
		"SEARXNG_URL",
		"SEARXNG_API_KEY",
		"FORGE_SEARXNG_ALLOW_PRIVATE",
		"TAVILY_API_KEY",
		"BRAVE_API_KEY",
		"BING_API_KEY",
	} {
		t.Setenv(key, "")
	}
	return dir
}

// searchConfig loads the same Config the registry would pass to the tool,
// including the isolated FORGE_HOME and any test environment variables.
func searchConfig(t *testing.T) *config.Config {
	t.Helper()
	dir := os.Getenv("FORGE_HOME")
	if dir == "" {
		t.Fatal("isolateSearchConfig must set FORGE_HOME before searchConfig")
	}
	cfg := config.Load(config.Overrides{DataDir: dir, Cwd: dir})
	return &cfg
}

// stubSearchBackendHTTP replaces the guarded fetch with one that forwards to a
// local httptest server, keeping the original host visible to the handler. The
// production guard itself is exercised separately by the SSRF test.
func stubSearchBackendHTTP(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	previous := searchHTTP
	searchHTTP = func(ctx context.Context, req searchRequest) ([]byte, error) {
		u, err := url.Parse(req.URL)
		if err != nil {
			return nil, err
		}
		var body io.Reader
		if len(req.Body) > 0 {
			body = bytes.NewReader(req.Body)
		}
		httpReq, err := http.NewRequestWithContext(ctx, req.Method, srv.URL+u.RequestURI(), body)
		if err != nil {
			return nil, err
		}
		for k, v := range req.Headers {
			httpReq.Header.Set(k, v)
		}
		httpReq.Header.Set("X-Test-Original-Host", u.Host)
		resp, err := srv.Client().Do(httpReq)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("HTTP %d %s", resp.StatusCode, resp.Status)
		}
		return io.ReadAll(io.LimitReader(resp.Body, searchMaxBytes))
	}
	t.Cleanup(func() { searchHTTP = previous })
}

func runWebSearch(t *testing.T, args map[string]any) string {
	t.Helper()
	res, err := newWebSearchTool(searchConfig(t)).fn(context.Background(), args)
	if err != nil {
		t.Fatalf("web_search returned error: %v", err)
	}
	return res.Content
}

func TestSearXNGBackendParsing(t *testing.T) {
	isolateSearchConfig(t)
	t.Setenv("SEARXNG_URL", "https://searxng.example.com/base")
	t.Setenv("SEARXNG_API_KEY", "sx-key")

	var gotPath, gotQuery, gotFormat, gotKey string
	stubSearchBackendHTTP(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.Query().Get("q")
		gotFormat = r.URL.Query().Get("format")
		gotKey = r.Header.Get("X-API-Key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"results":[
			{"title":"Go <b>docs</b>","url":"https://go.dev/doc/","content":"Official &amp; stdlib docs"},
			{"title":"bad","url":"ftp://example.com/x","content":"skipped"}
		]}`)
	})

	out := runWebSearch(t, map[string]any{"query": "go docs"})
	if gotPath != "/base/search" || gotQuery != "go docs" || gotFormat != "json" {
		t.Fatalf("unexpected SearXNG request: path=%q q=%q format=%q", gotPath, gotQuery, gotFormat)
	}
	if gotKey != "sx-key" {
		t.Fatalf("missing SearXNG X-API-Key header, got %q", gotKey)
	}
	if !strings.Contains(out, "backend=searxng") && !strings.Contains(out, "# Web Search (searxng)") {
		t.Fatalf("output must name the searxng backend: %s", out)
	}
	if !strings.Contains(out, "https://go.dev/doc/") || !strings.Contains(out, "Official & stdlib docs") {
		t.Fatalf("SearXNG result not parsed: %s", out)
	}
	if strings.Contains(out, "ftp://example.com/x") {
		t.Fatalf("non-http result must be dropped: %s", out)
	}
}

func TestTavilyBackendParsing(t *testing.T) {
	isolateSearchConfig(t)
	t.Setenv("FORGE_WEB_SEARCH_BACKEND", "tavily")
	t.Setenv("TAVILY_API_KEY", "tvly-key")

	var gotMethod, gotAuth string
	var gotBody struct {
		Query      string `json:"query"`
		MaxResults int    `json:"max_results"`
	}
	stubSearchBackendHTTP(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"results":[{"title":"Tavily hit","url":"https://example.com/tavily","content":"from tavily"}]}`)
	})

	out := runWebSearch(t, map[string]any{"query": "agent search", "limit": 3})
	if gotMethod != http.MethodPost || gotAuth != "Bearer tvly-key" {
		t.Fatalf("unexpected Tavily request: method=%q auth=%q", gotMethod, gotAuth)
	}
	if gotBody.Query != "agent search" || gotBody.MaxResults != 3 {
		t.Fatalf("unexpected Tavily body: %+v", gotBody)
	}
	if !strings.Contains(out, "# Web Search (tavily)") || !strings.Contains(out, "https://example.com/tavily") {
		t.Fatalf("Tavily result not parsed: %s", out)
	}
}

func TestBraveAndBingBackendParsing(t *testing.T) {
	t.Run("brave", func(t *testing.T) {
		isolateSearchConfig(t)
		t.Setenv("BRAVE_API_KEY", "brave-key")

		var gotHost, gotPath, gotToken, gotQuery string
		stubSearchBackendHTTP(t, func(w http.ResponseWriter, r *http.Request) {
			gotHost = r.Header.Get("X-Test-Original-Host")
			gotPath = r.URL.Path
			gotToken = r.Header.Get("X-Subscription-Token")
			gotQuery = r.URL.Query().Get("q")
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"web":{"results":[{"title":"Brave hit","url":"https://example.com/brave","description":"from brave"}]}}`)
		})

		out := runWebSearch(t, map[string]any{"query": "brave query"})
		if gotHost != "api.search.brave.com" || gotPath != "/res/v1/web/search" || gotToken != "brave-key" || gotQuery != "brave query" {
			t.Fatalf("unexpected Brave request: host=%q path=%q token=%q q=%q", gotHost, gotPath, gotToken, gotQuery)
		}
		if !strings.Contains(out, "# Web Search (brave)") || !strings.Contains(out, "https://example.com/brave") {
			t.Fatalf("Brave result not parsed: %s", out)
		}
	})

	t.Run("bing", func(t *testing.T) {
		isolateSearchConfig(t)
		t.Setenv("BING_API_KEY", "bing-key")

		var gotPath, gotKey string
		stubSearchBackendHTTP(t, func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotKey = r.Header.Get("Ocp-Apim-Subscription-Key")
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"webPages":{"value":[{"name":"Bing hit","url":"https://example.com/bing","snippet":"from bing"}]}}`)
		})

		out := runWebSearch(t, map[string]any{"query": "bing query"})
		if gotPath != "/v7.0/search" || gotKey != "bing-key" {
			t.Fatalf("unexpected Bing request: path=%q key=%q", gotPath, gotKey)
		}
		if !strings.Contains(out, "# Web Search (bing)") || !strings.Contains(out, "https://example.com/bing") {
			t.Fatalf("Bing result not parsed: %s", out)
		}
	})
}

func TestSearchChainFallsBackOnErrorAndEmpty(t *testing.T) {
	isolateSearchConfig(t)
	t.Setenv("FORGE_WEB_SEARCH_BACKEND", "searxng")
	t.Setenv("SEARXNG_URL", "https://searxng.example.com")
	t.Setenv("TAVILY_API_KEY", "tvly-key")

	t.Run("error then success", func(t *testing.T) {
		stubSearchBackendHTTP(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.Header.Get("X-Test-Original-Host") {
			case "searxng.example.com":
				http.Error(w, "upstream down", http.StatusBadGateway)
			case "api.tavily.com":
				_, _ = io.WriteString(w, `{"results":[{"title":"fallback hit","url":"https://example.com/fb","content":"ok"}]}`)
			default:
				t.Fatalf("unexpected backend host %q", r.Header.Get("X-Test-Original-Host"))
			}
		})

		out := runWebSearch(t, map[string]any{"query": "fallback"})
		if !strings.Contains(out, "# Web Search (tavily)") {
			t.Fatalf("expected tavily fallback, got: %s", out)
		}
		if !strings.Contains(out, "已跳过：searxng") || !strings.Contains(out, "HTTP 502") {
			t.Fatalf("degradation detail missing: %s", out)
		}
	})

	t.Run("empty then success", func(t *testing.T) {
		stubSearchBackendHTTP(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.Header.Get("X-Test-Original-Host") {
			case "searxng.example.com":
				_, _ = io.WriteString(w, `{"results":[]}`)
			case "api.tavily.com":
				_, _ = io.WriteString(w, `{"results":[{"title":"after empty","url":"https://example.com/empty-fb","content":"ok"}]}`)
			default:
				t.Fatalf("unexpected backend host %q", r.Header.Get("X-Test-Original-Host"))
			}
		})

		out := runWebSearch(t, map[string]any{"query": "empty"})
		if !strings.Contains(out, "# Web Search (tavily)") || !strings.Contains(out, "searxng（未返回结果）") {
			t.Fatalf("expected empty-result degradation, got: %s", out)
		}
	})
}

func TestSearchChainAllFailReportsEveryBackend(t *testing.T) {
	isolateSearchConfig(t)
	t.Setenv("SEARXNG_URL", "https://searxng.example.com")
	t.Setenv("TAVILY_API_KEY", "tvly-key")
	t.Setenv("BRAVE_API_KEY", "brave-key")
	t.Setenv("BING_API_KEY", "bing-key")

	stubSearchBackendHTTP(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	})

	res, err := newWebSearchTool(searchConfig(t)).fn(context.Background(), map[string]any{"query": "everything down"})
	if err != nil {
		t.Fatalf("web_search returned Go error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected tool error result, got %+v", res)
	}
	for _, want := range []string{"全部搜索后端失败", "searxng", "tavily", "brave", "bing", "duckduckgo", "HTTP 500"} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("error must mention %q: %s", want, res.Content)
		}
	}
}

func TestSearchChainExplicitBackendWithoutCredentials(t *testing.T) {
	isolateSearchConfig(t)
	t.Setenv("FORGE_WEB_SEARCH_BACKEND", "tavily")

	stubSearchBackendHTTP(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	})

	res, err := newWebSearchTool(searchConfig(t)).fn(context.Background(), map[string]any{"query": "no key"})
	if err != nil {
		t.Fatalf("web_search returned Go error: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "缺少 TAVILY_API_KEY") {
		t.Fatalf("expected missing credential detail, got: %+v", res)
	}
}

func TestWebSearchZeroConfigUsesDuckDuckGo(t *testing.T) {
	isolateSearchConfig(t)

	var gotHost, gotPath string
	stubSearchBackendHTTP(t, func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Header.Get("X-Test-Original-Host")
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<div class="result">
			<a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgo.dev%2Fdoc%2F">Go <b>Documentation</b></a>
			<a class="result__snippet">Official Go &amp; stdlib docs.</a>
		</div>`)
	})

	out := runWebSearch(t, map[string]any{"query": "go"})
	if gotHost != "html.duckduckgo.com" || gotPath != "/html/" {
		t.Fatalf("unexpected DuckDuckGo request: host=%q path=%q", gotHost, gotPath)
	}
	if !strings.Contains(out, "# Web Search (duckduckgo)") || !strings.Contains(out, "https://go.dev/doc/") {
		t.Fatalf("zero-config DDG search failed: %s", out)
	}
}

func TestGuardedSearchRequestRejectsSSRF(t *testing.T) {
	cases := []struct {
		url  string
		want string
	}{
		{"http://127.0.0.1:8080/search", "内网"},
		{"http://localhost/search", "内网"},
		{"http://10.1.2.3/search", "内网"},
		{"http://169.254.169.254/latest/meta-data/", "内网"},
		{"http://192.168.0.1/", "内网"},
		{"http://[::1]/search", "内网"},
		{"file:///etc/passwd", "无效"},
		{"http:///missing-host", "无效"},
	}
	for _, tc := range cases {
		_, err := guardedSearchRequest(context.Background(), searchRequest{Method: http.MethodGet, URL: tc.url})
		if err == nil {
			t.Fatalf("%s must be rejected", tc.url)
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: expected %q in error, got %v", tc.url, tc.want, err)
		}
	}

}

func TestSearXNGPrivateOriginOptIn(t *testing.T) {
	isolateSearchConfig(t)
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"results":[{"title":"local","url":"https://example.com/local","content":"self-hosted"}]}`)
	}))
	defer srv.Close()

	// Without the opt-in the guarded fetch rejects the loopback origin before
	// any connection is made.
	if _, err := runSearXNGSearch(context.Background(), "q", srv.URL, "", false, 3); err == nil || !strings.Contains(err.Error(), "拒绝访问内网地址") {
		t.Fatalf("expected SSRF rejection without opt-in, got %v", err)
	}
	if requests != 0 {
		t.Fatalf("private SearXNG must not be contacted without opt-in, got %d requests", requests)
	}

	// With the opt-in the explicitly configured origin is reachable.
	cfg := &config.Config{
		WebSearchBackend:    config.WebSearchSearXNG,
		SearXNGURL:          srv.URL,
		SearXNGAllowPrivate: true,
	}
	res, err := newWebSearchTool(cfg).fn(context.Background(), map[string]any{"query": "self hosted"})
	if err != nil {
		t.Fatalf("web_search returned Go error: %v", err)
	}
	if res.IsError || !strings.Contains(res.Content, "# Web Search (searxng)") || !strings.Contains(res.Content, "self-hosted") {
		t.Fatalf("opt-in SearXNG should succeed: %+v", res)
	}
	if requests != 1 {
		t.Fatalf("expected exactly one request to the opted-in server, got %d", requests)
	}

	// The opt-in is origin-scoped: another private origin stays blocked.
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer other.Close()
	_, err = guardedSearchRequest(context.Background(), searchRequest{
		URL:                other.URL,
		AllowPrivateOrigin: srv.URL,
	})
	if err == nil || !strings.Contains(err.Error(), "拒绝访问内网地址") {
		t.Fatalf("opt-in must not cover a different origin, got %v", err)
	}
}

func TestSearXNGPrivateOptInStillRejectsRedirects(t *testing.T) {
	isolateSearchConfig(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/moved", http.StatusFound)
	}))
	defer srv.Close()

	_, err := runSearXNGSearch(context.Background(), "q", srv.URL, "", true, 3)
	if err == nil || !strings.Contains(err.Error(), "拒绝重定向到内网地址") {
		t.Fatalf("private SearXNG redirects must stay blocked, got %v", err)
	}
}

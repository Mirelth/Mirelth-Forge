package mcpext

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

// OAuthSettings configures the authorization-code + PKCE flow for an HTTP MCP
// server. ClientSecret is optional: MCP clients are public clients by default.
type OAuthSettings struct {
	ClientID         string   `json:"clientId"`
	ClientSecret     string   `json:"clientSecret,omitempty"`
	AuthorizationURL string   `json:"authorizationUrl"`
	TokenURL         string   `json:"tokenUrl"`
	Scopes           []string `json:"scopes,omitempty"`
	RedirectURL      string   `json:"redirectUrl,omitempty"`
	Resource         string   `json:"resource,omitempty"`
}

// OAuthToken is a persisted bearer token set for one MCP server.
type OAuthToken struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken,omitempty"`
	TokenType    string `json:"tokenType,omitempty"`
	Scope        string `json:"scope,omitempty"`
	ExpiresAt    int64  `json:"expiresAt,omitempty"` // Unix milliseconds
}

// Expired reports whether the access token is past (or within 30s of) expiry.
func (t OAuthToken) Expired(now time.Time) bool {
	if t.AccessToken == "" {
		return true
	}
	if t.ExpiresAt <= 0 {
		return false
	}
	return now.Add(30*time.Second).UnixMilli() >= t.ExpiresAt
}

func oauthTokenPath(dataDir string) string {
	return filepath.Join(dataDir, "mcp-oauth-tokens.json")
}

func oauthTokenKey(server, serverURL string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(serverURL))))
	return server + "|" + base64.RawURLEncoding.EncodeToString(sum[:12])
}

// LoadOAuthToken returns the stored token for a server URL, if any.
func LoadOAuthToken(dataDir, server, serverURL string) (OAuthToken, bool) {
	if strings.TrimSpace(dataDir) == "" {
		return OAuthToken{}, false
	}
	raw, err := os.ReadFile(oauthTokenPath(dataDir))
	if err != nil {
		return OAuthToken{}, false
	}
	var m map[string]OAuthToken
	if json.Unmarshal(raw, &m) != nil {
		return OAuthToken{}, false
	}
	tok, ok := m[oauthTokenKey(server, serverURL)]
	return tok, ok && tok.AccessToken != ""
}

// SaveOAuthToken persists a token with 0600 permissions.
func SaveOAuthToken(dataDir, server, serverURL string, tok OAuthToken) error {
	if strings.TrimSpace(dataDir) == "" {
		return fmt.Errorf("未设置 DataDir，无法保存 OAuth token")
	}
	if strings.TrimSpace(tok.AccessToken) == "" {
		return fmt.Errorf("OAuth token 为空")
	}
	m := map[string]OAuthToken{}
	if raw, err := os.ReadFile(oauthTokenPath(dataDir)); err == nil {
		_ = json.Unmarshal(raw, &m)
	}
	if m == nil {
		m = map[string]OAuthToken{}
	}
	m[oauthTokenKey(server, serverURL)] = tok
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(oauthTokenPath(dataDir), append(raw, '\n'), 0o600)
}

func validateOAuthEndpoint(raw, label string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return fmt.Errorf("%s 无效：%s", label, raw)
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && isLoopbackURL(u)) {
		return fmt.Errorf("%s 必须使用 HTTPS（本机回环地址除外）：%s", label, raw)
	}
	return nil
}

func isLoopbackURL(u *url.URL) bool {
	h := strings.ToLower(u.Hostname())
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func randomURLSafe(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// BuildOAuthAuthorizationURL creates the authorization-code URL with PKCE S256.
func BuildOAuthAuthorizationURL(settings OAuthSettings, redirectURL, state, verifier, resource string) (string, error) {
	if err := validateOAuthEndpoint(settings.AuthorizationURL, "authorizationUrl"); err != nil {
		return "", err
	}
	if strings.TrimSpace(settings.ClientID) == "" {
		return "", fmt.Errorf("OAuth clientId 不能为空")
	}
	if strings.TrimSpace(state) == "" || strings.TrimSpace(verifier) == "" {
		return "", fmt.Errorf("OAuth state/verifier 不能为空")
	}
	challenge := sha256.Sum256([]byte(verifier))
	u, err := url.Parse(settings.AuthorizationURL)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", settings.ClientID)
	q.Set("redirect_uri", redirectURL)
	q.Set("state", state)
	q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(challenge[:]))
	q.Set("code_challenge_method", "S256")
	if len(settings.Scopes) > 0 {
		q.Set("scope", strings.Join(settings.Scopes, " "))
	}
	if strings.TrimSpace(resource) != "" {
		q.Set("resource", resource)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

type oauthTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	Scope        string `json:"scope"`
	ExpiresIn    int64  `json:"expires_in"`
	Error        string `json:"error"`
	ErrorDesc    string `json:"error_description"`
}

func postOAuthToken(ctx context.Context, settings OAuthSettings, form url.Values, resource string) (OAuthToken, error) {
	if err := validateOAuthEndpoint(settings.TokenURL, "tokenUrl"); err != nil {
		return OAuthToken{}, err
	}
	form.Set("client_id", settings.ClientID)
	if settings.ClientSecret != "" {
		form.Set("client_secret", settings.ClientSecret)
	}
	if strings.TrimSpace(resource) != "" {
		form.Set("resource", resource)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, settings.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return OAuthToken{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return OAuthToken{}, fmt.Errorf("OAuth token 请求失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out oauthTokenResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return OAuthToken{}, fmt.Errorf("解析 OAuth token 响应失败：%w（HTTP %s）", err, resp.Status)
	}
	if resp.StatusCode != http.StatusOK || out.AccessToken == "" {
		msg := strings.TrimSpace(out.Error + " " + out.ErrorDesc)
		if msg == "" {
			msg = strings.TrimSpace(string(raw))
		}
		return OAuthToken{}, fmt.Errorf("OAuth token 交换失败：%s：%s", resp.Status, msg)
	}
	tok := OAuthToken{
		AccessToken:  out.AccessToken,
		RefreshToken: out.RefreshToken,
		TokenType:    out.TokenType,
		Scope:        out.Scope,
	}
	if tok.TokenType == "" {
		tok.TokenType = "Bearer"
	}
	if out.ExpiresIn > 0 {
		tok.ExpiresAt = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second).UnixMilli()
	}
	return tok, nil
}

// ExchangeOAuthCode swaps an authorization code for tokens using PKCE.
func ExchangeOAuthCode(ctx context.Context, settings OAuthSettings, code, redirectURL, verifier, resource string) (OAuthToken, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURL},
		"code_verifier": {verifier},
	}
	return postOAuthToken(ctx, settings, form, resource)
}

// RefreshOAuthToken obtains a new access token from a refresh token.
func RefreshOAuthToken(ctx context.Context, settings OAuthSettings, refreshToken, resource string) (OAuthToken, error) {
	if strings.TrimSpace(refreshToken) == "" {
		return OAuthToken{}, fmt.Errorf("没有可用的 refresh_token")
	}
	return postOAuthToken(ctx, settings, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	}, resource)
}

func openBrowser(rawURL string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", rawURL)
	case "darwin":
		cmd = exec.Command("open", rawURL)
	default:
		cmd = exec.Command("xdg-open", rawURL)
	}
	_ = cmd.Start()
	if cmd.Process != nil {
		go func() { _ = cmd.Wait() }()
	}
}

// browserOpener launches the authorization URL; tests replace it.
var browserOpener = openBrowser

// RunOAuthFlow performs the authorization-code + PKCE flow for a named MCP
// server, binds a loopback callback listener, stores the token, and prints the
// verification URL for headless environments.
func RunOAuthFlow(ctx context.Context, cfg config.Config, server string, out io.Writer) error {
	servers := LoadServers(cfg)
	sc, ok := servers[server]
	if !ok {
		return fmt.Errorf("未找到 MCP 服务器 %q（检查 mcp.json 并确认项目文件已信任）", server)
	}
	if sc.URL == "" {
		return fmt.Errorf("MCP 服务器 %q 是 stdio 服务器（缺少 url），无需 OAuth 登录", server)
	}
	if sc.OAuth == nil {
		return fmt.Errorf("MCP 服务器 %q 没有 oauth 配置：请在 mcp.json 补充 oauth.authorizationUrl / tokenUrl / clientId（也可用 mcp_add_server 的 oauth 参数写入）", server)
	}
	settings := *sc.OAuth
	redirect := strings.TrimSpace(settings.RedirectURL)
	if redirect == "" {
		redirect = "http://127.0.0.1:8765/callback"
	}
	ru, err := url.Parse(redirect)
	if err != nil || ru.Host == "" {
		return fmt.Errorf("OAuth redirectUrl 无效：%s", redirect)
	}
	if !isLoopbackURL(ru) {
		return fmt.Errorf("OAuth redirectUrl 必须使用 127.0.0.1/localhost 回环地址：%s", redirect)
	}
	resource := strings.TrimSpace(settings.Resource)
	if resource == "" {
		resource = sc.URL
	}

	state, err := randomURLSafe(24)
	if err != nil {
		return err
	}
	verifier, err := randomURLSafe(48)
	if err != nil {
		return err
	}
	authURL, err := BuildOAuthAuthorizationURL(settings, redirect, state, verifier, resource)
	if err != nil {
		return err
	}

	ln, err := net.Listen("tcp", ru.Host)
	if err != nil {
		return fmt.Errorf("无法监听 OAuth 回调地址 %s：%w（可修改 oauth.redirectUrl）", ru.Host, err)
	}
	defer ln.Close()
	callbackPath := ru.Path
	if callbackPath == "" {
		callbackPath = "/callback"
	}

	type callbackResult struct {
		code string
		err  error
	}
	resultCh := make(chan callbackResult, 1)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second}
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != callbackPath {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		if e := q.Get("error"); e != "" {
			desc := q.Get("error_description")
			fmt.Fprintf(w, "授权失败：%s %s\n可以关闭此页面。", e, desc)
			resultCh <- callbackResult{err: fmt.Errorf("授权被拒绝：%s %s", e, desc)}
			return
		}
		if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
			http.Error(w, "state 校验失败", http.StatusBadRequest)
			resultCh <- callbackResult{err: fmt.Errorf("OAuth state 校验失败（可能存在 CSRF）")}
			return
		}
		code := q.Get("code")
		if code == "" {
			http.Error(w, "缺少 code", http.StatusBadRequest)
			resultCh <- callbackResult{err: fmt.Errorf("OAuth 回调缺少 code")}
			return
		}
		fmt.Fprintln(w, "授权成功，可以关闭此页面返回 Forge。")
		resultCh <- callbackResult{code: code}
	})
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	fmt.Fprintf(out, "请在浏览器完成 %s 的 OAuth 授权。\n如果浏览器没有自动打开，请访问：\n%s\n", server, authURL)
	browserOpener(authURL)
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	var cb callbackResult
	select {
	case cb = <-resultCh:
	case <-waitCtx.Done():
		return fmt.Errorf("等待 OAuth 回调超时（5 分钟），请重试 `forge mcp auth %s`", server)
	}
	if cb.err != nil {
		return cb.err
	}
	tok, err := ExchangeOAuthCode(ctx, settings, cb.code, redirect, verifier, resource)
	if err != nil {
		return err
	}
	if err := SaveOAuthToken(cfg.DataDir, server, sc.URL, tok); err != nil {
		return err
	}
	fmt.Fprintf(out, "✓ 已保存 %s 的 OAuth token（%s）\n", server, oauthTokenPath(cfg.DataDir))
	return nil
}

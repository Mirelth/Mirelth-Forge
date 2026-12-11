package mcpext

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func TestBuildOAuthAuthorizationURLPKCE(t *testing.T) {
	settings := OAuthSettings{
		ClientID:         "client-123",
		AuthorizationURL: "https://auth.example.com/authorize",
		TokenURL:         "https://auth.example.com/token",
		Scopes:           []string{"mcp.read", "mcp.write"},
	}
	raw, err := BuildOAuthAuthorizationURL(settings, "http://127.0.0.1:8765/callback", "state-xyz", "verifier-abc", "https://mcp.example.com")
	if err != nil {
		t.Fatalf("BuildOAuthAuthorizationURL: %v", err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("response_type") != "code" || q.Get("client_id") != "client-123" {
		t.Errorf("query = %v", q)
	}
	if q.Get("scope") != "mcp.read mcp.write" || q.Get("state") != "state-xyz" {
		t.Errorf("scope/state = %q/%q", q.Get("scope"), q.Get("state"))
	}
	if q.Get("code_challenge_method") != "S256" {
		t.Errorf("challenge method = %q", q.Get("code_challenge_method"))
	}
	want := sha256.Sum256([]byte("verifier-abc"))
	if q.Get("code_challenge") != base64.RawURLEncoding.EncodeToString(want[:]) {
		t.Errorf("code_challenge = %q, want S256(verifier)", q.Get("code_challenge"))
	}
	if q.Get("resource") != "https://mcp.example.com" {
		t.Errorf("resource = %q", q.Get("resource"))
	}
	if _, err := BuildOAuthAuthorizationURL(OAuthSettings{ClientID: "c", AuthorizationURL: "http://evil.example.com/a"}, "http://127.0.0.1/cb", "s", "v", ""); err == nil {
		t.Fatal("plain HTTP authorization endpoint should be rejected")
	}
}

func TestOAuthTokenStoreAndExpiry(t *testing.T) {
	dir := t.TempDir()
	tok := OAuthToken{AccessToken: "access-1", RefreshToken: "refresh-1", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}
	if err := SaveOAuthToken(dir, "srv", "https://mcp.example.com", tok); err != nil {
		t.Fatalf("SaveOAuthToken: %v", err)
	}
	got, ok := LoadOAuthToken(dir, "srv", "https://mcp.example.com")
	if !ok || got.AccessToken != "access-1" || got.RefreshToken != "refresh-1" {
		t.Fatalf("LoadOAuthToken = %+v, %v", got, ok)
	}
	if got.Expired(time.Now()) {
		t.Fatal("fresh token should not be expired")
	}
	if !(OAuthToken{AccessToken: "x", ExpiresAt: time.Now().Add(-time.Minute).UnixMilli()}).Expired(time.Now()) {
		t.Fatal("past token should be expired")
	}
	if _, ok := LoadOAuthToken(dir, "srv", "https://other.example.com"); ok {
		t.Fatal("token leaked across server URLs")
	}
}

func TestExchangeAndRefreshOAuthCode(t *testing.T) {
	var gotForm url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		gotForm = r.PostForm
		if r.PostForm.Get("grant_type") == "refresh_token" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "access-2", "refresh_token": "refresh-2", "token_type": "Bearer", "expires_in": 3600,
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "access-1", "refresh_token": "refresh-1", "token_type": "Bearer", "expires_in": 60,
		})
	}))
	defer srv.Close()
	settings := OAuthSettings{ClientID: "client", AuthorizationURL: srv.URL + "/authorize", TokenURL: srv.URL + "/token", ClientSecret: "secret"}

	tok, err := ExchangeOAuthCode(context.Background(), settings, "code-1", "http://127.0.0.1:8765/callback", "verifier-1", "https://mcp.example.com")
	if err != nil {
		t.Fatalf("ExchangeOAuthCode: %v", err)
	}
	if tok.AccessToken != "access-1" || tok.RefreshToken != "refresh-1" || tok.ExpiresAt <= time.Now().UnixMilli() {
		t.Fatalf("token = %+v", tok)
	}
	if gotForm.Get("code_verifier") != "verifier-1" || gotForm.Get("client_secret") != "secret" || gotForm.Get("resource") != "https://mcp.example.com" {
		t.Errorf("exchange form = %v", gotForm)
	}

	tok, err = RefreshOAuthToken(context.Background(), settings, "refresh-1", "https://mcp.example.com")
	if err != nil {
		t.Fatalf("RefreshOAuthToken: %v", err)
	}
	if tok.AccessToken != "access-2" || gotForm.Get("grant_type") != "refresh_token" {
		t.Fatalf("refreshed token = %+v, form=%v", tok, gotForm)
	}
}

func reservePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestRunOAuthFlowEndToEnd(t *testing.T) {
	var gotVerifier string
	mux := http.NewServeMux()
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256" {
			http.Error(w, "missing pkce", http.StatusBadRequest)
			return
		}
		redirect := q.Get("redirect_uri")
		state := q.Get("state")
		http.Redirect(w, r, redirect+"?code=auth-code&state="+url.QueryEscape(state), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotVerifier = r.PostForm.Get("code_verifier")
		if r.PostForm.Get("code") != "auth-code" {
			http.Error(w, "bad code", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "flow-access", "refresh_token": "flow-refresh", "token_type": "Bearer", "expires_in": 3600,
		})
	})
	authSrv := httptest.NewServer(mux)
	defer authSrv.Close()

	dataDir := t.TempDir()
	cwd := t.TempDir()
	port := reservePort(t)
	redirect := fmt.Sprintf("http://127.0.0.1:%d/callback", port)
	serverURL := "https://mcp.example.com/rpc"
	mcpJSON := fmt.Sprintf(`{"servers":{"remote":{"url":%q,"oauth":{"clientId":"client-1","authorizationUrl":%q,"tokenUrl":%q,"redirectUrl":%q,"scopes":["mcp.read"]}}}}`,
		serverURL, authSrv.URL+"/authorize", authSrv.URL+"/token", redirect)
	if err := os.WriteFile(filepath.Join(dataDir, "mcp.json"), []byte(mcpJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	oldOpener := browserOpener
	browserOpener = func(raw string) {
		go func() {
			client := &http.Client{Timeout: 5 * time.Second}
			if resp, err := client.Get(raw); err == nil {
				_ = resp.Body.Close()
			}
		}()
	}
	defer func() { browserOpener = oldOpener }()

	cfg := config.Config{DataDir: dataDir, Cwd: cwd}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var out strings.Builder
	if err := RunOAuthFlow(ctx, cfg, "remote", &out); err != nil {
		t.Fatalf("RunOAuthFlow: %v\noutput: %s", err, out.String())
	}
	if gotVerifier == "" {
		t.Fatal("token endpoint never received code_verifier")
	}
	tok, ok := LoadOAuthToken(dataDir, "remote", serverURL)
	if !ok || tok.AccessToken != "flow-access" || tok.RefreshToken != "flow-refresh" {
		t.Fatalf("stored token = %+v, %v", tok, ok)
	}
	if !strings.Contains(out.String(), "authorizationUrl") && !strings.Contains(out.String(), authSrv.URL) {
		t.Logf("flow output: %s", out.String())
	}
}

package mcpext

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

var mcpServerNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// ValidateServerConfig rejects malformed or unsafe MCP server definitions before
// they are written to mcp.json.
func ValidateServerConfig(sc ServerConfig) error {
	command := strings.TrimSpace(sc.Command)
	rawURL := strings.TrimSpace(sc.URL)
	if command == "" && rawURL == "" {
		return fmt.Errorf("MCP 服务器需要 command（stdio）或 url（远程）")
	}
	if command != "" && rawURL != "" {
		return fmt.Errorf("MCP 服务器不能同时设置 command 与 url")
	}
	if strings.ContainsAny(command, "\x00\r\n") {
		return fmt.Errorf("MCP command 含非法字符")
	}
	for _, arg := range sc.Args {
		if strings.ContainsRune(arg, 0) {
			return fmt.Errorf("MCP args 含 NUL 字符")
		}
	}
	for key, value := range sc.Env {
		if strings.TrimSpace(key) == "" || strings.ContainsAny(key, "=\x00\r\n") {
			return fmt.Errorf("MCP env 变量名无效：%q", key)
		}
		if strings.ContainsRune(value, 0) {
			return fmt.Errorf("MCP env %s 含 NUL 字符", key)
		}
	}
	for key := range sc.Headers {
		if strings.TrimSpace(key) == "" || strings.ContainsAny(key, ":\x00\r\n") {
			return fmt.Errorf("MCP header 名称无效：%q", key)
		}
	}
	if rawURL != "" {
		u, err := url.Parse(rawURL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("MCP url 无效：%s", rawURL)
		}
		if u.Scheme == "http" && !isLoopbackURL(u) {
			return fmt.Errorf("MCP url 必须使用 HTTPS（本机回环地址除外）：%s", rawURL)
		}
	}
	switch strings.ToLower(strings.TrimSpace(sc.Trust)) {
	case "", "read", "all":
	default:
		return fmt.Errorf("MCP trust 只能是 read 或 all")
	}
	if sc.OAuth != nil {
		if rawURL == "" {
			return fmt.Errorf("OAuth 仅适用于带 url 的 MCP 服务器")
		}
		if strings.TrimSpace(sc.OAuth.ClientID) == "" {
			return fmt.Errorf("OAuth clientId 不能为空")
		}
		if err := validateOAuthEndpoint(sc.OAuth.AuthorizationURL, "authorizationUrl"); err != nil {
			return err
		}
		if err := validateOAuthEndpoint(sc.OAuth.TokenURL, "tokenUrl"); err != nil {
			return err
		}
		if redir := strings.TrimSpace(sc.OAuth.RedirectURL); redir != "" {
			ru, err := url.Parse(redir)
			if err != nil || ru.Host == "" || !isLoopbackURL(ru) {
				return fmt.Errorf("OAuth redirectUrl 必须使用回环地址：%s", redir)
			}
		}
	}
	return nil
}

// UpsertServer writes or replaces one server in the global or project mcp.json.
// The project file stays untrusted until /mcp-trust (or TrustProject) records
// its new SHA-256, so a written entry is visible but not executed automatically.
func UpsertServer(cfg config.Config, scope, name string, sc ServerConfig) (string, error) {
	name = strings.TrimSpace(name)
	if !mcpServerNameRe.MatchString(name) {
		return "", fmt.Errorf("非法的 MCP 服务器名 %q（字母/数字开头，允许 - _）", name)
	}
	if err := ValidateServerConfig(sc); err != nil {
		return "", err
	}
	scope = strings.ToLower(strings.TrimSpace(scope))
	var file string
	switch scope {
	case "", "global", "user":
		file = globalFile(cfg)
	case "project", "local":
		file = projectFile(cfg)
	default:
		return "", fmt.Errorf("未知 scope %q（支持 global / project）", scope)
	}

	doc := map[string]json.RawMessage{}
	if raw, err := os.ReadFile(file); err == nil {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return "", fmt.Errorf("%s 解析失败，拒绝覆盖：%w", file, err)
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	servers := map[string]ServerConfig{}
	if rawServers, ok := doc["servers"]; ok {
		if err := json.Unmarshal(rawServers, &servers); err != nil {
			return "", fmt.Errorf("%s 的 servers 字段无效，拒绝覆盖：%w", file, err)
		}
	}
	if servers == nil {
		servers = map[string]ServerConfig{}
	}
	servers[name] = sc
	rawServers, err := json.Marshal(servers)
	if err != nil {
		return "", err
	}
	doc["servers"] = rawServers
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return "", err
	}
	return file, writeMCPServerFile(file, append(out, '\n'))
}

func writeMCPServerFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

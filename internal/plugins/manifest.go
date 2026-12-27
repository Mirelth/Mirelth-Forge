package plugins

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// A unified plugin manifest (`forge.plugin.json`) extends the WASM-only plugin
// format with Agent Skills, slash commands, MCP server definitions and a
// restricted system-prompt fragment. Manifests are classified into three trust
// tiers:
//
//   - official: signed by a key shipped inside the binary;
//   - custom:   signed by a user-added marketplace key (e.g. a pinned index);
//   - local:    unsigned or signed by an unknown key. Installation and runtime
//     expose an explicit warning.
//
// WASM artifacts keep using the signed-index flow in plugins.go; manifests are
// additive and never bypass signature checks for WASM code.
const (
	ManifestFile       = "forge.plugin.json"
	ManifestRecordExt  = ".plugin.json"
	maxManifestBytes   = 256 << 10
	MaxPluginPromptLen = 4000
	maxManifestEntries = 128
)

// OfficialManifestKeyB64 is the built-in Ed25519 public key that signs
// official plugin manifests. The matching private key is held by the release
// pipeline and is never present in the repository.
const OfficialManifestKeyB64 = "dTgR9FWqbUwRhFlPUXlN7ejFUaqIRktlyNzgcXHdTHY="

// TrustLevel is the trust classification of an installed plugin manifest.
type TrustLevel string

const (
	TrustOfficial TrustLevel = "official"
	TrustCustom   TrustLevel = "custom"
	TrustLocal    TrustLevel = "local"
)

// ParseTrustLevel normalizes a trust label, returning "" for unknown values.
func ParseTrustLevel(raw string) TrustLevel {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(TrustOfficial):
		return TrustOfficial
	case string(TrustCustom):
		return TrustCustom
	case string(TrustLocal):
		return TrustLocal
	default:
		return ""
	}
}

// Label renders a short user-facing trust label.
func (t TrustLevel) Label() string {
	switch t {
	case TrustOfficial:
		return "official（内置公钥签名）"
	case TrustCustom:
		return "custom（用户市场签名）"
	case TrustLocal:
		return "local（未签名，本地）"
	default:
		return string(t)
	}
}

// Warning is the explicit notice shown on install and at runtime for unsigned
// local plugins. Signed tiers return "".
func (t TrustLevel) Warning(name string) string {
	if t != TrustLocal {
		return ""
	}
	return fmt.Sprintf("插件 %s 为 local 未签名包：不受官方或自定义市场签名保护，仅在确认来源可信后使用。", name)
}

// ManifestMCPServer mirrors the mcp.json server shape so a plugin can bundle an
// MCP server definition without importing the MCP client package.
type ManifestMCPServer struct {
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Trust   string            `json:"trust,omitempty"`
	OAuth   *ManifestOAuth    `json:"oauth,omitempty"`
}

// ManifestOAuth carries the authorization-code + PKCE settings for an HTTP MCP
// server. It intentionally mirrors mcpext.OAuthSettings field-for-field.
type ManifestOAuth struct {
	ClientID         string   `json:"clientId,omitempty"`
	ClientSecret     string   `json:"clientSecret,omitempty"`
	AuthorizationURL string   `json:"authorizationUrl,omitempty"`
	TokenURL         string   `json:"tokenUrl,omitempty"`
	Scopes           []string `json:"scopes,omitempty"`
	RedirectURL      string   `json:"redirectUrl,omitempty"`
	Resource         string   `json:"resource,omitempty"`
}

// Manifest is the on-disk `forge.plugin.json` document.
type Manifest struct {
	Schema        int                          `json:"schema"`
	Name          string                       `json:"name"`
	Version       string                       `json:"version"`
	Description   string                       `json:"description,omitempty"`
	Skills        []string                     `json:"skills,omitempty"`
	SlashCommands []string                     `json:"slashCommands,omitempty"`
	MCPServers    map[string]ManifestMCPServer `json:"mcpServers,omitempty"`
	SystemPrompt  string                       `json:"systemPrompt,omitempty"`
	// BundleSHA256 covers every file under the referenced skills/slashCommands
	// trees (sorted relative path + size + content). It is part of the signed
	// payload, so an official/custom signature also covers skill content.
	BundleSHA256 string `json:"bundleSha256,omitempty"`
	Signature    string `json:"signature,omitempty"`
	PublicKey    string `json:"publicKey,omitempty"`
}

// ManifestInstallOptions controls InstallManifest.
type ManifestInstallOptions struct {
	// SourceDir is the directory holding forge.plugin.json (or the manifest
	// file itself).
	SourceDir string
	// DestDir is the plugin root (global: <dataDir>/plugins, project:
	// <cwd>/.forge/plugins).
	DestDir string
	// Scope labels the install record ("global" or "project").
	Scope string
	// DataDir persists custom marketplace keys so later loads can re-verify
	// custom-signed manifests.
	DataDir string
	// Trust overrides signature classification when the caller already
	// verified the manifest through a signed marketplace index.
	Trust        TrustLevel
	OfficialKeys [][]byte
	CustomKeys   [][]byte
	Force        bool
}

// ManifestInstallResult describes a successful manifest installation.
type ManifestInstallResult struct {
	Name            string
	Version         string
	Trust           TrustLevel
	Warning         string
	Path            string
	Skills          []string
	Commands        []string
	MCPServers      []string
	PromptChars     int
	ContentSHA256   string
	ContentVerified bool
}

// ManifestRecord is the install record used to list and load a plugin without
// trusting the mutable source tree again.
//
// On disk, Skills/SlashCmds are relative to the plugin directory. Loaders
// resolve them and overwrite the fields with absolute paths; absolute or
// out-of-tree entries are rejected.
type ManifestRecord struct {
	Schema      int        `json:"schema"`
	Name        string     `json:"name"`
	Version     string     `json:"version"`
	Description string     `json:"description,omitempty"`
	Trust       TrustLevel `json:"trust"`
	// DeclaredTrust is what the record claimed; Trust is the effective tier
	// after load-time signature and content verification.
	DeclaredTrust TrustLevel                   `json:"declaredTrust,omitempty"`
	Scope         string                       `json:"scope,omitempty"`
	Path          string                       `json:"path,omitempty"`
	Skills        []string                     `json:"skills,omitempty"`
	SlashCmds     []string                     `json:"slashCommands,omitempty"`
	MCPServers    map[string]ManifestMCPServer `json:"mcpServers,omitempty"`
	Prompt        string                       `json:"prompt,omitempty"`
	Signed        bool                         `json:"signed"`
	// ContentSHA256 is the install-time bundle hash of the referenced files.
	ContentSHA256 string `json:"contentSha256,omitempty"`
	// ContentVerified reports whether a signed manifest declared and matched
	// ContentSHA256.
	ContentVerified bool   `json:"contentVerified,omitempty"`
	Warning         string `json:"warning,omitempty"`
	InstalledAt     int64  `json:"installedAt,omitempty"`
}

// DefaultOfficialKeys returns the built-in official manifest verification keys.
func DefaultOfficialKeys() [][]byte {
	pub, err := base64.StdEncoding.DecodeString(OfficialManifestKeyB64)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return nil
	}
	return [][]byte{pub}
}

// ManifestPayload returns the canonical bytes covered by the manifest
// signature (the document without signature/publicKey).
func ManifestPayload(m *Manifest) ([]byte, error) {
	if m == nil {
		return nil, fmt.Errorf("插件清单为空")
	}
	cp := *m
	cp.Signature = ""
	cp.PublicKey = ""
	return json.Marshal(cp)
}

// SignManifest signs the manifest payload with an Ed25519 private key.
func SignManifest(m *Manifest, priv ed25519.PrivateKey) error {
	if m == nil || len(priv) != ed25519.PrivateKeySize {
		return fmt.Errorf("Ed25519 私钥无效")
	}
	payload, err := ManifestPayload(m)
	if err != nil {
		return err
	}
	sig := ed25519.Sign(priv, payload)
	m.Signature = base64.StdEncoding.EncodeToString(sig)
	m.PublicKey = base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey))
	return nil
}

// VerifyManifestSignature verifies the manifest against one public key.
func VerifyManifestSignature(m *Manifest, pub []byte) error {
	if m == nil {
		return fmt.Errorf("插件清单为空")
	}
	if len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("清单公钥无效")
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(m.Signature))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return fmt.Errorf("插件清单缺少有效签名")
	}
	payload, err := ManifestPayload(m)
	if err != nil {
		return err
	}
	if !ed25519.Verify(pub, payload, sig) {
		return fmt.Errorf("插件清单 Ed25519 验签失败")
	}
	return nil
}

// ClassifyManifest returns official/custom/local for m. Unsigned or
// unknown-key manifests classify as local; that is a warning, not an error.
func ClassifyManifest(m *Manifest, officialKeys, customKeys [][]byte) TrustLevel {
	if m == nil {
		return TrustLocal
	}
	if len(officialKeys) == 0 {
		officialKeys = DefaultOfficialKeys()
	}
	if declared, err := base64.StdEncoding.DecodeString(strings.TrimSpace(m.PublicKey)); err == nil && len(declared) == ed25519.PublicKeySize {
		// Only consider the key the manifest claims, then check it against the
		// trusted set. This keeps a signature from one tier from being
		// mislabelled by another tier's key list.
		for _, key := range officialKeys {
			if !bytesEqual(key, declared) {
				continue
			}
			if VerifyManifestSignature(m, key) == nil {
				return TrustOfficial
			}
		}
		for _, key := range customKeys {
			if !bytesEqual(key, declared) {
				continue
			}
			if VerifyManifestSignature(m, key) == nil {
				return TrustCustom
			}
		}
	}
	return TrustLocal
}

func validateManifest(m *Manifest) error {
	if m == nil {
		return fmt.Errorf("插件清单为空")
	}
	if !validPluginName(m.Name) {
		return fmt.Errorf("插件名 %q 含非法字符", m.Name)
	}
	if strings.TrimSpace(m.Version) == "" {
		return fmt.Errorf("插件 %s 缺少 version", m.Name)
	}
	if len(m.Skills) > maxManifestEntries || len(m.SlashCommands) > maxManifestEntries {
		return fmt.Errorf("插件 %s 的 skills/slashCommands 条目过多", m.Name)
	}
	if len(m.MCPServers) > maxManifestEntries {
		return fmt.Errorf("插件 %s 的 mcpServers 条目过多", m.Name)
	}
	for name, srv := range m.MCPServers {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("插件 %s 的 mcpServers 含空名称", m.Name)
		}
		if strings.TrimSpace(srv.Command) == "" && strings.TrimSpace(srv.URL) == "" {
			return fmt.Errorf("插件 %s 的 MCP 服务器 %s 缺少 command/url", m.Name, name)
		}
		if strings.TrimSpace(srv.Command) != "" && strings.TrimSpace(srv.URL) != "" {
			return fmt.Errorf("插件 %s 的 MCP 服务器 %s 不能同时设置 command 与 url", m.Name, name)
		}
		if rawURL := strings.TrimSpace(srv.URL); rawURL != "" {
			u, err := url.Parse(rawURL)
			if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
				return fmt.Errorf("插件 %s 的 MCP 服务器 %s url 无效：%s", m.Name, name, rawURL)
			}
			if u.Scheme == "http" && !isLoopbackHost(u.Hostname()) {
				return fmt.Errorf("插件 %s 的 MCP 服务器 %s 必须使用 HTTPS（本机回环地址除外）", m.Name, name)
			}
		}
	}
	return nil
}

// SanitizePluginPrompt strips NUL/control characters (keeping newlines and
// tabs) and caps the fragment at MaxPluginPromptLen runes.
func SanitizePluginPrompt(raw string) (string, bool) {
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r == '\r':
			b.WriteRune('\n')
		case r < 0x20 || r == 0x7f:
			continue
		default:
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	truncated := false
	runes := []rune(out)
	if len(runes) > MaxPluginPromptLen {
		out = strings.TrimSpace(string(runes[:MaxPluginPromptLen]))
		truncated = true
	}
	return out, truncated
}

// ComputeManifestBundleHash hashes all referenced skill/command files under
// root using the same canonical algorithm as install/load verification.
func ComputeManifestBundleHash(m *Manifest, root string) (string, error) {
	if m == nil {
		return "", fmt.Errorf("插件清单为空")
	}
	refs := append(append([]string{}, m.Skills...), m.SlashCommands...)
	return ComputeBundleHash(root, refs)
}

// ComputeBundleHash returns sha256 over every file under refs (sorted by
// relative path, including size). It resolves symlinks/junctions and rejects
// targets outside root.
func ComputeBundleHash(root string, refs []string) (string, error) {
	realRoot, err := resolvePathLinks(root)
	if err != nil {
		return "", fmt.Errorf("无法解析插件目录：%w", err)
	}
	files := map[string]string{}
	for _, ref := range refs {
		rel := strings.TrimSpace(ref)
		if rel == "" {
			return "", fmt.Errorf("插件引用路径不能为空")
		}
		abs, err := resolvePluginPath(realRoot, rel)
		if err != nil {
			return "", err
		}
		if err := collectBundleFiles(realRoot, abs, files, 0); err != nil {
			return "", err
		}
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, name := range names {
		abs := files[name]
		info, err := os.Stat(abs)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", name, info.Size())
		f, err := os.Open(abs)
		if err != nil {
			return "", err
		}
		if _, err := io.Copy(h, f); err != nil {
			_ = f.Close()
			return "", err
		}
		_ = f.Close()
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func collectBundleFiles(realRoot, path string, files map[string]string, depth int) error {
	if depth > 32 {
		return fmt.Errorf("插件资源目录层级过深：%s", path)
	}
	// Validate that every component still resolves inside root, but keep the
	// lexical path for the canonical name. In-root links therefore hash as
	// alias/... in the source tree and as alias/... in the installed tree,
	// where the link has been expanded to a real file/directory.
	resolved, err := resolvePathLinks(path)
	if err != nil {
		return err
	}
	if !withinRoot(realRoot, resolved) {
		return fmt.Errorf("插件引用路径经由 symlink 逃逸：%s", path)
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		rel, err := filepath.Rel(realRoot, path)
		if err != nil {
			return err
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return fmt.Errorf("插件引用路径越界：%s", path)
		}
		files[filepath.ToSlash(rel)] = path
		return nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := collectBundleFiles(realRoot, filepath.Join(path, e.Name()), files, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// LoadTrustedManifestKeys returns the custom marketplace keys pinned in
// <dataDir>/trusted-manifest-keys.json.
func LoadTrustedManifestKeys(dataDir string) [][]byte {
	if strings.TrimSpace(dataDir) == "" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, trustedManifestKeysFile))
	if err != nil {
		return nil
	}
	var doc struct {
		Keys []string `json:"keys"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	keys, err := TrustedKeysFromB64(doc.Keys)
	if err != nil {
		return nil
	}
	return keys
}

const trustedManifestKeysFile = "trusted-manifest-keys.json"

// SaveTrustedManifestKeys pins custom marketplace keys so custom-signed
// manifests can be re-verified at load time.
func SaveTrustedManifestKeys(dataDir string, keys [][]byte) error {
	if strings.TrimSpace(dataDir) == "" {
		return fmt.Errorf("未设置 DataDir，无法保存市场公钥")
	}
	seen := map[string]bool{}
	var list []string
	for _, key := range LoadTrustedManifestKeys(dataDir) {
		enc := base64.StdEncoding.EncodeToString(key)
		seen[enc] = true
		list = append(list, enc)
	}
	for _, key := range keys {
		if len(key) != ed25519.PublicKeySize {
			continue
		}
		enc := base64.StdEncoding.EncodeToString(key)
		if seen[enc] {
			continue
		}
		seen[enc] = true
		list = append(list, enc)
	}
	sort.Strings(list)
	raw, err := json.MarshalIndent(struct {
		Keys []string `json:"keys"`
	}{Keys: list}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	return writeAtomic(filepath.Join(dataDir, trustedManifestKeysFile), append(raw, '\n'))
}

func readManifestFile(path string) (*Manifest, []byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	if fi.IsDir() {
		path = filepath.Join(path, ManifestFile)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, fmt.Errorf("读取插件清单失败：%w", err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxManifestBytes+1))
	if err != nil {
		return nil, nil, err
	}
	if len(raw) > maxManifestBytes {
		return nil, nil, fmt.Errorf("插件清单超过 %d 字节限制", maxManifestBytes)
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, nil, fmt.Errorf("解析 %s 失败：%w", ManifestFile, err)
	}
	return &m, raw, nil
}

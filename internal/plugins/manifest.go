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
	"time"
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

func withinRoot(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "" {
		return err == nil
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

// resolvePluginPath confines rel to root and rejects both lexical escapes and
// symlink/junction escapes pointing outside root.
func resolvePluginPath(root, rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return "", fmt.Errorf("插件清单含空路径")
	}
	if filepath.IsAbs(rel) {
		return "", fmt.Errorf("插件清单路径必须为相对路径：%s", rel)
	}
	clean := filepath.Clean(rel)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("插件路径越界：%s", rel)
	}
	abs := filepath.Join(root, clean)
	if !withinRoot(root, abs) {
		return "", fmt.Errorf("插件路径越界：%s", rel)
	}
	realRoot, err := resolvePathLinks(root)
	if err != nil {
		return "", fmt.Errorf("无法解析插件目录：%w", err)
	}
	realTarget, err := resolvePathLinks(abs)
	if err != nil {
		return "", fmt.Errorf("无法解析插件路径 %s：%w", rel, err)
	}
	if !withinRoot(realRoot, realTarget) {
		return "", fmt.Errorf("插件路径经由 symlink 逃逸：%s", rel)
	}
	return abs, nil
}

// readLinkPath reports symlinks and Windows directory junctions. Go's
// EvalSymlinks does not resolve junctions, so Readlink is used explicitly.
func readLinkPath(path string) (string, bool) {
	target, err := os.Readlink(path)
	if err != nil {
		return "", false
	}
	return target, true
}

// resolvePathLinks resolves symlinks and junctions in every path component.
func resolvePathLinks(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return resolveLinkChain(abs, 0)
}

func resolveLinkChain(path string, depth int) (string, error) {
	if depth > 32 {
		return "", fmt.Errorf("符号链接/junction 层级过深：%s", path)
	}
	if target, ok := readLinkPath(path); ok {
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		return resolveLinkChain(filepath.Clean(target), depth+1)
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path, nil
	}
	resolvedParent, err := resolveLinkChain(parent, depth)
	if err != nil {
		return "", err
	}
	if resolvedParent == parent {
		return path, nil
	}
	return filepath.Join(resolvedParent, filepath.Base(path)), nil
}

// checkSymlinkEscapes rejects any symlink or junction in the source tree whose
// resolved target leaves the plugin root.
func checkSymlinkEscapes(root string) error {
	realRoot, err := resolvePathLinks(root)
	if err != nil {
		return fmt.Errorf("无法解析插件目录：%w", err)
	}
	return filepath.WalkDir(realRoot, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		target, linked := readLinkPath(p)
		if !linked {
			return nil
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(p), target)
		}
		resolved, err := resolvePathLinks(target)
		if err != nil {
			return fmt.Errorf("插件符号链接无法解析：%s", p)
		}
		if !withinRoot(realRoot, resolved) {
			rel, _ := filepath.Rel(realRoot, p)
			return fmt.Errorf("插件包含 symlink 逃逸，已拒绝：%s -> %s", filepath.ToSlash(rel), resolved)
		}
		if d.IsDir() {
			// Do not walk through an in-root junction; copyPluginDir follows it.
			return filepath.SkipDir
		}
		return nil
	})
}

func copyPluginTree(src, dst string) error {
	real, err := resolvePathLinks(src)
	if err != nil {
		return fmt.Errorf("解析插件资源失败：%s：%w", src, err)
	}
	info, err := os.Stat(real)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return copyPluginFile(real, dst)
	}
	return copyPluginDir(real, dst, 0)
}

// copyPluginDir follows in-root symlinks/junctions (validated by
// checkSymlinkEscapes) instead of recreating them, so the installed tree has no
// links that can point outside the plugin.
func copyPluginDir(src, dst string, depth int) error {
	if depth > 32 {
		return fmt.Errorf("插件资源目录层级过深（可能存在符号链接循环）：%s", src)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	for _, e := range entries {
		srcPath := filepath.Join(src, e.Name())
		dstPath := filepath.Join(dst, e.Name())
		resolved, err := resolvePathLinks(srcPath)
		if err != nil {
			return fmt.Errorf("解析插件资源失败：%s：%w", srcPath, err)
		}
		info, err := os.Stat(resolved)
		if err != nil {
			return err
		}
		if info.IsDir() {
			if err := copyPluginDir(resolved, dstPath, depth+1); err != nil {
				return err
			}
			continue
		}
		if err := copyPluginFile(resolved, dstPath); err != nil {
			return err
		}
	}
	return nil
}

func copyPluginFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// InstallManifest validates and installs a forge.plugin.json package into
// DestDir/<name>, writing a trust-stamped install record. It refuses lexical
// path escapes and symlinks whose target leaves the source tree.
func InstallManifest(opts ManifestInstallOptions) (*ManifestInstallResult, error) {
	if strings.TrimSpace(opts.DestDir) == "" {
		return nil, fmt.Errorf("缺少插件安装目录")
	}
	src := strings.TrimSpace(opts.SourceDir)
	if src == "" {
		return nil, fmt.Errorf("缺少插件源目录")
	}
	srcInfo, err := os.Stat(src)
	if err != nil {
		return nil, fmt.Errorf("插件源目录不可用：%w", err)
	}
	sourceRoot := src
	if !srcInfo.IsDir() {
		sourceRoot = filepath.Dir(src)
	}
	m, manifestRaw, err := readManifestFile(src)
	if err != nil {
		return nil, err
	}
	if err := validateManifest(m); err != nil {
		return nil, err
	}
	if err := checkSymlinkEscapes(sourceRoot); err != nil {
		return nil, err
	}
	bundleHash, err := ComputeManifestBundleHash(m, sourceRoot)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(m.BundleSHA256) != "" && !strings.EqualFold(strings.TrimSpace(m.BundleSHA256), bundleHash) {
		return nil, fmt.Errorf("插件 %s bundleSha256 校验失败（清单 %s，实际 %s）", m.Name, m.BundleSHA256, bundleHash)
	}

	trust := opts.Trust
	if trust != "" && trust != TrustOfficial && trust != TrustCustom && trust != TrustLocal {
		return nil, fmt.Errorf("未知信任级别：%s", trust)
	}
	if trust == "" {
		trust = ClassifyManifest(m, opts.OfficialKeys, opts.CustomKeys)
	} else if trust == TrustOfficial || trust == TrustCustom {
		keys := opts.OfficialKeys
		if trust == TrustCustom {
			keys = opts.CustomKeys
		}
		verified := false
		for _, key := range keys {
			if VerifyManifestSignature(m, key) == nil {
				verified = true
				break
			}
		}
		if !verified {
			return nil, fmt.Errorf("插件清单未被声明为 %s 的可信公钥签名", trust)
		}
	}
	declaredTrust := trust
	var trustNotes []string
	// A signed manifest must also cover content; otherwise the signature only
	// protects JSON metadata and a swapped skill file would keep the tier.
	if (trust == TrustOfficial || trust == TrustCustom) && strings.TrimSpace(m.BundleSHA256) == "" {
		trust = TrustLocal
		trustNotes = append(trustNotes, "清单签名未覆盖技能/命令内容（缺少 bundleSha256），已降级 local")
	}
	if trust == TrustLocal {
		trustNotes = append(trustNotes, TrustLocal.Warning(m.Name))
	}
	if strings.TrimSpace(m.BundleSHA256) == "" {
		trustNotes = append(trustNotes, "清单未声明 bundleSha256：安装时记录内容哈希，后续篡改将降级 local")
	}

	byName := filepath.Join(opts.DestDir, m.Name)
	if _, err := os.Stat(byName); err == nil && !opts.Force {
		return nil, fmt.Errorf("插件 %s 已安装（使用 --force 覆盖）", m.Name)
	}
	if err := os.MkdirAll(opts.DestDir, 0o700); err != nil {
		return nil, err
	}
	if opts.Force {
		if err := os.RemoveAll(byName); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(byName, 0o755); err != nil {
		return nil, err
	}

	var skillRefs, cmdRefs []string
	copyRef := func(rel string) (string, error) {
		abs, err := resolvePluginPath(sourceRoot, rel)
		if err != nil {
			return "", err
		}
		if _, err := os.Stat(abs); err != nil {
			return "", fmt.Errorf("插件资源不存在：%s", rel)
		}
		dest := filepath.Join(byName, filepath.Clean(rel))
		if !withinRoot(byName, dest) {
			return "", fmt.Errorf("插件资源目标越界：%s", rel)
		}
		if err := copyPluginTree(abs, dest); err != nil {
			return "", err
		}
		return filepath.ToSlash(filepath.Clean(rel)), nil
	}
	for _, rel := range m.Skills {
		ref, err := copyRef(rel)
		if err != nil {
			return nil, err
		}
		skillRefs = append(skillRefs, ref)
	}
	for _, rel := range m.SlashCommands {
		ref, err := copyRef(rel)
		if err != nil {
			return nil, err
		}
		cmdRefs = append(cmdRefs, ref)
	}
	// Keep the signed manifest byte-for-byte so load-time verification can
	// re-check the same payload the signer produced.
	if err := os.WriteFile(filepath.Join(byName, ManifestFile), manifestRaw, 0o644); err != nil {
		return nil, err
	}

	prompt, _ := SanitizePluginPrompt(m.SystemPrompt)
	signed := trust == TrustOfficial || trust == TrustCustom
	rec := ManifestRecord{
		Schema:          m.Schema,
		Name:            m.Name,
		Version:         m.Version,
		Description:     m.Description,
		Trust:           trust,
		DeclaredTrust:   declaredTrust,
		Scope:           opts.Scope,
		Skills:          skillRefs,
		SlashCmds:       cmdRefs,
		MCPServers:      m.MCPServers,
		Prompt:          prompt,
		Signed:          signed,
		ContentSHA256:   bundleHash,
		ContentVerified: signed && strings.TrimSpace(m.BundleSHA256) != "",
		Warning:         strings.Join(trustNotes, "；"),
		InstalledAt:     time.Now().UnixMilli(),
	}
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := writeAtomic(filepath.Join(opts.DestDir, m.Name+ManifestRecordExt), append(raw, '\n')); err != nil {
		return nil, err
	}
	if len(opts.CustomKeys) > 0 && strings.TrimSpace(opts.DataDir) != "" {
		if err := SaveTrustedManifestKeys(opts.DataDir, opts.CustomKeys); err != nil {
			return nil, err
		}
	}
	result := &ManifestInstallResult{
		Name:            m.Name,
		Version:         m.Version,
		Trust:           trust,
		Warning:         rec.Warning,
		Path:            byName,
		Skills:          skillRefs,
		Commands:        cmdRefs,
		PromptChars:     len([]rune(prompt)),
		ContentSHA256:   bundleHash,
		ContentVerified: rec.ContentVerified,
	}
	for name := range m.MCPServers {
		result.MCPServers = append(result.MCPServers, name)
	}
	sort.Strings(result.MCPServers)
	return result, nil
}

// PluginDirs returns the global and project plugin roots.
func PluginDirs(dataDir, cwd string) map[string]string {
	dirs := map[string]string{}
	if strings.TrimSpace(dataDir) != "" {
		dirs["global"] = filepath.Join(dataDir, "plugins")
	}
	if strings.TrimSpace(cwd) != "" {
		dirs["project"] = filepath.Join(cwd, ".forge", "plugins")
	}
	return dirs
}

// RecordLoadOptions tunes load-time trust evaluation.
type RecordLoadOptions struct {
	// OfficialKeys overrides the embedded official keys (tests/enterprise
	// rotation). Empty uses DefaultOfficialKeys.
	OfficialKeys [][]byte
	// CustomKeys are marketplace keys pinned via /plugins install --key.
	CustomKeys [][]byte
	// ProjectTrusted is true only after /mcp-trust pinned the project plugin
	// directory hash. Before that, project records are always treated as local.
	ProjectTrusted bool
}

// LoadManifestRecords scans plugin directories for install records. Records are
// sorted by scope then name; a later scope (project) wins on name collisions.
// The caller directory scope always wins over the record's stored scope.
func LoadManifestRecords(dirs map[string]string, customKeys ...[]byte) []ManifestRecord {
	return LoadManifestRecordsWithOptions(dirs, RecordLoadOptions{CustomKeys: customKeys})
}

// LoadManifestRecordsWithOptions is LoadManifestRecords with explicit trust
// options. Every record is re-validated: scope comes from the directory, paths
// must stay inside the plugin directory, and declared official/custom trust is
// only kept when the manifest signature and content hash verify.
func LoadManifestRecordsWithOptions(dirs map[string]string, opts RecordLoadOptions) []ManifestRecord {
	byKey := map[string]ManifestRecord{}
	scopes := make([]string, 0, len(dirs))
	for scope := range dirs {
		scopes = append(scopes, scope)
	}
	// Deterministic precedence: later scopes win on name collisions, and the
	// project scope sorts after global.
	sort.Strings(scopes)
	for _, scope := range scopes {
		dir := dirs[scope]
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ManifestRecordExt) {
				continue
			}
			rec, ok := loadManifestRecord(dir, scope, filepath.Join(dir, e.Name()), opts)
			if !ok {
				continue
			}
			byKey[rec.Name] = rec
		}
	}
	out := make([]ManifestRecord, 0, len(byKey))
	for _, rec := range byKey {
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Scope != out[j].Scope {
			return out[i].Scope < out[j].Scope
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// loadManifestRecord validates one install record and its installed content.
func loadManifestRecord(scopeDir, scope, recordPath string, opts RecordLoadOptions) (ManifestRecord, bool) {
	raw, err := os.ReadFile(recordPath)
	if err != nil {
		return ManifestRecord{}, false
	}
	var rec ManifestRecord
	if json.Unmarshal(raw, &rec) != nil || !validPluginName(rec.Name) {
		return ManifestRecord{}, false
	}
	// Never trust a record's own scope: a project-directory record must not be
	// able to claim global scope and bypass /mcp-trust.
	rec.Scope = scope
	base := filepath.Join(scopeDir, rec.Name)
	rec.Path = base
	declared := ParseTrustLevel(string(rec.DeclaredTrust))
	if declared == "" {
		declared = ParseTrustLevel(string(rec.Trust))
	}
	if declared == "" {
		declared = TrustLocal
	}
	rec.DeclaredTrust = declared
	effective := declared
	var notes []string

	m, _, merr := readManifestFile(base)
	manifestOK := merr == nil && m != nil
	if manifestOK {
		if !strings.EqualFold(strings.TrimSpace(m.Name), rec.Name) ||
			(strings.TrimSpace(m.Version) != "" && strings.TrimSpace(rec.Version) != "" && m.Version != rec.Version) {
			manifestOK = false
			m = nil
			notes = append(notes, "清单身份与安装记录不一致")
		}
	}
	if declared != TrustLocal {
		switch {
		case !manifestOK:
			effective = TrustLocal
			notes = append(notes, "清单缺失或无效，已降级 local")
		case !manifestSignatureVerified(m, declared, opts):
			effective = TrustLocal
			notes = append(notes, "签名验证失败，已降级 local")
		case strings.TrimSpace(m.BundleSHA256) == "":
			effective = TrustLocal
			notes = append(notes, "签名未覆盖技能/命令内容（缺少 bundleSha256），已降级 local")
		}
	}
	if scope == "project" && !opts.ProjectTrusted {
		effective = TrustLocal
		notes = append(notes, "项目插件在 /mcp-trust 前一律按 local 处理")
	}

	skillRefs := rec.Skills
	cmdRefs := rec.SlashCmds
	if manifestOK {
		skillRefs = m.Skills
		cmdRefs = m.SlashCommands
	}
	skillsAbs, err := resolveRecordRefs(base, skillRefs)
	if err != nil {
		return ManifestRecord{}, false
	}
	cmdsAbs, err := resolveRecordRefs(base, cmdRefs)
	if err != nil {
		return ManifestRecord{}, false
	}

	actualHash := ""
	if manifestOK || len(skillRefs) > 0 || len(cmdRefs) > 0 {
		refs := append(append([]string{}, skillRefs...), cmdRefs...)
		hash, herr := ComputeBundleHash(base, refs)
		if herr != nil {
			notes = append(notes, "内容哈希计算失败："+herr.Error())
			effective = TrustLocal
		} else {
			actualHash = hash
			if strings.TrimSpace(rec.ContentSHA256) == "" {
				notes = append(notes, "安装记录缺少内容哈希，无法确认安装后未被篡改")
				effective = TrustLocal
			} else if !strings.EqualFold(rec.ContentSHA256, hash) {
				notes = append(notes, "安装内容哈希不匹配（文件可能已被篡改），已降级 local")
				effective = TrustLocal
			}
			if manifestOK && strings.TrimSpace(m.BundleSHA256) != "" && !strings.EqualFold(m.BundleSHA256, hash) {
				notes = append(notes, "清单 bundleSha256 与安装内容不匹配，已降级 local")
				effective = TrustLocal
			}
		}
	}

	if manifestOK {
		rec.Version = m.Version
		rec.Description = m.Description
		rec.MCPServers = m.MCPServers
		rec.Prompt, _ = SanitizePluginPrompt(m.SystemPrompt)
	} else {
		rec.Prompt, _ = SanitizePluginPrompt(rec.Prompt)
	}
	rec.Trust = effective
	rec.Signed = effective == TrustOfficial || effective == TrustCustom
	rec.ContentSHA256 = actualHash
	rec.ContentVerified = rec.Signed && manifestOK && strings.EqualFold(strings.TrimSpace(m.BundleSHA256), actualHash)
	rec.Skills = skillsAbs
	rec.SlashCmds = cmdsAbs
	if effective == TrustLocal {
		notes = append(notes, TrustLocal.Warning(rec.Name))
	}
	rec.Warning = joinNotes(notes)
	return rec, true
}

func manifestSignatureVerified(m *Manifest, declared TrustLevel, opts RecordLoadOptions) bool {
	if m == nil {
		return false
	}
	keys := opts.OfficialKeys
	if len(keys) == 0 {
		keys = DefaultOfficialKeys()
	}
	if declared == TrustCustom {
		keys = opts.CustomKeys
	}
	for _, key := range keys {
		if VerifyManifestSignature(m, key) == nil {
			return true
		}
	}
	return false
}

// resolveRecordRefs confines record/manifest relative paths to base and returns
// resolved absolute paths. Absolute or out-of-tree entries reject the record.
func resolveRecordRefs(base string, refs []string) ([]string, error) {
	realBase, err := resolvePathLinks(base)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		rel := strings.TrimSpace(ref)
		if rel == "" {
			return nil, fmt.Errorf("插件记录含空路径")
		}
		if filepath.IsAbs(rel) {
			return nil, fmt.Errorf("插件记录路径必须为相对路径：%s", rel)
		}
		clean := filepath.Clean(rel)
		if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("插件记录路径越界：%s", rel)
		}
		abs := filepath.Join(base, clean)
		if !withinRoot(base, abs) {
			return nil, fmt.Errorf("插件记录路径越界：%s", rel)
		}
		resolved, err := resolvePathLinks(abs)
		if err != nil {
			return nil, fmt.Errorf("插件记录路径无法解析：%s", rel)
		}
		if !withinRoot(realBase, resolved) {
			return nil, fmt.Errorf("插件记录路径经由 symlink 逃逸：%s", rel)
		}
		if _, err := os.Stat(resolved); err != nil {
			return nil, fmt.Errorf("插件记录引用的文件不存在：%s", rel)
		}
		out = append(out, resolved)
	}
	return out, nil
}

func joinNotes(notes []string) string {
	seen := map[string]bool{}
	out := make([]string, 0, len(notes))
	for _, note := range notes {
		note = strings.TrimSpace(note)
		if note == "" || seen[note] {
			continue
		}
		seen[note] = true
		out = append(out, note)
	}
	return strings.Join(out, "；")
}

// ManifestSkillRoots returns the installed skill paths contributed by plugin
// records, plus the plugin name that owns each path.
func ManifestSkillRoots(records []ManifestRecord) map[string]string {
	out := map[string]string{}
	for _, rec := range records {
		for _, p := range rec.Skills {
			out[p] = rec.Name
		}
	}
	return out
}

// ManifestCommands returns installed slash-command paths keyed by plugin name.
func ManifestCommands(records []ManifestRecord) map[string][]string {
	out := map[string][]string{}
	for _, rec := range records {
		out[rec.Name] = append(out[rec.Name], rec.SlashCmds...)
	}
	return out
}

// PluginMCPServer is one MCP definition bundled by a plugin.
type PluginMCPServer struct {
	Plugin string
	Scope  string
	Trust  TrustLevel
	Server ManifestMCPServer
}

// ManifestMCPServers merges plugin-provided MCP servers; later records win.
func ManifestMCPServers(records []ManifestRecord) map[string]PluginMCPServer {
	out := map[string]PluginMCPServer{}
	for _, rec := range records {
		for name, srv := range rec.MCPServers {
			out[name] = PluginMCPServer{Plugin: rec.Name, Scope: rec.Scope, Trust: rec.Trust, Server: srv}
		}
	}
	return out
}

// PromptFragments returns capped prompt fragments shipped by plugins.
func PromptFragments(records []ManifestRecord) []PromptFragment {
	var out []PromptFragment
	for _, rec := range records {
		text, _ := SanitizePluginPrompt(rec.Prompt)
		if text == "" {
			continue
		}
		out = append(out, PromptFragment{Plugin: rec.Name, Trust: rec.Trust, Text: text, Warning: rec.Warning})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Plugin < out[j].Plugin })
	return out
}

// PromptFragment is a restricted system-prompt contribution from a plugin.
type PromptFragment struct {
	Plugin  string
	Trust   TrustLevel
	Text    string
	Warning string
}

// TrustNotices renders the runtime warnings for untrusted local plugins.
func TrustNotices(records []ManifestRecord) []string {
	var out []string
	for _, rec := range records {
		if rec.Trust == TrustLocal {
			out = append(out, rec.Warning)
		}
	}
	sort.Strings(out)
	return out
}

// PluginTrustHash hashes every file under the project plugin directory
// (records, manifests, skill files, command templates, scripts) so /mcp-trust
// pins the exact content that will be loaded. It returns false when there are
// no manifest records or when a link escapes the directory.
func PluginTrustHash(dir string) (string, bool) {
	if strings.TrimSpace(dir) == "" {
		return "", false
	}
	realDir, err := resolvePathLinks(dir)
	if err != nil {
		return "", false
	}
	type hashedFile struct {
		rel  string
		abs  string
		link string
	}
	var files []hashedFile
	hasRecords := false
	err = filepath.WalkDir(realDir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(realDir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if !d.IsDir() && strings.HasSuffix(rel, ManifestRecordExt) {
			hasRecords = true
		}
		if target, linked := readLinkPath(p); linked {
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(p), target)
			}
			resolved, err := resolvePathLinks(target)
			if err != nil || !withinRoot(realDir, resolved) {
				return fmt.Errorf("插件目录包含越界链接：%s", rel)
			}
			files = append(files, hashedFile{rel: rel, link: resolved})
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		files = append(files, hashedFile{rel: rel, abs: p})
		return nil
	})
	if err != nil || !hasRecords {
		return "", false
	}
	sort.Slice(files, func(i, j int) bool { return files[i].rel < files[j].rel })
	h := sha256.New()
	for _, f := range files {
		if f.link != "" {
			fmt.Fprintf(h, "%s\x00link\x00%s\x00", f.rel, f.link)
			continue
		}
		info, err := os.Stat(f.abs)
		if err != nil {
			return "", false
		}
		fmt.Fprintf(h, "%s\x00%d\x00", f.rel, info.Size())
		in, err := os.Open(f.abs)
		if err != nil {
			return "", false
		}
		if _, err := io.Copy(h, in); err != nil {
			_ = in.Close()
			return "", false
		}
		_ = in.Close()
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

func pluginTrustFile(dataDir string) string {
	return filepath.Join(dataDir, "trusted-plugins.json")
}

// ProjectPluginsTrusted reports whether the project plugin directory hash is
// pinned. Project plugin MCP definitions never launch processes until this is
// true, so cloning a repository cannot execute an MCP command silently.
func ProjectPluginsTrusted(dataDir, projectDir string) bool {
	if strings.TrimSpace(dataDir) == "" || strings.TrimSpace(projectDir) == "" {
		return false
	}
	hash, ok := PluginTrustHash(projectDir)
	if !ok {
		return false
	}
	raw, err := os.ReadFile(pluginTrustFile(dataDir))
	if err != nil {
		return false
	}
	var m map[string]string
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	abs := projectDir
	if a, err := filepath.Abs(projectDir); err == nil {
		abs = a
	}
	return m[abs] == hash
}

// ProjectPluginPreview describes exactly what /mcp-trust would pin: the
// effective trust of every project plugin record and every MCP command, arg or
// URL it would execute. Callers must show this before trusting.
func ProjectPluginPreview(dataDir, projectDir string) []string {
	records := LoadManifestRecordsWithOptions(
		map[string]string{"project": projectDir},
		RecordLoadOptions{CustomKeys: LoadTrustedManifestKeys(dataDir)},
	)
	if len(records) == 0 {
		return nil
	}
	var lines []string
	if hash, ok := PluginTrustHash(projectDir); ok {
		short := hash
		if len(short) > 16 {
			short = short[:16]
		}
		lines = append(lines, fmt.Sprintf("项目插件目录整体 hash：%s（记录/清单/技能/命令/脚本全部纳入）", short))
	}
	for _, rec := range records {
		declared := rec.DeclaredTrust
		if declared == "" {
			declared = rec.Trust
		}
		lines = append(lines, fmt.Sprintf("插件 %s v%s：声明 %s / 实际 %s", rec.Name, rec.Version, declared, rec.Trust))
		names := make([]string, 0, len(rec.MCPServers))
		for name := range rec.MCPServers {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			srv := rec.MCPServers[name]
			if strings.TrimSpace(srv.Command) != "" {
				lines = append(lines, fmt.Sprintf("  MCP %s: command=%s args=%s env=%d", name, srv.Command, strings.Join(srv.Args, " "), len(srv.Env)))
			} else {
				lines = append(lines, fmt.Sprintf("  MCP %s: url=%s", name, srv.URL))
			}
		}
		content := rec.ContentSHA256
		if len(content) > 16 {
			content = content[:16]
		}
		lines = append(lines, fmt.Sprintf("  skills=%d commands=%d contentSha256=%s contentVerified=%v",
			len(rec.Skills), len(rec.SlashCmds), content, rec.ContentVerified))
		if rec.Warning != "" {
			lines = append(lines, "  警告: "+rec.Warning)
		}
	}
	return lines
}

// TrustProjectPlugins pins the current project plugin directory hash. It
// returns false when there is nothing to trust.
func TrustProjectPlugins(dataDir, projectDir string) (bool, error) {
	if strings.TrimSpace(dataDir) == "" {
		return false, fmt.Errorf("未设置 DataDir，无法保存插件信任记录")
	}
	if strings.TrimSpace(projectDir) == "" {
		return false, nil
	}
	hash, ok := PluginTrustHash(projectDir)
	if !ok {
		return false, nil
	}
	m := map[string]string{}
	if raw, err := os.ReadFile(pluginTrustFile(dataDir)); err == nil {
		_ = json.Unmarshal(raw, &m)
	}
	if m == nil {
		m = map[string]string{}
	}
	abs := projectDir
	if a, err := filepath.Abs(projectDir); err == nil {
		abs = a
	}
	m[abs] = hash
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return false, err
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return false, err
	}
	return true, os.WriteFile(pluginTrustFile(dataDir), append(raw, '\n'), 0o600)
}

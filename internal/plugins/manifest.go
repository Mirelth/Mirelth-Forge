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
	Signature     string                       `json:"signature,omitempty"`
	PublicKey     string                       `json:"publicKey,omitempty"`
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
	// Trust overrides signature classification when the caller already
	// verified the manifest through a signed marketplace index.
	Trust        TrustLevel
	OfficialKeys [][]byte
	CustomKeys   [][]byte
	Force        bool
}

// ManifestInstallResult describes a successful manifest installation.
type ManifestInstallResult struct {
	Name        string
	Version     string
	Trust       TrustLevel
	Warning     string
	Path        string
	Skills      []string
	Commands    []string
	MCPServers  []string
	PromptChars int
}

// ManifestRecord is the install record used to list and load a plugin without
// trusting the mutable source tree again.
type ManifestRecord struct {
	Schema      int                          `json:"schema"`
	Name        string                       `json:"name"`
	Version     string                       `json:"version"`
	Description string                       `json:"description,omitempty"`
	Trust       TrustLevel                   `json:"trust"`
	Scope       string                       `json:"scope,omitempty"`
	Path        string                       `json:"path"`
	Skills      []string                     `json:"skills,omitempty"`
	SlashCmds   []string                     `json:"slashCommands,omitempty"`
	MCPServers  map[string]ManifestMCPServer `json:"mcpServers,omitempty"`
	Prompt      string                       `json:"prompt,omitempty"`
	Signed      bool                         `json:"signed"`
	Warning     string                       `json:"warning,omitempty"`
	InstalledAt int64                        `json:"installedAt,omitempty"`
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
	m, _, err := readManifestFile(src)
	if err != nil {
		return nil, err
	}
	if err := validateManifest(m); err != nil {
		return nil, err
	}
	if err := checkSymlinkEscapes(sourceRoot); err != nil {
		return nil, err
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

	var skillPaths, cmdPaths []string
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
		info, err := os.Stat(dest)
		if err != nil {
			return "", err
		}
		if info.IsDir() {
			return dest, nil
		}
		return dest, nil
	}
	for _, rel := range m.Skills {
		dest, err := copyRef(rel)
		if err != nil {
			return nil, err
		}
		skillPaths = append(skillPaths, dest)
	}
	for _, rel := range m.SlashCommands {
		dest, err := copyRef(rel)
		if err != nil {
			return nil, err
		}
		cmdPaths = append(cmdPaths, dest)
	}

	prompt, _ := SanitizePluginPrompt(m.SystemPrompt)
	signed := trust == TrustOfficial || trust == TrustCustom
	rec := ManifestRecord{
		Schema:      m.Schema,
		Name:        m.Name,
		Version:     m.Version,
		Description: m.Description,
		Trust:       trust,
		Scope:       opts.Scope,
		Path:        byName,
		Skills:      skillPaths,
		SlashCmds:   cmdPaths,
		MCPServers:  m.MCPServers,
		Prompt:      prompt,
		Signed:      signed,
		Warning:     trust.Warning(m.Name),
		InstalledAt: time.Now().UnixMilli(),
	}
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := writeAtomic(filepath.Join(opts.DestDir, m.Name+ManifestRecordExt), append(raw, '\n')); err != nil {
		return nil, err
	}
	result := &ManifestInstallResult{
		Name:        m.Name,
		Version:     m.Version,
		Trust:       trust,
		Warning:     rec.Warning,
		Path:        byName,
		Skills:      skillPaths,
		Commands:    cmdPaths,
		PromptChars: len([]rune(prompt)),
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

// LoadManifestRecords scans plugin directories for install records. Records are
// sorted by scope then name; a later scope (project) wins on name collisions.
func LoadManifestRecords(dirs map[string]string) []ManifestRecord {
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
			raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				continue
			}
			var rec ManifestRecord
			if json.Unmarshal(raw, &rec) != nil || !validPluginName(rec.Name) {
				continue
			}
			if rec.Scope == "" {
				rec.Scope = scope
			}
			if rec.Path == "" {
				rec.Path = filepath.Join(dir, rec.Name)
			}
			if rec.Trust == "" {
				rec.Trust = TrustLocal
			}
			if rec.Warning == "" {
				rec.Warning = rec.Trust.Warning(rec.Name)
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

// PluginTrustHash hashes every project plugin install record (sorted by name).
// It is empty/false when the directory has no manifest records.
func PluginTrustHash(dir string) (string, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ManifestRecordExt) {
			names = append(names, e.Name())
		}
	}
	if len(names) == 0 {
		return "", false
	}
	sort.Strings(names)
	h := sha256.New()
	for _, name := range names {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return "", false
		}
		h.Write([]byte(name))
		h.Write([]byte{0})
		h.Write(raw)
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
	if strings.TrimSpace(dataDir) == "" {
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

// TrustProjectPlugins pins the current project plugin directory hash. It
// returns false when there is nothing to trust.
func TrustProjectPlugins(dataDir, projectDir string) (bool, error) {
	if strings.TrimSpace(dataDir) == "" {
		return false, fmt.Errorf("未设置 DataDir，无法保存插件信任记录")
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

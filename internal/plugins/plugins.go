// Package plugins implements signed WASM plugin indexes and installation.
//
// An index is a JSON document whose "schema"+"plugins" payload is signed with
// Ed25519. The signing public key must either be passed explicitly (--key) or
// already pinned in <dataDir>/trusted-wasm-keys.json. Every artifact is
// additionally checked against the index SHA-256 and its own Ed25519 signature
// before anything is written to disk.
package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/upgrade"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

const (
	maxArtifactBytes = 32 << 20
	maxIndexBytes    = 2 << 20
)

// Version describes one downloadable plugin build.
type Version struct {
	Version string `json:"version"`
	URL     string `json:"url"`
	MetaURL string `json:"metaUrl"`
	SigURL  string `json:"sigUrl,omitempty"`
	SHA256  string `json:"sha256"`
}

// Plugin is one index entry.
type Plugin struct {
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	Versions    []Version `json:"versions"`
}

// SignedIndex is the on-disk index format.
type SignedIndex struct {
	Schema    int      `json:"schema"`
	Plugins   []Plugin `json:"plugins"`
	Signature string   `json:"signature"`
	PublicKey string   `json:"publicKey"`
}

type indexPayload struct {
	Schema  int      `json:"schema"`
	Plugins []Plugin `json:"plugins"`
}

// Payload returns the canonical bytes covered by the index signature.
func Payload(schema int, entries []Plugin) ([]byte, error) {
	return json.Marshal(indexPayload{Schema: schema, Plugins: entries})
}

// VerifyIndex checks the index payload against an expected Ed25519 public key
// and confirms the key matches the index's declared public key.
func VerifyIndex(idx *SignedIndex, expectedPub []byte) error {
	if idx == nil {
		return fmt.Errorf("插件索引为空")
	}
	pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(idx.PublicKey))
	if err != nil || len(pub) == 0 {
		return fmt.Errorf("插件索引 publicKey 无效")
	}
	if len(expectedPub) > 0 && !bytesEqual(pub, expectedPub) {
		return fmt.Errorf("插件索引签名公钥与提供的受信公钥不一致")
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(idx.Signature))
	if err != nil || len(sig) == 0 {
		return fmt.Errorf("插件索引缺少有效签名")
	}
	payload, err := Payload(idx.Schema, idx.Plugins)
	if err != nil {
		return err
	}
	if err := synth.WASMVerifySignature(payload, sig, pub); err != nil {
		return fmt.Errorf("插件索引 Ed25519 验签失败：%w", err)
	}
	return nil
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TrustedKeysFromB64 decodes base64 Ed25519 public keys.
func TrustedKeysFromB64(keys []string) ([][]byte, error) {
	var out [][]byte
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		pub, err := base64.StdEncoding.DecodeString(k)
		if err != nil || len(pub) != 32 {
			return nil, fmt.Errorf("Ed25519 公钥无效（需要 32 字节 base64）")
		}
		out = append(out, pub)
	}
	return out, nil
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(host)
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func validateDownloadURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("无效的 URL：%s", raw)
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && isLoopbackHost(u.Hostname())) {
		return nil, fmt.Errorf("插件下载必须使用 HTTPS（本机回环地址除外）：%s", raw)
	}
	return u, nil
}

var httpClient = &http.Client{Timeout: 60 * time.Second}

func readRef(ctx context.Context, ref string) ([]byte, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, fmt.Errorf("缺少插件索引地址")
	}
	if strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") {
		u, err := validateDownloadURL(ref)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, err
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("下载插件索引失败：%w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("下载插件索引失败：%s", resp.Status)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxIndexBytes))
		if err != nil {
			return nil, err
		}
		if len(data) >= maxIndexBytes {
			return nil, fmt.Errorf("插件索引超过 2 MB 限制")
		}
		return data, nil
	}
	return os.ReadFile(ref)
}

func fetchArtifact(ctx context.Context, raw string) ([]byte, error) {
	u, err := validateDownloadURL(raw)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("下载 %s 失败：%w", raw, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载 %s 失败：%s", raw, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxArtifactBytes))
	if err != nil {
		return nil, err
	}
	if len(data) >= maxArtifactBytes {
		return nil, fmt.Errorf("插件文件超过 32 MB 限制")
	}
	return data, nil
}

// LoadIndex reads and parses an index from a local path or HTTPS URL. The
// caller is responsible for calling VerifyIndex with a trusted key.
func LoadIndex(ctx context.Context, ref string) (*SignedIndex, error) {
	raw, err := readRef(ctx, ref)
	if err != nil {
		return nil, err
	}
	var idx SignedIndex
	if err := json.Unmarshal(raw, &idx); err != nil {
		return nil, fmt.Errorf("解析插件索引失败：%w", err)
	}
	return &idx, nil
}

// InstallOptions controls Install.
type InstallOptions struct {
	IndexRef    string
	Name        string
	Version     string
	PublicKey   string // base64; empty means use TrustedKeys
	TrustedKeys [][]byte
	DestDir     string
	Force       bool
}

// InstallResult describes a successful installation.
type InstallResult struct {
	Plugin       string
	Version      string
	WasmPath     string
	PublicKeyB64 string
	Fingerprint  string
}

// FindPlugin returns the index entry whose name matches case-insensitively.
func FindPlugin(idx *SignedIndex, name string) (*Plugin, bool) {
	if idx == nil {
		return nil, false
	}
	name = strings.TrimSpace(name)
	for i := range idx.Plugins {
		if strings.EqualFold(idx.Plugins[i].Name, name) {
			return &idx.Plugins[i], true
		}
	}
	return nil, false
}

// LatestVersion returns the highest semver build in p.
func LatestVersion(p Plugin) (Version, error) {
	return selectVersion(p, "")
}

func selectVersion(p Plugin, want string) (Version, error) {
	if len(p.Versions) == 0 {
		return Version{}, fmt.Errorf("插件 %s 没有可用版本", p.Name)
	}
	if want != "" {
		for _, v := range p.Versions {
			if v.Version == want {
				return v, nil
			}
		}
		return Version{}, fmt.Errorf("插件 %s 没有版本 %s", p.Name, want)
	}
	versions := append([]Version(nil), p.Versions...)
	sort.Slice(versions, func(i, j int) bool {
		return upgrade.CompareVersions(versions[i].Version, versions[j].Version) > 0
	})
	return versions[0], nil
}

// Install downloads, verifies, and writes one plugin into DestDir.
func Install(ctx context.Context, opts InstallOptions) (*InstallResult, error) {
	raw, err := readRef(ctx, opts.IndexRef)
	if err != nil {
		return nil, err
	}
	var idx SignedIndex
	if err := json.Unmarshal(raw, &idx); err != nil {
		return nil, fmt.Errorf("解析插件索引失败：%w", err)
	}
	expected := opts.TrustedKeys
	if strings.TrimSpace(opts.PublicKey) != "" {
		keys, err := TrustedKeysFromB64([]string{opts.PublicKey})
		if err != nil {
			return nil, err
		}
		expected = keys
	}
	if len(expected) == 0 {
		return nil, fmt.Errorf("没有受信的索引公钥：请用 --key 指定，或先 `forge plugin trust` 钉扎")
	}
	verified := false
	for _, pub := range expected {
		if err := VerifyIndex(&idx, pub); err == nil {
			verified = true
			break
		}
	}
	if !verified {
		return nil, fmt.Errorf("插件索引验签失败：签名与所有受信公钥都不匹配")
	}

	var entry *Plugin
	for i := range idx.Plugins {
		if strings.EqualFold(idx.Plugins[i].Name, opts.Name) {
			entry = &idx.Plugins[i]
			break
		}
	}
	if entry == nil {
		return nil, fmt.Errorf("索引中没有插件 %q", opts.Name)
	}
	if !validPluginName(entry.Name) {
		return nil, fmt.Errorf("插件名 %q 含非法字符", entry.Name)
	}
	ver, err := selectVersion(*entry, opts.Version)
	if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(ver.URL)) == 0 || len(strings.TrimSpace(ver.MetaURL)) == 0 || len(strings.TrimSpace(ver.SHA256)) == 0 {
		return nil, fmt.Errorf("插件 %s@%s 的索引条目缺少 url/metaUrl/sha256", entry.Name, ver.Version)
	}

	wasmBytes, err := fetchArtifact(ctx, ver.URL)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(wasmBytes)
	if !strings.EqualFold(hex.EncodeToString(sum[:]), strings.TrimSpace(ver.SHA256)) {
		return nil, fmt.Errorf("插件 %s@%s sha256 校验失败（索引声明 %s，实际 %s）",
			entry.Name, ver.Version, ver.SHA256, hex.EncodeToString(sum[:]))
	}
	metaRaw, err := fetchArtifact(ctx, ver.MetaURL)
	if err != nil {
		return nil, err
	}
	var meta synth.WASMToolMetadata
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		return nil, fmt.Errorf("解析插件元数据失败：%w", err)
	}
	if !strings.EqualFold(meta.Name, entry.Name) {
		return nil, fmt.Errorf("插件元数据 name=%q 与索引 %q 不一致", meta.Name, entry.Name)
	}
	if meta.Version != "" && ver.Version != "" && meta.Version != ver.Version {
		return nil, fmt.Errorf("插件元数据 version=%q 与索引 %q 不一致", meta.Version, ver.Version)
	}
	pub, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(idx.PublicKey))
	sig := meta.Signature
	if len(sig) == 0 && strings.TrimSpace(ver.SigURL) != "" {
		sig, err = fetchArtifact(ctx, ver.SigURL)
		if err != nil {
			return nil, err
		}
	}
	if len(sig) == 0 {
		return nil, fmt.Errorf("插件 %s@%s 缺少 Ed25519 签名", entry.Name, ver.Version)
	}
	if err := synth.WASMVerifySignature(wasmBytes, sig, pub); err != nil {
		return nil, fmt.Errorf("插件 %s@%s 验签失败：%w", entry.Name, ver.Version, err)
	}
	meta.Signature = sig
	meta.PublicKey = pub

	if err := os.MkdirAll(opts.DestDir, 0o700); err != nil {
		return nil, err
	}
	wasmPath := filepath.Join(opts.DestDir, entry.Name+".wasm")
	if _, err := os.Stat(wasmPath); err == nil && !opts.Force {
		return nil, fmt.Errorf("插件 %s 已安装在 %s（使用 --force 覆盖）", entry.Name, wasmPath)
	}
	metaOut, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return nil, err
	}
	metaOut = append(metaOut, '\n')
	files := []struct {
		path string
		data []byte
	}{
		{wasmPath, wasmBytes},
		{filepath.Join(opts.DestDir, entry.Name+".meta.json"), metaOut},
		{filepath.Join(opts.DestDir, entry.Name+".sig"), sig},
	}
	for _, f := range files {
		if err := writeAtomic(f.path, f.data); err != nil {
			return nil, err
		}
	}
	return &InstallResult{
		Plugin:       entry.Name,
		Version:      ver.Version,
		WasmPath:     wasmPath,
		PublicKeyB64: idx.PublicKey,
		Fingerprint:  synth.WASMKeyFingerprint(pub),
	}, nil
}

func validPluginName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') && !(r >= '0' && r <= '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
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

// Installed describes a plugin present on disk.
type Installed struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
	Path        string `json:"path"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Scope       string `json:"scope"`
	// Trust is the manifest trust tier (official/custom/local). WASM plugins
	// verified through a pinned index leave it empty.
	Trust string `json:"trust,omitempty"`
	// Warning is the explicit local-unsigned notice, if any.
	Warning string `json:"warning,omitempty"`
	// Kind distinguishes "wasm" artifacts from unified "manifest" packages.
	Kind string `json:"kind,omitempty"`
}

// ListInstalled scans the given plugin directories (global, project).
func ListInstalled(dirs map[string]string, customKeys ...[]byte) []Installed {
	return ListInstalledWithOptions(dirs, RecordLoadOptions{CustomKeys: customKeys})
}

// ListInstalledWithOptions is ListInstalled with explicit load-time trust
// options (custom keys and project pin state).
func ListInstalledWithOptions(dirs map[string]string, opts RecordLoadOptions) []Installed {
	var out []Installed
	for scope, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".meta.json") {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				continue
			}
			var meta synth.WASMToolMetadata
			if json.Unmarshal(raw, &meta) != nil || meta.Name == "" {
				continue
			}
			rec := Installed{Name: meta.Name, Version: meta.Version, Description: meta.Description, Path: filepath.Join(dir, meta.Name+".wasm"), Scope: scope, Kind: "wasm"}
			if len(meta.PublicKey) > 0 {
				rec.Fingerprint = synth.WASMKeyFingerprint(meta.PublicKey)
			}
			out = append(out, rec)
		}
	}
	for _, rec := range LoadManifestRecordsWithOptions(dirs, opts) {
		out = append(out, Installed{
			Name:        rec.Name,
			Version:     rec.Version,
			Description: rec.Description,
			Path:        rec.Path,
			Scope:       rec.Scope,
			Trust:       string(rec.Trust),
			Warning:     rec.Warning,
			Kind:        "manifest",
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Scope != out[j].Scope {
			return out[i].Scope < out[j].Scope
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Remove deletes a plugin's WASM files or manifest package from dir.
func Remove(dir, name string) error {
	if !validPluginName(name) {
		return fmt.Errorf("非法插件名：%s", name)
	}
	found := false
	for _, ext := range []string{".wasm", ".meta.json", ".sig", ManifestRecordExt} {
		p := filepath.Join(dir, name+ext)
		if err := os.Remove(p); err == nil {
			found = true
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	if pkg := filepath.Join(dir, name); withinRoot(dir, pkg) {
		if info, err := os.Stat(pkg); err == nil && info.IsDir() {
			if err := os.RemoveAll(pkg); err != nil {
				return err
			}
			found = true
		}
	}
	if !found {
		return fmt.Errorf("在 %s 中未找到插件 %s", dir, name)
	}
	return nil
}

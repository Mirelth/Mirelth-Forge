// Package upgrade implements `forge upgrade`: checking GitHub releases,
// verifying SHA-256 checksums, and atomically replacing the running binary.
//
// The updater is intentionally conservative: it only talks to GitHub over
// HTTPS, refuses a download whose checksum is missing or mismatched, and
// performs the replacement through a temporary file in the same directory so
// a failed update cannot leave a partially written executable behind.
package upgrade

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// DefaultRepo is the GitHub repository that publishes Forge releases.
const DefaultRepo = "Mirelth/Mirelth-Forge"

// DefaultAPIURL is the GitHub "latest release" endpoint.
const DefaultAPIURL = "https://api.github.com/repos/" + DefaultRepo + "/releases/latest"

const maxDownloadBytes = 256 << 20 // 256 MiB is far above the ~10 MiB archive.

// Release is the subset of the GitHub release API needed by the updater.
type Release struct {
	Version string            `json:"-"`
	Tag     string            `json:"tag_name"`
	Assets  map[string]string `json:"-"`
}

type releaseJSON struct {
	TagName string `json:"tag_name"`
	Assets  []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

// Check fetches the latest published release and reports whether it is newer
// than current. The API URL is a parameter so tests can use httptest.
func Check(ctx context.Context, client *http.Client, apiURL, current string) (Release, bool, error) {
	if client == nil {
		client = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return Release{}, false, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "forge-updater/"+strings.TrimSpace(current))
	resp, err := client.Do(req)
	if err != nil {
		return Release{}, false, fmt.Errorf("检查更新失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Release{}, false, fmt.Errorf("检查更新失败：GitHub 返回 %s", resp.Status)
	}
	var raw releaseJSON
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&raw); err != nil {
		return Release{}, false, fmt.Errorf("解析更新信息失败：%w", err)
	}
	rel := Release{
		Version: normalizeVersion(raw.TagName),
		Tag:     strings.TrimSpace(raw.TagName),
		Assets:  make(map[string]string, len(raw.Assets)),
	}
	for _, a := range raw.Assets {
		name := strings.TrimSpace(a.Name)
		if name == "" || a.URL == "" {
			continue
		}
		rel.Assets[name] = a.URL
	}
	if rel.Version == "" {
		return Release{}, false, errors.New("更新信息缺少版本号")
	}
	return rel, CompareVersions(current, rel.Version) < 0, nil
}

// AssetName returns the release archive name for a platform, matching
// scripts/build_release.sh and .goreleaser.yml.
func AssetName(version, goos, goarch string) string {
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	return fmt.Sprintf("forge-%s-%s-%s%s", normalizeVersion(version), goos, goarch, ext)
}

// ChecksumAssetName is the checksum manifest published beside the archives.
func ChecksumAssetName() string { return "SHA256SUMS.txt" }

// SignatureAssetName is the detached Ed25519 signature over SHA256SUMS.txt.
func SignatureAssetName() string { return "SHA256SUMS.txt.sig" }

// OfficialReleaseKeyB64 is the built-in Ed25519 public key that signs release
// checksum manifests. FORGE_UPGRADE_PUBKEY_B64 overrides it for self-hosted
// release mirrors and tests.
const OfficialReleaseKeyB64 = "d4xFB0Ie2147F+Z9pPjnnlXOS4iHingcQ+6hOKFEptA="

// ReleasePublicKey returns the trusted release-signing public key.
func ReleasePublicKey() ([]byte, error) {
	raw := strings.TrimSpace(os.Getenv("FORGE_UPGRADE_PUBKEY_B64"))
	if raw == "" {
		raw = OfficialReleaseKeyB64
	}
	pub, err := base64.StdEncoding.DecodeString(raw)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return nil, errors.New("无效的发布签名公钥（需要 32 字节 base64 Ed25519 公钥）")
	}
	return pub, nil
}

// VerifyChecksumSignature verifies the detached Ed25519 signature over the
// SHA256SUMS.txt bytes. The signature asset may be raw 64 bytes or base64 text.
func VerifyChecksumSignature(checksums, sig []byte, pub []byte) error {
	if len(pub) != ed25519.PublicKeySize {
		return errors.New("无效的 Ed25519 公钥")
	}
	// A raw Ed25519 signature may legitimately begin or end with whitespace
	// bytes, so only trim when the payload is base64 text.
	sigBytes := sig
	if len(sigBytes) != ed25519.SignatureSize {
		decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
		if err != nil || len(decoded) != ed25519.SignatureSize {
			return errors.New("发布签名格式无效（需要 64 字节 Ed25519 签名）")
		}
		sigBytes = decoded
	}
	if !ed25519.Verify(pub, checksums, sigBytes) {
		return errors.New("SHA256SUMS.txt Ed25519 验签失败，已拒绝更新")
	}
	return nil
}

// ParseChecksums parses GNU/coreutils sha256sum output. Both the text (" "),
// binary ("*") and Windows-style separators are accepted.
func ParseChecksums(raw []byte) (map[string]string, error) {
	out := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		sum := strings.ToLower(fields[0])
		if len(sum) != 64 {
			continue
		}
		if _, err := hex.DecodeString(sum); err != nil {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		name = filepath.Base(strings.TrimSpace(name))
		if name != "" {
			out[name] = sum
		}
	}
	if len(out) == 0 {
		return nil, errors.New("校验和文件为空或格式无效")
	}
	return out, nil
}

// Download fetches a release artifact with a size cap.
func Download(ctx context.Context, client *http.Client, rawURL string) ([]byte, error) {
	if client == nil {
		client = http.DefaultClient
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "https" {
		return nil, fmt.Errorf("拒绝非 HTTPS 下载地址：%s", rawURL)
	}
	if err := checkHost(u.Hostname()); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "forge-updater")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("下载失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载失败：服务器返回 %s", resp.Status)
	}
	if resp.ContentLength > maxDownloadBytes {
		return nil, fmt.Errorf("下载文件过大（%d 字节）", resp.ContentLength)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxDownloadBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取下载内容失败：%w", err)
	}
	if len(data) > maxDownloadBytes {
		return nil, errors.New("下载文件超过大小上限")
	}
	return data, nil
}

func checkHost(host string) error {
	if HostAllowed(host) {
		return nil
	}
	return fmt.Errorf("拒绝从非 GitHub 主机下载：%s", host)
}

// HostAllowed reports whether host is one of GitHub's release hosts. It is
// exported so callers can enforce the same policy on HTTP redirects.
func HostAllowed(host string) bool {
	switch strings.ToLower(host) {
	case "github.com", "api.github.com", "objects.githubusercontent.com",
		"github-releases.githubusercontent.com", "release-assets.githubusercontent.com":
		return true
	}
	return false
}

// VerifyChecksum compares data against a lowercase hex SHA-256.
func VerifyChecksum(data []byte, want string) error {
	sum := sha256.Sum256(data)
	got := hex.EncodeToString(sum[:])
	want = strings.ToLower(strings.TrimSpace(want))
	if want == "" {
		return errors.New("缺少 SHA-256 校验和，已拒绝更新")
	}
	if got != want {
		return fmt.Errorf("SHA-256 校验失败：期望 %s，实际 %s", want, got)
	}
	return nil
}

// ExtractBinary pulls forge (or forge.exe) out of a .tar.gz / .zip archive.
func ExtractBinary(archive string, data []byte) ([]byte, error) {
	lower := strings.ToLower(archive)
	switch {
	case strings.HasSuffix(lower, ".zip"):
		return extractZip(data)
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		return extractTarGz(data)
	default:
		return nil, fmt.Errorf("不支持的归档格式：%s", archive)
	}
}

func wantedBinary(name string) bool {
	base := strings.ToLower(filepath.Base(filepath.ToSlash(name)))
	return base == "forge" || base == "forge.exe"
}

func extractZip(data []byte) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("解析 zip 失败：%w", err)
	}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || !wantedBinary(f.Name) {
			continue
		}
		if f.UncompressedSize64 > maxDownloadBytes {
			return nil, errors.New("归档中的可执行文件过大")
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		bin, err := io.ReadAll(io.LimitReader(rc, maxDownloadBytes))
		rc.Close()
		if err != nil {
			return nil, err
		}
		return bin, nil
	}
	return nil, errors.New("归档中未找到 forge 可执行文件")
}

func extractTarGz(data []byte) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("解析 gzip 失败：%w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("解析 tar 失败：%w", err)
		}
		if hdr.Typeflag != tar.TypeReg || !wantedBinary(hdr.Name) {
			continue
		}
		if hdr.Size > maxDownloadBytes {
			return nil, errors.New("归档中的可执行文件过大")
		}
		bin, err := io.ReadAll(io.LimitReader(tr, maxDownloadBytes))
		if err != nil {
			return nil, err
		}
		return bin, nil
	}
	return nil, errors.New("归档中未找到 forge 可执行文件")
}

// Install atomically replaces target with bin. On Windows the running image
// cannot be overwritten in place, so the old file is renamed aside first and
// removed on a best-effort basis (the OS releases it after the process exits).
func Install(target string, bin []byte) error {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".forge-update-*")
	if err != nil {
		return fmt.Errorf("创建临时文件失败：%w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(bin); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o755); err != nil {
		return err
	}

	if runtime.GOOS == "windows" {
		old := target + ".old"
		_ = os.Remove(old)
		moved := false
		if _, statErr := os.Stat(target); statErr == nil {
			if err := os.Rename(target, old); err != nil {
				return fmt.Errorf("无法暂存旧版本（请关闭其他 forge 进程）：%w", err)
			}
			moved = true
		}
		if err := os.Rename(tmpName, target); err != nil {
			if moved {
				_ = os.Rename(old, target)
			}
			return fmt.Errorf("替换可执行文件失败：%w", err)
		}
		_ = os.Remove(old)
		return nil
	}
	if err := os.Rename(tmpName, target); err != nil {
		return fmt.Errorf("替换可执行文件失败：%w", err)
	}
	return nil
}

// CompareVersions compares two dotted versions ("v0.4.0" == "0.4.0") and
// returns -1, 0 or 1. Missing numeric components count as zero; a release
// sorts above its pre-release ("1.0.0" > "1.0.0-rc1").
func CompareVersions(a, b string) int {
	ac, apre := splitVersion(a)
	bc, bpre := splitVersion(b)
	n := len(ac)
	if len(bc) > n {
		n = len(bc)
	}
	for i := 0; i < n; i++ {
		var av, bv int
		if i < len(ac) {
			av = ac[i]
		}
		if i < len(bc) {
			bv = bc[i]
		}
		if av != bv {
			if av < bv {
				return -1
			}
			return 1
		}
	}
	if apre == bpre {
		return 0
	}
	if apre == "" {
		return 1
	}
	if bpre == "" {
		return -1
	}
	if apre < bpre {
		return -1
	}
	return 1
}

func splitVersion(v string) ([]int, string) {
	v = normalizeVersion(v)
	if idx := strings.IndexAny(v, "-+"); idx >= 0 {
		pre := v[idx+1:]
		if strings.HasPrefix(v[idx:], "+") {
			pre = ""
		}
		v = v[:idx]
		if pre != "" {
			return parseNums(v), pre
		}
		return parseNums(v), ""
	}
	return parseNums(v), ""
}

func parseNums(v string) []int {
	parts := strings.Split(v, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n := 0
		for _, r := range p {
			if r < '0' || r > '9' {
				break
			}
			n = n*10 + int(r-'0')
		}
		out = append(out, n)
	}
	return out
}

func normalizeVersion(v string) string {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "v")
	return v
}

// NormalizeVersion is the exported form for callers that print versions.
func NormalizeVersion(v string) string { return normalizeVersion(v) }

package plugins

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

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

// RemoveManifest deletes an installed manifest package (record and package
// directory) from dir. WASM artifacts with the same name are left untouched.
func RemoveManifest(dir, name string) error {
	if !validPluginName(name) {
		return fmt.Errorf("非法插件名：%s", name)
	}
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return fmt.Errorf("缺少插件安装目录")
	}
	found := false
	record := filepath.Join(dir, name+ManifestRecordExt)
	if err := os.Remove(record); err == nil {
		found = true
	} else if !os.IsNotExist(err) {
		return err
	}
	pkg := filepath.Join(dir, name)
	if !withinRoot(dir, pkg) {
		return fmt.Errorf("插件目录越界：%s", name)
	}
	if info, err := os.Lstat(pkg); err == nil && info.IsDir() {
		if err := os.RemoveAll(pkg); err != nil {
			return err
		}
		found = true
	}
	if !found {
		return fmt.Errorf("在 %s 中未找到 Manifest 插件 %s", dir, name)
	}
	return nil
}

// RemoveManifestFromDirs removes a manifest package, trying the preferred
// scope first and then the remaining scopes in sorted order. It returns the
// directory the package was removed from.
func RemoveManifestFromDirs(dirs map[string]string, preferScope, name string) (string, error) {
	scopes := make([]string, 0, len(dirs))
	if _, ok := dirs[preferScope]; ok {
		scopes = append(scopes, preferScope)
	}
	rest := make([]string, 0, len(dirs))
	for scope := range dirs {
		if scope != preferScope {
			rest = append(rest, scope)
		}
	}
	sort.Strings(rest)
	scopes = append(scopes, rest...)
	var firstErr error
	for _, scope := range scopes {
		dir := strings.TrimSpace(dirs[scope])
		if dir == "" {
			continue
		}
		if err := RemoveManifest(dir, name); err == nil {
			return dir, nil
		} else if firstErr == nil {
			firstErr = err
		}
	}
	if firstErr == nil {
		firstErr = fmt.Errorf("缺少插件安装目录")
	}
	return "", firstErr
}

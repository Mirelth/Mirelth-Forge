package plugins

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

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

func pluginTrustKey(projectDir string) string {
	p := projectDir
	if resolved, err := resolvePathLinks(p); err == nil {
		p = resolved
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	p = filepath.Clean(p)
	if runtime.GOOS == "windows" {
		p = strings.ToLower(p)
	}
	return p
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
	return m[pluginTrustKey(projectDir)] == hash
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
	m[pluginTrustKey(projectDir)] = hash
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return false, err
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return false, err
	}
	return true, os.WriteFile(pluginTrustFile(dataDir), append(raw, '\n'), 0o600)
}

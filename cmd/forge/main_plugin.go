package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/plugins"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/upgrade"
)

type pluginListEntry struct {
	Scope       string
	Kind        string
	Name        string
	Version     string
	Trust       string
	Fingerprint string
	Path        string
	Details     string
	Warning     string
}

func shortPluginFingerprint(fp string) string {
	fp = strings.TrimSpace(fp)
	if len(fp) > 16 {
		return fp[:16]
	}
	return fp
}

// collectInstalledPlugins unifies WASM plugins (<dataDir>/wasm, .forge/wasm)
// and manifest packages (<dataDir>/plugins, .forge/plugins) for `plugin list`.
func collectInstalledPlugins(dataDir, cwd string) []pluginListEntry {
	wasmDirs := map[string]string{
		"global":  filepath.Join(dataDir, "wasm"),
		"project": filepath.Join(cwd, ".forge", "wasm"),
	}
	var out []pluginListEntry
	for _, p := range plugins.ListInstalledWithOptions(wasmDirs, plugins.RecordLoadOptions{}) {
		if p.Kind == "manifest" {
			continue
		}
		kind := p.Kind
		if kind == "" {
			kind = "wasm"
		}
		trust := "pinned-index"
		if lvl := plugins.ParseTrustLevel(p.Trust); lvl != "" {
			trust = string(lvl)
		}
		out = append(out, pluginListEntry{
			Scope:       p.Scope,
			Kind:        kind,
			Name:        p.Name,
			Version:     p.Version,
			Trust:       trust,
			Fingerprint: shortPluginFingerprint(p.Fingerprint),
			Path:        p.Path,
			Warning:     p.Warning,
		})
	}
	manifestDirs := plugins.PluginDirs(dataDir, cwd)
	loadOpts := plugins.RecordLoadOptions{
		CustomKeys:     plugins.LoadTrustedManifestKeys(dataDir),
		ProjectTrusted: plugins.ProjectPluginsTrusted(dataDir, manifestDirs["project"]),
	}
	for _, rec := range plugins.LoadManifestRecordsWithOptions(manifestDirs, loadOpts) {
		trust := string(rec.Trust)
		if trust == "" {
			trust = string(plugins.TrustLocal)
		}
		out = append(out, pluginListEntry{
			Scope:       rec.Scope,
			Kind:        "manifest",
			Name:        rec.Name,
			Version:     rec.Version,
			Trust:       trust,
			Fingerprint: shortPluginFingerprint(rec.ContentSHA256),
			Path:        rec.Path,
			Details: fmt.Sprintf("skills=%d commands=%d mcp=%d prompt=%d chars",
				len(rec.Skills), len(rec.SlashCmds), len(rec.MCPServers), len([]rune(rec.Prompt))),
			Warning: rec.Warning,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Scope != out[j].Scope {
			return out[i].Scope < out[j].Scope
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// runPlugin implements `forge plugin list|search|install|update|remove|index|install-manifest|remove-manifest`.
func runPlugin(ctx context.Context, args []string, dataDir, cwd, indexRef, keyB64 string, trust, project, force bool) int {
	sub := "list"
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
	}
	globalDir := filepath.Join(dataDir, "wasm")
	projectDir := filepath.Join(cwd, ".forge", "wasm")
	dest := globalDir
	if project {
		dest = projectDir
	}

	trusted, _ := security.LoadTrustedWASMKeys(dataDir)
	if strings.TrimSpace(keyB64) != "" {
		keys, err := plugins.TrustedKeysFromB64([]string{keyB64})
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			return 1
		}
		trusted = keys
	}

	switch sub {
	case "list":
		entries := collectInstalledPlugins(dataDir, cwd)
		if len(entries) == 0 {
			fmt.Println("尚未安装插件。使用 `forge plugin install <名称> --index <索引地址> --key <公钥>` 安装 WASM 插件，或 `forge plugin install-manifest <目录>` 安装统一清单插件。")
			return 0
		}
		fmt.Printf("%-8s %-9s %-24s %-10s %-12s %-18s %s\n", "SCOPE", "TYPE", "NAME", "VERSION", "TRUSTLEVEL", "FINGERPRINT", "PATH")
		for _, e := range entries {
			fmt.Printf("%-8s %-9s %-24s %-10s %-12s %-18s %s\n", e.Scope, e.Kind, e.Name, e.Version, e.Trust, e.Fingerprint, e.Path)
			if e.Details != "" {
				fmt.Printf("  %s\n", e.Details)
			}
			if e.Warning != "" {
				fmt.Printf("  ⚠ %s\n", e.Warning)
			}
		}
		return 0
	case "install-manifest":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "用法：forge plugin install-manifest <目录|forge.plugin.json> [--project] [--key <市场公钥>] [--force]")
			return 1
		}
		src := strings.TrimSpace(args[1])
		if src == "" {
			fmt.Fprintln(os.Stderr, "缺少插件清单目录")
			return 1
		}
		if !filepath.IsAbs(src) && strings.TrimSpace(cwd) != "" {
			src = filepath.Join(cwd, src)
		}
		var customKeys [][]byte
		if strings.TrimSpace(keyB64) != "" {
			keys, kerr := plugins.TrustedKeysFromB64([]string{keyB64})
			if kerr != nil {
				fmt.Fprintf(os.Stderr, "市场公钥无效：%v\n", kerr)
				return 1
			}
			customKeys = keys
		}
		scope := "global"
		if project {
			scope = "project"
		}
		res, err := plugins.InstallManifest(plugins.ManifestInstallOptions{
			SourceDir:    src,
			DestDir:      plugins.PluginDirs(dataDir, cwd)[scope],
			Scope:        scope,
			DataDir:      dataDir,
			OfficialKeys: plugins.DefaultOfficialKeys(),
			CustomKeys:   customKeys,
			Force:        force,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "安装 Manifest 插件失败：%v\n", err)
			return 1
		}
		fmt.Printf("✓ 已安装 Manifest 插件 %s v%s（scope=%s，trustLevel=%s）\n", res.Name, res.Version, scope, res.Trust)
		fmt.Printf("  路径：%s\n", res.Path)
		fmt.Printf("  skills=%d commands=%d mcp=%d prompt=%d chars\n", len(res.Skills), len(res.Commands), len(res.MCPServers), res.PromptChars)
		if res.ContentSHA256 != "" {
			fmt.Printf("  内容指纹：%s\n", shortPluginFingerprint(res.ContentSHA256))
		}
		if res.Warning != "" {
			fmt.Printf("  ⚠ %s\n", res.Warning)
		}
		if project {
			fmt.Println("提示：项目插件若包含 MCP 服务器，需在会话中执行 /mcp-trust 后才会加载；/mcp-trust 前项目清单一律按 local 处理。")
		}
		return 0
	case "remove-manifest":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "用法：forge plugin remove-manifest <名称> [--project]")
			return 1
		}
		prefer := "global"
		if project {
			prefer = "project"
		}
		removedDir, err := plugins.RemoveManifestFromDirs(plugins.PluginDirs(dataDir, cwd), prefer, args[1])
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			return 1
		}
		fmt.Printf("✓ 已从 %s 移除 Manifest 插件 %s\n", removedDir, args[1])
		return 0
	case "install":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "用法：forge plugin install <名称>[@版本] --index <索引地址|文件> [--key <公钥>] [--project] [--trust] [--force]")
			return 1
		}
		if strings.TrimSpace(indexRef) == "" {
			fmt.Fprintln(os.Stderr, "缺少 --index <插件索引地址|文件>")
			return 1
		}
		name, version := args[1], ""
		if i := strings.IndexByte(name, '@'); i > 0 {
			name, version = name[:i], name[i+1:]
		}
		res, err := plugins.Install(ctx, plugins.InstallOptions{
			IndexRef:    indexRef,
			Name:        name,
			Version:     version,
			PublicKey:   keyB64,
			TrustedKeys: trusted,
			DestDir:     dest,
			Force:       force,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "安装失败：%v\n", err)
			return 1
		}
		fmt.Printf("✓ 已安装插件 %s@%s\n  文件：%s\n  公钥指纹：%s\n", res.Plugin, res.Version, res.WasmPath, res.Fingerprint)
		if trust {
			keys, kerr := plugins.TrustedKeysFromB64([]string{res.PublicKeyB64})
			if kerr != nil || len(keys) == 0 {
				fmt.Fprintf(os.Stderr, "钉扎公钥失败：%v\n", kerr)
				return 1
			}
			if _, serr := security.SaveTrustedWASMKey(dataDir, res.Plugin, keys[0]); serr != nil {
				fmt.Fprintf(os.Stderr, "钉扎公钥失败：%v\n", serr)
				return 1
			}
			fmt.Println("✓ 已将索引公钥钉扎到受信列表，重启 Forge 后生效")
		} else if project {
			fmt.Println("下一步：在会话中执行 /wasm-trust 钉扎并加载；未钉扎的插件不会被加载。")
		} else {
			fmt.Println("提示：插件尚未被信任。确认来源后重新安装并加 --trust 钉扎公钥，或使用项目目录 + /wasm-trust。")
		}
		return 0
	case "remove", "uninstall":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "用法：forge plugin remove <名称> [--project]")
			return 1
		}
		if err := plugins.Remove(dest, args[1]); err != nil {
			other := projectDir
			if project {
				other = globalDir
			}
			if err2 := plugins.Remove(other, args[1]); err2 != nil {
				fmt.Fprintf(os.Stderr, "%v\n", err)
				return 1
			}
			fmt.Printf("✓ 已从 %s 移除插件 %s\n", other, args[1])
			return 0
		}
		fmt.Printf("✓ 已从 %s 移除插件 %s\n", dest, args[1])
		return 0
	case "search":
		if strings.TrimSpace(indexRef) == "" {
			fmt.Fprintln(os.Stderr, "用法：forge plugin search [关键词] --index <索引地址|文件> [--key <公钥>]")
			return 1
		}
		if len(trusted) == 0 {
			fmt.Fprintln(os.Stderr, "没有受信的索引公钥：请用 --key 指定索引公钥")
			return 1
		}
		idx, err := plugins.LoadIndex(ctx, indexRef)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			return 1
		}
		verified := false
		for _, pub := range trusted {
			if plugins.VerifyIndex(idx, pub) == nil {
				verified = true
				break
			}
		}
		if !verified {
			fmt.Fprintln(os.Stderr, "插件索引验签失败：签名与所有受信公钥都不匹配")
			return 1
		}
		query := ""
		if len(args) > 1 {
			query = strings.ToLower(strings.TrimSpace(args[1]))
		}
		matches := 0
		for _, p := range idx.Plugins {
			if query != "" && !strings.Contains(strings.ToLower(p.Name), query) &&
				!strings.Contains(strings.ToLower(p.Description), query) {
				continue
			}
			ver := "-"
			if v, verr := plugins.LatestVersion(p); verr == nil {
				ver = v.Version
			}
			fmt.Printf("%-24s %-10s %s\n", p.Name, ver, p.Description)
			matches++
		}
		if matches == 0 {
			fmt.Println("没有匹配的插件。")
		}
		return 0
	case "update", "upgrade":
		if strings.TrimSpace(indexRef) == "" {
			fmt.Fprintln(os.Stderr, "用法：forge plugin update [名称] --index <索引地址|文件> [--key <公钥>] [--project]")
			return 1
		}
		if len(trusted) == 0 {
			fmt.Fprintln(os.Stderr, "没有受信的索引公钥：请用 --key 指定索引公钥")
			return 1
		}
		idx, err := plugins.LoadIndex(ctx, indexRef)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			return 1
		}
		verified := false
		for _, pub := range trusted {
			if plugins.VerifyIndex(idx, pub) == nil {
				verified = true
				break
			}
		}
		if !verified {
			fmt.Fprintln(os.Stderr, "插件索引验签失败：签名与所有受信公钥都不匹配")
			return 1
		}
		want := ""
		if len(args) > 1 {
			want = strings.TrimSpace(args[1])
		}
		dirs := map[string]string{"global": globalDir, "project": projectDir}
		if project {
			dirs = map[string]string{"project": projectDir}
		}
		installed := plugins.ListInstalled(dirs)
		if len(installed) == 0 {
			fmt.Println("尚未安装插件。")
			return 0
		}
		updated, failed := 0, 0
		for _, inst := range installed {
			if want != "" && !strings.EqualFold(inst.Name, want) {
				continue
			}
			entry, ok := plugins.FindPlugin(idx, inst.Name)
			if !ok {
				fmt.Printf("- %s：索引中没有该插件，跳过\n", inst.Name)
				continue
			}
			latest, verr := plugins.LatestVersion(*entry)
			if verr != nil {
				fmt.Printf("- %s：%v\n", inst.Name, verr)
				continue
			}
			if upgrade.CompareVersions(latest.Version, inst.Version) <= 0 {
				fmt.Printf("- %s@%s 已是最新\n", inst.Name, inst.Version)
				continue
			}
			target := dirs["global"]
			if inst.Scope == "project" {
				target = projectDir
			}
			res, ierr := plugins.Install(ctx, plugins.InstallOptions{
				IndexRef:    indexRef,
				Name:        inst.Name,
				Version:     latest.Version,
				TrustedKeys: trusted,
				DestDir:     target,
				Force:       true,
			})
			if ierr != nil {
				fmt.Fprintf(os.Stderr, "✗ %s 更新失败：%v\n", inst.Name, ierr)
				failed++
				continue
			}
			fmt.Printf("✓ %s %s → %s\n", res.Plugin, inst.Version, res.Version)
			updated++
		}
		if updated == 0 && failed == 0 {
			fmt.Println("所有已安装插件均为最新。")
		}
		if failed > 0 {
			return 1
		}
		return 0
	case "index":
		if strings.TrimSpace(indexRef) == "" {
			fmt.Fprintln(os.Stderr, "用法：forge plugin index --index <索引地址|文件> [--key <公钥>]")
			return 1
		}
		idx, err := plugins.LoadIndex(ctx, indexRef)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			return 1
		}
		verified := false
		for _, pub := range trusted {
			if plugins.VerifyIndex(idx, pub) == nil {
				verified = true
				break
			}
		}
		status := "未验证（没有匹配的受信公钥）"
		if verified {
			status = "签名有效"
		}
		fmt.Printf("插件索引：%s\n状态：%s\n公钥：%s\n", indexRef, status, idx.PublicKey)
		for _, p := range idx.Plugins {
			fmt.Printf("\n  %s  %s\n", p.Name, p.Description)
			for _, v := range p.Versions {
				fmt.Printf("    - %s  %s\n", v.Version, v.URL)
			}
		}
		if !verified {
			return 1
		}
		return 0
	default:
		fmt.Fprintln(os.Stderr, "用法：forge plugin [list|search|install|update|remove|index|install-manifest|remove-manifest] ...")
		return 1
	}
}

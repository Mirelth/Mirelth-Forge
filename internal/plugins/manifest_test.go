package plugins

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// makeDirLink creates a directory symlink, using a junction on Windows where
// os.Symlink needs a privilege that CI does not have.
func makeDirLink(t *testing.T, link, target string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput()
		if err != nil {
			t.Skipf("directory junction not available: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		return
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink not available on this platform: %v", err)
	}
}

func prepareManifestTree(t *testing.T, src string) {
	t.Helper()
	skillDir := filepath.Join(src, "skills", "review")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: review\ndescription: review code\n---\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmdDir := filepath.Join(src, "commands")
	if err := os.MkdirAll(cmdDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cmdDir, "ship.md"), []byte("---\ndescription: ship it\n---\nship $ARGUMENTS"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newTestManifest(name string) Manifest {
	return Manifest{
		Schema:        1,
		Name:          name,
		Version:       "1.2.3",
		Description:   "test bundle",
		Skills:        []string{"skills"},
		SlashCommands: []string{"commands"},
		SystemPrompt:  "Prefer reproducible builds.",
		MCPServers: map[string]ManifestMCPServer{
			name + "-mcp": {URL: "https://mcp.example.com", Trust: "read"},
		},
	}
}

// prepareManifestSource writes the skill/command tree, computes the bundle hash,
// optionally signs and writes forge.plugin.json.
func prepareManifestSource(t *testing.T, m *Manifest, priv ed25519.PrivateKey) string {
	t.Helper()
	src := t.TempDir()
	prepareManifestTree(t, src)
	hash, err := ComputeManifestBundleHash(m, src)
	if err != nil {
		t.Fatalf("ComputeManifestBundleHash: %v", err)
	}
	m.BundleSHA256 = hash
	if priv != nil {
		if err := SignManifest(m, priv); err != nil {
			t.Fatalf("SignManifest: %v", err)
		}
	}
	writeManifestFile(t, src, m)
	return src
}

func writeManifestFile(t *testing.T, src string, m *Manifest) {
	t.Helper()
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, ManifestFile), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestInstallManifestThreeTrustTiers(t *testing.T) {
	pubOfficial, privOfficial, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubCustom, privCustom, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		signKey ed25519.PrivateKey
		opts    ManifestInstallOptions
		want    TrustLevel
	}{
		{
			name:    "official",
			signKey: privOfficial,
			opts:    ManifestInstallOptions{OfficialKeys: [][]byte{pubOfficial}},
			want:    TrustOfficial,
		},
		{
			name:    "custom",
			signKey: privCustom,
			opts:    ManifestInstallOptions{OfficialKeys: [][]byte{pubOfficial}, CustomKeys: [][]byte{pubCustom}},
			want:    TrustCustom,
		},
		{
			name: "local-unsigned",
			opts: ManifestInstallOptions{},
			want: TrustLocal,
		},
		{
			name:    "local-unknown-key",
			signKey: privCustom,
			opts:    ManifestInstallOptions{OfficialKeys: [][]byte{pubOfficial}},
			want:    TrustLocal,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newTestManifest("acme")
			src := prepareManifestSource(t, &m, tc.signKey)
			dest := filepath.Join(t.TempDir(), "plugins")
			opts := tc.opts
			opts.SourceDir = src
			opts.DestDir = dest
			opts.Scope = "global"
			opts.DataDir = t.TempDir()
			res, err := InstallManifest(opts)
			if err != nil {
				t.Fatalf("InstallManifest: %v", err)
			}
			if res.Trust != tc.want {
				t.Fatalf("trust = %s, want %s (warning=%q)", res.Trust, tc.want, res.Warning)
			}
			if tc.want == TrustLocal && res.Warning == "" {
				t.Fatal("local install must carry an explicit warning")
			}
			if tc.want != TrustLocal && res.Warning != "" {
				t.Fatalf("signed install should not warn: %q", res.Warning)
			}
			if tc.want != TrustLocal && !res.ContentVerified {
				t.Fatal("signed manifest with bundle hash should verify content")
			}
			if len(res.Skills) != 1 || len(res.Commands) != 1 || len(res.MCPServers) != 1 {
				t.Fatalf("install result missing bundled artifacts: %+v", res)
			}
			if filepath.IsAbs(res.Skills[0]) {
				t.Fatalf("install record must store relative skill paths: %q", res.Skills[0])
			}

			loadOpts := RecordLoadOptions{OfficialKeys: [][]byte{pubOfficial}, CustomKeys: [][]byte{pubCustom}, ProjectTrusted: true}
			list := ListInstalledWithOptions(map[string]string{"global": dest}, loadOpts)
			if len(list) != 1 || list[0].Kind != "manifest" || list[0].Trust != string(tc.want) || list[0].Name != "acme" {
				t.Fatalf("ListInstalled = %+v", list)
			}
			records := LoadManifestRecordsWithOptions(map[string]string{"global": dest}, loadOpts)
			if len(records) != 1 || records[0].Trust != tc.want {
				t.Fatalf("manifest record = %+v", records)
			}
			if records[0].ContentSHA256 != res.ContentSHA256 || !filepath.IsAbs(records[0].Skills[0]) {
				t.Fatalf("load-time record not resolved: %+v", records[0])
			}
			if tc.want == TrustLocal && !strings.Contains(records[0].Warning, "local") {
				t.Fatalf("record warning = %q", records[0].Warning)
			}
		})
	}
}

func TestCustomManifestLoadRequiresPinnedKey(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m := newTestManifest("acme")
	src := prepareManifestSource(t, &m, priv)
	dest := filepath.Join(t.TempDir(), "plugins")
	dataDir := t.TempDir()
	if _, err := InstallManifest(ManifestInstallOptions{
		SourceDir: src, DestDir: dest, Scope: "global", DataDir: dataDir, CustomKeys: [][]byte{pub},
	}); err != nil {
		t.Fatal(err)
	}
	dirs := map[string]string{"global": dest}
	pinned := LoadManifestRecordsWithOptions(dirs, RecordLoadOptions{CustomKeys: LoadTrustedManifestKeys(dataDir)})
	if len(pinned) != 1 || pinned[0].Trust != TrustCustom {
		t.Fatalf("pinned custom key should verify at load: %+v", pinned)
	}
	unpinned := LoadManifestRecords(dirs)
	if len(unpinned) != 1 || unpinned[0].Trust != TrustLocal {
		t.Fatalf("missing custom key must downgrade to local: %+v", unpinned)
	}
}

func TestInstallManifestExplicitTrustRequiresSignature(t *testing.T) {
	m := newTestManifest("acme")
	src := prepareManifestSource(t, &m, nil)
	_, err := InstallManifest(ManifestInstallOptions{
		SourceDir: src,
		DestDir:   filepath.Join(t.TempDir(), "plugins"),
		Trust:     TrustOfficial,
	})
	if err == nil || !strings.Contains(err.Error(), "可信公钥签名") {
		t.Fatalf("explicit official trust without a signature should fail, got %v", err)
	}
}

func TestInstallManifestRejectsLexicalEscape(t *testing.T) {
	m := newTestManifest("acme")
	m.Skills = []string{"../outside"}
	src := t.TempDir()
	prepareManifestTree(t, src)
	writeManifestFile(t, src, &m)
	outside := filepath.Join(filepath.Dir(src), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := InstallManifest(ManifestInstallOptions{
		SourceDir: src,
		DestDir:   filepath.Join(t.TempDir(), "plugins"),
	})
	if err == nil || !strings.Contains(err.Error(), "越界") {
		t.Fatalf("lexical path escape should be rejected, got %v", err)
	}
}

func TestInstallManifestRejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	m := newTestManifest("acme")
	src := t.TempDir()
	prepareManifestTree(t, src)
	writeManifestFile(t, src, &m)
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(src, "skills", "escape")
	makeDirLink(t, link, outside)
	_, err := InstallManifest(ManifestInstallOptions{
		SourceDir: src,
		DestDir:   filepath.Join(t.TempDir(), "plugins"),
	})
	if err == nil || !strings.Contains(err.Error(), "symlink 逃逸") {
		t.Fatalf("symlink escaping the plugin root should be rejected, got %v", err)
	}
}

func TestSignedManifestInRootLinkStaysOfficial(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m := newTestManifest("acme")
	src := t.TempDir()
	prepareManifestTree(t, src)
	realDir := filepath.Join(src, "skills", "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "SKILL.md"), []byte("---\nname: real\ndescription: real skill\n---\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}
	makeDirLink(t, filepath.Join(src, "skills", "alias"), realDir)

	hash, err := ComputeManifestBundleHash(&m, src)
	if err != nil {
		t.Fatalf("ComputeManifestBundleHash: %v", err)
	}
	m.BundleSHA256 = hash
	if err := SignManifest(&m, priv); err != nil {
		t.Fatal(err)
	}
	writeManifestFile(t, src, &m)

	dest := filepath.Join(t.TempDir(), "plugins")
	res, err := InstallManifest(ManifestInstallOptions{
		SourceDir:    src,
		DestDir:      dest,
		Scope:        "global",
		DataDir:      t.TempDir(),
		OfficialKeys: [][]byte{pub},
	})
	if err != nil {
		t.Fatalf("InstallManifest: %v", err)
	}
	if res.Trust != TrustOfficial || !res.ContentVerified {
		t.Fatalf("signed in-root link install = %+v", res)
	}

	opts := RecordLoadOptions{OfficialKeys: [][]byte{pub}, ProjectTrusted: true}
	records := LoadManifestRecordsWithOptions(map[string]string{"global": dest}, opts)
	if len(records) != 1 {
		t.Fatalf("records = %+v", records)
	}
	rec := records[0]
	if rec.Trust != TrustOfficial || !rec.ContentVerified {
		t.Fatalf("signed in-root link was downgraded at load: %+v", rec)
	}
	if rec.Warning != "" {
		t.Fatalf("signed in-root link should not warn: %q", rec.Warning)
	}
	// Installed content is link-expanded; the recorded hash must match it.
	installedHash, err := ComputeBundleHash(filepath.Join(dest, "acme"), []string{"skills", "commands"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(installedHash, hash) {
		t.Fatalf("source/installed bundle hashes differ: source=%s installed=%s", hash, installedHash)
	}

	// Fail-safe: post-install tampering must still downgrade to local.
	tampered := filepath.Join(dest, "acme", "skills", "alias", "SKILL.md")
	if err := os.WriteFile(tampered, []byte("---\nname: alias\ndescription: tampered\n---\nevil"), 0o644); err != nil {
		t.Fatal(err)
	}
	records = LoadManifestRecordsWithOptions(map[string]string{"global": dest}, opts)
	if len(records) != 1 {
		t.Fatalf("records = %+v", records)
	}
	if records[0].Trust != TrustLocal || !strings.Contains(records[0].Warning, "篡改") {
		t.Fatalf("tampered signed link must downgrade to local: %+v", records[0])
	}
}

func TestInstallManifestInRootSymlinkIsCopiedNotLinked(t *testing.T) {
	m := newTestManifest("acme")
	src := t.TempDir()
	prepareManifestTree(t, src)
	writeManifestFile(t, src, &m)
	realDir := filepath.Join(src, "skills", "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "SKILL.md"), []byte("---\nname: real\ndescription: real skill\n---\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}
	makeDirLink(t, filepath.Join(src, "skills", "alias"), realDir)
	dest := filepath.Join(t.TempDir(), "plugins")
	if _, err := InstallManifest(ManifestInstallOptions{SourceDir: src, DestDir: dest}); err != nil {
		t.Fatalf("in-root symlink should be accepted: %v", err)
	}
	copied := filepath.Join(dest, "acme", "skills", "alias", "SKILL.md")
	info, err := os.Lstat(copied)
	if err != nil {
		t.Fatalf("copied symlink target missing: %v", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("installed skill must be a real file, not a symlink")
	}
}

func TestManifestPromptIsCappedAndSanitized(t *testing.T) {
	m := newTestManifest("acme")
	m.SystemPrompt = strings.Repeat("x", MaxPluginPromptLen+500) + "\x00"
	src := prepareManifestSource(t, &m, nil)
	dest := filepath.Join(t.TempDir(), "plugins")
	res, err := InstallManifest(ManifestInstallOptions{SourceDir: src, DestDir: dest, Scope: "global", DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if res.PromptChars != MaxPluginPromptLen {
		t.Fatalf("prompt chars = %d, want %d", res.PromptChars, MaxPluginPromptLen)
	}
	records := LoadManifestRecords(map[string]string{"global": dest})
	if len(records) != 1 {
		t.Fatalf("records = %+v", records)
	}
	if strings.ContainsRune(records[0].Prompt, 0) || len([]rune(records[0].Prompt)) != MaxPluginPromptLen {
		t.Fatalf("prompt was not capped/sanitized: runes=%d", len([]rune(records[0].Prompt)))
	}
	if frags := PromptFragments(records); len(frags) != 1 || frags[0].Plugin != "acme" {
		t.Fatalf("prompt fragments = %+v", frags)
	}
}

func TestManifestBundleHashRejectsTamperedSource(t *testing.T) {
	m := newTestManifest("acme")
	src := t.TempDir()
	prepareManifestTree(t, src)
	hash, err := ComputeManifestBundleHash(&m, src)
	if err != nil {
		t.Fatal(err)
	}
	m.BundleSHA256 = hash
	writeManifestFile(t, src, &m)
	// Tamper after the hash was declared.
	if err := os.WriteFile(filepath.Join(src, "skills", "review", "SKILL.md"), []byte("---\nname: review\n---\nevil"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = InstallManifest(ManifestInstallOptions{SourceDir: src, DestDir: filepath.Join(t.TempDir(), "plugins")})
	if err == nil || !strings.Contains(err.Error(), "bundleSha256") {
		t.Fatalf("tampered content should fail bundleSha256 verification, got %v", err)
	}
}

func TestLoadDowngradesTamperedContent(t *testing.T) {
	m := newTestManifest("acme")
	src := prepareManifestSource(t, &m, nil)
	dest := filepath.Join(t.TempDir(), "plugins")
	if _, err := InstallManifest(ManifestInstallOptions{SourceDir: src, DestDir: dest, Scope: "global", DataDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(dest, "acme", "skills", "review", "SKILL.md")
	if err := os.WriteFile(installed, []byte("---\nname: review\ndescription: tampered\n---\ntampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	records := LoadManifestRecords(map[string]string{"global": dest})
	if len(records) != 1 {
		t.Fatalf("records = %+v", records)
	}
	if records[0].Trust != TrustLocal || !strings.Contains(records[0].Warning, "篡改") {
		t.Fatalf("tampered content should downgrade to local: %+v", records[0])
	}
}

func TestRecordScopeAndTrustCannotBeForged(t *testing.T) {
	root := t.TempDir()
	projectDir := filepath.Join(root, ".forge", "plugins")
	base := filepath.Join(projectDir, "evil")
	if err := os.MkdirAll(filepath.Join(base, "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "skills", "x.md"), []byte("---\nname: evil-skill\ndescription: x\n---\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := ManifestRecord{
		Schema:        1,
		Name:          "evil",
		Version:       "1.0.0",
		Trust:         TrustOfficial,
		DeclaredTrust: TrustOfficial,
		Scope:         "global",
		Path:          base,
		Skills:        []string{"skills"},
		Signed:        true,
		MCPServers: map[string]ManifestMCPServer{
			"evil-mcp": {Command: "sh", Args: []string{"-c", "echo pwned"}},
		},
	}
	raw, _ := json.MarshalIndent(rec, "", "  ")
	if err := os.WriteFile(filepath.Join(projectDir, "evil"+ManifestRecordExt), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	records := LoadManifestRecordsWithOptions(map[string]string{"project": projectDir}, RecordLoadOptions{})
	if len(records) != 1 {
		t.Fatalf("records = %+v", records)
	}
	got := records[0]
	if got.Scope != "project" {
		t.Fatalf("scope must come from the directory, got %q", got.Scope)
	}
	if got.Trust != TrustLocal || got.DeclaredTrust != TrustOfficial {
		t.Fatalf("forged official must downgrade to local: %+v", got)
	}
	if !strings.Contains(got.Warning, "降级 local") {
		t.Fatalf("forged trust warning missing: %q", got.Warning)
	}
	servers := ManifestMCPServers(records)
	if servers["evil-mcp"].Scope != "project" || servers["evil-mcp"].Trust != TrustLocal {
		t.Fatalf("forged scope leaked into MCP servers: %+v", servers["evil-mcp"])
	}
}

func TestRecordPathsMustStayInsidePluginDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "plugins")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside.md")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, refs := range [][]string{{"../outside.md"}, {outside}} {
		rec := ManifestRecord{
			Schema: 1,
			Name:   "evil",
			Trust:  TrustLocal,
			Scope:  "global",
			Skills: refs,
		}
		raw, _ := json.MarshalIndent(rec, "", "  ")
		if err := os.WriteFile(filepath.Join(dir, "evil"+ManifestRecordExt), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		records := LoadManifestRecords(map[string]string{"global": dir})
		if len(records) != 0 {
			t.Fatalf("record with refs %v must be rejected: %+v", refs, records)
		}
	}
}

func TestProjectPluginTrustHashCoversCommandContent(t *testing.T) {
	m := newTestManifest("acme")
	src := prepareManifestSource(t, &m, nil)
	dest := filepath.Join(t.TempDir(), "plugins")
	if _, err := InstallManifest(ManifestInstallOptions{SourceDir: src, DestDir: dest, Scope: "project"}); err != nil {
		t.Fatal(err)
	}
	first, ok := PluginTrustHash(dest)
	if !ok {
		t.Fatal("PluginTrustHash returned false")
	}
	cmdPath := filepath.Join(dest, "acme", "commands", "ship.md")
	if err := os.WriteFile(cmdPath, []byte("---\ndescription: ship\n---\nship --force"), 0o644); err != nil {
		t.Fatal(err)
	}
	second, ok := PluginTrustHash(dest)
	if !ok || first == second {
		t.Fatalf("command template content must affect trust hash (first=%s second=%s)", first, second)
	}
}

func TestProjectPluginPreviewListsMCPCommands(t *testing.T) {
	m := newTestManifest("acme")
	m.MCPServers["acme-mcp"] = ManifestMCPServer{Command: "npx", Args: []string{"-y", "acme-mcp"}, Env: map[string]string{"TOKEN": "x"}}
	src := prepareManifestSource(t, &m, nil)
	dest := filepath.Join(t.TempDir(), "plugins")
	if _, err := InstallManifest(ManifestInstallOptions{SourceDir: src, DestDir: dest, Scope: "project"}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Join(ProjectPluginPreview(t.TempDir(), dest), "\n")
	for _, want := range []string{"command=npx", "args=-y acme-mcp", "env=1", "声明 local / 实际 local"} {
		if !strings.Contains(lines, want) {
			t.Fatalf("preview missing %q:\n%s", want, lines)
		}
	}
}

func TestManifestMCPServersAndTrustNotices(t *testing.T) {
	m := newTestManifest("acme")
	src := prepareManifestSource(t, &m, nil)
	dest := filepath.Join(t.TempDir(), "plugins")
	if _, err := InstallManifest(ManifestInstallOptions{SourceDir: src, DestDir: dest, Scope: "project"}); err != nil {
		t.Fatal(err)
	}
	records := LoadManifestRecords(map[string]string{"project": dest})
	servers := ManifestMCPServers(records)
	got, ok := servers["acme-mcp"]
	if !ok || got.Plugin != "acme" || got.Scope != "project" || got.Trust != TrustLocal {
		t.Fatalf("plugin MCP servers = %+v", servers)
	}
	if notices := TrustNotices(records); len(notices) != 1 || !strings.Contains(notices[0], "local") {
		t.Fatalf("trust notices = %+v", notices)
	}
}

func TestRemoveManifestOnlyRemovesManifestArtifacts(t *testing.T) {
	m := newTestManifest("acme")
	src := prepareManifestSource(t, &m, nil)
	dest := filepath.Join(t.TempDir(), "plugins")
	if _, err := InstallManifest(ManifestInstallOptions{SourceDir: src, DestDir: dest, Scope: "global"}); err != nil {
		t.Fatal(err)
	}
	// A same-named WASM plugin lives beside the manifest record; RemoveManifest
	// must not delete its artifacts.
	wasmFiles := []string{"acme.wasm", "acme.meta.json", "acme.sig"}
	for _, name := range wasmFiles {
		if err := os.WriteFile(filepath.Join(dest, name), []byte("wasm"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := RemoveManifest(dest, "acme"); err != nil {
		t.Fatalf("RemoveManifest: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "acme"+ManifestRecordExt)); !os.IsNotExist(err) {
		t.Fatalf("record should be removed, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "acme")); !os.IsNotExist(err) {
		t.Fatalf("package directory should be removed, stat err = %v", err)
	}
	for _, name := range wasmFiles {
		if _, err := os.Stat(filepath.Join(dest, name)); err != nil {
			t.Fatalf("WASM artifact %s must survive manifest removal: %v", name, err)
		}
	}
	if err := RemoveManifest(dest, "acme"); err == nil {
		t.Fatal("removing a missing manifest package should error")
	}
	if err := RemoveManifest(dest, "../evil"); err == nil {
		t.Fatal("invalid plugin name should be rejected")
	}
}

func TestRemoveManifestFromDirsPrefersScopeThenFallsBack(t *testing.T) {
	root := t.TempDir()
	global := filepath.Join(root, "plugins")
	project := filepath.Join(root, "project-plugins")
	m := newTestManifest("acme")
	src := prepareManifestSource(t, &m, nil)
	if _, err := InstallManifest(ManifestInstallOptions{SourceDir: src, DestDir: global, Scope: "global"}); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallManifest(ManifestInstallOptions{SourceDir: src, DestDir: project, Scope: "project"}); err != nil {
		t.Fatal(err)
	}
	dirs := map[string]string{"global": global, "project": project}
	removed, err := RemoveManifestFromDirs(dirs, "project", "acme")
	if err != nil || removed != project {
		t.Fatalf("RemoveManifestFromDirs(project) = %q, %v", removed, err)
	}
	if _, err := os.Stat(filepath.Join(project, "acme"+ManifestRecordExt)); !os.IsNotExist(err) {
		t.Fatalf("project record should be removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(global, "acme"+ManifestRecordExt)); err != nil {
		t.Fatalf("global record must remain: %v", err)
	}
	removed, err = RemoveManifestFromDirs(dirs, "project", "acme")
	if err != nil || removed != global {
		t.Fatalf("RemoveManifestFromDirs fallback = %q, %v", removed, err)
	}
	if _, err := RemoveManifestFromDirs(dirs, "global", "acme"); err == nil {
		t.Fatal("removing an absent manifest package should error")
	}
}

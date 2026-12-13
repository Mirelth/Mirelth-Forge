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

func writeManifestSource(t *testing.T, m *Manifest) string {
	t.Helper()
	src := t.TempDir()
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, ManifestFile), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return src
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
			if tc.signKey != nil {
				if err := SignManifest(&m, tc.signKey); err != nil {
					t.Fatal(err)
				}
			}
			src := writeManifestSource(t, &m)
			prepareManifestTree(t, src)
			dest := filepath.Join(t.TempDir(), "plugins")
			opts := tc.opts
			opts.SourceDir = src
			opts.DestDir = dest
			opts.Scope = "global"
			res, err := InstallManifest(opts)
			if err != nil {
				t.Fatalf("InstallManifest: %v", err)
			}
			if res.Trust != tc.want {
				t.Fatalf("trust = %s, want %s", res.Trust, tc.want)
			}
			if tc.want == TrustLocal && res.Warning == "" {
				t.Fatal("local install must carry an explicit warning")
			}
			if tc.want != TrustLocal && res.Warning != "" {
				t.Fatalf("signed install should not warn: %q", res.Warning)
			}
			if len(res.Skills) != 1 || len(res.Commands) != 1 || len(res.MCPServers) != 1 {
				t.Fatalf("install result missing bundled artifacts: %+v", res)
			}

			list := ListInstalled(map[string]string{"global": dest})
			if len(list) != 1 || list[0].Kind != "manifest" || list[0].Trust != string(tc.want) || list[0].Name != "acme" {
				t.Fatalf("ListInstalled = %+v", list)
			}
			records := LoadManifestRecords(map[string]string{"global": dest})
			if len(records) != 1 || records[0].Trust != tc.want {
				t.Fatalf("manifest record = %+v", records)
			}
			if tc.want == TrustLocal && !strings.Contains(records[0].Warning, "local") {
				t.Fatalf("record warning = %q", records[0].Warning)
			}
		})
	}
}

func TestInstallManifestExplicitTrustRequiresSignature(t *testing.T) {
	m := newTestManifest("acme")
	src := writeManifestSource(t, &m)
	prepareManifestTree(t, src)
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
	src := writeManifestSource(t, &m)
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
	src := writeManifestSource(t, &m)
	prepareManifestTree(t, src)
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

func TestInstallManifestInRootSymlinkIsCopiedNotLinked(t *testing.T) {
	m := newTestManifest("acme")
	src := writeManifestSource(t, &m)
	prepareManifestTree(t, src)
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
	src := writeManifestSource(t, &m)
	prepareManifestTree(t, src)
	dest := filepath.Join(t.TempDir(), "plugins")
	res, err := InstallManifest(ManifestInstallOptions{SourceDir: src, DestDir: dest, Scope: "global"})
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

func TestProjectPluginTrustHash(t *testing.T) {
	m := newTestManifest("acme")
	src := writeManifestSource(t, &m)
	prepareManifestTree(t, src)
	dest := filepath.Join(t.TempDir(), "plugins")
	if _, err := InstallManifest(ManifestInstallOptions{SourceDir: src, DestDir: dest, Scope: "project"}); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	if ProjectPluginsTrusted(dataDir, dest) {
		t.Fatal("fresh project plugin records must not be trusted")
	}
	ok, err := TrustProjectPlugins(dataDir, dest)
	if err != nil || !ok {
		t.Fatalf("TrustProjectPlugins = %v, %v", ok, err)
	}
	if !ProjectPluginsTrusted(dataDir, dest) {
		t.Fatal("trusted project plugins should verify")
	}
	// Any record change invalidates the pinned hash.
	recPath := filepath.Join(dest, "acme"+ManifestRecordExt)
	raw, err := os.ReadFile(recPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recPath, append(raw, ' '), 0o644); err != nil {
		t.Fatal(err)
	}
	if ProjectPluginsTrusted(dataDir, dest) {
		t.Fatal("modified project plugin record must invalidate trust")
	}
}

func TestManifestMCPServersAndTrustNotices(t *testing.T) {
	m := newTestManifest("acme")
	src := writeManifestSource(t, &m)
	prepareManifestTree(t, src)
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

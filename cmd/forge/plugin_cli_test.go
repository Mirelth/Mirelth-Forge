package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/plugins"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func capturePluginOutput(t *testing.T, fn func() int) (int, string, string) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = outW, errW
	code := 0
	func() {
		defer func() {
			os.Stdout, os.Stderr = oldOut, oldErr
			_ = outW.Close()
			_ = errW.Close()
		}()
		code = fn()
	}()
	out, _ := io.ReadAll(outR)
	errOut, _ := io.ReadAll(errR)
	_ = outR.Close()
	_ = errR.Close()
	return code, string(out), string(errOut)
}

func writePluginCLIManifest(t *testing.T, name string, signKey ed25519.PrivateKey) string {
	t.Helper()
	src := t.TempDir()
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
	m := plugins.Manifest{
		Schema:        1,
		Name:          name,
		Version:       "2.0.0",
		Description:   "cli test bundle",
		Skills:        []string{"skills"},
		SlashCommands: []string{"commands"},
		SystemPrompt:  "Prefer reproducible builds.",
		MCPServers: map[string]plugins.ManifestMCPServer{
			name + "-mcp": {URL: "https://mcp.example.com"},
		},
	}
	hash, err := plugins.ComputeManifestBundleHash(&m, src)
	if err != nil {
		t.Fatal(err)
	}
	m.BundleSHA256 = hash
	if signKey != nil {
		if err := plugins.SignManifest(&m, signKey); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, plugins.ManifestFile), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return src
}

func TestPluginCLIInstallManifestLocalCustomAndForce(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	ctx := context.Background()

	localSrc := writePluginCLIManifest(t, "local-demo", nil)
	code, out, errOut := capturePluginOutput(t, func() int {
		return runPlugin(ctx, []string{"install-manifest", localSrc}, dataDir, cwd, "", "", false, false, false)
	})
	if code != 0 {
		t.Fatalf("install-manifest local exit = %d, stderr=%s", code, errOut)
	}
	for _, want := range []string{"local-demo", "scope=global", "trustLevel=local", "内容指纹：", "⚠", "local"} {
		if !strings.Contains(out, want) {
			t.Fatalf("install-manifest local output missing %q:\n%s", want, out)
		}
	}
	record := filepath.Join(dataDir, "plugins", "local-demo"+plugins.ManifestRecordExt)
	if _, err := os.Stat(record); err != nil {
		t.Fatalf("global manifest record missing: %v", err)
	}

	// Reinstalling without --force must fail, then succeed with force.
	code, _, errOut = capturePluginOutput(t, func() int {
		return runPlugin(ctx, []string{"install-manifest", localSrc}, dataDir, cwd, "", "", false, false, false)
	})
	if code == 0 || !strings.Contains(errOut, "已安装") {
		t.Fatalf("duplicate install should fail: code=%d stderr=%s", code, errOut)
	}
	code, _, errOut = capturePluginOutput(t, func() int {
		return runPlugin(ctx, []string{"install-manifest", localSrc}, dataDir, cwd, "", "", false, false, true)
	})
	if code != 0 {
		t.Fatalf("forced install failed: code=%d stderr=%s", code, errOut)
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyB64 := base64.StdEncoding.EncodeToString(pub)
	customSrc := writePluginCLIManifest(t, "custom-demo", priv)
	code, out, errOut = capturePluginOutput(t, func() int {
		return runPlugin(ctx, []string{"install-manifest", customSrc}, dataDir, cwd, "", keyB64, false, true, false)
	})
	if code != 0 {
		t.Fatalf("install-manifest custom exit = %d, stderr=%s", code, errOut)
	}
	for _, want := range []string{"custom-demo", "scope=project", "trustLevel=custom", "/mcp-trust"} {
		if !strings.Contains(out, want) {
			t.Fatalf("install-manifest custom output missing %q:\n%s", want, out)
		}
	}
	if _, err := os.Stat(filepath.Join(cwd, ".forge", "plugins", "custom-demo"+plugins.ManifestRecordExt)); err != nil {
		t.Fatalf("project manifest record missing: %v", err)
	}
	if keys := plugins.LoadTrustedManifestKeys(dataDir); len(keys) != 1 {
		t.Fatalf("custom marketplace key was not persisted: %+v", keys)
	}

	code, _, errOut = capturePluginOutput(t, func() int {
		return runPlugin(ctx, []string{"install-manifest"}, dataDir, cwd, "", "", false, false, false)
	})
	if code == 0 || !strings.Contains(errOut, "用法") {
		t.Fatalf("missing source should print usage: code=%d stderr=%s", code, errOut)
	}
	badKey := base64.StdEncoding.EncodeToString([]byte("short"))
	code, _, errOut = capturePluginOutput(t, func() int {
		return runPlugin(ctx, []string{"install-manifest", customSrc}, dataDir, cwd, "", badKey, false, false, false)
	})
	if code == 0 || !strings.Contains(errOut, "公钥无效") {
		t.Fatalf("invalid --key should fail: code=%d stderr=%s", code, errOut)
	}
}

func TestPluginCLIListUnifiesWasmAndManifest(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	ctx := context.Background()

	// Empty state still points at both install flows.
	code, out, _ := capturePluginOutput(t, func() int {
		return runPlugin(ctx, []string{"list"}, dataDir, cwd, "", "", false, false, false)
	})
	if code != 0 || !strings.Contains(out, "install-manifest") {
		t.Fatalf("empty list should mention manifest install: code=%d out=%s", code, out)
	}

	// WASM plugin (global).
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	wasmDir := filepath.Join(dataDir, "wasm")
	if err := os.MkdirAll(wasmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	meta := synth.WASMToolMetadata{
		Name:        "wasm-demo",
		Description: "signed wasm plugin",
		Version:     "1.0.0",
		PublicKey:   pub,
	}
	metaRaw, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wasmDir, "wasm-demo.meta.json"), metaRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wasmDir, "wasm-demo.wasm"), []byte("wasm"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Manifest plugins: local (global), custom (global), and an untrusted project one.
	localSrc := writePluginCLIManifest(t, "local-demo", nil)
	if code, _, errOut := capturePluginOutput(t, func() int {
		return runPlugin(ctx, []string{"install-manifest", localSrc}, dataDir, cwd, "", "", false, false, false)
	}); code != 0 {
		t.Fatalf("install local manifest: %s", errOut)
	}
	customPub, customPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	customKey := base64.StdEncoding.EncodeToString(customPub)
	customSrc := writePluginCLIManifest(t, "custom-demo", customPriv)
	if code, _, errOut := capturePluginOutput(t, func() int {
		return runPlugin(ctx, []string{"install-manifest", customSrc}, dataDir, cwd, "", customKey, false, false, false)
	}); code != 0 {
		t.Fatalf("install custom manifest: %s", errOut)
	}
	projectSrc := writePluginCLIManifest(t, "project-demo", nil)
	if code, _, errOut := capturePluginOutput(t, func() int {
		return runPlugin(ctx, []string{"install-manifest", projectSrc}, dataDir, cwd, "", "", false, true, false)
	}); code != 0 {
		t.Fatalf("install project manifest: %s", errOut)
	}

	code, out, _ = capturePluginOutput(t, func() int {
		return runPlugin(ctx, []string{"list"}, dataDir, cwd, "", "", false, false, false)
	})
	if code != 0 {
		t.Fatalf("list exit = %d:\n%s", code, out)
	}
	for _, want := range []string{
		"SCOPE", "TYPE", "TRUSTLEVEL", "FINGERPRINT",
		"global", "wasm", "wasm-demo", "pinned-index", synth.WASMKeyFingerprint(pub),
		"manifest", "local-demo", "custom-demo", "project-demo",
		"local", "custom",
		"skills=1 commands=1 mcp=1",
		"项目插件在 /mcp-trust 前一律按 local 处理",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("list output missing %q:\n%s", want, out)
		}
	}
	records := plugins.LoadManifestRecordsWithOptions(plugins.PluginDirs(dataDir, cwd), plugins.RecordLoadOptions{
		CustomKeys: plugins.LoadTrustedManifestKeys(dataDir),
	})
	for _, rec := range records {
		if rec.Name == "custom-demo" && rec.Trust != plugins.TrustCustom {
			t.Fatalf("custom manifest should stay custom in list: %+v", rec)
		}
		if rec.ContentSHA256 != "" && !strings.Contains(out, rec.ContentSHA256[:16]) {
			t.Fatalf("list output missing fingerprint %s for %s:\n%s", rec.ContentSHA256[:16], rec.Name, out)
		}
	}

	// Project install shows up with project scope and local trust before /mcp-trust.
	if !strings.Contains(out, "project") || !strings.Contains(out, filepath.Join(cwd, ".forge", "plugins")) {
		t.Fatalf("list output missing project scope path:\n%s", out)
	}
}

func TestPluginCLIRemoveManifest(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	ctx := context.Background()

	src := writePluginCLIManifest(t, "local-demo", nil)
	if code, _, errOut := capturePluginOutput(t, func() int {
		return runPlugin(ctx, []string{"install-manifest", src}, dataDir, cwd, "", "", false, false, false)
	}); code != 0 {
		t.Fatalf("install global manifest: %s", errOut)
	}
	if code, _, errOut := capturePluginOutput(t, func() int {
		return runPlugin(ctx, []string{"install-manifest", src}, dataDir, cwd, "", "", false, true, false)
	}); code != 0 {
		t.Fatalf("install project manifest: %s", errOut)
	}
	// Same-named WASM artifacts in the WASM dir must survive remove-manifest.
	wasmDir := filepath.Join(dataDir, "wasm")
	if err := os.MkdirAll(wasmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wasmFile := filepath.Join(wasmDir, "local-demo.wasm")
	if err := os.WriteFile(wasmFile, []byte("wasm"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := capturePluginOutput(t, func() int {
		return runPlugin(ctx, []string{"remove-manifest", "local-demo"}, dataDir, cwd, "", "", false, true, false)
	})
	if code != 0 || !strings.Contains(out, "已从") || !strings.Contains(out, "local-demo") {
		t.Fatalf("remove-manifest project: code=%d out=%s stderr=%s", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(cwd, ".forge", "plugins", "local-demo"+plugins.ManifestRecordExt)); !os.IsNotExist(err) {
		t.Fatalf("project record should be removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "plugins", "local-demo"+plugins.ManifestRecordExt)); err != nil {
		t.Fatalf("global record must remain: %v", err)
	}
	if _, err := os.Stat(wasmFile); err != nil {
		t.Fatalf("WASM artifact must not be removed: %v", err)
	}

	// Fallback removes the remaining global copy.
	code, out, errOut = capturePluginOutput(t, func() int {
		return runPlugin(ctx, []string{"remove-manifest", "local-demo"}, dataDir, cwd, "", "", false, true, false)
	})
	if code != 0 || !strings.Contains(out, filepath.Join(dataDir, "plugins")) {
		t.Fatalf("remove-manifest global fallback: code=%d out=%s stderr=%s", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "plugins", "local-demo")); !os.IsNotExist(err) {
		t.Fatalf("global package directory should be removed: %v", err)
	}

	code, _, errOut = capturePluginOutput(t, func() int {
		return runPlugin(ctx, []string{"remove-manifest", "local-demo"}, dataDir, cwd, "", "", false, false, false)
	})
	if code == 0 || !strings.Contains(errOut, "未找到") {
		t.Fatalf("removing absent manifest should fail: code=%d stderr=%s", code, errOut)
	}
	code, _, errOut = capturePluginOutput(t, func() int {
		return runPlugin(ctx, []string{"remove-manifest"}, dataDir, cwd, "", "", false, false, false)
	})
	if code == 0 || !strings.Contains(errOut, "用法") {
		t.Fatalf("missing manifest name should print usage: code=%d stderr=%s", code, errOut)
	}
}

func TestPluginCLIManifestFlagsParseAfterSubcommand(t *testing.T) {
	key := base64.StdEncoding.EncodeToString([]byte("01234567890123456789012345678901"))
	opts, code, done := parseFlags([]string{"plugin", "install-manifest", "pkg/dir", "--project", "--key", key, "--force"})
	if done || code != 0 {
		t.Fatalf("parseFlags failed: done=%v code=%d", done, code)
	}
	if len(opts.positional) != 3 || opts.positional[0] != "plugin" || opts.positional[1] != "install-manifest" || opts.positional[2] != "pkg/dir" {
		t.Fatalf("positional = %v", opts.positional)
	}
	if !opts.skillsProject || !opts.skillsForce || opts.pluginKey != key {
		t.Fatalf("manifest flags = project:%v force:%v key:%q", opts.skillsProject, opts.skillsForce, opts.pluginKey)
	}
}

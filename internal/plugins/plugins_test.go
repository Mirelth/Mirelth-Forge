package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

type pluginFixture struct {
	index  SignedIndex
	wasm   []byte
	meta   synth.WASMToolMetadata
	priv   []byte
	pub    []byte
	sig    []byte
	server *httptest.Server
}

func newPluginFixture(t *testing.T, tamper bool) *pluginFixture {
	t.Helper()
	priv, pub, err := synth.WASMGenerateKeyPair()
	if err != nil {
		t.Fatalf("WASMGenerateKeyPair: %v", err)
	}
	wasm := security.BuildSampleAuditWASM()
	sig, _, err := synth.WASMSignWASM(wasm, priv)
	if err != nil {
		t.Fatalf("WASMSignWASM: %v", err)
	}
	meta := synth.WASMToolMetadata{
		Name:        "audit_probe",
		Description: "signed audit probe",
		Version:     "1.0.0",
		ExecuteFunc: "tool_execute",
		Parameters:  json.RawMessage(`{"type":"object"}`),
		Signature:   sig,
		PublicKey:   pub,
	}
	metaRaw, _ := json.Marshal(meta)

	mux := http.NewServeMux()
	mux.HandleFunc("/plugin.wasm", func(w http.ResponseWriter, r *http.Request) {
		out := wasm
		if tamper {
			out = append(append([]byte(nil), wasm...), 0x00)
		}
		_, _ = w.Write(out)
	})
	mux.HandleFunc("/plugin.meta.json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(metaRaw)
	})
	mux.HandleFunc("/plugin.sig", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(sig)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	sum := sha256.Sum256(wasm)
	idx := SignedIndex{
		Schema: 1,
		Plugins: []Plugin{{
			Name:        "audit_probe",
			Description: "signed audit probe",
			Versions: []Version{
				{Version: "0.9.0", URL: srv.URL + "/plugin.wasm", MetaURL: srv.URL + "/plugin.meta.json", SigURL: srv.URL + "/plugin.sig", SHA256: strings.Repeat("0", 64)},
				{Version: "1.0.0", URL: srv.URL + "/plugin.wasm", MetaURL: srv.URL + "/plugin.meta.json", SigURL: srv.URL + "/plugin.sig", SHA256: hex.EncodeToString(sum[:])},
			},
		}},
		PublicKey: base64.StdEncoding.EncodeToString(pub),
	}
	payload, err := Payload(idx.Schema, idx.Plugins)
	if err != nil {
		t.Fatal(err)
	}
	idxSig, _, err := synth.WASMSignWASM(payload, priv)
	if err != nil {
		t.Fatalf("sign index: %v", err)
	}
	idx.Signature = base64.StdEncoding.EncodeToString(idxSig)
	return &pluginFixture{index: idx, wasm: wasm, meta: meta, priv: priv, pub: pub, sig: sig, server: srv}
}

func writeIndexFile(t *testing.T, idx SignedIndex) string {
	t.Helper()
	raw, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "index.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestInstallSignedPluginAndLoad(t *testing.T) {
	fx := newPluginFixture(t, false)
	indexPath := writeIndexFile(t, fx.index)
	dest := t.TempDir()
	res, err := Install(context.Background(), InstallOptions{
		IndexRef:  indexPath,
		Name:      "audit_probe",
		PublicKey: base64.StdEncoding.EncodeToString(fx.pub),
		DestDir:   dest,
	})
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if res.Version != "1.0.0" {
		t.Errorf("version = %q, want latest 1.0.0", res.Version)
	}
	for _, ext := range []string{".wasm", ".meta.json", ".sig"} {
		if _, err := os.Stat(filepath.Join(dest, "audit_probe"+ext)); err != nil {
			t.Fatalf("missing %s: %v", ext, err)
		}
	}
	host := security.NewWASMHost(fx.pub)
	defer host.Close()
	loaded, errs := host.LoadFromDir(context.Background(), dest)
	if len(errs) > 0 {
		t.Fatalf("LoadFromDir errors: %v", errs)
	}
	if len(loaded) != 1 || loaded[0] != "audit_probe" {
		t.Fatalf("loaded = %v", loaded)
	}
	// Second install without --force is refused.
	if _, err := Install(context.Background(), InstallOptions{IndexRef: indexPath, Name: "audit_probe", PublicKey: res.PublicKeyB64, DestDir: dest}); err == nil {
		t.Fatal("duplicate install should require --force")
	}
	if _, err := Install(context.Background(), InstallOptions{IndexRef: indexPath, Name: "audit_probe", PublicKey: res.PublicKeyB64, DestDir: dest, Force: true}); err != nil {
		t.Fatalf("forced reinstall: %v", err)
	}
}

func TestInstallRejectsWrongKeyAndTampering(t *testing.T) {
	fx := newPluginFixture(t, false)
	indexPath := writeIndexFile(t, fx.index)
	otherPriv, otherPub, _ := synth.WASMGenerateKeyPair()
	_ = otherPriv
	_, err := Install(context.Background(), InstallOptions{
		IndexRef:  indexPath,
		Name:      "audit_probe",
		PublicKey: base64.StdEncoding.EncodeToString(otherPub),
		DestDir:   t.TempDir(),
	})
	if err == nil {
		t.Fatal("wrong key should fail index verification")
	}

	tampered := newPluginFixture(t, true)
	tamperedPath := writeIndexFile(t, tampered.index)
	_, err = Install(context.Background(), InstallOptions{
		IndexRef:  tamperedPath,
		Name:      "audit_probe",
		PublicKey: base64.StdEncoding.EncodeToString(tampered.pub),
		DestDir:   t.TempDir(),
	})
	if err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("tampered artifact error = %v, want sha256 mismatch", err)
	}
}

func TestInstallRejectsUnsignedMeta(t *testing.T) {
	fx := newPluginFixture(t, false)
	unsigned := fx.meta
	unsigned.Signature = nil
	metaRaw, _ := json.Marshal(unsigned)
	sum := sha256.Sum256(fx.wasm)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/plugin.wasm":
			_, _ = w.Write(fx.wasm)
		case "/plugin.meta.json":
			_, _ = w.Write(metaRaw)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	fx.index.Plugins[0].Versions = []Version{{
		Version: "1.0.0", URL: srv.URL + "/plugin.wasm", MetaURL: srv.URL + "/plugin.meta.json",
		SHA256: hex.EncodeToString(sum[:]),
	}}
	payload, _ := Payload(fx.index.Schema, fx.index.Plugins)
	sig, _, _ := synth.WASMSignWASM(payload, fx.priv)
	fx.index.Signature = base64.StdEncoding.EncodeToString(sig)
	indexPath := writeIndexFile(t, fx.index)
	_, err := Install(context.Background(), InstallOptions{
		IndexRef:  indexPath,
		Name:      "audit_probe",
		PublicKey: base64.StdEncoding.EncodeToString(fx.pub),
		DestDir:   t.TempDir(),
	})
	if err == nil || !strings.Contains(err.Error(), "签名") {
		t.Fatalf("unsigned meta error = %v, want missing-signature error", err)
	}
}

func TestListInstalledAndRemove(t *testing.T) {
	fx := newPluginFixture(t, false)
	indexPath := writeIndexFile(t, fx.index)
	dest := t.TempDir()
	global := filepath.Join(dest, "global")
	project := filepath.Join(dest, "project")
	if _, err := Install(context.Background(), InstallOptions{
		IndexRef: indexPath, Name: "audit_probe",
		PublicKey: base64.StdEncoding.EncodeToString(fx.pub), DestDir: global,
	}); err != nil {
		t.Fatal(err)
	}
	list := ListInstalled(map[string]string{"global": global, "project": project})
	if len(list) != 1 || list[0].Name != "audit_probe" || list[0].Scope != "global" || list[0].Version != "1.0.0" {
		t.Fatalf("ListInstalled = %+v", list)
	}
	if err := Remove(global, "audit_probe"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if got := ListInstalled(map[string]string{"global": global}); len(got) != 0 {
		t.Fatalf("plugins remain after remove: %+v", got)
	}
	if err := Remove(global, "audit_probe"); err == nil {
		t.Fatal("removing a missing plugin should error")
	}
}

func TestInstallRejectsPlainHTTPIndexAndBadNames(t *testing.T) {
	fx := newPluginFixture(t, false)
	if _, err := Install(context.Background(), InstallOptions{
		IndexRef:  "http://example.com/index.json",
		Name:      "audit_probe",
		PublicKey: base64.StdEncoding.EncodeToString(fx.pub),
		DestDir:   t.TempDir(),
	}); err == nil {
		t.Fatal("plain HTTP index should be rejected")
	}
	bad := fx.index
	bad.Plugins[0].Name = "../evil"
	payload, _ := Payload(bad.Schema, bad.Plugins)
	sig, _, _ := synth.WASMSignWASM(payload, fx.priv)
	bad.Signature = base64.StdEncoding.EncodeToString(sig)
	path := writeIndexFile(t, bad)
	if _, err := Install(context.Background(), InstallOptions{
		IndexRef: path, Name: "../evil", PublicKey: base64.StdEncoding.EncodeToString(fx.pub), DestDir: t.TempDir(),
	}); err == nil {
		t.Fatal("path-traversal plugin name should be rejected")
	}
}

func TestFindPluginAndLatestVersion(t *testing.T) {
	idx := &SignedIndex{Plugins: []Plugin{
		{Name: "audit_probe", Versions: []Version{{Version: "1.0.0"}, {Version: "2.1.0"}, {Version: "1.9.9"}}},
		{Name: "formatter", Versions: []Version{{Version: "0.2.0"}}},
	}}
	entry, ok := FindPlugin(idx, "AUDIT_PROBE")
	if !ok || entry.Name != "audit_probe" {
		t.Fatalf("FindPlugin = %+v, %v", entry, ok)
	}
	if _, ok := FindPlugin(idx, "missing"); ok {
		t.Fatal("FindPlugin found a missing plugin")
	}
	latest, err := LatestVersion(*entry)
	if err != nil || latest.Version != "2.1.0" {
		t.Fatalf("LatestVersion = %+v, %v", latest, err)
	}
	if _, err := LatestVersion(Plugin{Name: "empty"}); err == nil {
		t.Fatal("empty versions should error")
	}
}

package upgrade

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"0.4.0", "0.4.0", 0},
		{"v0.4.0", "0.4.0", 0},
		{"0.4.0", "0.4.1", -1},
		{"0.5", "0.4.9", 1},
		{"1.0.0-rc1", "1.0.0", -1},
		{"1.0.0", "1.0.0-rc1", 1},
		{"1.0.0-rc2", "1.0.0-rc1", 1},
		{"1.0", "1.0.1", -1},
	}
	for _, c := range cases {
		if got := CompareVersions(c.a, c.b); got != c.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestAssetName(t *testing.T) {
	if got := AssetName("v0.4.1", "linux", "amd64"); got != "forge-0.4.1-linux-amd64.tar.gz" {
		t.Fatalf("unexpected linux asset name %q", got)
	}
	if got := AssetName("0.4.1", "windows", "arm64"); got != "forge-0.4.1-windows-arm64.zip" {
		t.Fatalf("unexpected windows asset name %q", got)
	}
}

func TestParseChecksums(t *testing.T) {
	sum := sha256.Sum256([]byte("forge"))
	hexSum := hex.EncodeToString(sum[:])
	raw := []byte(hexSum + "  forge-0.4.0-linux-amd64.tar.gz\n" +
		hexSum + " *forge-0.4.0-windows-amd64.zip\r\n" +
		"not-a-checksum  ignored\n")
	got, err := ParseChecksums(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got["forge-0.4.0-linux-amd64.tar.gz"] != hexSum || got["forge-0.4.0-windows-amd64.zip"] != hexSum {
		t.Fatalf("unexpected checksums: %v", got)
	}
	if _, err := ParseChecksums([]byte("garbage")); err == nil {
		t.Fatal("expected an error for an invalid checksum file")
	}
}

func TestVerifyChecksum(t *testing.T) {
	data := []byte("payload")
	sum := sha256.Sum256(data)
	if err := VerifyChecksum(data, hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	if err := VerifyChecksum(data, ""); err == nil {
		t.Fatal("expected an error for a missing checksum")
	}
	if err := VerifyChecksum(data, hex.EncodeToString(make([]byte, 32))); err == nil {
		t.Fatal("expected an error for a mismatched checksum")
	}
}

func TestExtractBinaryTarGz(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := []byte("#!/bin/sh\necho forge\n")
	if err := tw.WriteHeader(&tar.Header{Name: "forge-0.4.0-linux-amd64/forge", Mode: 0o755, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	gz.Close()

	got, err := ExtractBinary("forge-0.4.0-linux-amd64.tar.gz", buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("unexpected binary: %q", got)
	}
}

func TestExtractBinaryZip(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("forge-0.4.0-windows-amd64/forge.exe")
	if err != nil {
		t.Fatal(err)
	}
	body := []byte("MZ fake exe")
	if _, err := w.Write(body); err != nil {
		t.Fatal(err)
	}
	zw.Close()

	got, err := ExtractBinary("forge-0.4.0-windows-amd64.zip", buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("unexpected binary: %q", got)
	}
}

func TestInstallReplacesTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "forge")
	if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Install(target, []byte("new")); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new" {
		t.Fatalf("target content = %q, want new", got)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(target)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o111 == 0 {
			t.Fatalf("installed binary is not executable: %v", info.Mode())
		}
	}
}

func TestCheckLatestRelease(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "application/vnd.github+json" {
			t.Errorf("missing Accept header")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name": "v0.5.0",
			"assets": []map[string]string{
				{"name": "forge-0.5.0-linux-amd64.tar.gz", "browser_download_url": srvURL(r)},
				{"name": "SHA256SUMS.txt", "browser_download_url": srvURL(r)},
			},
		})
	}))
	defer srv.Close()

	rel, newer, err := Check(context.Background(), srv.Client(), srv.URL, "0.4.0")
	if err != nil {
		t.Fatal(err)
	}
	if rel.Version != "0.5.0" || !newer {
		t.Fatalf("unexpected release: %+v newer=%v", rel, newer)
	}
	if rel.Assets["forge-0.5.0-linux-amd64.tar.gz"] == "" {
		t.Fatal("asset URL missing")
	}

	_, newer, err = Check(context.Background(), srv.Client(), srv.URL, "0.5.0")
	if err != nil {
		t.Fatal(err)
	}
	if newer {
		t.Fatal("same version must not be considered newer")
	}
}

func srvURL(r *http.Request) string {
	return "https://github.com" + r.URL.Path
}

func TestHostAllowed(t *testing.T) {
	for _, host := range []string{"github.com", "api.github.com", "objects.githubusercontent.com"} {
		if !HostAllowed(host) {
			t.Fatalf("host %q should be allowed", host)
		}
	}
	for _, host := range []string{"evil.com", "github.com.evil.com", ""} {
		if HostAllowed(host) {
			t.Fatalf("host %q should be rejected", host)
		}
	}
}

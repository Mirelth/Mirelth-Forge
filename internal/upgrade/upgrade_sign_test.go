package upgrade

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
)

func TestVerifyChecksumSignature(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sums := []byte("abc  forge-1.0.0-linux-amd64.tar.gz\n")
	sig := ed25519.Sign(priv, sums)

	if err := VerifyChecksumSignature(sums, sig, pub); err != nil {
		t.Fatalf("raw signature rejected: %v", err)
	}
	b64 := []byte(base64.StdEncoding.EncodeToString(sig) + "\n")
	if err := VerifyChecksumSignature(sums, b64, pub); err != nil {
		t.Fatalf("base64 signature rejected: %v", err)
	}
	if err := VerifyChecksumSignature([]byte("tampered\n"), b64, pub); err == nil {
		t.Fatal("tampered checksum manifest accepted")
	}
	if err := VerifyChecksumSignature(sums, []byte("short"), pub); err == nil {
		t.Fatal("malformed signature accepted")
	}
	if err := VerifyChecksumSignature(sums, sig, []byte("bad")); err == nil {
		t.Fatal("malformed public key accepted")
	}
}

func TestReleasePublicKeyDefaultAndOverride(t *testing.T) {
	t.Setenv("FORGE_UPGRADE_PUBKEY_B64", "")
	pub, err := ReleasePublicKey()
	if err != nil || len(pub) != ed25519.PublicKeySize {
		t.Fatalf("default release public key invalid: len=%d err=%v", len(pub), err)
	}
	t.Setenv("FORGE_UPGRADE_PUBKEY_B64", "not-base64!")
	if _, err := ReleasePublicKey(); err == nil {
		t.Fatal("invalid override accepted")
	}
}

func TestSignatureAssetName(t *testing.T) {
	if got := SignatureAssetName(); !strings.HasSuffix(got, ".sig") {
		t.Fatalf("signature asset = %q", got)
	}
}

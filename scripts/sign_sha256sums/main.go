// Command sign_sha256sums signs a release checksum manifest with Ed25519.
//
// Usage:
//
//	FORGE_RELEASE_ED25519_KEY=<base64 32-byte seed or 64-byte key> go run ./scripts/sign_sha256sums SHA256SUMS.txt
//
// It writes <file>.sig containing the base64 signature (64 bytes).
package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: sign_sha256sums <file>")
		os.Exit(2)
	}
	rawKey := strings.TrimSpace(os.Getenv("FORGE_RELEASE_ED25519_KEY"))
	if rawKey == "" {
		fmt.Fprintln(os.Stderr, "FORGE_RELEASE_ED25519_KEY is not set")
		os.Exit(2)
	}
	key, err := base64.StdEncoding.DecodeString(rawKey)
	if err != nil {
		fmt.Fprintf(os.Stderr, "decode key: %v\n", err)
		os.Exit(1)
	}
	var priv ed25519.PrivateKey
	switch len(key) {
	case ed25519.SeedSize:
		priv = ed25519.NewKeyFromSeed(key)
	case ed25519.PrivateKeySize:
		priv = ed25519.PrivateKey(key)
	default:
		fmt.Fprintf(os.Stderr, "invalid Ed25519 key length %d (want 32 or 64)\n", len(key))
		os.Exit(1)
	}
	data, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "read %s: %v\n", os.Args[1], err)
		os.Exit(1)
	}
	sig := ed25519.Sign(priv, data)
	if err := os.WriteFile(os.Args[1]+".sig", []byte(base64.StdEncoding.EncodeToString(sig)+"\n"), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "write signature: %v\n", err)
		os.Exit(1)
	}
	pub := priv.Public().(ed25519.PublicKey)
	fmt.Printf("signed %s (pubkey=%s)\n", os.Args[1], base64.StdEncoding.EncodeToString(pub))
}

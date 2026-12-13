//go:build ignore

package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintf(os.Stderr, "usage: go run ./scripts/sign.go <input-file> <output-sig-file>\n")
		os.Exit(2)
	}
	seedB64 := strings.TrimSpace(os.Getenv("SIGNING_PRIVATE_KEY"))
	if seedB64 == "" {
		fmt.Fprintln(os.Stderr, "SIGNING_PRIVATE_KEY env var is required")
		os.Exit(1)
	}
	seed, err := base64.StdEncoding.DecodeString(seedB64)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid base64 signing key: %v\n", err)
		os.Exit(1)
	}
	var priv ed25519.PrivateKey
	switch len(seed) {
	case ed25519.SeedSize:
		priv = ed25519.NewKeyFromSeed(seed)
	case ed25519.PrivateKeySize:
		priv = ed25519.PrivateKey(seed)
	default:
		fmt.Fprintf(os.Stderr, "unexpected key length: %d bytes\n", len(seed))
		os.Exit(1)
	}

	data, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "read %s: %v\n", os.Args[1], err)
		os.Exit(1)
	}
	sig := ed25519.Sign(priv, data)
	out := base64.StdEncoding.EncodeToString(sig) + "\n"
	if err := os.WriteFile(os.Args[2], []byte(out), 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "write %s: %v\n", os.Args[2], err)
		os.Exit(1)
	}
}

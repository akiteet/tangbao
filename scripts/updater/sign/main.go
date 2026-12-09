// Command sign prints the base64 Ed25519 signature of the SHA-256 digest of
// a file — the same algorithm mygo v0.7.4's internal/update.Sign uses for
// update archives (base64(ed25519.Sign(key, sha256(archive)))).
//
// github.com/egoist/mygo/internal/update cannot be imported from outside the
// mygo module (Go internal-package rule), so the algorithm is implemented
// inline; the signature is verified against scripts/updater/mygo-update.pub
// before it is printed. The private key is read but never printed.
package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	keyPath := flag.String("key", "", "path of mygo-update.key (base64, 64 bytes)")
	file := flag.String("archive", "", "file to sign (its SHA-256 digest is signed)")
	flag.Parse()
	if *keyPath == "" || *file == "" {
		flag.Usage()
		os.Exit(2)
	}
	raw, err := os.ReadFile(*keyPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	key, err := parsePrivateKey(string(raw))
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", *keyPath, err)
		os.Exit(1)
	}
	f, err := os.Open(*file)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	digest := h.Sum(nil)
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(key, digest))

	// Self-check: the signature must verify against the repo public key, so
	// a key/config mismatch can never publish an unverifiable manifest.
	pub, err := parsePublicKey(pubText())
	if err != nil {
		fmt.Fprintf(os.Stderr, "scripts/updater/mygo-update.pub: %v\n", err)
		os.Exit(1)
	}
	sigBytes, err := base64.StdEncoding.DecodeString(sig)
	if err != nil || !ed25519.Verify(pub, digest, sigBytes) {
		fmt.Fprintln(os.Stderr, "the signing key does not match scripts/updater/mygo-update.pub")
		os.Exit(1)
	}
	fmt.Println(sig)
}

// pubText reads the canonical repo public key, relative to the repo root
// (run the command from the repository root, as release.ps1 does).
func pubText() string {
	b, err := os.ReadFile(filepath.Join("scripts", "updater", "mygo-update.pub"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	return strings.TrimSpace(string(b))
}

func parsePublicKey(s string) (ed25519.PublicKey, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("invalid update public key")
	}
	return ed25519.PublicKey(b), nil
}

func parsePrivateKey(s string) (ed25519.PrivateKey, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil || len(b) != ed25519.PrivateKeySize {
		return nil, errors.New("invalid update private key")
	}
	return ed25519.PrivateKey(b), nil
}

package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/carlosframework/platform/internal/release"
)

type pointerStore struct {
	release.Store
	body []byte
}

func (s pointerStore) Get(_ context.Context, key string) ([]byte, string, error) {
	if key != release.SystemPointerKey("router", "stable") {
		return nil, "", fmt.Errorf("unexpected key %q", key)
	}
	return s.body, "local", nil
}

func verify(pointerPath, pubkeyPath string) (*release.SystemPointer, error) {
	body, err := os.ReadFile(pointerPath)
	if err != nil {
		return nil, err
	}
	key, err := os.ReadFile(pubkeyPath)
	if err != nil {
		return nil, err
	}
	pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(key)))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("invalid release public key")
	}
	p, _, err := release.GetSystemPointer(context.Background(), pointerStore{body: body}, ed25519.PublicKey(pub), "router", "stable")
	return p, err
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: witness-pointer POINTER PUBKEY")
		os.Exit(2)
	}
	p, err := verify(os.Args[1], os.Args[2])
	if err == nil {
		err = json.NewEncoder(os.Stdout).Encode(p)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

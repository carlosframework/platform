package main

// Unit tests for refuseScopedKey — the console's root-key-only guard on
// CARLOS_RELEASE_KEY (serve(), main.go), pulled out into its own testable
// function per issue #26 item 2: it was the single untested check protecting
// every signing door the console has, and it grew from three to five without
// ever being pinned.

import (
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func TestRefuseScopedKeyRefusesScopedSeed(t *testing.T) {
	rootSeed, _, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	rootKey, err := release.ParseSigningKey(rootSeed, "root")
	if err != nil {
		t.Fatal(err)
	}
	scopedSeed, _, err := release.MintKeyGrant(rootKey, "ci-builder", []string{release.RungCanary}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// Confirmed BEFORE the assertion it explains: if MintKeyGrant ever
	// stopped emitting the scoped prefix, refuseScopedKey would return nil
	// and the assertion below would already fail on its own (misleadingly,
	// as "no refusal") — this check is what would tell someone WHY.
	if !strings.HasPrefix(scopedSeed, release.ScopedKeyPrefix) {
		t.Fatalf("test setup: MintKeyGrant seed %q does not carry the scoped prefix — this test would pass for the wrong reason", scopedSeed)
	}

	err = refuseScopedKey(scopedSeed)
	if err == nil {
		t.Fatal("refuseScopedKey with a scoped seed = nil, want a refusal")
	}
	want := "console: CARLOS_RELEASE_KEY holds a scoped key — the console promotes with the deployment's ROOT key or runs read-only with none; a scoped key would sign pointers the fleet refuses"
	if err.Error() != want {
		t.Fatalf("refuseScopedKey error = %q, want the exact message %q", err.Error(), want)
	}
}

func TestRefuseScopedKeyAcceptsRootSeed(t *testing.T) {
	rootSeed, _, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := refuseScopedKey(rootSeed); err != nil {
		t.Fatalf("refuseScopedKey with a root seed = %v, want nil", err)
	}
}

func TestRefuseScopedKeySkipsEmpty(t *testing.T) {
	if err := refuseScopedKey(""); err != nil {
		t.Fatalf("refuseScopedKey(\"\") = %v, want nil", err)
	}
}

package main

import (
	"testing"

	"github.com/carlosframework/platform/internal/publicrelease"
)

// carlos system claims run publish-identity verifies a release's
// SHA256SUMS.txt with publicrelease.Default's key. It must be the key
// carlos update trusts for the same file.
func TestClaimsSumsKeyIsTheCLIUpdateKey(t *testing.T) {
	if publicrelease.Default().PubKey != cliUpdatePubKey {
		t.Fatalf("publicrelease key %q, cliUpdatePubKey %q", publicrelease.Default().PubKey, cliUpdatePubKey)
	}
}

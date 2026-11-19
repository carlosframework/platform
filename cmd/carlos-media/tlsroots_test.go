package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/mediahandler"
)

// rootsChildEnv marks the re-executed test binary that runs
// TestTLSRootsWithNoSystemRoots' check.
const rootsChildEnv = "CARLOS_MEDIA_TEST_ROOTS_CHILD"

// TestTLSRootsWithNoSystemRoots (branch review round 1, P1-B): the engine
// image has no CA bundle. With Go finding no system roots at all
// (SSL_CERT_FILE names nothing, SSL_CERT_DIR an empty directory), this
// package's binary still verifies a real S3 chain: its roots are the ones
// it embeds. selftest's tls-roots case is the same check, run on Fargate.
func TestTLSRootsWithNoSystemRoots(t *testing.T) {
	if os.Getenv(rootsChildEnv) != "" {
		var out bytes.Buffer
		if err := mediahandler.SelftestTLS(&out); err != nil {
			t.Fatalf("with no system roots: %s", out.String())
		}
		return
	}
	dir := t.TempDir()
	none := filepath.Join(dir, "no-certs")
	if err := os.Mkdir(none, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestTLSRootsWithNoSystemRoots$", "-test.count=1", "-test.v")
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "SSL_CERT_") && !strings.HasPrefix(kv, "GODEBUG=") {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, rootsChildEnv+"=1", "SSL_CERT_FILE="+filepath.Join(dir, "absent.pem"), "SSL_CERT_DIR="+none)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: TestTLSRootsWithNoSystemRoots") {
		t.Fatalf("the binary's own roots do not verify S3's chain: %v\n%s", err, out)
	}
}

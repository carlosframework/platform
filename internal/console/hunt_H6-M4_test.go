package console

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// H6-M4: the signed SHA256SUMS.txt does not name its tag, so release A's
// authentic sums, signature and binary served at tag B's download paths pass
// Feed.Sums and Feed.Asset. SECURE expectation: nothing is mirrored or signed
// under B, and once the origin serves B's real files again B ingests.
func TestHunt_H6_M4_ReplayedSignedSumsCannotPoisonAnotherVersion(t *testing.T) {
	fx := newConsoleFixture(t)
	feed := newHuntFeed(t, fx)
	binA := []byte("ELF carlos v0.30.0 arm64")
	binB := []byte("ELF carlos v0.30.1 arm64")
	feed.publish("v0.30.0", map[string][]byte{"carlos-linux-arm64": binA},
		strings.Repeat("a", 64)+"  carlos_0.30.0_arm64.deb")
	feed.publish("v0.30.1", map[string][]byte{"carlos-linux-arm64": binB},
		strings.Repeat("b", 64)+"  carlos_0.30.1_arm64.deb")
	seedBox(t, fx, "ie", "linux-arm64", "canary", "v0.29.0")
	owner := cliToken(t, fx, "paul@keymail.dev", "code-hunt-m4")

	// The attacker serves A's authentic files at B's paths.
	feed.replayAt("v0.30.1", "v0.30.0")
	job := huntUpdate(t, fx, owner, map[string]any{"channel": "canary", "version": "v0.30.1", "spread": "0s"})
	key := release.SystemArtifactKey("v0.30.1", "linux-arm64")
	mirrored, _, merr := fx.rel.Get(context.Background(), key)
	p, _, perr := release.GetSystemPointer(context.Background(), fx.rel, fx.pub, "router", "canary")
	if merr == nil && bytes.Equal(mirrored, binA) {
		t.Errorf("H6-M4 mirror: v0.30.0's bytes were mirrored under %s (job error %q)", key, job["error"])
	} else if merr != nil && !errors.Is(merr, os.ErrNotExist) {
		t.Fatal(merr)
	}
	if perr == nil && p.Current.Version == "v0.30.1" {
		t.Errorf("H6-M4 pointer: canary signed as v0.30.1 over artifact sha %s (A's bytes: %v)", p.Current.Artifacts["linux-arm64"].SHA256,
			bytes.Equal(mirrored, binA))
	}

	// The origin is repaired; the operator re-runs the update.
	feed.repair("v0.30.1")
	job = huntUpdate(t, fx, owner, map[string]any{"channel": "canary", "version": "v0.30.1", "spread": "0s"})
	if e, _ := job["error"].(string); e != "" {
		t.Errorf("H6-M4 recovery: the correct v0.30.1 can no longer be ingested: %s", e)
	}
}

//go:build linux

package ops

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/dbverify"
)

// TestWriteLocalVerifyFollowsNoLink: the drill's local copy is written
// through boxself.WriteFile, so a symlink planted at verify.json (or at a
// guessable scratch name beside it) is never written through; the file it
// points at is untouched.
func TestWriteLocalVerifyFollowsNoLink(t *testing.T) {
	rec := &dbverify.Record{V: 2, Box: "jolly-otter", CheckedAt: time.Now().UTC(), Hosts: map[string]dbverify.Verdict{}}
	for _, at := range []string{"verify.json", "verify.json.tmp"} {
		t.Run(at, func(t *testing.T) {
			data := t.TempDir()
			victim := filepath.Join(t.TempDir(), "victim")
			if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(data, "monitor"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(victim, filepath.Join(data, "monitor", at)); err != nil {
				t.Fatal(err)
			}
			err := writeLocalVerify(data, rec)
			if at == "verify.json" && err == nil {
				t.Fatal("a write through a symlinked verify.json succeeded")
			}
			if at != "verify.json" && err != nil {
				t.Fatalf("a link beside the target blocked the write: %v", err)
			}
			if body, err := os.ReadFile(victim); err != nil || string(body) != "keep" {
				t.Fatalf("the link target was touched: %q, %v", body, err)
			}
		})
	}
}

package host

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSystemChannelDefaultsToStable(t *testing.T) {
	if got := systemChannel(func(string) string { return "" }); got != "stable" {
		t.Fatalf("default = %q", got)
	}
	if got := systemChannel(func(k string) string {
		if k == systemChannelEnv {
			return " canary "
		}
		return ""
	}); got != "canary" {
		t.Fatalf("env = %q", got)
	}
}

func TestSystemStateProbeReadsRootsResult(t *testing.T) {
	opt := t.TempDir()
	if got := systemStateProbe(opt); got != nil {
		t.Fatalf("no result.json → %+v, want nil", got)
	}
	root := systemRootDir(opt)
	os.MkdirAll(root, 0o755)
	at := time.Date(2026, 9, 6, 9, 0, 0, 0, time.UTC)
	writeJSONDurable(filepath.Join(root, "result.json"), systemResult{Channel: "stable", Version: "v3", PromotedAt: at, Outcome: "applied", At: at}, 0o644)
	got := systemStateProbe(opt)
	if got == nil || got.Version != "v3" || got.Outcome != "applied" || !got.PromotedAt.Equal(at) {
		t.Fatalf("probe = %+v", got)
	}
}

//go:build linux

package host

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// plan9Fix2Systemctl fakes systemctl for a stopped edge whose unit file state
// is enabled. It records every call.
func plan9Fix2Systemctl(t *testing.T, enabled string, calls *[]string) {
	t.Helper()
	restore := claimSystemctl
	t.Cleanup(func() { claimSystemctl = restore })
	restoreOwner := claimQuiesceOwner
	t.Cleanup(func() { claimQuiesceOwner = restoreOwner })
	claimQuiesceOwner = func() (int, int, error) { return 1 << 30, 1 << 30, nil }
	claimSystemctl = func(_ context.Context, args ...string) ([]byte, error) {
		*calls = append(*calls, strings.Join(args, " "))
		switch args[0] {
		case "is-enabled":
			return []byte(enabled + "\n"), nil
		case "show":
			return []byte("inactive\n"), nil
		}
		return nil, nil
	}
}

func plan9Fix2MaskOwner(t *testing.T) string {
	t.Helper()
	restore := claimEdgeMaskOwner
	t.Cleanup(func() { claimEdgeMaskOwner = restore })
	claimEdgeMaskOwner = filepath.Join(t.TempDir(), "edge-mask")
	return claimEdgeMaskOwner
}

func plan9Fix2Boot(t *testing.T) string {
	t.Helper()
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(boot))
}

// m-7: a runtime mask left by a migration that was killed while masked is
// recognised as the migration's own and lifted by the next attempt.
func TestPlan9Fix2QuiesceLiftsMaskLeftByCrashedAttempt(t *testing.T) {
	var calls []string
	plan9Fix2Systemctl(t, "masked-runtime", &calls)
	owner := plan9Fix2MaskOwner(t)
	if err := os.WriteFile(owner, []byte(plan9Fix2Boot(t)), 0600); err != nil {
		t.Fatal(err)
	}
	release, err := quiesceLegacyClaimJournals(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	release()
	if !slices.Contains(calls, "unmask --runtime carlos-edge.service") {
		t.Fatalf("mask left by a crashed migration not lifted: %v", calls)
	}
	if _, err = os.Stat(owner); !os.IsNotExist(err) {
		t.Fatalf("mask record kept after the mask was lifted: %v", err)
	}
}

// m-7: the record is written before the mask, so a kill between the two still
// leaves the mask recognisable.
func TestPlan9Fix2QuiesceRecordsMaskBeforeMasking(t *testing.T) {
	var calls []string
	plan9Fix2Systemctl(t, "enabled", &calls)
	owner := plan9Fix2MaskOwner(t)
	restore := claimSystemctl
	claimSystemctl = func(ctx context.Context, args ...string) ([]byte, error) {
		if args[0] == "mask" {
			if raw, err := os.ReadFile(owner); err != nil || string(raw) != plan9Fix2Boot(t) {
				t.Errorf("masked before the record was written: %q %v", raw, err)
			}
		}
		return restore(ctx, args...)
	}
	release, err := quiesceLegacyClaimJournals(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	release()
	if !slices.Contains(calls, "mask --runtime carlos-edge.service") || !slices.Contains(calls, "unmask --runtime carlos-edge.service") {
		t.Fatalf("calls: %v", calls)
	}
	if _, err = os.Stat(owner); !os.IsNotExist(err) {
		t.Fatalf("mask record kept: %v", err)
	}
}

// m-7: an operator's runtime mask, or one with a record from another boot,
// is never lifted.
func TestPlan9Fix2QuiesceKeepsOperatorMask(t *testing.T) {
	for _, record := range []string{"", "another-boot"} {
		var calls []string
		plan9Fix2Systemctl(t, "masked-runtime", &calls)
		owner := plan9Fix2MaskOwner(t)
		if record != "" {
			if err := os.WriteFile(owner, []byte(record), 0600); err != nil {
				t.Fatal(err)
			}
		}
		release, err := quiesceLegacyClaimJournals(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		release()
		for _, call := range calls {
			if strings.HasPrefix(call, "unmask") || strings.HasPrefix(call, "mask") {
				t.Fatalf("record %q: operator mask touched: %v", record, calls)
			}
		}
		if _, err = os.Stat(owner); !os.IsNotExist(err) {
			t.Fatalf("stale record kept: %v", err)
		}
	}
}

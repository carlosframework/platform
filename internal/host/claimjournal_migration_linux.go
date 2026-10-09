//go:build linux

package host

import (
	"context"
	"errors"
	"github.com/carlosframework/platform/internal/hostbox"
	"golang.org/x/sys/unix"
	"log"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

var claimQuiesceOwner = claimStateOwner

// claimEdgeMaskOwner records that the migration, not an operator, put the
// edge's runtime mask in place. It holds the boot ID and is written before
// the mask: a runtime mask ends at reboot, so a record from another boot is
// stale. It lives in root's own journal directory, which the agent cannot
// write.
var claimEdgeMaskOwner = "/var/lib/carlos-claims/edge-mask"

var claimSystemctl = func(ctx context.Context, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, "systemctl", args...).Output()
}

func claimEdgeStopped(ctx context.Context) error {
	state, err := claimSystemctl(ctx, "show", "-p", "ActiveState", "--value", "carlos-edge.service")
	if err != nil || (strings.TrimSpace(string(state)) != "inactive" && strings.TrimSpace(string(state)) != "failed") {
		return errors.Join(err, hostbox.ErrTypedJournal)
	}
	return nil
}

// Migration is an offline upgrade. A running edge refuses before any mask is
// written; otherwise runtime-mask the stopped edge, check again, and retain
// the mask through the import. A live controller or same-UID child refuses
// migration; the operator stops them before retrying.
func quiesceLegacyClaimJournals(ctx context.Context) (func(), error) {
	uid, _, err := claimQuiesceOwner()
	if err != nil {
		return nil, err
	}
	if err = claimEdgeStopped(ctx); err != nil {
		return nil, err
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return nil, err
	}
	record, err := os.ReadFile(claimEdgeMaskOwner)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	before, err := claimSystemctl(ctx, "is-enabled", "carlos-edge.service")
	state := strings.TrimSpace(string(before))
	masked := state == "masked" || state == "masked-runtime"
	if err != nil && !masked {
		return nil, err
	}
	// A runtime mask recorded in this boot was left by a migration that was
	// killed while masked: it is ours to lift. Any other existing mask belongs
	// to its operator and stays in place, and a record that names no live
	// mask of ours is stale.
	ours := state == "masked-runtime" && len(record) != 0 && string(record) == strings.TrimSpace(string(boot))
	if !ours && record != nil {
		if err = os.Remove(claimEdgeMaskOwner); err != nil {
			return nil, err
		}
	}
	if !masked {
		if err = os.WriteFile(claimEdgeMaskOwner, []byte(strings.TrimSpace(string(boot))), 0600); err != nil {
			return nil, err
		}
		if _, err = claimSystemctl(ctx, "mask", "--runtime", "carlos-edge.service"); err != nil {
			return nil, err
		}
		ours = true
	}
	release := func() {
		if !ours {
			return
		}
		if _, err := claimSystemctl(context.Background(), "unmask", "--runtime", "carlos-edge.service"); err != nil {
			log.Printf("claim journal migration: edge runtime mask remains: %v", err)
			return
		}
		if err := os.Remove(claimEdgeMaskOwner); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("claim journal migration: edge mask record remains: %v", err)
		}
	}
	// The edge may have started between the first check and the mask.
	if err = claimEdgeStopped(ctx); err != nil {
		release()
		return nil, err
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		release()
		return nil, err
	}
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		var st unix.Stat_t
		if err = unix.Stat("/proc/"+entry.Name(), &st); errors.Is(err, unix.ENOENT) {
			continue
		}
		if err != nil || int(st.Uid) == uid {
			release()
			return nil, errors.Join(err, hostbox.ErrTypedJournal)
		}
	}
	return release, nil
}

func recoverLegacyClaimEdgeMask(ctx context.Context) error {
	record, err := os.ReadFile(claimEdgeMaskOwner)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	before, err := claimSystemctl(ctx, "is-enabled", "carlos-edge.service")
	state := strings.TrimSpace(string(before))
	if err != nil && state != "masked" && state != "masked-runtime" {
		return err
	}
	if state == "masked-runtime" && string(record) == strings.TrimSpace(string(boot)) {
		if _, err = claimSystemctl(ctx, "unmask", "--runtime", "carlos-edge.service"); err != nil {
			return err
		}
	}
	if err = os.Remove(claimEdgeMaskOwner); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

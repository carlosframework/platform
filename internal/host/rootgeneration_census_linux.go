//go:build linux

package host

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootstate"
	"golang.org/x/sys/unix"
)

// census checks the whole staged namespace, including unreserved builds. This
// verifier accepts running tenants only with root-retained launch containment.
// Other service tasks and unexplained namespaces still refuse completeness.
func (k generationKernel) census(ctx context.Context, tree string) (string, string, error) {
	before, err := k.boot()
	if err != nil {
		return "", "", err
	}
	f, err := os.Open(tree)
	if err != nil {
		return "", "", err
	}
	id, err := rootstate.Identity(f)
	f.Close()
	if err != nil {
		return "", "", err
	}
	r := release.GenerationReservation{Binding: release.GenerationBinding{Tree: tree, Path: tree, TreeIdentity: id, Executable: id}}
	digest, err := k.absent(ctx, r)
	if err != nil {
		return "", "", err
	}
	after, err := k.boot()
	if err != nil || after != before {
		return "", "", os.ErrPermission
	}
	return before, digest, nil
}
func checkedGenerationTree(ctx context.Context, tree string) error {
	state, err := rootstate.Open(tree, false, true)
	if err != nil {
		return err
	}
	defer state.Close()
	count := 0
	return filepath.WalkDir(tree, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		count++
		if count > 8192 {
			return os.ErrPermission
		}
		var st unix.Stat_t
		if err := unix.Lstat(path, &st); err != nil {
			return err
		}
		if st.Uid != 0 || st.Mode&0022 != 0 || (st.Mode&unix.S_IFMT == unix.S_IFREG && st.Nlink != 1) || (st.Mode&unix.S_IFMT != unix.S_IFREG && st.Mode&unix.S_IFMT != unix.S_IFDIR) {
			return os.ErrPermission
		}
		return nil
	})
}
func productionGenerationKernelCensus(ctx context.Context) (string, string, error) {
	if os.Geteuid() != 0 {
		return "", "", os.ErrPermission
	}
	if err := verifyStopKernelMounts("/sys/fs/cgroup", "/proc"); err != nil {
		return "", "", err
	}
	hardlinks, err := generationRead("/proc/sys/fs/protected_hardlinks")
	if err != nil || string(hardlinks) != "1\n" {
		return "", "", os.ErrPermission
	}
	tree := filepath.Join(release.OptDir(), "versions")
	if err := checkedGenerationTree(ctx, tree); err != nil {
		return "", "", err
	}
	records, _ := ctx.Value(generationCensusReservationsKey{}).([]release.GenerationReservation)
	return generationCensusRetry(ctx, func() (string, string, error) {
		return (generationKernel{proc: "/proc", cgroups: "/sys/fs/cgroup", contained: records, service: generationServiceReader(ctx)}).census(ctx, tree)
	})
}

func generationCensusRetry(ctx context.Context, inspect func() (string, string, error)) (string, string, error) {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		boot, digest, err := inspect()
		if attempt == 2 || (!errors.Is(err, os.ErrNotExist) && !errors.Is(err, unix.ESRCH)) {
			return boot, digest, err
		}
	}
}

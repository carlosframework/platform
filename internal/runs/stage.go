package runs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/release"
)

// StageFiles makes <instanceDir>/.carlos-run/<id>/ and downloads the run's
// files into it (run spec §5.2 step 3). Both directories are created
// beneath the instance's own directory, 0700, without following a symlink.
// A directory that is already there is accepted as it is: the tenant shares
// the agent's uid so its mode and owner prove nothing, the run id is
// console-minted and unguessable, and a collision only denies the tenant's
// own run. Anything else at either name (a symlink, a file, a FIFO) is a
// refusal. Each file is created O_EXCL 0600 through instancefs, so a name
// the tenant planted first is a refusal, never a write through it, and is
// streamed from the store through a limit of its recorded size plus one
// byte, so the read is bounded however large the object is; its length and
// sha256 are checked against request.json as it is written, and its name
// against PlainName. The directory exists even when there are no files: it
// is CARLOS_RUN_DIR.
//
// When a file fails after the run directory is in place, the directory is
// removed again (no symlink followed), so a refused staging leaves nothing
// half-written; a failure to remove it is joined onto the error returned.
func StageFiles(ctx context.Context, s release.Store, instanceDir string, req Request) (string, error) {
	if !ValidID(req.ID) {
		return "", fmt.Errorf("runs: %q is not a run id", req.ID)
	}
	root := filepath.Join(instanceDir, DirName)
	if _, err := instancefs.EnsureDirBeneath(instanceDir, DirName, 0o700); err != nil {
		return "", err
	}
	if _, err := instancefs.EnsureDirBeneath(root, req.ID, 0o700); err != nil {
		return "", err
	}
	dir := filepath.Join(root, req.ID)
	if err := stageEach(ctx, s, dir, req); err != nil {
		if rerr := instancefs.RemoveAllBeneath(root, req.ID); rerr != nil {
			err = errors.Join(err, rerr)
		}
		return "", err
	}
	return dir, nil
}

// stageOne streams one input into dir/f.Name: created first, so a planted
// name is refused before anything is fetched, then copied through a limit
// of f.Size+1 into the file and a hasher at once. A length or hash that is
// not the recorded one is an error; the caller removes the run directory.
func stageOne(ctx context.Context, s release.Store, dir string, req Request, f File) error {
	out, err := instancefs.OpenBeneath(dir, f.Name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	rc, _, err := release.OpenObject(ctx, s, InputKey(req.Account, req.App, req.ID, f.Name))
	if err != nil {
		return fmt.Errorf("runs: read %s: %w", f.Name, err)
	}
	defer rc.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(rc, f.Size+1))
	if err != nil {
		return fmt.Errorf("runs: read %s: %w", f.Name, err)
	}
	if n != f.Size || hex.EncodeToString(h.Sum(nil)) != f.SHA256 {
		return fmt.Errorf("runs: %s does not match its size and sha256", f.Name)
	}
	return out.Close()
}

func stageEach(ctx context.Context, s release.Store, dir string, req Request) error {
	for _, f := range req.Files {
		if !PlainName(f.Name) {
			return fmt.Errorf("runs: %q is not a plain file name", f.Name)
		}
		if err := stageOne(ctx, s, dir, req, f); err != nil {
			return err
		}
	}
	return nil
}

// RemoveRunDir deletes one run's directory, following no symlink. A tenant
// can make a tree uncleanable (by depth or mode): the caller logs the error
// and carries on, it never fails a run.
func RemoveRunDir(instanceDir, id string) error {
	if !ValidID(id) {
		return fmt.Errorf("runs: %q is not a run id", id)
	}
	return instancefs.RemoveAllBeneath(filepath.Join(instanceDir, DirName), id)
}

// SweepRunDirs deletes every instance's .carlos-run directory (run spec
// §5.8, the box sweep). It runs at agent start, before any run is picked:
// the edge's stop took every cmd unit with it (BindsTo=carlos-edge.service),
// so no run on this box is open. One instance it cannot clean (a tenant can
// make a tree uncleanable) does not stop it: it moves on to the next and
// returns every failure joined, for the caller to log.
func SweepRunDirs(dataDir string) error {
	base := filepath.Join(dataDir, "instances")
	ents, err := os.ReadDir(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		if err := instancefs.RemoveAllBeneath(filepath.Join(base, e.Name()), DirName); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

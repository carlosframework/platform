package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/imagehelper"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/safefile"
)

const (
	// imageHelperDir is the directory image-ensure makes for the helper, and
	// imageHelperFile the one file in it, which carlos-image@.service runs.
	imageHelperDir  = "/var/lib/carlos-image"
	imageHelperFile = "carlos-image"
	// imageSocketUnit is the helper's socket. Only image-ensure starts it.
	imageSocketUnit = "carlos-image.socket"
	// imageWorkerTemplate is one worker per connection to the socket, and
	// imageEnsureUnit the oneshot that runs image-ensure.
	imageWorkerTemplate = "carlos-image@.service"
	imageEnsureUnit     = "carlos-image-ensure.service"
	// imageHelperLimit bounds the fetch: the helper is a few MB.
	imageHelperLimit = 64 << 20
)

// errImageEnsureStale is a run whose inputs changed under it: another
// carlos was installed, or host.env changed what it asks for.
var errImageEnsureStale = errors.New("image-ensure: carlos or host.env changed during the run; the next run settles it")

// RunSystemImageEnsure is `carlos system image-ensure`, the root oneshot of
// carlos-image-ensure.service (edge image resize plan 2, Task 6). A box whose
// host.env asks for image resizing gets the pinned helper and its socket;
// every other box gets neither. ctx ends when systemd stops the unit.
func RunSystemImageEnsure(ctx context.Context, args []string) {
	if len(args) != 0 {
		log.Fatal("usage: carlos system image-ensure")
	}
	getenv, err := sandboxHostEnvironment()
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 110*time.Second)
	defer cancel()
	e := imageEnsure{
		dir:       imageHelperDir,
		platform:  runtime.GOOS + "-" + runtime.GOARCH,
		pin:       imagehelper.For,
		store:     func(ctx context.Context) (release.Store, error) { return openDeployStoreEnv(ctx, getenv) },
		systemctl: runscSystemctl,
		checkDir:  execsandbox.CheckRootDir,
		open:      execsandbox.OpenRootFile,
		lock:      lockImageDir,
		reap:      func(dir string) error { return safefile.ReapStages(dir, 0) },
		current:   imageEnsureCurrent,
		group:     func() bool { return groupMarkerPresent(liveEtc) },
	}
	if err := e.run(ctx, getenv); err != nil {
		log.Fatal(err)
	}
}

// imageEnsureCurrent refuses a run whose inputs changed under it: the carlos
// it runs is no longer the installed one, or host.env no longer asks what it
// asked (wanted) when the run began.
func imageEnsureCurrent(wanted bool) error {
	self, err := os.Stat("/proc/self/exe")
	if err != nil {
		return err
	}
	installed, err := os.Stat(filepath.Join(release.OptDir(), "carlos"))
	if err != nil {
		return err
	}
	if !os.SameFile(self, installed) {
		return errImageEnsureStale
	}
	getenv, err := sandboxHostEnvironment()
	if err != nil {
		return err
	}
	if imageResizeArmed(getenv) != wanted {
		return errImageEnsureStale
	}
	return nil
}

// imageEnsure is image-ensure with its box behind seams, for tests.
type imageEnsure struct {
	dir, platform string
	pin           func(platform string) (imagehelper.Pin, bool)
	store         func(context.Context) (release.Store, error)
	systemctl     func(context.Context, ...string) (string, error)
	// checkDir refuses a directory root does not own, or one others can
	// write (execsandbox.CheckRootDir); tests pass a check that holds.
	checkDir func(string) error
	// open opens a file only if it is root's alone: root-owned, one link,
	// and no link on the way to it (execsandbox.OpenRootFile).
	open func(string) (*os.File, error)
	// lock takes the directory for this run alone (lockImageDir), so no
	// other run is writing in it; unlock lets it go.
	lock func(dir string) (unlock func(), err error)
	// reap removes the staging directories a fetch cut short left in the
	// directory (safefile.ReapStages: the writer's exact name, root's,
	// 0700, its one data file, nothing followed). Called only under lock,
	// so every stage it finds is a dead run's, whatever its age.
	reap func(dir string) error
	// current is imageEnsureCurrent.
	current func(wanted bool) error
	// group reports a group box, which changes only inside a maintenance
	// permit and has no image resizing.
	group func() bool
}

// run puts the box in the state its host.env asks for. It never runs the
// helper: the edge's arming asks it what it is.
//
// The edge wants this unit at every start, but a start while a run is
// still going (an update, a rollback or a changed host.env in the middle
// of a fetch) joins that run rather than starting another. So a run checks
// at its end, and before it replaces the file, that nothing it decided by
// has changed; if something has, it fails, and Restart=on-failure runs the
// new carlos over the new host.env a minute later. Until then the agent
// does not arm: the helper it finds is not the one its build pins.
func (e imageEnsure) run(ctx context.Context, getenv func(string) string) error {
	if e.group() {
		log.Printf("image-ensure: a group box has no image resizing; nothing changed")
		return nil
	}
	wanted := imageResizeArmed(getenv)
	pin, published := e.pin(e.platform)
	var err error
	if !wanted || !published {
		err = e.off(ctx)
	} else if err = e.install(ctx, pin, wanted); err == nil {
		if _, err = e.systemctl(ctx, "start", imageSocketUnit); err != nil {
			err = fmt.Errorf("image-ensure: start %s: %w", imageSocketUnit, err)
		}
	}
	if err != nil {
		return err
	}
	return e.current(wanted)
}

// off stops the socket, so nothing listens, and then removes the helper, so
// a box that does not ask has no image program on it. A worker that is still
// running keeps the file it started with. The file is removed only from a
// directory root alone writes; no directory is nothing to remove.
func (e imageEnsure) off(ctx context.Context) error {
	out, _ := e.systemctl(ctx, "is-active", imageSocketUnit)
	if active := parseIsActive(out); active == nil || *active {
		if _, err := e.systemctl(ctx, "stop", imageSocketUnit); err != nil {
			return fmt.Errorf("image-ensure: stop %s: %w", imageSocketUnit, err)
		}
	}
	if err := e.checkDir(e.dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("image-ensure: %s: %w", e.dir, err)
	}
	unlock, err := e.lock(e.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("image-ensure: %s: %w", e.dir, err)
	}
	defer unlock()
	e.reapStages()
	return removeImageFiles(e.dir, imageHelperFile, imageHelperFile+".next")
}

// reapStages removes what a fetch cut short by a power cut or a kill left:
// the writer's staging directory, which the deferred removal never reached.
// Its file is not executable, so a failure here is said and the next run
// tries again; it stops nothing.
func (e imageEnsure) reapStages() {
	if err := e.reap(e.dir); err != nil {
		log.Printf("image-ensure: %v", err)
	}
}

// removeImageFiles removes names from dir, a directory root alone writes;
// one that is not there is nothing to remove. The .next file is the stage a
// fetch renames over the helper, which a power cut between its chmod and
// the rename leaves executable.
func removeImageFiles(dir string, names ...string) error {
	for _, name := range names {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("image-ensure: %w", err)
		}
	}
	return nil
}

// install makes the helper file the pinned one. A file that already is the
// pinned one, and root's alone, is left alone, without a word to the bucket.
// Otherwise the pinned file is fetched beside it, checked by its sha256, made
// executable and renamed over it: one path, replaced whole. A fetch that
// fails, or brings other bytes, leaves the file that was there, and so does
// a run whose inputs changed during the fetch.
func (e imageEnsure) install(ctx context.Context, pin imagehelper.Pin, wanted bool) error {
	// Made here, after run has decided this is no group box, not by systemd
	// before it. One that is already there must be root's alone.
	if err := os.Mkdir(e.dir, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("image-ensure: %w", err)
	}
	if err := e.checkDir(e.dir); err != nil {
		return fmt.Errorf("image-ensure: %s: %w", e.dir, err)
	}
	unlock, err := e.lock(e.dir)
	if err != nil {
		return fmt.Errorf("image-ensure: %s: %w", e.dir, err)
	}
	defer unlock()
	e.reapStages()
	path := filepath.Join(e.dir, imageHelperFile)
	if e.pinned(path, pin.SHA256) {
		return removeImageFiles(e.dir, imageHelperFile+".next")
	}
	key := pin.ObjectKey()
	if key == "" {
		return fmt.Errorf("image-ensure: no bucket key for %s", pin.Platform)
	}
	store, err := e.store(ctx)
	if err != nil {
		return fmt.Errorf("image-ensure: deployment bucket: %w", err)
	}
	next := path + ".next"
	defer os.Remove(next)
	if err := release.FetchToFile(ctx, store, key, next, imageHelperLimit, pin.SHA256); err != nil {
		return fmt.Errorf("image-ensure: %w", err)
	}
	if err := os.Chmod(next, 0o755); err != nil {
		return err
	}
	if err := e.current(wanted); err != nil {
		return err
	}
	if err := os.Rename(next, path); err != nil {
		return err
	}
	if err := syncDir(e.dir); err != nil {
		return err
	}
	log.Printf("image-ensure: installed image helper %s (%s)", pin.Version, pin.Platform)
	return nil
}

// pinned reports whether path is the pinned file and root's alone (e.open),
// and leaves it executable. The hash and the mode are both of the inode it
// opened, so nothing can change between the look and the use.
func (e imageEnsure) pinned(path, want string) bool {
	f, err := e.open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	if n, err := io.Copy(h, io.LimitReader(f, imageHelperLimit+1)); err != nil || n > imageHelperLimit {
		return false
	}
	if !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), want) {
		return false
	}
	return f.Chmod(0o755) == nil
}

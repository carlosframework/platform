package host

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/systemd"
)

func RunSystemRunscEnsure(args []string) {
	if len(args) != 0 {
		log.Fatal(execsandbox.ErrConfig)
	}
	getenv, err := sandboxHostEnvironment()
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 110*time.Second)
	defer cancel()
	if err := ensureRunsc(ctx, getenv, nil, runscSystemctl); err != nil {
		log.Fatal(err)
	}
}
func runscSystemctl(ctx context.Context, args ...string) (string, error) {
	out, err := systemd.Command(systemd.Systemctl, args...).CombinedOutput(ctx)
	return string(out), err
}

func runscRequired(getenv func(string) string) (bool, error) {
	_, effective, err := execsandbox.ResolveFromEnv(getenv)
	return effective == execsandbox.EffectiveGVisor, err
}

func ensureRunsc(ctx context.Context, getenv func(string) string, store release.Store, systemctl func(context.Context, ...string) (string, error)) error {
	required, err := runscRequired(getenv)
	if err != nil {
		return err
	}
	if !required {
		return nil
	}
	platform := runtime.GOOS + "-" + runtime.GOARCH
	pin, err := execsandbox.RunscFor(platform)
	if err != nil {
		return err
	}
	root := filepath.Dir(execsandbox.RunscDir(pin))
	if err := execsandbox.CheckRootDir(root); err != nil {
		return fmt.Errorf("%w: %v", execsandbox.ErrRunsc, err)
	}
	// The oneshot and any manual retry share one lock under the only writable root.
	lock, err := openRunscLock(filepath.Join(root, ".install.lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := flockExclusiveNonblock(lock); err != nil {
		return err
	}
	if err := os.Chmod(root, 0755); err != nil {
		return err
	}
	verifier := new(execsandbox.RunscVerifier)
	if verifier.Verify(execsandbox.RunscPath(pin), pin) != nil {
		if store == nil {
			store, err = openDeployStoreEnv(ctx, getenv)
			if err != nil {
				return err
			}
		}
		if err := installRunscSet(ctx, root, platform, pin, store, execsandbox.CheckRootDir, verifier.Verify); err != nil {
			return err
		}
	}
	if systemctl == nil {
		return nil
	}
	// Enumeration failures retain all old sets; installation is still usable.
	if err := pruneRunscSets(ctx, root, pin.SetID(), func(ctx context.Context) ([]byte, error) { return runscCommandInventory(ctx, systemctl) }, execsandbox.CheckRootDir); err != nil {
		log.Printf("runsc-ensure: retain old sets: %v", err)
	}
	return nil
}

func installRunscSet(ctx context.Context, root, platform string, pin execsandbox.RunscPin, store release.Store, checkDir func(string) error, verify func(string, execsandbox.RunscPin) error) error {
	if pin.SetID() == "" {
		return execsandbox.ErrRunsc
	}
	if err := checkDir(root); err != nil {
		return err
	}
	if err := os.Chmod(root, 0755); err != nil {
		return err
	}
	target := filepath.Join(root, pin.SetID())
	if _, err := os.Lstat(target); err == nil {
		if err := checkDir(target); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	temp, err := os.MkdirTemp(root, ".set-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	if err := os.Chmod(temp, 0755); err != nil {
		return err
	}
	helpers := filepath.Join(temp, "gvisor-bin")
	if err := os.Mkdir(helpers, 0755); err != nil {
		return err
	}
	if err := os.Chmod(helpers, 0755); err != nil {
		return err
	}
	for _, member := range pin.Files {
		key := execsandbox.RunscObjectKey(platform, pin, member.Path)
		if key == "" {
			return execsandbox.ErrRunsc
		}
		path := filepath.Join(temp, member.Path)
		if err := release.FetchToFile(ctx, store, key, path, execsandbox.BinaryLimit, member.SHA256); err != nil {
			return fmt.Errorf("%w: store %T key %s: %v", execsandbox.ErrRunsc, store, key, err)
		}
		if err := os.Chmod(path, 0755); err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		err = f.Sync()
		f.Close()
		if err != nil {
			return err
		}
	}
	if err := syncDir(helpers); err != nil {
		return err
	}
	if err := syncDir(temp); err != nil {
		return err
	}
	if err := verify(filepath.Join(temp, "runsc"), pin); err != nil {
		return err
	}
	if err := replaceRunscSet(temp, target); err != nil {
		return err
	}
	return syncDir(root)
}

// The inventory includes loaded units, queued jobs, installed templates and drop-ins.
// Any unresolved path or command aborts collection and therefore prevents pruning.
func runscCommandInventory(ctx context.Context, systemctl func(context.Context, ...string) (string, error)) ([]byte, error) {
	names := map[string]bool{}
	var inventory strings.Builder
	for _, verb := range []string{"list-units", "list-jobs", "list-unit-files"} {
		out, err := systemctl(ctx, verb, "--all", "--plain", "--no-legend", "--no-pager")
		if err != nil {
			return nil, err
		}
		inventory.WriteString(out)
		for _, line := range strings.Split(out, "\n") {
			fields := strings.Fields(line)
			if len(fields) == 0 {
				continue
			}
			index := 0
			if verb == "list-jobs" {
				index = 1
			}
			if len(fields) <= index || !strings.Contains(fields[index], ".") {
				return nil, execsandbox.ErrRunsc
			}
			names[fields[index]] = true
		}
	}
	for name := range names {
		out, err := systemctl(ctx, "show", name, "--property=ExecStart,ExecStartPre,ExecStop,ExecStopPost,FragmentPath,DropInPaths,LoadState", "--no-pager")
		if err != nil || strings.TrimSpace(out) == "" {
			return nil, execsandbox.ErrRunsc
		}
		inventory.WriteString(out)
	}
	for _, root := range []string{"/etc/systemd/system", "/run/systemd/system", "/usr/lib/systemd/system"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if errors.Is(err, os.ErrNotExist) && path == root {
				return nil
			}
			if err != nil {
				return err
			}
			if d.IsDir() {
				return execsandbox.CheckRootDir(path)
			}
			// Links to /dev/null mask units. Other links must resolve to checked files.
			if d.Type()&os.ModeSymlink != 0 {
				target, e := filepath.EvalSymlinks(path)
				if e != nil {
					return e
				}
				if target == "/dev/null" {
					return nil
				}
				path = target
			}
			f, err := execsandbox.OpenRootFile(path)
			if err != nil {
				return err
			}
			defer f.Close()
			st, err := f.Stat()
			if err != nil || st.Size() > 1<<20 {
				return execsandbox.ErrRunsc
			}
			b := make([]byte, st.Size())
			if _, err := f.ReadAt(b, 0); err != nil && len(b) > 0 {
				return err
			}
			inventory.Write(b)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return []byte(inventory.String()), nil
}
func pruneRunscSets(ctx context.Context, root, current string, inventory func(context.Context) ([]byte, error), checkDir func(string) error) error {
	commands, err := inventory(ctx)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == current || len(name) != 64 || strings.Trim(name, "0123456789abcdef") != "" {
			continue
		}
		path := filepath.Join(root, name)
		if strings.Contains(string(commands), path) {
			continue
		}
		if err := checkDir(path); err != nil {
			return err
		}
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	return syncDir(root)
}

type runscReadiness struct {
	verifier  execsandbox.RunscVerifier
	mu        sync.Mutex
	next      time.Time
	delay     time.Duration
	running   bool
	systemctl func(context.Context, ...string) (string, error)
}

func (r *runscReadiness) check(ctx context.Context) error {
	pin, err := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
	if err != nil {
		return err
	}
	if err := r.verifier.Verify(execsandbox.RunscPath(pin), pin); err == nil {
		r.mu.Lock()
		r.delay = 0
		r.next = time.Time{}
		r.mu.Unlock()
		return nil
	}
	r.retry()
	return execsandbox.ErrRunsc
}
func (r *runscReadiness) retry() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running || time.Now().Before(r.next) {
		return
	}
	r.running = true
	if r.delay == 0 {
		r.delay = 2 * time.Second
	} else {
		r.delay *= 2
		if r.delay > 30*time.Second {
			r.delay = 30 * time.Second
		}
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 125*time.Second)
		defer cancel()
		_, err := r.systemctl(ctx, "start", "carlos-runsc.service")
		if err != nil {
			log.Printf("runsc-ensure retry: %v", err)
		}
		r.mu.Lock()
		r.running = false
		r.next = time.Now().Add(r.delay)
		r.mu.Unlock()
	}()
}

func wireSandboxReadiness(settings *instancectl.SandboxSettings) {
	settings.Environment = func() error { return sandboxEnvironmentProblem(sandboxHostEnvironment) }
	recovery, err := unitsFS.ReadFile("units/" + systemRecoverUnit)
	settings.Baseline = func() error {
		if err != nil {
			return err
		}
		return checkExecSandboxBaseline("/opt/carlos", "/etc/systemd/system", recovery)
	}
	readiness := &runscReadiness{systemctl: runscSystemctl}
	settings.Runsc = readiness.check
}

//go:build linux

package instancectl

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
	"golang.org/x/sys/unix"
)

type snapshotWitnessInput struct {
	Mode   string
	Files  []string
	Socket string
}

func TestDemoClaimSnapshotRealWorker(t *testing.T) {
	if os.Getenv("CARLOS_SNAPSHOT_WITNESS_HELPER") != "1" {
		t.Skip("private snapshot witness helper")
	}
	if err := democlaim.RunSnapshotWorker(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func prepareSnapshotWorkerWAL(t *testing.T, work string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "source.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, query := range []string{"PRAGMA journal_mode=WAL", "PRAGMA wal_autocheckpoint=0", "CREATE TABLE items(value TEXT)", "PRAGMA wal_checkpoint(TRUNCATE)", "INSERT INTO items VALUES ('committed in WAL')"} {
		if _, err = db.ExecContext(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	// Copy before closing SQLite: its last connection checkpoints the source WAL.
	for _, suffix := range []string{"", "-wal"} {
		raw, err := os.ReadFile(path + suffix)
		if err != nil || len(raw) == 0 {
			t.Fatal("missing fixture bytes", suffix, err)
		}
		f, err := os.OpenFile(filepath.Join(work, "snapshot.db"+suffix), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		_, writeErr := f.Write(raw)
		err = errors.Join(writeErr, f.Chmod(0666), f.Sync(), f.Close())
		if err != nil {
			t.Fatal(err)
		}
	}
	// Immutable mode ignores the WAL, proving that the copied DB lacks the row.
	base, err := sql.Open("sqlite", "file:"+filepath.Join(work, "snapshot.db")+"?immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer base.Close()
	var count int
	if err = base.QueryRowContext(t.Context(), "SELECT count(*) FROM items").Scan(&count); err != nil || count != 0 {
		t.Fatal("fixture row is not WAL-only", count, err)
	}
}

// This hostile replacement for SQLite uses the already-built test binary.
// Only the gated witness installs it, under the shipped unit's restrictions.
func TestDemoClaimSnapshotHostileHelper(t *testing.T) {
	if os.Getenv("CARLOS_SNAPSHOT_WITNESS_HELPER") != "1" {
		t.Skip("private snapshot witness helper")
	}
	if os.Geteuid() == 0 {
		t.Fatal("root worker")
	}
	raw, err := os.ReadFile("/work/witness.json")
	if err != nil {
		t.Fatal(err)
	}
	var in snapshotWitnessInput
	if err = json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	if in.Mode == "memory" {
		if err = os.WriteFile("/work/started", []byte("1"), 0600); err != nil {
			t.Fatal(err)
		}
		var held [][]byte
		for n := 0; n < 40; n++ {
			b := make([]byte, 8<<20)
			for i := 0; i < len(b); i += 4096 {
				b[i] = 1
			}
			held = append(held, b)
		}
		runtime.KeepAlive(held)
		os.WriteFile("/work/escaped", []byte("memory"), 0600)
		t.Fatal("memory limit absent")
	}
	if in.Mode == "isolation" {
		for _, path := range in.Files {
			if _, e := os.ReadFile(path); e == nil {
				t.Fatal("host file readable", path)
			}
		}
		for _, family := range []int{unix.AF_INET, unix.AF_INET6} {
			fd, e := unix.Socket(family, unix.SOCK_STREAM, 0)
			if e == nil {
				unix.Close(fd)
				t.Fatal("network available")
			}
		}
		if c, e := net.DialTimeout("unix", in.Socket, time.Second); e == nil {
			c.Close()
			t.Fatal("host socket reachable")
		}
		if e := os.WriteFile("/tmp/snapshot-escape", []byte("x"), 0600); e == nil {
			t.Fatal("writable scratch outside quota")
		}
		buf := make([]byte, 1<<20)
		written := int64(0)
		full := false
		var files []string
		for n := 0; n < 49 && !full; n++ {
			name := fmt.Sprintf("/work/fill-%d", n)
			f, e := os.Create(name)
			if e != nil {
				t.Fatal(e)
			}
			files = append(files, name)
			for k := 0; k < 16; k++ {
				count, e := f.Write(buf)
				written += int64(count)
				if e != nil {
					if !errors.Is(e, syscall.ENOSPC) {
						f.Close()
						t.Fatal(e)
					}
					full = true
					break
				}
			}
			f.Close()
		}
		if !full || written > democlaim.MaxScratchBytes {
			t.Fatal("aggregate disk limit absent", written)
		}
		for _, path := range files {
			if e := os.Remove(path); e != nil {
				t.Fatal(e)
			}
		}
		child := exec.Command("/snapshot-worker", "-test.run=^TestDemoClaimSnapshotDescendant$")
		child.Env = os.Environ()
		if err = child.Start(); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.WriteFile("/work/ready", []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	signal.Ignore(syscall.SIGTERM)
	for {
		time.Sleep(time.Second)
	}
}
func TestDemoClaimSnapshotDescendant(t *testing.T) {
	if os.Getenv("CARLOS_SNAPSHOT_WITNESS_HELPER") != "1" {
		t.Skip("private snapshot witness descendant")
	}
	signal.Ignore(syscall.SIGTERM)
	for {
		time.Sleep(time.Second)
	}
}

func TestDemoClaimSnapshotRuntimeDevWitness(t *testing.T) {
	if os.Getenv("CARLOS_DEMO_CLAIM_DEV_WITNESS") != "1" {
		t.Skip("R6: real snapshot mount, resource, isolation and descendant witness requires an explicitly designated idle systemd sandbox and a prebuilt test binary")
	}
	if os.Geteuid() != 0 {
		t.Fatal("sandbox root required; never compile this test on the box")
	}
	ctl := func(ctx context.Context, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "/usr/bin/systemctl", args...)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "SYSTEMD_COLORS=0", "SYSTEMD_PAGER="}
		out, e := cmd.CombinedOutput()
		return string(out), e
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	if raw, e := ctl(ctx, "is-active", "carlos-instance-control.service"); e != nil || strings.TrimSpace(raw) != "active" {
		t.Fatal("sandbox root control must be active, with build worker disabled", e)
	}
	if raw, e := ctl(ctx, "list-units", "--no-legend", "--state=active,activating", "carlos-demo-build@*.service", "carlos-demo-snapshot@*.service"); e != nil || strings.TrimSpace(raw) != "" {
		t.Fatal("sandbox has active work", raw, e)
	}
	entries, err := os.ReadDir(demoSnapshotRoot)
	if err != nil || len(entries) != 0 {
		t.Fatal("sandbox snapshot root must be installed and empty", err)
	}
	s := &Server{Systemctl: ctl, Run: func(ctx context.Context, args ...string) (string, error) {
		out, e := exec.CommandContext(ctx, args[0], args[1:]...).CombinedOutput()
		return string(out), e
	}, DropInDir: "/run/systemd/system", CgroupRoot: "/sys/fs/cgroup"}
	p := newDemoSnapshotSupervisor(s)
	if err = p.initialize(ctx); err != nil {
		t.Fatal("installed template refused", err)
	}
	fixture := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	dst, err := os.OpenFile(filepath.Join(fixture, "worker"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0555)
	if err != nil {
		src.Close()
		t.Fatal(err)
	}
	_, err = io.Copy(dst, src)
	src.Close()
	dst.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"realWorker", "isolation", "memory", "duration"} {
		t.Run(mode, func(t *testing.T) {
			id, e := demobuild.NewJobID()
			if e != nil {
				t.Fatal(e)
			}
			dir := filepath.Join(p.root, id)
			if e = os.Mkdir(dir, 0700); e != nil {
				t.Fatal(e)
			}
			// Cleanup reaps before unmounting, even when a witness assertion fails.
			defer func() {
				if e := p.cleanup(id); e != nil {
					t.Error("sandbox cleanup", e)
				}
			}()
			if avail, _, e := statfsBytes(p.root); e != nil || avail < uint64(democlaim.MaxScratchBytes) {
				t.Fatal("sandbox disk reservation unavailable", e)
			}
			if e = p.prepareDisk(ctx, id); e != nil {
				t.Fatal(e)
			}
			helper := "TestDemoClaimSnapshotHostileHelper"
			if mode == "realWorker" {
				helper = "TestDemoClaimSnapshotRealWorker"
				prepareSnapshotWorkerWAL(t, filepath.Join(dir, "work"))
			}
			input := snapshotWitnessInput{Mode: mode}
			for _, base := range []string{"/data", "/etc/carlos", "/var/lib"} {
				path := filepath.Join(base, "snapshot-witness-"+id)
				f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
				if e != nil {
					t.Fatal(e)
				}
				io.WriteString(f, "host sentinel")
				f.Close()
				defer os.Remove(path)
				input.Files = append(input.Files, path)
			}
			input.Socket = "/run/carlos-control/snapshot-" + id
			ln, e := net.Listen("unix", input.Socket)
			if e != nil {
				t.Fatal(e)
			}
			defer ln.Close()
			if e = os.Chmod(input.Socket, 0666); e != nil {
				t.Fatal(e)
			}
			raw, _ := json.Marshal(input)
			if e = os.WriteFile(filepath.Join(dir, "work/witness.json"), raw, 0644); e != nil {
				t.Fatal(e)
			}
			drop := filepath.Join(s.DropInDir, snapshotUnit(id)+".d")
			if e = os.Mkdir(drop, 0755); e != nil {
				t.Fatal(e)
			}
			defer func() {
				os.Remove(filepath.Join(drop, "90-witness.conf"))
				os.Remove(drop)
				ctl(context.Background(), "daemon-reload")
			}()
			// An empty BindReadOnlyPaths= clears every bind mount, BindPaths too.
			text := "[Service]\nExecStart=\nExecStart=/snapshot-worker -test.run=^" + helper + "$\nBindReadOnlyPaths=\nBindPaths=" + filepath.Join(dir, "work") + ":/work\nBindReadOnlyPaths=" + filepath.Join(fixture, "worker") + ":/snapshot-worker\nEnvironment=CARLOS_SNAPSHOT_WITNESS_HELPER=1\n"
			if e = os.WriteFile(filepath.Join(drop, "90-witness.conf"), []byte(text), 0644); e != nil {
				t.Fatal(e)
			}
			if _, e = ctl(ctx, "daemon-reload"); e != nil {
				t.Fatal(e)
			}
			if e = p.checkUnit(ctx, id); e == nil {
				t.Fatal("production gate accepted witness executable override")
			}
			// The template was checked before this test-only executable replacement.
			oldAssert := p.assertUnit
			p.assertUnit = func(context.Context, string) error { return nil }
			defer func() { p.assertUnit = oldAssert }()
			if mode == "realWorker" {
				if e = p.run(ctx, id); e != nil {
					t.Fatal("real worker failed", e)
				}
				// Match exportDemoSnapshot: reap before trusting the result files.
				if e = p.stop(id); e != nil {
					t.Fatal("real worker did not stop", e)
				}
				source, meta, e := p.result(ctx, id)
				if e != nil {
					t.Fatal("real worker result rejected", e)
				}
				if e = source.Close(); e != nil {
					t.Fatal(e)
				}
				if meta.Bytes <= 0 || meta.SHA256 == "" {
					t.Fatal("empty snapshot metadata", meta)
				}
				// Read the DB alone as root; the worker must have checkpointed the WAL.
				db, e := sql.Open("sqlite", "file:"+filepath.Join(dir, "work/snapshot.db")+"?immutable=1")
				if e != nil {
					t.Fatal(e)
				}
				var value string
				e = db.QueryRowContext(ctx, "SELECT value FROM items").Scan(&value)
				e = errors.Join(e, db.Close())
				if e != nil || value != "committed in WAL" {
					t.Fatal("committed WAL row missing", value, e)
				}
				if e = p.cleanup(id); e != nil {
					t.Fatal(e)
				}
				if _, e = os.Stat(dir); !os.IsNotExist(e) {
					t.Fatal("scratch survived", e)
				}
				return
			}
			runCtx, stop := context.WithTimeout(ctx, democlaim.SnapshotWindow)
			defer stop()
			watcherDone := make(chan struct{})
			go func() {
				defer close(watcherDone)
				ticker := time.NewTicker(20 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-runCtx.Done():
						return
					case <-ticker.C:
						if mode == "isolation" {
							if _, e := os.Stat(filepath.Join(dir, "work/ready")); e == nil {
								stop()
								return
							}
						}
					}
				}
			}()
			start := time.Now()
			e = p.run(runCtx, id)
			stop()
			<-watcherDone
			if e == nil {
				t.Fatal("hostile worker completed")
			}
			if time.Since(start) > democlaim.SnapshotWindow+5*time.Second {
				t.Fatal("runtime bound exceeded")
			}
			if mode == "memory" {
				result, e := ctl(ctx, "show", snapshotUnit(id), "-p", "Result")
				if e != nil || snapshotProperties(result)["Result"] != "oom-kill" {
					t.Fatal("memory limit did not kill helper", result, e)
				}
				if _, e = os.Stat(filepath.Join(dir, "work/escaped")); !os.IsNotExist(e) {
					t.Fatal("helper exceeded memory budget")
				}
			} else {
				if _, e = os.Stat(filepath.Join(dir, "work/ready")); e != nil {
					t.Fatal("helper failed isolation or disk assertions", e)
				}
			}
			if e = p.stop(id); e != nil {
				t.Fatal("descendants survived", e)
			}
			if e = p.emptyCgroup(id); e != nil {
				t.Fatal(e)
			}
			if e = p.cleanup(id); e != nil {
				t.Fatal(e)
			}
			if _, e = os.Stat(dir); !os.IsNotExist(e) {
				t.Fatal("scratch survived", e)
			}
		})
	}
}

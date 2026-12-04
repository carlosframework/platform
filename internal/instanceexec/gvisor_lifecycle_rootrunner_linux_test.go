//go:build linux && rootrunner

package instanceexec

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
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/democlaim"
	"golang.org/x/sys/unix"
	_ "modernc.org/sqlite"
)

// Only the rootrunner binary dispatches these fixture applets. The three
// platform applets call the same exported implementation as the carlos CLI.
func init() {
	if len(os.Args) < 2 {
		return
	}
	switch os.Args[1] {
	case "__demo-snapshot":
		if err := democlaim.RunSnapshotWorker(context.Background()); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(75)
		}
		os.Exit(0)
	case "instance-exec":
		RunExec(os.Args[2:])
		os.Exit(0)
	case "instance-probe":
		// The host containment witness (F4) enters the probe unit while the
		// guest holds; the fixture creates this file only around that witness.
		if _, err := os.Stat("/run/carlos/instances/_probe/containment-hold"); err == nil {
			rootrunnerProbeHold()
		}
		if fault := os.Getenv("CARLOS_TASK9_PROBE_FAULT"); fault != "" {
			json.NewEncoder(os.Stdout).Encode(rootrunnerGVisorProbeChecks(fault))
			os.Exit(0)
		}
		RunProbe(os.Args[2:])
		os.Exit(0)
	case "instance-exit":
		RunExit(os.Args[2:])
		os.Exit(0)
	case "gvisor-lifecycle-app":
		if err := rootrunnerLifecycleGuest(os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(72)
		}
		os.Exit(0)
	case "gvisor-orphan-parent":
		c := exec.Command("/opt/carlos/app", "gvisor-orphan-child")
		if err := c.Start(); err != nil {
			os.Exit(72)
		}
		fmt.Println(c.Process.Pid)
		c.Process.Release()
		os.Exit(0)
	case "gvisor-orphan-child":
		time.Sleep(100 * time.Millisecond)
		os.Exit(0)
	case "gvisor-fixture-ping":
		os.Exit(0)
	}
}

// rootrunnerProbeHold holds the probe guest until the host witness has
// been inside its unit: the guest listens on a socket in its own run
// directory and the witness connects once it is done, failed or not. The
// wait is bounded under the probe's own 25 s proof window; a witness that
// never releases leaves a probe the host reads as late, never a hang.
func rootrunnerProbeHold() {
	const release = "/run/carlos/instances/_probe/containment-release.sock"
	os.Remove(release)
	l, err := net.Listen("unix", release)
	if err != nil {
		fmt.Fprintln(os.Stderr, "containment hold:", err)
		return
	}
	defer os.Remove(release)
	defer l.Close()
	l.(*net.UnixListener).SetDeadline(time.Now().Add(18 * time.Second))
	c, err := l.Accept()
	if err != nil {
		fmt.Fprintln(os.Stderr, "containment hold: no release:", err)
		return
	}
	c.SetDeadline(time.Now().Add(2 * time.Second))
	io.ReadAll(c)
	c.Close()
}

// rootrunnerFileOps is the guest's file operations on its own files (F4
// round 1): what a tenant may do to what it owns, so the host bounding
// set is measured against it. Each check is "ok" or the error.
func rootrunnerFileOps(dir string) map[string]string {
	result := map[string]string{}
	check := func(name string, err error) {
		if err == nil {
			result[name] = "ok"
		} else {
			result[name] = err.Error()
		}
	}
	root := filepath.Join(dir, "fileops")
	os.RemoveAll(root)
	check("mkdir", os.Mkdir(root, 0700))
	file := filepath.Join(root, "file")
	check("create", os.WriteFile(file, []byte("fileops"), 0600))
	mode := func(path string, want os.FileMode) error {
		st, err := os.Stat(path)
		if err != nil {
			return err
		}
		if got := st.Mode() & (os.ModePerm | os.ModeSetgid | os.ModeSetuid); got != want {
			return fmt.Errorf("mode %v, want %v", got, want)
		}
		return nil
	}
	check("chmod", errors.Join(os.Chmod(file, 0640), mode(file, 0640)))
	uid, gid := os.Getuid(), os.Getgid()
	owner := func(path string, wantGID int) error {
		var st unix.Stat_t
		if err := unix.Stat(path, &st); err != nil {
			return err
		}
		if int(st.Uid) != uid || int(st.Gid) != wantGID {
			return fmt.Errorf("owner %d:%d, want %d:%d", st.Uid, st.Gid, uid, wantGID)
		}
		return nil
	}
	check("chown-own", errors.Join(os.Chown(file, uid, gid), owner(file, gid)))
	check("chgrp-own", errors.Join(os.Lchown(file, -1, gid), owner(file, gid)))
	check("fchown-own", func() error {
		f, err := os.Open(file)
		if err != nil {
			return err
		}
		defer f.Close()
		return f.Chown(uid, gid)
	}())
	stamp := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	check("utimes", func() error {
		if err := os.Chtimes(file, stamp, stamp); err != nil {
			return err
		}
		st, err := os.Stat(file)
		if err != nil {
			return err
		}
		if !st.ModTime().Equal(stamp) {
			return fmt.Errorf("mtime %v", st.ModTime())
		}
		return nil
	}())
	check("utimes-now", unix.UtimesNanoAt(unix.AT_FDCWD, file, []unix.Timespec{{Nsec: unix.UTIME_NOW}, {Nsec: unix.UTIME_NOW}}, 0))
	check("chmod-setgid-file", errors.Join(os.Chmod(file, 0750|os.ModeSetgid), mode(file, 0750|os.ModeSetgid)))
	// Recorded, not asserted: whether a write clears the set-group-ID bit
	// of a group-executable file, as Linux does for a writer without
	// CAP_FSETID.
	if f, err := os.OpenFile(file, os.O_WRONLY|os.O_APPEND, 0); err == nil {
		f.Write([]byte("more"))
		f.Close()
		st, _ := os.Stat(file)
		result["write-setgid-after"] = fmt.Sprint(st.Mode()&os.ModeSetgid != 0)
	}
	shared := filepath.Join(root, "setgid")
	check("mkdir-setgid", errors.Join(os.Mkdir(shared, 0770), os.Chmod(shared, 0770|os.ModeSetgid), mode(shared, 0770|os.ModeSetgid)))
	check("setgid-inherit-dir", func() error {
		sub := filepath.Join(shared, "sub")
		if err := os.Mkdir(sub, 0700); err != nil {
			return err
		}
		st, err := os.Stat(sub)
		if err != nil {
			return err
		}
		if st.Mode()&os.ModeSetgid == 0 {
			return fmt.Errorf("subdirectory mode %v lacks setgid", st.Mode())
		}
		return owner(sub, gid)
	}())
	check("setgid-inherit-file", func() error {
		inner := filepath.Join(shared, "file")
		if err := os.WriteFile(inner, nil, 0600); err != nil {
			return err
		}
		return owner(inner, gid)
	}())
	check("truncate", os.Truncate(file, 3))
	check("rename", os.Rename(file, file+".renamed"))
	check("link", os.Link(file+".renamed", file+".link"))
	check("symlink", errors.Join(os.Symlink("file.renamed", file+".symlink"), func() error {
		target, err := os.Readlink(file + ".symlink")
		if err == nil && target != "file.renamed" {
			err = fmt.Errorf("readlink %q", target)
		}
		return err
	}()))
	check("unlink", errors.Join(os.Remove(file+".link"), os.Remove(file+".symlink")))
	check("removeall", os.RemoveAll(root))
	return result
}

func rootrunnerLifecycleGuest(host string) error {
	dir := "/data/instances/" + host
	db, err := sql.Open("sqlite", filepath.Join(dir, host+".db"))
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	for _, q := range []string{"PRAGMA journal_mode=WAL", "PRAGMA synchronous=FULL", "PRAGMA wal_autocheckpoint=0", "CREATE TABLE IF NOT EXISTS witness (n INTEGER PRIMARY KEY)"} {
		if _, err := db.Exec(q); err != nil {
			return err
		}
	}
	// Deliberately leave the last connection open at exit, preserving the WAL
	// for the kill/restart and claim snapshot witnesses.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM)
	go func() { <-sigs; os.WriteFile(filepath.Join(dir, "graceful"), []byte("SIGTERM"), 0600); os.Exit(0) }()
	timer := time.AfterFunc(3*time.Minute, func() { os.Exit(74) })
	defer timer.Stop()
	socket := "/run/carlos/instances/" + host + "/app.sock"
	os.Remove(socket)
	l, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	defer l.Close()
	for {
		c, err := l.Accept()
		if err != nil {
			return err
		}
		c.SetDeadline(time.Now().Add(5 * time.Second))
		var req struct {
			Command string
			N       int
		}
		if err := json.NewDecoder(c).Decode(&req); err != nil {
			c.Close()
			return err
		}
		response := map[string]any{}
		switch req.Command {
		case "evidence":
			groups, e := os.Getgroups()
			if e != nil {
				return e
			}
			var limit unix.Rlimit
			if e := unix.Getrlimit(unix.RLIMIT_NOFILE, &limit); e != nil {
				return e
			}
			status, e := os.ReadFile("/proc/self/status")
			if e != nil {
				return e
			}
			sid, e := unix.Getsid(0)
			if e != nil {
				return e
			}
			// Exercise the real subreaper by orphaning a descendant through a child.
			raw, e := exec.Command("/opt/carlos/app", "gvisor-orphan-parent").Output()
			if e != nil {
				return e
			}
			pid, e := strconv.Atoi(strings.TrimSpace(string(raw)))
			if e != nil {
				return e
			}
			reaped := false
			for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				if _, e := os.Stat(fmt.Sprintf("/proc/%d", pid)); os.IsNotExist(e) {
					reaped = true
					break
				}
			}
			response = map[string]any{"uid": os.Getuid(), "gid": os.Getgid(), "pid": os.Getpid(), "ppid": os.Getppid(), "sid": sid, "groups": groups, "env": os.Environ(), "nofile": limit, "status": string(status), "reaped": reaped}
		case "write":
			if _, err := db.Exec("INSERT INTO witness(n) VALUES (?)", req.N); err != nil {
				return err
			}
			response["ack"] = req.N
		case "integrity":
			var integrity string
			var count int
			if err := db.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil {
				return err
			}
			if err := db.QueryRow("SELECT count(*) FROM witness").Scan(&count); err != nil {
				return err
			}
			response["integrity"] = integrity
			response["count"] = count
		case "oom":
			json.NewEncoder(c).Encode(map[string]bool{"allocating": true})
			c.Close()
			runtime.GOMAXPROCS(8)
			for worker := 0; worker < 8; worker++ {
				go func() {
					var held [][]byte
					for {
						b := make([]byte, 8<<20)
						for i := 0; i < len(b); i += 4096 {
							b[i] = 1
						}
						held = append(held, b)
						runtime.KeepAlive(held)
					}
				}()
			}
			select {}
		case "hang":
			signal.Ignore(syscall.SIGTERM)
			response["hung"] = true
		case "fileops":
			response["fileops"] = rootrunnerFileOps(dir)
		case "stdio":
			// F9: one line to each of the guest's own stdout and stderr.
			fmt.Fprintf(os.Stdout, "F9 guest stdout %d\n", req.N)
			fmt.Fprintf(os.Stderr, "F9 guest stderr %d\n", req.N)
			response["written"] = req.N
		default:
			return fmt.Errorf("unknown fixture command %q", req.Command)
		}
		err = json.NewEncoder(c).Encode(response)
		c.Close()
		if err != nil {
			return err
		}
	}
}

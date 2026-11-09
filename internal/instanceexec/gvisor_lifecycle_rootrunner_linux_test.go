//go:build linux && rootrunner

package instanceexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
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

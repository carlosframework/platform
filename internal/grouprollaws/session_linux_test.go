//go:build linux

package grouprollaws

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/carlosframework/platform/internal/grouproll"
)

type killCall struct {
	pgid     int
	reserved bool // the leader was still unreaped when the kill was sent
}

// observeKills wraps killGroup. Each call records whether pgid's leader
// was still an unreaped child of this process (waitid WNOHANG|WNOWAIT:
// ECHILD means it was already reaped and its id may be reused).
func observeKills(t *testing.T) func() []killCall {
	t.Helper()
	var mu sync.Mutex
	var calls []killCall
	real := killGroup
	killGroup = func(pgid int) error {
		var info unix.Siginfo
		err := unix.Waitid(unix.P_PID, pgid, &info, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT, nil)
		mu.Lock()
		calls = append(calls, killCall{pgid: pgid, reserved: err == nil})
		mu.Unlock()
		return real(pgid)
	}
	t.Cleanup(func() { killGroup = real })
	return func() []killCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]killCall(nil), calls...)
	}
}

func TestSessionLeaderExitsBeforeOutputEnds(t *testing.T) {
	// The plugin exits at once while its child keeps the terminal open, so
	// the read loop outlives the leader. The leader must stay unreaped until
	// the group is killed; the child must still be cleaned up.
	cases := []struct {
		mode    string
		timeout bool // else the output cap
	}{{"orphan", true}, {"orphanflood", false}}
	for _, c := range cases {
		t.Run(c.mode, func(t *testing.T) {
			dir := withFakePlugin(t, fakeControl{Mode: c.mode})
			shortBound(t, 1500*time.Millisecond)
			kills := observeKills(t)
			a, _ := sessionAdapter(t, "eu-west-1")
			_, err := a.Run(ctx, testIID, "status", grouproll.BoxArgs{}, func(string) {})
			if c.timeout {
				if u := uncertainKey(t, err); u.Key != "remote" || !u.Timeout {
					t.Fatalf("error %#v, want Uncertain{remote, timeout}", u)
				}
			} else if k := refusalKey(t, err); k != "remote" {
				t.Fatalf("refusal %q, want remote", k)
			}
			f := readRecord(t, dir)
			var plugin bool
			for _, k := range kills() {
				if !k.reserved {
					t.Fatalf("SIGKILL sent to group %d after its leader was reaped", k.pgid)
				}
				plugin = plugin || k.pgid == f.PID
			}
			if !plugin {
				t.Fatalf("the plugin's group %d was never killed: %+v", f.PID, kills())
			}
			waitGone(t, "plugin", f.PID)
			waitGone(t, "plugin child", f.Child)
		})
	}
}

func TestSessionNormalExitNoKill(t *testing.T) {
	// A plugin that ends normally is reaped without a kill, as the script's
	// finally skips killpg once returncode is set.
	dir := withFakePlugin(t, fakeControl{Body: statusBody})
	a, _ := sessionAdapter(t, "eu-west-1")
	if err := a.CheckPlugin(ctx); err != nil {
		t.Fatal(err)
	}
	kills := observeKills(t)
	if _, err := a.Run(ctx, testIID, "status", grouproll.BoxArgs{}, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if k := kills(); len(k) != 0 {
		t.Fatalf("kills %+v for plugin %d", k, readRecord(t, dir).PID)
	}
}

func TestPluginVersionBounded(t *testing.T) {
	old := versionBound
	versionBound = time.Second
	t.Cleanup(func() { versionBound = old })
	for _, mode := range []string{"fork", "hang"} {
		t.Run(mode, func(t *testing.T) {
			dir := withFakePlugin(t, fakeControl{VersionMode: mode})
			kills := observeKills(t)
			a, rec := sessionAdapter(t, "eu-west-1")
			start := time.Now()
			err := a.CheckPlugin(ctx)
			elapsed := time.Since(start)
			if elapsed > versionBound+time.Second {
				t.Fatalf("the check took %v, bound %v", elapsed, versionBound)
			}
			if k := refusalKey(t, err); k != "plugin_old" {
				t.Fatalf("refusal %q, want plugin_old", k)
			}
			for _, k := range kills() {
				if !k.reserved {
					t.Fatalf("SIGKILL sent to group %d after its leader was reaped", k.pgid)
				}
			}
			if len(kills()) == 0 {
				t.Fatal("the version run's group was never killed")
			}
			raw, rerr := os.ReadFile(filepath.Join(dir, "fakeplugin-version-child"))
			if rerr != nil {
				t.Fatal(rerr)
			}
			pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
			waitGone(t, "the --version descendant", pid)
			// A cancelled check returns promptly too, and is not cached.
			c, cancel := contextWithCancelAfter(300 * time.Millisecond)
			defer cancel()
			b, _ := sessionAdapter(t, "eu-west-1")
			start = time.Now()
			if err := b.CheckPlugin(c); err == nil || time.Since(start) > 900*time.Millisecond {
				t.Fatalf("cancelled check: %v after %v", err, time.Since(start))
			}
			if len(rec.requests()) != 0 {
				t.Fatalf("requests %v", rec.actions())
			}
		})
	}
}

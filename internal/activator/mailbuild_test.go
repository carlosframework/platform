package activator

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// manifestReads is a fake ExecBackend.ManifestOf: every version's staged
// manifest declares mail, and the reads are recorded.
type manifestReads struct {
	mu    sync.Mutex
	mail  string
	err   error
	asked []string
}

func (r *manifestReads) of(rt registry.Route, version string) (*release.Manifest, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = append(r.asked, rt.Host+"@"+version)
	if r.err != nil {
		return nil, r.err
	}
	return &release.Manifest{Schema: 1, App: rt.App, Version: version, Kind: "binary", Mail: r.mail}, nil
}

func (r *manifestReads) reads() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.asked...)
}

func (s *lockedSink) count(substr string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, e := range s.events {
		if e.level == "error" && strings.Contains(e.msg, substr) {
			n++
		}
	}
	return n
}

const undeclaredMailLine = "does not declare --mail submit, and email submission is on for"

// spawnFlat runs host once through the real flat Start path, with a live
// build that records its argv, and waits for the child to have run: the
// argv file is written by the process itself, so its presence is the proof
// the spawn was not refused. The fake never binds its socket, so Start then
// fails its health wait; that failure is the fake's, not the check's.
func spawnFlat(t *testing.T, b *ExecBackend, host string) {
	t.Helper()
	argvPath, _ := stageRecordingLiveFullEnv(t, b, host, "v1")
	// startAndReachControlSocket's route, with an app name for the switch.
	rt := registry.Route{Host: host, Kind: "instance", Socket: tmpSock(t), App: "docs"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	var proc Proc
	var startErr error
	go func() {
		proc, _, startErr = b.Start(ctx, rt)
		close(done)
	}()
	ran := false
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		if _, err := os.Stat(argvPath); err == nil {
			ran = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if proc != nil {
		proc.Stop(context.Background())
	}
	if !ran {
		t.Fatalf("spawn of %s never ran its build (Start: %v)", host, startErr)
	}
	if startErr != nil && strings.Contains(startErr.Error(), "mail") {
		t.Fatalf("spawn of %s refused over mail: %v", host, startErr)
	}
}

// Test 8.12's wake half (decision 10, gap G7): with email submission on and
// a staged manifest that does not declare --mail submit, the spawn is never
// refused. It logs at error level and emits one instance event, once per
// (host, version), however many times that build is spawned. A declared
// build logs nothing, and an unreadable manifest is logged once and refuses
// nothing.
func TestWakeNeverRefusedForUndeclaredBuild(t *testing.T) {
	on := switchedIf(func(acct, app string) bool { return acct == "abcxyz" && app == "docs" })
	// spawnFlat's route names no account, so it is the ops account's.
	docsOn := switchedIf(func(_, app string) bool { return app == "docs" })

	t.Run("undeclared, flat spawn", func(t *testing.T) {
		logs := captureLogLines(t)
		b := testExecBackend(t)
		sink := &lockedSink{}
		reads := &manifestReads{}
		b.Logs, b.MailSwitch, b.ManifestOf = sink, docsOn, reads.of
		const host = "undeclared.docs.example.com"
		spawnFlat(t, b, host)
		spawnFlat(t, b, host)
		if got := reads.reads(); len(got) == 0 || got[0] != host+"@v1" {
			t.Fatalf("manifest reads %v, want the spawned build %s@v1", got, host)
		}
		if n := logs.matching("ERROR", host, "build v1", undeclaredMailLine, "/docs", "ship with --mail submit, or switch submission off"); n != 1 {
			t.Fatalf("logged %d times, want once:\n%s", n, logs)
		}
		if n := sink.count("build v1 does not declare --mail submit"); n != 1 {
			t.Fatalf("emitted %d error events, want one: %v", n, sink.errors())
		}
	})

	t.Run("declared, flat spawn", func(t *testing.T) {
		logs := captureLogLines(t)
		b := testExecBackend(t)
		sink := &lockedSink{}
		reads := &manifestReads{mail: release.MailSubmit}
		b.Logs, b.MailSwitch, b.ManifestOf = sink, docsOn, reads.of
		spawnFlat(t, b, "declared.docs.example.com")
		if len(reads.reads()) == 0 {
			t.Fatal("the declared build's manifest was never read")
		}
		if n := logs.matching("declared.docs.example.com", "--mail submit"); n != 0 {
			t.Fatalf("a declared build logged:\n%s", logs)
		}
		if n := sink.count("--mail submit"); n != 0 {
			t.Fatalf("a declared build emitted %v", sink.errors())
		}
	})

	t.Run("per (host, version)", func(t *testing.T) {
		logs := captureLogLines(t)
		sink := &lockedSink{}
		reads := &manifestReads{}
		b := &ExecBackend{Logs: sink, MailSwitch: on, ManifestOf: reads.of}
		a := registry.Route{Host: "a.docs.example.com", Account: "abcxyz", App: "docs"}
		c := registry.Route{Host: "c.docs.example.com", Account: "abcxyz", App: "docs"}
		for range 3 {
			b.warnUndeclaredMailBuild(a, "v1")
		}
		b.warnUndeclaredMailBuild(a, "v2")
		b.warnUndeclaredMailBuild(c, "v1")
		if n := logs.matching(undeclaredMailLine); n != 3 {
			t.Fatalf("logged %d times, want 3 (a@v1, a@v2, c@v1):\n%s", n, logs)
		}
		if n := sink.count("does not declare --mail submit"); n != 3 {
			t.Fatalf("emitted %d events, want 3: %v", n, sink.errors())
		}
	})

	t.Run("switch off or not wired", func(t *testing.T) {
		logs := captureLogLines(t)
		reads := &manifestReads{}
		rt := registry.Route{Host: "s.sheets.example.com", Account: "abcxyz", App: "sheets"}
		for _, b := range []*ExecBackend{
			{MailSwitch: on, ManifestOf: reads.of}, // another app is switched
			{ManifestOf: reads.of},                 // no switch reader
			{MailSwitch: func(string, string) MailSwitchState { return MailSwitchOn }}, // no manifest reader
		} {
			b.warnUndeclaredMailBuild(rt, "v1")
		}
		if got := reads.reads(); len(got) != 0 {
			t.Fatalf("an unswitched app's manifest was read: %v", got)
		}
		if strings.Contains(logs.String(), "--mail submit") {
			t.Fatalf("an unswitched app logged:\n%s", logs)
		}
	})

	t.Run("unreadable manifest", func(t *testing.T) {
		logs := captureLogLines(t)
		b := testExecBackend(t)
		sink := &lockedSink{}
		reads := &manifestReads{err: errors.New("staged manifest docs/v1: unexpected EOF")}
		b.Logs, b.MailSwitch, b.ManifestOf = sink, docsOn, reads.of
		const host = "unreadable.docs.example.com"
		spawnFlat(t, b, host)
		spawnFlat(t, b, host)
		if n := logs.matching("ERROR", host, "build v1", "mail declaration could not be read", "unexpected EOF"); n != 1 {
			t.Fatalf("logged %d times, want once:\n%s", n, logs)
		}
		if n := sink.count("--mail submit"); n != 0 {
			t.Fatalf("an unreadable manifest emitted %v", sink.errors())
		}
	})
}

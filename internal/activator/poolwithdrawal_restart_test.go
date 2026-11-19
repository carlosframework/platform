package activator

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
)

func TestPoolWithdrawalFreshProcess(t *testing.T) {
	if mode := os.Getenv("CARLOS_TEST_WITHDRAWAL_MODE"); mode != "" {
		withdrawalFreshProcess(t, mode, os.Getenv("CARLOS_TEST_WITHDRAWAL_SEED"))
		return
	}
	// Seed the child with evidence written by the real clean-release path.
	s, e := haServiceEntry(t, "shop.example.com")
	s.stopForTest(e)
	body, err := readRecordFile(recordPath(s.b.pathsFor(s.rt), s.rt.Host))
	if err != nil {
		t.Fatal(err)
	}
	seed := t.TempDir()
	if err := os.WriteFile(filepath.Join(seed, "record.json"), body, 0600); err != nil {
		t.Fatal(err)
	}
	// A failed marker publication must remain visible after process restart.
	e, err = s.wakeForTest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s.failMarkerPuts(1)
	s.stopForTest(e)
	owed, err := os.ReadDir(s.owedDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(owed) != 1 {
		t.Fatalf("persisted obligations=%d", len(owed))
	}
	raw, err := os.ReadFile(filepath.Join(s.owedDir, owed[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(seed, "owed"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, "owed", owed[0].Name()), raw, 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{
		"own-clean", "own-clean-unswept", "own-clean-no-sweep", "own-clean-populated", "own-clean-flat-populated", "own-clean-cgroup-error",
		"own-clean-unclean", "own-clean-wrong-box", "own-clean-wrong-iid", "own-clean-wrong-lifetime", "own-clean-no-files", "own-clean-wrong-version",
		"own-clean-owed", "own-clean-store-unopened", "own-clean-missing-record", "own-clean-malformed-record", "own-clean-mismatch", "own-clean-wrong-owner",
		"successor", "successor-released", "same-owner", "absent-lock", "invalid-owner",
		"missing-record", "malformed-record", "unclean", "wrong-box", "wrong-iid", "wrong-lifetime", "no-files", "wrong-version",
		"owed", "store-unopened", "never-held-store-unopened", "unswept", "no-sweep", "populated", "flat-populated", "cgroup-error",
		"never-held", "never-held-absent", "never-held-self", "never-held-released", "never-held-owed", "never-held-db", "never-held-acquired", "never-held-unswept",
		// Storage generations: the same proofs over a generations marker
		// (carlos_release_g, owner ;gen=1). The local record never carries
		// the format.
		"own-clean-gen", "own-clean-mismatch-gen", "own-clean-wrong-owner-gen", "successor-released-gen", "never-held-released-gen",
	} {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestPoolWithdrawalFreshProcess$", "-test.count=1", "-test.timeout=30s")
			cmd.Dir = t.TempDir()
			cmd.Env = append(os.Environ(), "CARLOS_TEST_WITHDRAWAL_MODE="+mode, "CARLOS_TEST_WITHDRAWAL_SEED="+seed)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("fresh process: %v\n%s", err, out)
			}
		})
	}
}

func withdrawalFreshProcess(t *testing.T, mode, seed string) {
	mode, gen := strings.CutSuffix(mode, "-gen")
	own := strings.HasPrefix(mode, "own-clean")
	if own {
		mode = strings.TrimPrefix(mode, "own-clean-")
	}
	s := haService(t, "shop.example.com")
	row := withdrawalFixture(t, s)
	never := strings.HasPrefix(mode, "never-held")
	if !never && mode != "missing-record" {
		body, err := os.ReadFile(filepath.Join(seed, "record.json"))
		if err != nil {
			t.Fatal(err)
		}
		var rec hafresh.LocalRecord
		if err := json.Unmarshal(body, &rec); err != nil {
			t.Fatal(err)
		}
		switch mode {
		case "unclean":
			rec.Marker.Clean = false
		case "wrong-box":
			rec.Marker.Box = "other"
		case "wrong-iid":
			rec.Marker.IID = "i-other"
		case "wrong-lifetime":
			rec.Marker.Lifetime += "-old"
		case "no-files":
			rec.Marker.FilesGen = ""
		case "wrong-version":
			rec.Marker.V = 2
		}
		body, err = json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if mode == "malformed-record" {
			body = []byte("{")
		}
		path := recordPath(s.b.pathsFor(row), row.Host)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0600); err != nil {
			t.Fatal(err)
		}
		// A previously held host has a DB; losing its record must not turn it
		// into a never-held proof.
		if err := ensureDB(s.b.pathsFor(row).dbPath); err != nil {
			t.Fatal(err)
		}
	}
	if mode == "missing-record" || mode == "never-held-db" {
		if err := ensureDB(s.b.pathsFor(row).dbPath); err != nil {
			t.Fatal(err)
		}
	}
	self := s.b.self()
	owner := hafresh.Self{Ref: "successor", IID: "i-successor"}
	if mode == "same-owner" || mode == "never-held-self" {
		owner = self
	}
	lock := hafresh.Lock{Generation: 1, Owner: hafresh.OwnerFor(owner, 77, true), ExpiresAt: time.Now().Add(time.Hour)}
	if mode == "invalid-owner" {
		lock.Owner = "unknown"
	}
	body, err := json.Marshal(lock)
	if err != nil {
		t.Fatal(err)
	}
	if mode == "successor-released" || mode == "never-held-released" {
		body, err = hafresh.MarkerBody(1, hafresh.Marker{V: 1, Box: owner.Ref, IID: owner.IID, Lifetime: row.WakeIncarnation, Clean: true, Gen: gen})
		if err != nil {
			t.Fatal(err)
		}
	}
	if own {
		raw, err := os.ReadFile(filepath.Join(seed, "record.json"))
		if err != nil {
			t.Fatal(err)
		}
		var rec hafresh.LocalRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			t.Fatal(err)
		}
		if mode == "mismatch" {
			rec.Marker.TXID++
		}
		rec.Marker.Gen = gen
		body, err = hafresh.MarkerBody(1, rec.Marker)
		if err != nil {
			t.Fatal(err)
		}
		if mode == "wrong-owner" {
			var lock hafresh.Lock
			if err := json.Unmarshal(body, &lock); err != nil {
				t.Fatal(err)
			}
			lock.Owner = hafresh.OwnerFor(self, 77, true)
			body, err = json.Marshal(lock)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if mode != "absent-lock" && mode != "never-held-absent" {
		s.fx.PutLock(s.b.Cfg.hibernatePrefix(row.Host), body)
	}
	if mode == "owed" || mode == "never-held-owed" || strings.Contains(mode, "store-unopened") {
		entries, err := os.ReadDir(filepath.Join(seed, "owed"))
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			body, err := os.ReadFile(filepath.Join(seed, "owed", entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(s.owedDir, entry.Name()), body, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if strings.Contains(mode, "store-unopened") {
			if err := os.WriteFile(filepath.Join(s.owedDir, "foreign.json"), []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := lease.RestartObligationsForTest(s.owedDir); err == nil {
				t.Fatal("foreign obligation file accepted")
			}
			if len(lease.PendingObligations()) != 0 {
				t.Fatal("failed startup partially loaded obligations")
			}
		} else {
			if err := lease.RestartObligationsForTest(s.owedDir); err != nil {
				t.Fatal(err)
			}
			if len(lease.PendingObligations()) != 1 {
				t.Fatal("owed marker not loaded")
			}
		}
	}
	switch mode {
	case "unswept", "never-held-unswept":
		s.b.StartupSwept = func() bool { return false }
	case "no-sweep":
		s.b.StartupSwept = nil
	case "populated":
		s.b.CgroupEvents = sliceEvents(true)
	case "flat-populated":
		s.b.sameBox.flatEvents = func(string) (bool, bool, error) { return true, true, nil }
	case "cgroup-error":
		s.b.CgroupEvents = func(string, string) (bool, bool, error) { return false, false, os.ErrPermission }
	case "never-held-acquired":
		markAcquiredHere(s.b, row.Host)
	}
	if len(s.a.poolWithdrawals) != 0 || len(s.a.stopHistory) != 0 || len(s.a.entries) != 0 {
		t.Fatal("fresh process has in-memory withdrawal evidence")
	}
	want := mode == "own-clean" || mode == "successor" || mode == "successor-released" || mode == "never-held" || mode == "never-held-absent" || mode == "never-held-self" || mode == "never-held-released"
	err = awaitWithdrawal(t, s, row, want)
	if (err == nil) != want {
		t.Fatalf("mode=%s want success=%v err=%v", mode, want, err)
	}
	if strings.Contains(mode, "store-unopened") && (err == nil || !strings.Contains(err.Error(), "code=release")) {
		t.Fatalf("unopened store must keep release pending: %v", err)
	}
	if !s.a.Fenced(row.Host) {
		t.Fatal("withdrawal failed to fence admission")
	}
	for _, req := range s.fx.Requests() {
		if strings.HasPrefix(req, "PUT ") || strings.HasPrefix(req, "DELETE ") {
			t.Fatalf("withdrawal wrote remote state: %s", req)
		}
	}
	got, err := s.b.Registry.Get(row.Host)
	if err != nil || got == nil || *got != withdrawalRow(row) {
		t.Fatalf("proof changed row: %+v %v", got, err)
	}
}

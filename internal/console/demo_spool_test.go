package console

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDemoJobSpoolRecoveryInvalidPath(t *testing.T) {
	for _, state := range []string{"ready", "failed", "published"} {
		for _, damage := range []string{"moved", "relative", "malformed"} {
			t.Run(state+"/"+damage, func(t *testing.T) {
				s, _ := demoJobServer(t)
				d, j := reserveDemoJob(t, s)
				_, healthy := reserveDemoJob(t, s)
				outside := filepath.Join(t.TempDir(), j.ID+".bin")
				const contents = "unrelated file must survive recovery"
				if err := os.WriteFile(outside, []byte(contents), 0600); err != nil {
					t.Fatal(err)
				}
				path := outside
				switch damage {
				case "relative":
					path = j.ID + ".bin"
				case "malformed":
					path = "\x00bad-path"
				}
				if _, err := s.store.db.Exec(`UPDATE demo_jobs SET state=?,spool_path=? WHERE id=?`, state, path, j.ID); err != nil {
					t.Fatal(err)
				}
				s = reopenDemoJobs(t, s)
				var logs bytes.Buffer
				previous := log.Writer()
				log.SetOutput(&logs)
				t.Cleanup(func() { log.SetOutput(previous) })
				if err := s.ReconcileDemoJobs(t.Context(), true); err != nil {
					t.Fatalf("startup failed over one bad spool: %v", err)
				}
				if row, err := s.readDemoJob(t.Context(), healthy.ID); err != nil || row.State != "queued" {
					t.Fatalf("unrelated job changed: state=%q err=%v", row.State, err)
				}
				var gotState, gotPath string
				if err := s.store.db.QueryRow(`SELECT state,spool_path FROM demo_jobs WHERE id=?`, j.ID).Scan(&gotState, &gotPath); err != nil {
					t.Fatal(err)
				}
				want := state
				if state == "ready" {
					want = "failed"
				}
				if gotState != want || gotPath != "" {
					t.Fatalf("recovered state=%q path=%q, want %q and cleared path", gotState, gotPath, want)
				}
				if state != "published" {
					var active string
					if err := s.store.db.QueryRow(`SELECT active_job_id FROM demo_apps WHERE demo_id=?`, d.ID).Scan(&active); err != nil || active != "" {
						t.Fatalf("failed job still active: %q %v", active, err)
					}
				}
				data, err := os.ReadFile(outside)
				if err != nil || string(data) != contents {
					t.Fatalf("unrelated spool changed: %q %v", data, err)
				}
				if !strings.Contains(logs.String(), j.ID) || !strings.Contains(logs.String(), "spool") {
					t.Fatalf("missing job spool recovery log: %q", logs.String())
				}
				// A second startup must not repeat the damaged-row handling.
				logs.Reset()
				if err := s.ReconcileDemoJobs(t.Context(), true); err != nil {
					t.Fatal(err)
				}
				// Only this job's own lines count: the logger is process-wide,
				// and a goroutine left by another test (an edge tunnel ping,
				// CI 2026-11-08) can log into the buffer meanwhile.
				if strings.Contains(logs.String(), j.ID) {
					t.Fatalf("recovery was not durable: %s", logs.String())
				}
			})
		}
	}
}

func TestDemoJobSpoolTightensExistingDirectory(t *testing.T) {
	s, _ := demoJobServer(t)
	if err := os.MkdirAll(s.store.demoSpoolDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(s.store.demoSpoolDir, 0777); err != nil {
		t.Fatal(err)
	}
	f, err := s.newDemoSpool()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for path, want := range map[string]os.FileMode{s.store.demoSpoolDir: 0700, f.Name(): 0600} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s permissions=%o want=%o", path, info.Mode().Perm(), want)
		}
	}
}

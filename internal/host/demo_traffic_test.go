package host

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/demo"
)

func TestDemoTrafficDurability(t *testing.T) {
	path := filepath.Join(t.TempDir(), "demo-traffic.db")
	a, err := openDemoTraffic(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := openDemoTraffic(path)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for _, handle := range []*demoTrafficStore{a, b} {
		var sync int
		if err := handle.db.QueryRow("PRAGMA synchronous").Scan(&sync); err != nil || sync != 2 {
			t.Fatalf("FULL sync: %d %v", sync, err)
		}
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("private database: %v %v", info, err)
	}
	ctx := t.Context()
	id := demo.TrafficIdentity{ID: "shop", Lifetime: "life", Host: "shop.example.com"}
	caps := demo.TrafficCaps{Requests: 2000, BodyBytes: 200000000}
	if err := a.Initialize(ctx, id, caps); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE demo_traffic SET requests=1999`); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, s := range []*demoTrafficStore{a, b} {
		wg.Add(1)
		go func() { defer wg.Done(); results <- s.Admit(ctx, id) }()
	}
	wg.Wait()
	close(results)
	admitted := 0
	for err := range results {
		if err == nil {
			admitted++
		} else if !errors.Is(err, demo.ErrTrafficLimit) {
			t.Fatal(err)
		}
	}
	if admitted != 1 {
		t.Fatalf("admitted %d", admitted)
	}
	if n, err := a.DebitBytes(ctx, id, 199999999); n != 199999999 || err != nil {
		t.Fatalf("debit %d %v", n, err)
	}
	bytes := make(chan int64, 2)
	for _, s := range []*demoTrafficStore{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := s.DebitBytes(ctx, id, 1)
			if err != nil && !errors.Is(err, demo.ErrTrafficLimit) {
				t.Error(err)
			}
			bytes <- n
		}()
	}
	wg.Wait()
	close(bytes)
	var total int64
	for n := range bytes {
		total += n
	}
	if total != 1 {
		t.Fatalf("bytes %d", total)
	}
	if err := a.Initialize(ctx, id, caps); err != nil {
		t.Fatal(err)
	}
	c, err := openDemoTraffic(path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if !errors.Is(c.Admit(ctx, id), demo.ErrTrafficLimit) {
		t.Fatal("reopen reset requests")
	}
	wrong := id
	wrong.Host = "other.example.com"
	if err := c.Admit(ctx, wrong); err == nil || errors.Is(err, demo.ErrTrafficLimit) {
		t.Fatalf("binding %v", err)
	}
	if _, err := c.DebitBytes(ctx, id, -1); err == nil {
		t.Fatal("negative debit")
	}
}

func TestDemoTrafficPurge(t *testing.T) {
	s, err := openDemoTraffic(filepath.Join(t.TempDir(), "demo-traffic.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := demo.TrafficIdentity{ID: "shop", Lifetime: "life", Host: "shop.example.com"}
	caps := demo.TrafficCaps{Requests: 2000, BodyBytes: 200000000}
	if err := s.Initialize(t.Context(), id, caps); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.Purge(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Initialize(t.Context(), id, caps); err == nil {
		t.Fatal("purge resurrected")
	}
	if err := s.Admit(t.Context(), id); err == nil {
		t.Fatal("stale route admitted")
	}
	if n, err := s.DebitBytes(context.Background(), id, 1); err == nil || n != 0 {
		t.Fatal("stale writer admitted")
	}
}

func TestDemoTrafficStorageFailures(t *testing.T) {
	for _, mode := range []string{"missing", "corrupt-row", "read-only", "disk-full", "commit-failure", "closed", "replacement"} {
		t.Run(mode, func(t *testing.T) {
			s, err := openDemoTraffic(filepath.Join(t.TempDir(), "demo-traffic.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			id := demo.TrafficIdentity{ID: "shop", Lifetime: "life", Host: "shop.example.com"}
			caps := demo.TrafficCaps{Requests: 2000, BodyBytes: 200000000}
			if mode != "replacement" {
				if err = s.Initialize(t.Context(), id, caps); err != nil {
					t.Fatal(err)
				}
			}
			var setup string
			switch mode {
			case "missing":
				setup = `DELETE FROM demo_traffic`
			case "corrupt-row":
				setup = `PRAGMA ignore_check_constraints=ON; UPDATE demo_traffic SET body_bytes=-1`
			case "read-only":
				setup = `PRAGMA query_only=ON`
			case "disk-full":
				setup = `PRAGMA max_page_count=10; CREATE TABLE fill(data BLOB); CREATE TRIGGER full_debit BEFORE UPDATE ON demo_traffic BEGIN INSERT INTO fill VALUES(zeroblob(1000000)); END`
			case "commit-failure":
				setup = `CREATE TABLE parent(id INTEGER PRIMARY KEY); CREATE TABLE child(id INTEGER REFERENCES parent(id) DEFERRABLE INITIALLY DEFERRED); CREATE TRIGGER failed_commit BEFORE UPDATE ON demo_traffic BEGIN INSERT INTO child VALUES(1); END`
			case "closed":
				s.Close()
			}
			if setup != "" {
				if _, err = s.db.Exec(setup); err != nil {
					t.Fatal(err)
				}
			}
			if err = s.Admit(t.Context(), id); err == nil || errors.Is(err, demo.ErrTrafficLimit) {
				t.Fatalf("request failure = %v", err)
			}
			if n, err := s.DebitBytes(t.Context(), id, 10); n != 0 || err == nil || errors.Is(err, demo.ErrTrafficLimit) {
				t.Fatalf("bytes %d %v", n, err)
			}
			if mode == "missing" {
				if err = s.Initialize(t.Context(), id, caps); err == nil {
					t.Fatal("missing counter reset")
				}
			}
			if mode == "disk-full" || mode == "commit-failure" {
				var requests, bytes int64
				if err = s.db.QueryRow(`SELECT requests,body_bytes FROM demo_traffic`).Scan(&requests, &bytes); err != nil || requests != 0 || bytes != 0 {
					t.Fatalf("rollback %d %d %v", requests, bytes, err)
				}
			}
		})
	}
	t.Run("corrupt-database", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "demo-traffic.db")
		if err := os.WriteFile(path, []byte("not a database"), 0600); err != nil {
			t.Fatal(err)
		}
		if s, err := openDemoTraffic(path); err == nil {
			s.Close()
			t.Fatal("corrupt database accepted")
		}
	})
}

func TestDemoTrafficCrashBoundaries(t *testing.T) {
	for _, boundary := range []string{"before-request-commit", "after-request-commit", "before-byte-commit", "after-byte-commit", "after-output"} {
		t.Run(boundary, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "demo-traffic.db")
			s, err := openDemoTraffic(path)
			if err != nil {
				t.Fatal(err)
			}
			id := demo.TrafficIdentity{ID: "shop", Lifetime: "life", Host: "shop.example.com"}
			if err = s.Initialize(t.Context(), id, demo.TrafficCaps{Requests: 2000, BodyBytes: 200000000}); err != nil {
				t.Fatal(err)
			}
			s.Close()
			cmd := exec.Command(os.Args[0], "-test.run=^TestDemoTrafficCrashChild$")
			cmd.Env = append(os.Environ(), "CARLOS_TEST_TRAFFIC_DB="+path, "CARLOS_TEST_TRAFFIC_BOUNDARY="+boundary)
			cmd.Dir = t.TempDir()
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer stdin.Close()
			cmd.Stderr = os.Stderr
			if err = cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if cmd.ProcessState == nil {
					cmd.Process.Kill()
					cmd.Wait()
				}
			})
			scanner := bufio.NewScanner(stdout)
			if !scanner.Scan() || scanner.Text() != "boundary" {
				t.Fatal("child did not reach boundary")
			}
			if err = cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			_ = cmd.Wait()
			s, err = openDemoTraffic(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			var requests, bytes int64
			if err = s.db.QueryRow(`SELECT requests,body_bytes FROM demo_traffic`).Scan(&requests, &bytes); err != nil {
				t.Fatal(err)
			}
			wantReq, wantBytes := int64(1), int64(0)
			if boundary == "before-request-commit" {
				wantReq = 0
			}
			if boundary == "after-byte-commit" || boundary == "after-output" {
				wantBytes = 17
			}
			if requests != wantReq || bytes != wantBytes {
				t.Fatalf("after crash: %d/%d want %d/%d", requests, bytes, wantReq, wantBytes)
			}
			delivered, err := os.ReadFile(path + ".output")
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if int64(len(delivered)) > bytes {
				t.Fatal("delivered bytes escaped commit")
			}
		})
	}
}

func TestDemoTrafficCrashChild(t *testing.T) {
	path := os.Getenv("CARLOS_TEST_TRAFFIC_DB")
	if path == "" {
		t.Skip("subprocess helper")
	}
	s, err := openDemoTraffic(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	id := demo.TrafficIdentity{ID: "shop", Lifetime: "life", Host: "shop.example.com"}
	boundary := os.Getenv("CARLOS_TEST_TRAFFIC_BOUNDARY")
	if boundary == "before-request-commit" || boundary == "before-byte-commit" {
		if boundary == "before-byte-commit" {
			if err = s.Admit(ctx, id); err != nil {
				t.Fatal(err)
			}
		}
		c, err := s.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = c.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			t.Fatal(err)
		}
		update := `UPDATE demo_traffic SET requests=requests+1`
		if boundary == "before-byte-commit" {
			update = `UPDATE demo_traffic SET body_bytes=body_bytes+17`
		}
		if _, err = c.ExecContext(ctx, update); err != nil {
			t.Fatal(err)
		}
	} else {
		if err = s.Admit(ctx, id); err != nil {
			t.Fatal(err)
		}
		if boundary != "after-request-commit" {
			if n, err := s.DebitBytes(ctx, id, 17); err != nil || n != 17 {
				t.Fatal("debit", n, err)
			}
		}
		if boundary == "after-output" {
			if err = os.WriteFile(path+".output", []byte(strings.Repeat("x", 17)), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	fmt.Println("boundary")
	var ack [1]byte
	_, _ = os.Stdin.Read(ack[:])
}

func TestDemoTrafficWALSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "demo-traffic.db")
	s, err := openDemoTraffic(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var mode string
	var synchronous int
	if err = s.db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal %q %v", mode, err)
	}
	if err = s.db.QueryRow(`PRAGMA synchronous`).Scan(&synchronous); err != nil || synchronous != 2 {
		t.Fatalf("sync %d %v", synchronous, err)
	}
	for _, file := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0077 != 0 {
			t.Fatalf("public traffic state: %s %v", file, info.Mode())
		}
	}
}

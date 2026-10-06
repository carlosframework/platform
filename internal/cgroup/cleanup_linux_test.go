//go:build linux

package cgroup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func cleanupFixture(t *testing.T) (*Manager, string, string) {
	t.Helper()
	host, root := "cleanup.example", t.TempDir()
	dir := filepath.Join(root, ExecName(host))
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"cgroup.events": "populated 1\n", "cgroup.procs": "123\n456\n", "cgroup.kill": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return &Manager{root: root}, host, dir
}

func fixtureCleanup(t *testing.T, m *Manager, host string) *Cleanup {
	t.Helper()
	c, err := m.openCleanup(host, func(*os.File) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestCleanupReopensAndDrains(t *testing.T) {
	m, host, dir := cleanupFixture(t)
	c := fixtureCleanup(t, m, host)
	if _, exists := reflect.TypeOf(c).MethodByName("Start"); exists {
		t.Fatal("cleanup grants spawn")
	}
	if populated, err := c.Populated(); err != nil || !populated {
		t.Fatal(populated, err)
	}
	if members, err := c.Members(); err != nil || !reflect.DeepEqual(members, []int{123, 456}) {
		t.Fatal(members, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if err := c.KillAndEmpty(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "cgroup.kill")); err != nil || string(b) != "1" {
		t.Fatalf("kill: %q %v", b, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated 0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithTimeout(t.Context(), time.Second)
	defer cancel2()
	// Population alone is insufficient: the members still prevent success.
	ctx3, cancel3 := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel3()
	if err := c.KillAndEmpty(ctx3); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := c.KillAndEmpty(ctx2); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Populated(); !errors.Is(err, ErrStrictState) {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("close removed group", err)
	}
}

func TestCleanupRefusals(t *testing.T) {
	var absent *Manager
	if _, err := absent.OpenCleanup("cleanup.example"); !errors.Is(err, ErrNoDelegation) {
		t.Fatal(err)
	}
	if _, err := (&Manager{}).OpenCleanup("cleanup.example"); !errors.Is(err, ErrNoDelegation) {
		t.Fatal(err)
	}
	m, host, dir := cleanupFixture(t)
	if _, err := m.OpenCleanup(host); !errors.Is(err, ErrStrictUnsupported) {
		t.Fatal("ordinary filesystem admitted", err)
	}
	if _, err := m.openCleanup("../outside", func(*os.File) error { return nil }); !errors.Is(err, ErrStrictRefused) {
		t.Fatal(err)
	}
	if _, err := m.openCleanup("missing.example", func(*os.File) error { return nil }); !errors.Is(err, ErrNoCgroup) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(m.root, ExecName("missing.example"))); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created missing group", err)
	}
	c := fixtureCleanup(t, m, host)
	for _, body := range []string{"", "populated 2\n", "populated 0\npopulated 0\n", "broken\n"} {
		if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Populated(); err == nil {
			t.Fatal("malformed events accepted")
		}
	}
	for _, body := range []string{"0\n", "-1\n", "oops\n", "9999999999999999999999999\n"} {
		if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Members(); err == nil {
			t.Fatal("malformed members accepted")
		}
	}
	if err := c.KillAndEmpty(context.Background()); !errors.Is(err, ErrStrictDeadline) {
		t.Fatal(err)
	}
	if err := c.KillAndEmpty(nil); !errors.Is(err, ErrStrictDeadline) {
		t.Fatal(err)
	}
	if err := os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Populated(); err == nil {
		t.Fatal("replaced identity accepted")
	}
	if _, err := c.Members(); err == nil {
		t.Fatal("replaced membership accepted")
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupDeadlineWhileLocked(t *testing.T) {
	m, host, _ := cleanupFixture(t)
	c := fixtureCleanup(t, m, host)
	c.state.pin.mu.Lock()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.KillAndEmpty(ctx) }()
	select {
	case err := <-done:
		c.state.pin.mu.Unlock()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		c.state.pin.mu.Unlock()
		<-done
		t.Fatal("cleanup exceeded its deadline waiting for a handle lock")
	}
}

func TestCleanupRejectsMissingControlsAndSymlinks(t *testing.T) {
	for _, name := range []string{"cgroup.events", "cgroup.procs", "cgroup.kill"} {
		t.Run(name, func(t *testing.T) {
			m, host, dir := cleanupFixture(t)
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
			if c, err := m.openCleanup(host, func(*os.File) error { return nil }); err == nil || c != nil || errors.Is(err, ErrNoCgroup) {
				t.Fatalf("missing control: %v %v", c, err)
			}
			if err := os.Symlink(filepath.Join(dir, "elsewhere"), filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
			if c, err := m.openCleanup(host, func(*os.File) error { return nil }); err == nil || c != nil {
				t.Fatalf("symlink control: %v %v", c, err)
			}
		})
	}
}

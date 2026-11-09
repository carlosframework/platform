//go:build linux

package activator_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/layout"
)

func residentPass(t *testing.T) (*layout.Pass, *activator.Service, string) {
	t.Helper()
	svc, reg, eb, rt := activator.ResidentRefusalFixture(t)
	// The refusal is a start that did not happen, not an uncertain stop.
	if svc.StopUncertain(rt.Host) {
		t.Fatal("the refused resident wake left an uncertain stop on record")
	}
	p := &layout.Pass{Registry: reg, Fence: svc, DataDir: eb.DataDir, SocketDir: eb.RunDirOverride,
		SocketsGID: -1, Now: time.Now, DeferAwake: true, Logf: t.Logf}
	return p, svc, rt.Host
}

// The recovery the refusal promises, against the real Service and the real
// layout pass: the refused resident is migrated nested and unfenced.
// This is migration coverage, not a privileged unit-launch test.
func TestConvergeMigratesARefusedNewResident(t *testing.T) {
	p, svc, host := residentPass(t)
	rt, err := p.Registry.Get(host)
	if err != nil || rt == nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(rt.DBPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rt.DBPath, []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	var res layout.Result
	for _, r := range p.Converge(context.Background(), layout.ModeNested) {
		if r.Host == host {
			res = r
		}
	}
	if res.Outcome != "migrated" {
		t.Fatalf("result = %+v", res)
	}
	if svc.Fenced(host) || svc.StopUncertain(host) {
		t.Fatalf("fenced %v, uncertain %v after the pass", svc.Fenced(host), svc.StopUncertain(host))
	}
	plan, err := layout.PlanFor(p.DataDir, p.SocketDir, host, layout.ModeNested)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Registry.Get(host)
	if err != nil || got == nil {
		t.Fatal(err)
	}
	if got.DBPath != plan.To.DB || got.Socket != plan.To.Socket {
		t.Fatalf("row = db %q socket %q, want %q %q", got.DBPath, got.Socket, plan.To.DB, plan.To.Socket)
	}
}

// With no database on this box the pass refuses the row as it always has:
// the flat paths stay and nothing launches. A known recovery limitation.
func TestConvergeKeepsARefusedNewResidentWithoutADatabaseFlat(t *testing.T) {
	p, svc, host := residentPass(t)
	before, err := p.Registry.Get(host)
	if err != nil || before == nil {
		t.Fatal(err)
	}
	var res layout.Result
	for _, r := range p.Converge(context.Background(), layout.ModeNested) {
		if r.Host == host {
			res = r
		}
	}
	if res.Outcome != "refused" {
		t.Fatalf("result = %+v", res)
	}
	got, err := p.Registry.Get(host)
	if err != nil || got == nil {
		t.Fatal(err)
	}
	if got.DBPath != before.DBPath || got.Socket != before.Socket {
		t.Fatalf("paths moved: %+v -> %+v", before, got)
	}
	if svc.StopUncertain(host) {
		t.Fatal("uncertain stop recorded")
	}
}

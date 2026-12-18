package activator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

func TestPurgeSeedEscrowForgetsAbortedPublication(t *testing.T) {
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, envA)
	mustPublish(t, b, rt)
	if _, found := readEscrowLedger(b.DataDir, rt.Host); !found {
		t.Fatal("no ledger after publish")
	}
	if err := b.writeEscrowConflict(rt.Host, []string{InstanceKeyVar}); err != nil {
		t.Fatal(err)
	}
	b.beginPrep(rt.Host)
	st := b.escrow.state(rt.Host)
	if st.pub == nil || st.known == nil || st.prep == nil {
		t.Fatal("missing cached publication")
	}
	var removed bool
	remove := func(ctx context.Context, host string) error {
		removed = true
		st := b.escrow.state(host)
		if st.op.TryLock() {
			st.op.Unlock()
			t.Fatal("replica delete raced a publisher")
		}
		keys, err := b.FilesStore.List(ctx, b.filesPrefix(host))
		if err != nil {
			return err
		}
		for _, key := range keys {
			if err := b.FilesStore.Delete(ctx, key); err != nil {
				return err
			}
		}
		return nil
	}
	if err := b.PurgeSeedEscrow(t.Context(), rt.Host, remove); err == nil || removed {
		t.Fatal("removed a serving host's replica")
	}
	if err := b.escrow.leases[rt.Host].Release(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := RetireSeedKey(rt.DBPath, rt.Host, registry.EnvBeforeAbsent); err != nil {
		t.Fatal(err)
	}
	other := b.escrow.state("other.example.com")
	for range 2 {
		if err := b.PurgeSeedEscrow(t.Context(), rt.Host, remove); err != nil {
			t.Fatal(err)
		}
		if b.escrow.hosts[rt.Host] != nil || b.escrow.leases[rt.Host] != nil || b.escrow.hosts["other.example.com"] != other {
			t.Fatal("incorrect escrow book after cleanup")
		}
	}
	if _, found := readEscrowLedger(b.DataDir, rt.Host); found || b.escrowConflict(rt.Host) != nil {
		t.Fatal("local escrow survived cleanup")
	}
	// The next import can publish different bytes without inheriting the
	// previous seed's ownership or diverging from its old baseline.
	holdLease(t, b, rt)
	writeEnv(t, b, rt, "CARLOS_ADMIN_TOKEN=tok-b\nCARLOS_INSTANCE_KEY=key-b\n")
	mustPublish(t, b, rt)
}

func TestPurgeSeedEscrowScope(t *testing.T) {
	b := &ExecBackend{DataDir: t.TempDir()}
	remove := func(context.Context, string) error { return nil }
	for _, host := range []string{"", "..", "../shop", "shop.example.com/other", "SHOP.example.com"} {
		if err := b.PurgeSeedEscrow(t.Context(), host, func(context.Context, string) error { t.Fatal("invalid host reached replica deletion"); return nil }); !errors.Is(err, os.ErrInvalid) {
			t.Fatalf("host %q: %v", host, err)
		}
	}
	if err := b.PurgeSeedEscrow(t.Context(), escrowHost, remove); err != nil {
		t.Fatalf("missing escrow directory: %v", err)
	}
	dir := filepath.Join(b.DataDir, ".escrow")
	outside := t.TempDir()
	target := escrowLedgerPath(b.DataDir, escrowHost)
	victim := filepath.Join(outside, escrowHost+".json")
	if err := os.WriteFile(victim, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}
	if err := b.PurgeSeedEscrow(t.Context(), escrowHost, remove); err == nil {
		t.Fatal("followed symlinked escrow directory")
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, target); err != nil {
		t.Fatal(err)
	}
	if err := b.PurgeSeedEscrow(t.Context(), escrowHost, remove); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("ledger link survived", err)
	}
	if raw, err := os.ReadFile(victim); err != nil || string(raw) != "keep" {
		t.Fatal("removed symlink target", err)
	}
}

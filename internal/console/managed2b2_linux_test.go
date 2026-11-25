//go:build linux

package console

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/managedboot/boottest"
)

// managedFakeRoot is a box root owned by the test's own uid, laid out as
// the first boot's commit leaves it: the identity the console sent and an
// empty root-only admission directory. Root's real admission code runs
// against it with the test's uid standing in for root.
type managedFakeRoot struct {
	root  string
	owner managedboot.RootOwner
}

func newManagedFakeRoot(t *testing.T, id managedboot.Identity) managedFakeRoot {
	t.Helper()
	r := managedFakeRoot{root: managedTestRoot(t), owner: managedboot.RootOwner{UID: os.Getuid(), GID: os.Getgid()}}
	for _, d := range []struct {
		p    string
		mode os.FileMode
	}{{"etc", 0o755}, {"etc/carlos", 0o755}, {"var", 0o755}, {"var/lib", 0o755}, {managedboot.RootAdmissionDir, 0o700}} {
		p := filepath.Join(r.root, d.p)
		if err := os.Mkdir(p, d.mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, d.mode); err != nil {
			t.Fatal(err)
		}
	}
	if st, err := os.Stat(filepath.Join(r.root, managedboot.RootAdmissionDir)); err == nil {
		r.owner.GID = int(st.Sys().(*syscall.Stat_t).Gid)
	}
	body, err := managedboot.EncodeIdentity(id)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(r.root, managedboot.IdentityPath)
	if err = os.WriteFile(p, body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	return r
}

// joining is the box's live answer: managed and not admitted by root.
func (r managedFakeRoot) joining(t *testing.T) bool {
	t.Helper()
	managed, admitted, err := managedboot.RootAdmissionAs(r.root, r.owner)
	if err != nil || !managed {
		t.Fatalf("root admission: %v %v", managed, err)
	}
	return !admitted
}
func (r managedFakeRoot) commit(wire []byte) error {
	return managedboot.CommitAdmissionAs(r.root, wire, r.owner)
}

// TestManaged2B2ConsumedPublicationUncertain (review focus 2, C08): the PUT
// succeeds and root commits admission, but the console's verifying GET is
// lost, then reads a mismatch. The console stays publishing and uncertain,
// holds quota, and never revokes or terminates; the box stays admitted.
// The next clean verify resolves to ready with no second PUT.
func TestManaged2B2ConsumedPublicationUncertain(t *testing.T) {
	g := newOneBox(t)
	g.launch(func(script string) []byte { return []byte(boottest.Heredoc(script, "BOOTINPUT")) })
	g.seedAndTrade()
	g.mintKey()
	id := managedboot.IdentityOf(g.in)
	root := newManagedFakeRoot(t, id)
	b := g.box()
	st := &publishCountStore{Store: g.s.cfg.Releases, key: managedReadyKey(b)}
	g.s.cfg.Releases = st
	reg, err := openRegistry(g.s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	before, err := reg.ListFleetBoxes(id.Fleet)
	if err != nil || len(before) != 1 {
		t.Fatal(before, err)
	}
	at := g.now.Add(time.Minute)
	g.joining(at, managedboot.KeyStatusOK)
	// Fail exactly the GET that follows the PUT.
	armed := false
	g.s.cfg.Releases = &armAfterPut{publishCountStore: st, arm: func() { armed = true; st.failGets.Store(1) }}
	e2ePass(t, g.s, at)
	if !armed || st.puts.Load() != 1 {
		t.Fatalf("publication: armed %v, %d puts", armed, st.puts.Load())
	}
	b = g.box()
	if b.State != "publishing" {
		t.Fatalf("lost verify: %s", b.State)
	}
	// The box read the object and root committed it.
	raw, _, err := st.Store.Get(context.Background(), managedReadyKey(b))
	if err != nil {
		t.Fatal(err)
	}
	if err = root.commit(raw); err != nil || root.joining(t) {
		t.Fatal("root did not admit", err)
	}
	// Then the verify reads a mismatch for a while.
	st.lose.Store(true)
	for i := 1; i <= 3; i++ {
		g.s.wakeManagedFleets()
		e2ePass(t, g.s, at.Add(time.Duration(i)*10*time.Second))
	}
	b = g.box()
	if b.State != "publishing" || b.LastError != "uncertain" || managedHeld(t, g.s) != 1 {
		t.Fatalf("mismatch: %s %q held %d", b.State, b.LastError, managedHeld(t, g.s))
	}
	if c := g.cloud.Calls(); c["Terminate"] != 0 || st.puts.Load() != 1 {
		t.Fatal("uncertainty terminated or re-published", c, st.puts.Load())
	}
	after, err := reg.ListFleetBoxes(id.Fleet)
	if err != nil || len(after) != 1 || after[0].TokenHash != before[0].TokenHash || after[0].Status != before[0].Status {
		t.Fatalf("uncertainty revoked the box: %+v -> %+v", before, after)
	}
	if root.joining(t) {
		t.Fatal("box left admission")
	}
	// The next clean verify settles it, with no second PUT.
	st.lose.Store(false)
	g.s.wakeManagedFleets()
	e2ePass(t, g.s, at.Add(time.Minute))
	b = g.box()
	if b.State != "ready" || b.LastError != "" || st.puts.Load() != 1 {
		t.Fatalf("resolution: %s %q %d puts", b.State, b.LastError, st.puts.Load())
	}
}

// armAfterPut arms the store's GET failure when the ready object is PUT,
// so exactly the verifying GET that follows the write is lost.
type armAfterPut struct {
	*publishCountStore
	arm func()
}

func (a *armAfterPut) Put(ctx context.Context, k string, body []byte, ifMatch string) (string, error) {
	tag, err := a.publishCountStore.Put(ctx, k, body, ifMatch)
	if k == a.key {
		a.arm()
	}
	return tag, err
}

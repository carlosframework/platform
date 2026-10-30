package host

// Fleet public routes, Task 7 fix round 1 (Astra P1; invariant: an inert
// forward row never enters local lifecycle processing). Root's adoption pass
// with root update inputs reconstructs every registry host's route from its
// root installation BEFORE the adoption predicates run. A forward row has no
// installation on the hub, so resolving it answered os.ErrPermission and
// aborted the whole pass for every resident. The pass now drops forward rows
// before that reconstruction: the resident beside one is adopted, and the
// forward host is never resolved.

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rollout"
	"github.com/carlosframework/platform/internal/rootparticipation"
)

// frRootPass is root's adoption pass with root update inputs, through the
// production resolver (rootUpdateSource.resolve over a root installation
// store): one resident, blog, with a root installation and a pin to v1, and
// the extra registry rows given. It returns the pass's error, the resident's
// live version afterwards and every host Resolve was asked about. Each
// column in corrupt is written into every forward row by raw SQL after
// PutForward (corruptRow), so the row read back is not inert.
func frRootPass(t *testing.T, corrupt []registry.ForwardColumn, extra ...registry.Route) (error, string, []string) {
	t.Helper()
	ctx := context.Background()
	opt := t.TempDir()
	store := release.NewDirStore(t.TempDir())
	seed, public, _ := release.GenerateKey()
	priv, _ := release.ParseSigningKey(seed, "test")
	pub, _ := release.ParsePublicKey(public, "test")
	m := release.Manifest{Schema: 1, App: "blog", Version: "v1", Kind: "binary", Artifacts: map[string]release.Artifact{runtimePlatform(): {}}}
	if err := release.Ship(ctx, store, fpOwner, m, map[string][]byte{runtimePlatform(): []byte("v1")}); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(ctx, store, priv, fpOwner, "blog", "canary/x", "v1"); err != nil {
		t.Fatal(err)
	}
	rec := provision.Record{Schema: 1, Host: frNested, Account: fpOwner, App: "blog", Channel: "canary/x", Pin: "v1", CreatedAt: time.Now().UTC()}
	body, _ := json.Marshal(rec)
	if _, err := store.Put(ctx, provision.RecordKey(rec.Account, rec.App, rec.Host), body, ""); err != nil {
		t.Fatal(err)
	}
	inc, _ := hostclaim.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	state := &rollbackMemory{files: map[string][]byte{}}
	in := hostguard.RootInstallation{Host: rec.Host, Incarnation: inc, Stamp: 1, Account: rec.Account, App: rec.App,
		Record: provision.RecordKey(rec.Account, rec.App, rec.Host), Box: "box", Enrollment: "en", Migration: 1, InventoryRevision: 1}
	if err := hostguard.NewRootAuthority(state).RetainMigrationDeny(ctx, in, 1); err != nil {
		t.Fatal(err)
	}
	census := func() (rootparticipation.Census, error) {
		return rootparticipation.Census{Schema: 1, Box: "box", Enrollment: "en", Migration: 1, Complete: true}, nil
	}
	book, err := rollout.InitializeRootFailures(testRootFailureStore(t), "box/en/1", nil)
	if err != nil {
		t.Fatal(err)
	}
	p := rootUpdateSource{enforceFailures: true, source: rootRestartRequestSource{state: state, store: store, census: census},
		state: state, book: book, store: store, pub: pub, binding: &proofBindingSource{}, data: t.TempDir()}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	upsertRows(t, reg, provision.RouteFor(rec, p.data, "", false, nil))
	for _, rt := range extra {
		if rt.IsForward() {
			fpPutForward(t, reg, rt)
			for _, c := range corrupt {
				corruptRow(t, reg.Path(), rt.Host, c)
			}
			continue
		}
		upsertRows(t, reg, rt)
	}

	var mu sync.Mutex
	var resolved []string
	provider := func(context.Context, release.Store, ed25519.PublicKey) (*release.RootUpdateInputs, error) {
		return &release.RootUpdateInputs{Resolve: func(ctx context.Context, host string) (release.RootUpdateInput, error) {
			mu.Lock()
			resolved = append(resolved, host)
			mu.Unlock()
			return p.resolve(ctx, host)
		}}, nil
	}
	passErr := release.Pass(ctx, reg, store, pub, opt, func(string) error { return nil }, updatesPassOption(p.data, true, provider))
	v, _ := release.LiveVersion(opt, rec.Host)
	return passErr, v, resolved
}

// TestRootAdoptionSkipsAForwardRow: root update inputs on, an inert forward
// row with no root installation beside a resident that has one. The pass
// succeeds, the resident is adopted at its pinned v1, and Resolve is never
// asked about the forward host. Control: the resident alone adopts the same.
// A forward row that is not inert (its socket column corrupted) is left out
// the same way: it is not resolved, it does not pass as a resident, and it
// does not stop the resident's update.
func TestRootAdoptionSkipsAForwardRow(t *testing.T) {
	err, v, _ := frRootPass(t, nil)
	if err != nil || v != "v1" {
		t.Fatalf("control, resident alone: pass = %v, live %q, want nil and v1", err, v)
	}

	socket := registry.ForwardColumn{Field: "Socket", Column: "socket", Type: "TEXT"}
	for _, tc := range []struct {
		name    string
		corrupt []registry.ForwardColumn
	}{
		{"inert", nil},
		{"not inert", []registry.ForwardColumn{socket}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err, v, resolved := frRootPass(t, tc.corrupt, fpForward(frForward, "home", fpOwner))
			if err != nil {
				t.Fatalf("pass with a forward row beside the resident: %v", err)
			}
			if v != "v1" {
				t.Errorf("resident live version %q, want v1", v)
			}
			if slices.Contains(resolved, frForward) {
				t.Errorf("Resolve was asked about the forward host: %v", resolved)
			}
			if !slices.Contains(resolved, frNested) {
				t.Errorf("Resolve never asked about the resident: %v", resolved)
			}
		})
	}
}

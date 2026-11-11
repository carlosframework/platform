package registry

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Linked deployments, Task 7 (spec §5.1-§5.3, §6.2 home shapes): the home
// side's link and published set.

// chmodRegistry sets the mode of the registry file at path and of every
// journal beside it that exists.
func chmodRegistry(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	for _, sfx := range []string{"", "-wal", "-shm", "-journal"} {
		if err := os.Chmod(path+sfx, mode); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
}

// openHomeRegistry is openTestRegistry with the registry file and its
// journals at the mode a fresh bootstrap gives them (0640), so it may hold
// a link credential.
func openHomeRegistry(t *testing.T) *Registry {
	t.Helper()
	reg := openTestRegistry(t)
	chmodRegistry(t, reg.path, 0o640)
	return reg
}

func testHomeLink() HomeLink {
	return HomeLink{ID: testLinkA, ServingURL: "https://console.example.com", TunnelURL: "https://tunnel.example.com/register",
		Token: "secret-token", Account: "acct1", AppsDomain: "apps.example.com"}
}

func mustPutHomeLink(t *testing.T, reg *Registry, l HomeLink) {
	t.Helper()
	if err := reg.PutHomeLink(l); err != nil {
		t.Fatal(err)
	}
}

func connGen(t *testing.T, reg *Registry) uint64 {
	t.Helper()
	l, err := reg.HomeLink()
	if err != nil {
		t.Fatal(err)
	}
	if l == nil {
		return 0
	}
	return l.ConnGen
}

func TestHomeLinkClaimOnce(t *testing.T) {
	reg := openHomeRegistry(t)
	if won, err := reg.ClaimHomeLink("box-a"); err != nil || won {
		t.Fatalf("claim with no link = %v, %v; want false", won, err)
	}
	mustPutHomeLink(t, reg, testHomeLink())

	labels := []string{"box-a", "box-b", "box-c", "box-d"}
	wins := make([]bool, len(labels))
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, l := range labels {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			won, err := reg.ClaimHomeLink(l)
			if err != nil {
				t.Error(err)
			}
			wins[i] = won
		}()
	}
	close(start)
	wg.Wait()
	winner := ""
	for i, w := range wins {
		if w {
			if winner != "" {
				t.Fatalf("two labels won the claim: %s and %s", winner, labels[i])
			}
			winner = labels[i]
		}
	}
	if winner == "" {
		t.Fatal("no label won the claim")
	}
	l, err := reg.HomeLink()
	if err != nil || l == nil || l.BoxLabel != winner {
		t.Fatalf("HomeLink = %+v, %v; want box %s", l, err, winner)
	}
	// A rotation (same ID, new token) keeps the claim.
	rotated := testHomeLink()
	rotated.Token = "rotated-token"
	mustPutHomeLink(t, reg, rotated)
	if l, _ := reg.HomeLink(); l.BoxLabel != winner || l.Token != "rotated-token" {
		t.Fatalf("after rotation HomeLink = %+v; want box %s and the new token", l, winner)
	}
	if _, err := reg.ClaimHomeLink(""); err == nil {
		t.Fatal("an empty label claimed")
	}
}

func TestHomeLinkRoundTrip(t *testing.T) {
	reg := openHomeRegistry(t)
	if l, err := reg.HomeLink(); err != nil || l != nil {
		t.Fatalf("unlinked HomeLink = %+v, %v; want nil", l, err)
	}
	want := testHomeLink()
	mustPutHomeLink(t, reg, want)
	got, err := reg.HomeLink()
	if err != nil || got == nil {
		t.Fatal(got, err)
	}
	if got.ID != want.ID || got.ServingURL != want.ServingURL || got.TunnelURL != want.TunnelURL || got.Token != want.Token ||
		got.Account != want.Account || got.AppsDomain != want.AppsDomain || got.BoxLabel != "" || got.State != "" ||
		got.ConnGen != 0 || got.CreatedAt.IsZero() {
		t.Fatalf("HomeLink = %+v; want %+v", got, want)
	}
	if err := reg.SetHomeLinkState(HomeLinkConnected); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetHomeLinkState("sideways"); err == nil {
		t.Fatal("SetHomeLinkState took an unknown state")
	}
	if got, _ := reg.HomeLink(); got.State != HomeLinkConnected {
		t.Fatalf("state = %q", got.State)
	}
	if err := reg.PutHomeLinkApp(HomeLinkApp{Name: "shop", HomeAccount: "acct1", HomeApp: "shop", HomeHost: "shop.home.example.com"}); err != nil {
		t.Fatal(err)
	}
	// Another link ID replaces the link and its published set.
	other := testHomeLink()
	other.ID = testLinkB
	mustPutHomeLink(t, reg, other)
	if apps, err := reg.HomeLinkApps(); err != nil || len(apps) != 0 {
		t.Fatalf("after a new link HomeLinkApps = %v, %v; want none", apps, err)
	}
	if got, _ := reg.HomeLink(); got.ID != testLinkB {
		t.Fatalf("HomeLink = %+v; want %s", got, testLinkB)
	}
	if err := reg.PutHomeLinkApp(HomeLinkApp{Name: "shop", HomeAccount: "acct1", HomeApp: "shop", HomeHost: "h"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.DeleteHomeLink(); err != nil {
		t.Fatal(err)
	}
	if l, _ := reg.HomeLink(); l != nil {
		t.Fatalf("after DeleteHomeLink HomeLink = %+v", l)
	}
	if apps, _ := reg.HomeLinkApps(); len(apps) != 0 {
		t.Fatalf("DeleteHomeLink left the published set: %v", apps)
	}
	if err := reg.PutHomeLinkApp(HomeLinkApp{Name: "shop", HomeAccount: "acct1", HomeApp: "shop", HomeHost: "h"}); !errors.Is(err, ErrHomeNotLinked) {
		t.Fatalf("PutHomeLinkApp with no link = %v; want ErrHomeNotLinked", err)
	}
}

func TestHomeLinkConnGenBumps(t *testing.T) {
	reg := openHomeRegistry(t)
	mustPutHomeLink(t, reg, testHomeLink())
	shop := HomeLinkApp{Name: "shop", HomeAccount: "acct1", HomeApp: "shop", HomeHost: "shop.home.example.com"}
	if err := reg.PutHomeLinkApp(shop); err != nil {
		t.Fatal(err)
	}
	if g := connGen(t, reg); g != 0 {
		t.Fatalf("a new publication bumped conn_gen to %d", g)
	}
	if err := reg.PutHomeLinkApp(shop); err != nil {
		t.Fatal(err)
	}
	if g := connGen(t, reg); g != 0 {
		t.Fatalf("an unchanged publication bumped conn_gen to %d", g)
	}
	for i, retarget := range []HomeLinkApp{
		{Name: "shop", HomeAccount: "acct2", HomeApp: "shop", HomeHost: "shop.home.example.com"},
		{Name: "shop", HomeAccount: "acct2", HomeApp: "blog", HomeHost: "shop.home.example.com"},
		{Name: "shop", HomeAccount: "acct2", HomeApp: "blog", HomeHost: "blog.home.example.com"},
	} {
		if err := reg.PutHomeLinkApp(retarget); err != nil {
			t.Fatal(err)
		}
		if g := connGen(t, reg); g != uint64(i+1) {
			t.Fatalf("retarget %d: conn_gen = %d; want %d", i, g, i+1)
		}
		got, err := reg.HomeLinkAppByName(testLinkA, "shop")
		if err != nil || got == nil || *got != retarget {
			t.Fatalf("HomeLinkAppByName = %+v, %v; want %+v", got, err, retarget)
		}
	}
	if deleted, err := reg.DeleteHomeLinkApp("shop"); err != nil || !deleted {
		t.Fatalf("DeleteHomeLinkApp = %v, %v", deleted, err)
	}
	if g := connGen(t, reg); g != 4 {
		t.Fatalf("unpublish: conn_gen = %d; want 4", g)
	}
	if got, err := reg.HomeLinkAppByName(testLinkA, "shop"); err != nil || got != nil {
		t.Fatalf("after unpublish HomeLinkAppByName = %+v, %v", got, err)
	}
	if deleted, err := reg.DeleteHomeLinkApp("shop"); err != nil || deleted {
		t.Fatalf("second DeleteHomeLinkApp = %v, %v", deleted, err)
	}
	if g := connGen(t, reg); g != 4 {
		t.Fatalf("a no-op unpublish bumped conn_gen to %d", g)
	}
}

// TestHomeLinkFingerprint: conn_gen, the token and the published set move
// the fingerprint; the agent's state does not, and a registry with no link
// digests as an empty one.
func TestHomeLinkFingerprint(t *testing.T) {
	reg := openHomeRegistry(t)
	fp := func() string {
		t.Helper()
		f, err := reg.Fingerprint()
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	empty := fp()
	mustPutHomeLink(t, reg, testHomeLink())
	linked := fp()
	if linked == empty {
		t.Fatal("PutHomeLink did not move the fingerprint")
	}
	if err := reg.SetHomeLinkState(HomeLinkReconnecting); err != nil {
		t.Fatal(err)
	}
	if fp() != linked {
		t.Fatal("SetHomeLinkState moved the fingerprint")
	}
	rotated := testHomeLink()
	rotated.Token = "rotated-token"
	mustPutHomeLink(t, reg, rotated)
	afterRotate := fp()
	if afterRotate == linked {
		t.Fatal("a token change did not move the fingerprint")
	}
	if _, err := reg.ClaimHomeLink("box-a"); err != nil {
		t.Fatal(err)
	}
	claimed := fp()
	if claimed == afterRotate {
		t.Fatal("a claim did not move the fingerprint")
	}
	if err := reg.PutHomeLinkApp(HomeLinkApp{Name: "shop", HomeAccount: "acct1", HomeApp: "shop", HomeHost: "h"}); err != nil {
		t.Fatal(err)
	}
	published := fp()
	if published == claimed {
		t.Fatal("a publication did not move the fingerprint")
	}
	if _, err := reg.sql.Exec(`UPDATE home_link SET conn_gen = conn_gen + 1`); err != nil {
		t.Fatal(err)
	}
	if fp() == published {
		t.Fatal("conn_gen did not move the fingerprint")
	}
	if err := reg.DeleteHomeLink(); err != nil {
		t.Fatal(err)
	}
	if fp() != empty {
		t.Fatal("a registry with no link no longer digests as before")
	}
}

func TestHomeLinkRefusesReadableRegistry(t *testing.T) {
	reg := openTestRegistry(t)
	if err := os.Chmod(reg.path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := reg.PutHomeLink(testHomeLink()); !errors.Is(err, ErrCredentialFileReadable) {
		t.Fatalf("PutHomeLink into a 0644 registry = %v; want ErrCredentialFileReadable", err)
	}
	if l, _ := reg.HomeLink(); l != nil {
		t.Fatalf("the refused link was written: %+v", l)
	}
	link := filepath.Join(t.TempDir(), "registry.db")
	if err := os.Symlink(reg.path, link); err != nil {
		t.Fatal(err)
	}
	if err := CheckCredentialFile(link); !errors.Is(err, ErrCredentialFileReadable) {
		t.Fatalf("CheckCredentialFile(symlink) = %v", err)
	}
	chmodRegistry(t, reg.path, 0o640)
	if err := reg.PutHomeLink(testHomeLink()); err != nil {
		t.Fatalf("PutHomeLink into a 0640 registry = %v", err)
	}
}

// TestHomeLinkRefusesReadableJournal: the registry runs in WAL mode, so
// the token lands in registry.db-wal first. A 0640 database beside a
// nonempty 0644 WAL (a registry first opened 0644, then only the .db
// tightened) is refused, and so is a readable -shm or -journal.
func TestHomeLinkRefusesReadableJournal(t *testing.T) {
	for _, sfx := range []string{"-wal", "-shm", "-journal"} {
		t.Run(sfx, func(t *testing.T) {
			reg := openTestRegistry(t)
			chmodRegistry(t, reg.path, 0o644)
			if err := reg.Upsert(Route{Host: "shop.example.com", Kind: "instance", Status: "ready", App: "shop", Addr: "127.0.0.1:9"}); err != nil {
				t.Fatal(err)
			}
			if sfx == "-journal" {
				if err := os.WriteFile(reg.path+sfx, []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			fi, err := os.Stat(reg.path + sfx)
			if err != nil || fi.Size() == 0 {
				t.Fatalf("%s = %v, %v; want a nonempty file", sfx, fi, err)
			}
			chmodRegistry(t, reg.path, 0o640)
			if err := os.Chmod(reg.path+sfx, 0o644); err != nil {
				t.Fatal(err)
			}
			err = reg.PutHomeLink(testHomeLink())
			if !errors.Is(err, ErrCredentialFileReadable) || !strings.Contains(err.Error(), "registry.db"+sfx) {
				t.Fatalf("PutHomeLink beside a 0644 %s = %v; want ErrCredentialFileReadable naming it", sfx, err)
			}
			if sfx == "-journal" {
				// A stray rollback journal beside a WAL database is not one
				// SQLite wrote (a new connection would wait on it as hot):
				// gone before the database is read again, once its mode
				// has been checked below.
				if err := os.Chmod(reg.path+sfx, 0o640); err != nil {
					t.Fatal(err)
				}
				if err := CheckCredentialFile(reg.path); err != nil {
					t.Fatalf("CheckCredentialFile with every file 0640 = %v", err)
				}
				os.Remove(reg.path + sfx)
			}
			if l, _ := reg.HomeLink(); l != nil {
				t.Fatalf("the refused link was written: %+v", l)
			}
			if err := os.Chmod(reg.path+sfx, 0o640); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			if err := CheckCredentialFile(reg.path); err != nil {
				t.Fatalf("CheckCredentialFile with every file 0640 = %v", err)
			}
			if err := reg.PutHomeLink(testHomeLink()); err != nil {
				t.Fatalf("PutHomeLink with every file 0640 = %v", err)
			}
		})
	}
	// A journal that is a symbolic link is refused too.
	reg := openHomeRegistry(t)
	target := reg.path + ".elsewhere"
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, reg.path+"-journal"); err != nil {
		t.Fatal(err)
	}
	if err := CheckCredentialFile(reg.path); !errors.Is(err, ErrCredentialFileReadable) {
		t.Fatalf("CheckCredentialFile with a symlinked journal = %v", err)
	}
}

// TestHomeLinkUnlinkPending: the flag round-trips, survives a rotation,
// names its link, and does not move the fingerprint.
func TestHomeLinkUnlinkPending(t *testing.T) {
	reg := openHomeRegistry(t)
	mustPutHomeLink(t, reg, testHomeLink())
	before, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.SetHomeLinkUnlinkPending(testLinkB, true); err != nil {
		t.Fatal(err)
	}
	if l, _ := reg.HomeLink(); l.UnlinkPending {
		t.Fatal("another link's ID set the flag")
	}
	if err := reg.SetHomeLinkUnlinkPending(testLinkA, true); err != nil {
		t.Fatal(err)
	}
	if l, _ := reg.HomeLink(); !l.UnlinkPending {
		t.Fatal("the flag was not recorded")
	}
	if after, _ := reg.Fingerprint(); after != before {
		t.Fatal("the pending flag moved the fingerprint")
	}
	// Reopened, as a restarted console would.
	again, err := Open(reg.path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if l, _ := again.HomeLink(); l == nil || !l.UnlinkPending {
		t.Fatalf("after reopen HomeLink = %+v", l)
	}
	if err := reg.SetHomeLinkUnlinkPending(testLinkA, false); err != nil {
		t.Fatal(err)
	}
	if l, _ := reg.HomeLink(); l.UnlinkPending {
		t.Fatal("the flag was not cleared")
	}
	if err := reg.SetHomeLinkUnlinkPending("nope", true); err == nil {
		t.Fatal("a malformed ID was taken")
	}
}

// TestHomeLinkRotatePending: RotateHomeLinkKey saves the new key and its
// pending flag in one write, on its own link only, counting the rotation;
// ClearHomeLinkRotatePending clears only the rotation it names, so a later
// rotation's flag survives a clear for an earlier one (Astra final
// re-review, C). Neither moves the fingerprint beyond the token's own hash.
func TestHomeLinkRotatePending(t *testing.T) {
	reg := openHomeRegistry(t)
	mustPutHomeLink(t, reg, testHomeLink())
	if err := reg.RotateHomeLinkKey(testLinkB, "other-token", true); !errors.Is(err, ErrHomeNotLinked) {
		t.Fatalf("rotating another link's ID = %v; want ErrHomeNotLinked", err)
	}
	if l, _ := reg.HomeLink(); l.RotatePending || l.RotateGen != 0 || l.Token != "secret-token" {
		t.Fatalf("another link's ID wrote %+v", l)
	}
	for _, bad := range []struct{ id, token string }{{"nope", "t"}, {testLinkA, ""}} {
		if err := reg.RotateHomeLinkKey(bad.id, bad.token, true); err == nil {
			t.Fatalf("RotateHomeLinkKey(%q, %q) was taken", bad.id, bad.token)
		}
	}

	// Rotation 1, pending: the key and the flag together.
	if err := reg.RotateHomeLinkKey(testLinkA, "rotated-1", true); err != nil {
		t.Fatal(err)
	}
	one, _ := reg.HomeLink()
	if one == nil || one.Token != "rotated-1" || !one.RotatePending || one.RotateGen != 1 || one.UnlinkPending {
		t.Fatalf("after rotation 1 HomeLink = %+v; want the new key, pending, rotation 1", one)
	}
	before, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	// Rotation 2 lands before rotation 1's confirmation clears.
	if err := reg.RotateHomeLinkKey(testLinkA, "rotated-2", true); err != nil {
		t.Fatal(err)
	}
	if cleared, err := reg.ClearHomeLinkRotatePending(testLinkA, one.RotateGen); err != nil || cleared {
		t.Fatalf("clearing rotation 1 after rotation 2 = %v, %v; want nothing cleared", cleared, err)
	}
	two, _ := reg.HomeLink()
	if !two.RotatePending || two.RotateGen != 2 || two.Token != "rotated-2" {
		t.Fatalf("rotation 1's clear dropped rotation 2's flag: %+v", two)
	}
	if cleared, _ := reg.ClearHomeLinkRotatePending(testLinkB, two.RotateGen); cleared {
		t.Fatal("another link's ID cleared the flag")
	}
	mid, _ := reg.Fingerprint()
	if cleared, err := reg.ClearHomeLinkRotatePending(testLinkA, two.RotateGen); err != nil || !cleared {
		t.Fatalf("clearing rotation 2 = %v, %v", cleared, err)
	}
	if l, _ := reg.HomeLink(); l.RotatePending || l.RotateGen != 2 {
		t.Fatalf("after rotation 2's clear HomeLink = %+v", l)
	}
	if after, _ := reg.Fingerprint(); after != mid || mid == before {
		t.Fatalf("fingerprint: rotation 2 %v, the clear %v; want the key's hash to move it and the flag not", mid != before, after != mid)
	}
	// A rotation that is not pending clears any flag in the same write.
	if err := reg.RotateHomeLinkKey(testLinkA, "rotated-3", true); err != nil {
		t.Fatal(err)
	}
	if err := reg.RotateHomeLinkKey(testLinkA, "rotated-4", false); err != nil {
		t.Fatal(err)
	}
	if l, _ := reg.HomeLink(); l.RotatePending || l.RotateGen != 4 || l.Token != "rotated-4" {
		t.Fatalf("after a rotation that applied HomeLink = %+v", l)
	}
	// The link's own save (same ID) keeps the count and the flag.
	if err := reg.RotateHomeLinkKey(testLinkA, "rotated-5", true); err != nil {
		t.Fatal(err)
	}
	resaved := testHomeLink()
	resaved.Token = "rotated-5"
	mustPutHomeLink(t, reg, resaved)
	if l, _ := reg.HomeLink(); !l.RotatePending || l.RotateGen != 5 {
		t.Fatalf("after PutHomeLink of the same link HomeLink = %+v; want the flag and count kept", l)
	}
	if _, err := reg.ClearHomeLinkRotatePending("nope", 1); err == nil {
		t.Fatal("a malformed ID was taken")
	}
}

// TestHomeLinkRotateKeyRefusedWritesNothing: a refused RotateHomeLinkKey
// (the registry file readable by other users) saves neither the key nor the
// flag: there is no state with the new key and no pending warning.
func TestHomeLinkRotateKeyRefusedWritesNothing(t *testing.T) {
	reg := openHomeRegistry(t)
	mustPutHomeLink(t, reg, testHomeLink())
	chmodRegistry(t, reg.path, 0o644)
	if err := reg.RotateHomeLinkKey(testLinkA, "rotated-token", true); !errors.Is(err, ErrCredentialFileReadable) {
		t.Fatalf("RotateHomeLinkKey into a 0644 registry = %v; want ErrCredentialFileReadable", err)
	}
	chmodRegistry(t, reg.path, 0o640)
	if l, _ := reg.HomeLink(); l == nil || l.Token != "secret-token" || l.RotatePending || l.RotateGen != 0 {
		t.Fatalf("after the refused rotation HomeLink = %+v; want the old key, nothing pending", l)
	}
}

func TestHomeLinkCallsOverRemote(t *testing.T) {
	reg, path := remoteTestRegistry(t)
	chmodRegistry(t, path, 0o644)
	if err := reg.PutHomeLink(testHomeLink()); !errors.Is(err, ErrCredentialFileReadable) {
		t.Fatalf("remote PutHomeLink into a 0644 registry = %v; want ErrCredentialFileReadable", err)
	}
	chmodRegistry(t, path, 0o640)
	if err := reg.PutHomeLinkApp(HomeLinkApp{Name: "shop", HomeAccount: "acct1", HomeApp: "shop", HomeHost: "h"}); !errors.Is(err, ErrHomeNotLinked) {
		t.Fatalf("remote PutHomeLinkApp with no link = %v; want ErrHomeNotLinked", err)
	}
	mustPutHomeLink(t, reg, testHomeLink())
	if l, err := reg.HomeLink(); err != nil || l == nil || l.Token != "secret-token" {
		t.Fatalf("remote HomeLink = %+v, %v", l, err)
	}
	if won, err := reg.ClaimHomeLink("box-a"); err != nil || !won {
		t.Fatalf("remote ClaimHomeLink = %v, %v", won, err)
	}
	if err := reg.SetHomeLinkState(HomeLinkConnected); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetHomeLinkUnlinkPending(testLinkA, true); err != nil {
		t.Fatal(err)
	}
	if l, _ := reg.HomeLink(); !l.UnlinkPending {
		t.Fatal("remote SetHomeLinkUnlinkPending did not record the flag")
	}
	if err := reg.RotateHomeLinkKey(testLinkA, "rotated-token", true); err != nil {
		t.Fatal(err)
	}
	if l, _ := reg.HomeLink(); !l.RotatePending || l.RotateGen != 1 || l.Token != "rotated-token" {
		t.Fatalf("remote RotateHomeLinkKey wrote %+v", l)
	}
	if err := reg.RotateHomeLinkKey(testLinkB, "other-token", true); !errors.Is(err, ErrHomeNotLinked) {
		t.Fatalf("remote RotateHomeLinkKey of another link = %v; want ErrHomeNotLinked", err)
	}
	if cleared, err := reg.ClearHomeLinkRotatePending(testLinkA, 0); err != nil || cleared {
		t.Fatalf("remote clear of an earlier rotation = %v, %v", cleared, err)
	}
	if cleared, err := reg.ClearHomeLinkRotatePending(testLinkA, 1); err != nil || !cleared {
		t.Fatalf("remote clear of rotation 1 = %v, %v", cleared, err)
	}
	if l, _ := reg.HomeLink(); l.RotatePending {
		t.Fatal("remote ClearHomeLinkRotatePending did not clear the flag")
	}
	shop := HomeLinkApp{Name: "shop", HomeAccount: "acct1", HomeApp: "shop", HomeHost: "h"}
	if err := reg.PutHomeLinkApp(shop); err != nil {
		t.Fatal(err)
	}
	if apps, err := reg.HomeLinkApps(); err != nil || len(apps) != 1 || apps[0] != shop {
		t.Fatalf("remote HomeLinkApps = %v, %v", apps, err)
	}
	if a, err := reg.HomeLinkAppByName(testLinkA, "shop"); err != nil || a == nil || *a != shop {
		t.Fatalf("remote HomeLinkAppByName = %+v, %v", a, err)
	}
	if a, err := reg.HomeLinkAppByName(testLinkA, "blog"); err != nil || a != nil {
		t.Fatalf("remote HomeLinkAppByName(blog) = %+v, %v", a, err)
	}
	if deleted, err := reg.DeleteHomeLinkApp("shop"); err != nil || !deleted {
		t.Fatalf("remote DeleteHomeLinkApp = %v, %v", deleted, err)
	}
	if l, err := reg.HomeLink(); err != nil || l == nil || l.ConnGen != 1 {
		t.Fatalf("remote HomeLink after unpublish = %+v, %v; want conn_gen 1", l, err)
	}
	if l, _ := reg.HomeLink(); l.BoxLabel != "box-a" || l.State != HomeLinkConnected {
		t.Fatalf("remote HomeLink = %+v", l)
	}
	if err := reg.DeleteHomeLink(); err != nil {
		t.Fatal(err)
	}
	if l, err := reg.HomeLink(); err != nil || l != nil {
		t.Fatalf("remote HomeLink after delete = %+v, %v", l, err)
	}
}

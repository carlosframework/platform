package registry

import (
	"errors"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

const (
	testLinkA = "0123456789ab"
	testLinkB = "ba9876543210"
)

// testHash is a well-formed token hash: 64 lowercase hex characters.
func testHash(c byte) string { return strings.Repeat(string(c), 64) }

func activeLink(id, account string, gen uint64) LinkChannel {
	return LinkChannel{LinkID: id, Account: account, TokenHash: testHash('a'), Status: "active", Generation: gen}
}

func putLink(t *testing.T, reg *Registry, c LinkChannel) {
	t.Helper()
	applied, err := reg.PutLinkChannel(c)
	if err != nil || !applied {
		t.Fatalf("PutLinkChannel(%+v) = %v, %v; want applied", c, applied, err)
	}
}

func linkForward(host, account, linkID string) Route {
	return Route{Kind: KindForward, Host: host, App: "shop", Account: account, Region: LinkPlacementPrefix + linkID}
}

// randomTunnelName is a random string ValidTunnelName accepts.
func randomTunnelName(rng *rand.Rand) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789-"
	b := make([]byte, 1+rng.IntN(32))
	for i := range b {
		b[i] = alphabet[rng.IntN(len(alphabet))]
	}
	return string(b)
}

func TestLinkChannelNameNeverAFleet(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for range 2000 {
		f, l := randomTunnelName(rng), randomTunnelName(rng)
		if !ValidTunnelName(f) || !ValidTunnelName(l) {
			t.Fatalf("generator produced an invalid tunnel name %q / %q", f, l)
		}
		if id, ok := LinkOfChannel(f + "/" + l); ok {
			t.Fatalf("LinkOfChannel(%q) = %q, true; a fleet channel is never a link", f+"/"+l, id)
		}
	}
	for _, id := range []string{testLinkA, testLinkB, "000000000000", "ffffffffffff"} {
		if !ValidLinkID(id) {
			t.Fatalf("ValidLinkID(%q) = false", id)
		}
		name := LinkChannelName(id)
		if name != "link:"+id+"/home" {
			t.Fatalf("LinkChannelName(%q) = %q", id, name)
		}
		if got, ok := LinkOfChannel(name); !ok || got != id {
			t.Fatalf("LinkOfChannel(%q) = %q, %v; want %q, true", name, got, ok, id)
		}
		if got, ok := LinkPlacement(LinkPlacementPrefix + id); !ok || got != id {
			t.Fatalf("LinkPlacement(link/%s) = %q, %v", id, got, ok)
		}
	}
	for _, bad := range []string{"", "0123456789a", "0123456789abc", "0123456789AB", "0123456789ag", "NOTHEX"} {
		if ValidLinkID(bad) {
			t.Errorf("ValidLinkID(%q) = true", bad)
		}
		if _, ok := LinkOfChannel("link:" + bad + "/home"); ok {
			t.Errorf("LinkOfChannel(link:%s/home) = true", bad)
		}
	}
	for _, name := range []string{"link:" + testLinkA, "link:" + testLinkA + "/other", testLinkA + "/home", "link:" + testLinkA + "/home/x"} {
		if _, ok := LinkOfChannel(name); ok {
			t.Errorf("LinkOfChannel(%q) = true", name)
		}
	}
	for _, region := range []string{"fleet/x", "link/NOTHEX", "link/", "link/bad", "", "eu", "link/" + testLinkA + "/x"} {
		if _, ok := LinkPlacement(region); ok {
			t.Errorf("LinkPlacement(%q) = true", region)
		}
	}
	if _, ok := FleetPlacement(LinkPlacementPrefix + testLinkA); ok {
		t.Error("FleetPlacement accepts a link placement")
	}
}

func TestLinkChannelAuthOnlyActive(t *testing.T) {
	reg := openTestRegistry(t)
	a := activeLink(testLinkA, "acct1", 1)
	b := activeLink(testLinkB, "acct2", 1)
	b.TokenHash = testHash('b')
	putLink(t, reg, a)
	putLink(t, reg, b)
	if revoked, err := reg.RevokeLinkChannel(testLinkB); err != nil || !revoked {
		t.Fatalf("RevokeLinkChannel = %v, %v", revoked, err)
	}
	auth, err := reg.LinkChannelAuth()
	if err != nil {
		t.Fatal(err)
	}
	if len(auth) != 1 || auth["link:"+testLinkA+"/home"] != a.TokenHash {
		t.Fatalf("LinkChannelAuth = %v; want only link:%s/home", auth, testLinkA)
	}
	owners, err := reg.LinkOwners()
	if err != nil {
		t.Fatal(err)
	}
	if len(owners) != 1 || owners[testLinkA] != "acct1" {
		t.Fatalf("LinkOwners = %v; want only %s -> acct1", owners, testLinkA)
	}
}

func TestPutForwardAcceptsLinkPlacement(t *testing.T) {
	reg := openTestRegistry(t)
	putLink(t, reg, activeLink(testLinkA, "acct1", 1))
	rt := Route{Kind: KindForward, Host: "shop.acct1.apps.example.com", App: "shop", Account: "acct1", Region: "link/0123456789ab"}
	if err := reg.PutForward(rt); err != nil {
		t.Fatalf("PutForward(link row) = %v", err)
	}
	got, err := reg.Get(rt.Host)
	if err != nil || got == nil || !got.IsForward() || got.Region != rt.Region || got.Account != "acct1" || !got.InertForward() {
		t.Fatalf("stored row = %+v, %v", got, err)
	}
	bad := rt
	bad.Host = "blog.acct1.apps.example.com"
	bad.Region = "link/bad"
	if err := reg.PutForward(bad); !errors.Is(err, ErrNotForward) {
		t.Fatalf("PutForward(link/bad) = %v; want ErrNotForward", err)
	}
	labelled := rt
	labelled.Host = "blog.acct1.apps.example.com"
	labelled.FleetLabel = "box-1"
	if err := reg.PutForward(labelled); !errors.Is(err, ErrNotForward) {
		t.Fatalf("PutForward(link row with a fleet label) = %v; want ErrNotForward", err)
	}
	if got, err := reg.Get("blog.acct1.apps.example.com"); err != nil || got != nil {
		t.Fatalf("a refused put wrote %+v, %v", got, err)
	}
}

func TestLinkSeenDoesNotMoveFingerprint(t *testing.T) {
	reg := openTestRegistry(t)
	empty, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	putLink(t, reg, activeLink(testLinkA, "acct1", 1))
	before, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if before == empty {
		t.Fatal("PutLinkChannel did not move the fingerprint")
	}
	if err := reg.SetLinkSeen(testLinkA, 1, true, time.Unix(1000, 0)); err != nil {
		t.Fatal(err)
	}
	after, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatal("SetLinkSeen moved the fingerprint")
	}
	if err := reg.ResetLinkSeen(); err != nil {
		t.Fatal(err)
	}
	if again, err := reg.Fingerprint(); err != nil || again != before {
		t.Fatalf("ResetLinkSeen moved the fingerprint (%v)", err)
	}
	rotated := activeLink(testLinkA, "acct1", 2)
	rotated.TokenHash = testHash('c')
	putLink(t, reg, rotated)
	if rot, err := reg.Fingerprint(); err != nil || rot == before {
		t.Fatalf("a rotated token hash did not move the fingerprint (%v)", err)
	}
	mid, _ := reg.Fingerprint()
	if _, err := reg.RevokeLinkChannel(testLinkA); err != nil {
		t.Fatal(err)
	}
	if rev, err := reg.Fingerprint(); err != nil || rev == mid {
		t.Fatalf("a revocation did not move the fingerprint (%v)", err)
	}
}

func TestForwardClassesDisjoint(t *testing.T) {
	reg := openTestRegistry(t)
	putLink(t, reg, activeLink(testLinkA, "acct1", 1))
	putLink(t, reg, activeLink(testLinkB, "acct1", 1))
	const h = "shop.acct1.apps.example.com"

	// A link row on H: a fleet row cannot take it, nor another link's row.
	link := linkForward(h, "acct1", testLinkA)
	if err := reg.PutForward(link); err != nil {
		t.Fatal(err)
	}
	fleet := validForward(h, "home")
	fleet.Account = "acct1"
	if err := reg.PutForward(fleet); !errors.Is(err, ErrHostHeld) {
		t.Fatalf("fleet row over a link row = %v; want ErrHostHeld", err)
	}
	if err := reg.PutForward(linkForward(h, "acct1", testLinkB)); !errors.Is(err, ErrHostHeld) {
		t.Fatalf("link B's row over link A's = %v; want ErrHostHeld", err)
	}
	if got, err := reg.Get(h); err != nil || got == nil || got.Region != link.Region {
		t.Fatalf("H changed: %+v, %v", got, err)
	}
	if deleted, err := reg.DeleteForward(h); err != nil || deleted {
		t.Fatalf("DeleteForward(link row) = %v, %v; want false", deleted, err)
	}
	if deleted, err := reg.DeleteLinkForward(h, testLinkB); err != nil || deleted {
		t.Fatalf("DeleteLinkForward(H, other link) = %v, %v; want false", deleted, err)
	}
	if got, err := reg.Get(h); err != nil || got == nil || got.Region != link.Region {
		t.Fatalf("H changed: %+v, %v", got, err)
	}
	// The same link may rewrite its own row.
	if err := reg.PutForward(link); err != nil {
		t.Fatalf("link A rewriting its own row = %v", err)
	}
	if deleted, err := reg.DeleteLinkForward(h, testLinkA); err != nil || !deleted {
		t.Fatalf("DeleteLinkForward(H, own link) = %v, %v; want true", deleted, err)
	}

	// The reverse: a fleet row on H cannot be taken by a link row.
	if err := reg.PutForward(fleet); err != nil {
		t.Fatal(err)
	}
	if err := reg.PutForward(link); !errors.Is(err, ErrHostHeld) {
		t.Fatalf("link row over a fleet row = %v; want ErrHostHeld", err)
	}
	if got, err := reg.Get(h); err != nil || got == nil || got.Region != fleet.Region {
		t.Fatalf("H changed: %+v, %v", got, err)
	}
	if deleted, err := reg.DeleteLinkForward(h, testLinkA); err != nil || deleted {
		t.Fatalf("DeleteLinkForward(fleet row) = %v, %v; want false", deleted, err)
	}
	if deleted, err := reg.DeleteForward(h); err != nil || !deleted {
		t.Fatalf("DeleteForward(fleet row) = %v, %v; want true", deleted, err)
	}
}

func TestLinkSeenOrdering(t *testing.T) {
	reg := openTestRegistry(t)
	putLink(t, reg, activeLink(testLinkA, "acct1", 1))
	b := activeLink(testLinkB, "acct1", 1)
	putLink(t, reg, b)
	at := func(s int64) time.Time { return time.Unix(s, 0) }
	seen := func(id string) LinkSeen {
		t.Helper()
		all, err := reg.LinkSeen()
		if err != nil {
			t.Fatal(err)
		}
		return all[id]
	}

	for _, step := range []struct {
		seq       uint64
		connected bool
		at        int64
		want      bool
	}{
		{1, true, 10, true},
		{2, true, 20, true},
		{1, false, 30, true}, // the older connection's close
		{2, false, 40, false},
	} {
		if err := reg.SetLinkSeen(testLinkA, step.seq, step.connected, at(step.at)); err != nil {
			t.Fatal(err)
		}
		if got := seen(testLinkA); got.Connected != step.want {
			t.Fatalf("after seq %d connected=%v: %+v; want connected %v", step.seq, step.connected, got, step.want)
		}
	}
	if got := seen(testLinkA); !got.At.Equal(at(40)) {
		t.Fatalf("At = %v; want %v", got.At, at(40))
	}

	if err := reg.SetLinkSeen(testLinkA, 3, true, at(50)); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetLinkSeen(testLinkB, 1, true, at(50)); err != nil {
		t.Fatal(err)
	}
	if err := reg.ResetLinkSeen(); err != nil {
		t.Fatal(err)
	}
	all, err := reg.LinkSeen()
	if err != nil {
		t.Fatal(err)
	}
	for id, s := range all {
		if s.Connected {
			t.Fatalf("after ResetLinkSeen %s is still connected", id)
		}
	}
	if len(all) != 2 {
		t.Fatalf("LinkSeen = %v; want both links", all)
	}
}

func TestPutLinkChannelOneWriter(t *testing.T) {
	reg := openTestRegistry(t)
	stored := func() LinkChannel {
		t.Helper()
		var c LinkChannel
		if err := reg.sql.QueryRow(`SELECT link_id, account, token_hash, status, generation FROM link_channels WHERE link_id = ?`, testLinkA).
			Scan(&c.LinkID, &c.Account, &c.TokenHash, &c.Status, &c.Generation); err != nil {
			t.Fatal(err)
		}
		return c
	}

	putLink(t, reg, activeLink(testLinkA, "acct1", 2))
	stale := activeLink(testLinkA, "acct1", 1)
	stale.TokenHash = testHash('d')
	if applied, err := reg.PutLinkChannel(stale); err != nil || applied {
		t.Fatalf("generation 1 after 2 = %v, %v; want not applied", applied, err)
	}
	replay := activeLink(testLinkA, "acct1", 2)
	replay.TokenHash = testHash('d')
	if applied, err := reg.PutLinkChannel(replay); err != nil || applied {
		t.Fatalf("generation 2 replayed = %v, %v; want not applied", applied, err)
	}
	if got := stored(); got.TokenHash != testHash('a') || got.Generation != 2 {
		t.Fatalf("stored = %+v; want the generation-2 hash", got)
	}

	if revoked, err := reg.RevokeLinkChannel(testLinkA); err != nil || !revoked {
		t.Fatalf("RevokeLinkChannel = %v, %v", revoked, err)
	}
	later := activeLink(testLinkA, "acct1", 3)
	if applied, err := reg.PutLinkChannel(later); err != nil || applied {
		t.Fatalf("generation 3 after revoke = %v, %v; want not applied", applied, err)
	}
	if got := stored(); got.Status != "revoked" {
		t.Fatalf("stored = %+v; want revoked", got)
	}
	if revoked, err := reg.RevokeLinkChannel(testLinkA); err != nil || revoked {
		t.Fatalf("second RevokeLinkChannel = %v, %v; want false", revoked, err)
	}

	// A revocation that arrives before the channel was ever written still
	// reserves the ID: the late put is refused.
	if _, err := reg.RevokeLinkChannel(testLinkB); err != nil {
		t.Fatal(err)
	}
	if applied, err := reg.PutLinkChannel(activeLink(testLinkB, "acct1", 1)); err != nil || applied {
		t.Fatalf("put after an early revoke = %v, %v; want not applied", applied, err)
	}

	for _, bad := range []LinkChannel{
		{LinkID: "NOTHEX", Account: "acct1", TokenHash: testHash('a'), Status: "active", Generation: 9},
		{LinkID: "aaaaaaaaaaaa", Account: "", TokenHash: testHash('a'), Status: "active", Generation: 9},
		{LinkID: "aaaaaaaaaaaa", Account: "acct1", TokenHash: "plaintext-token", Status: "active", Generation: 9},
		{LinkID: "aaaaaaaaaaaa", Account: "acct1", TokenHash: testHash('a'), Status: "paused", Generation: 9},
	} {
		if applied, err := reg.PutLinkChannel(bad); err == nil || applied {
			t.Errorf("PutLinkChannel(%+v) = %v, %v; want an error", bad, applied, err)
		}
	}
}

func TestLinkForwardNeedsActiveChannel(t *testing.T) {
	reg := openTestRegistry(t)
	const h = "shop.acct1.apps.example.com"

	if err := reg.PutForward(linkForward(h, "acct1", testLinkA)); !errors.Is(err, ErrLinkInactive) {
		t.Fatalf("link row with no channel = %v; want ErrLinkInactive", err)
	}
	putLink(t, reg, activeLink(testLinkA, "acct1", 1))
	if err := reg.PutForward(linkForward(h, "acct2", testLinkA)); !errors.Is(err, ErrLinkInactive) {
		t.Fatalf("link row of another account = %v; want ErrLinkInactive", err)
	}
	if err := reg.PutForward(linkForward(h, "acct1", testLinkA)); err != nil {
		t.Fatal(err)
	}
	if err := reg.PutForward(linkForward("blog.acct1.apps.example.com", "acct1", testLinkA)); err != nil {
		t.Fatal(err)
	}
	fwds, err := reg.LinkForwards(testLinkA)
	if err != nil || len(fwds) != 2 {
		t.Fatalf("LinkForwards = %+v, %v; want two rows", fwds, err)
	}

	// Revocation removes the link's rows in the same transaction, and a
	// fleet row elsewhere is untouched.
	if err := reg.PutForward(validForward("other.example.com", "home")); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.RevokeLinkChannel(testLinkA); err != nil {
		t.Fatal(err)
	}
	if fwds, err := reg.LinkForwards(testLinkA); err != nil || len(fwds) != 0 {
		t.Fatalf("LinkForwards after revoke = %+v, %v; want none", fwds, err)
	}
	if got, err := reg.Get("other.example.com"); err != nil || got == nil {
		t.Fatalf("revocation touched a fleet row: %+v, %v", got, err)
	}
	if err := reg.PutForward(linkForward(h, "acct1", testLinkA)); !errors.Is(err, ErrLinkInactive) {
		t.Fatalf("link row on a revoked channel = %v; want ErrLinkInactive", err)
	}
	if got, err := reg.Get(h); err != nil || got != nil {
		t.Fatalf("a refused put wrote %+v, %v", got, err)
	}

	// A channel write that revokes prunes the link's rows the same way.
	putLink(t, reg, activeLink(testLinkB, "acct1", 1))
	if err := reg.PutForward(linkForward(h, "acct1", testLinkB)); err != nil {
		t.Fatal(err)
	}
	revoked := activeLink(testLinkB, "acct1", 2)
	revoked.Status = "revoked"
	putLink(t, reg, revoked)
	if fwds, err := reg.LinkForwards(testLinkB); err != nil || len(fwds) != 0 {
		t.Fatalf("LinkForwards after a revoking write = %+v, %v; want none", fwds, err)
	}
}

// TestLinkCallsOverRemote: every link door crosses the remote transport,
// and ErrLinkInactive survives it.
func TestLinkCallsOverRemote(t *testing.T) {
	reg, _ := remoteTestRegistry(t)
	const h = "shop.acct1.apps.example.com"
	if err := reg.PutForward(linkForward(h, "acct1", testLinkA)); !errors.Is(err, ErrLinkInactive) {
		t.Fatalf("remote PutForward with no channel = %v; want ErrLinkInactive", err)
	}
	putLink(t, reg, activeLink(testLinkA, "acct1", 1))
	if applied, err := reg.PutLinkChannel(activeLink(testLinkA, "acct1", 1)); err != nil || applied {
		t.Fatalf("remote replay = %v, %v", applied, err)
	}
	if err := reg.PutForward(linkForward(h, "acct1", testLinkA)); err != nil {
		t.Fatal(err)
	}
	if auth, err := reg.LinkChannelAuth(); err != nil || auth[LinkChannelName(testLinkA)] != testHash('a') {
		t.Fatalf("remote LinkChannelAuth = %v, %v", auth, err)
	}
	if owners, err := reg.LinkOwners(); err != nil || owners[testLinkA] != "acct1" {
		t.Fatalf("remote LinkOwners = %v, %v", owners, err)
	}
	if err := reg.SetLinkSeen(testLinkA, 1, true, time.Unix(77, 0)); err != nil {
		t.Fatal(err)
	}
	if seen, err := reg.LinkSeen(); err != nil || !seen[testLinkA].Connected || !seen[testLinkA].At.Equal(time.Unix(77, 0)) {
		t.Fatalf("remote LinkSeen = %v, %v", seen, err)
	}
	if err := reg.ResetLinkSeen(); err != nil {
		t.Fatal(err)
	}
	if seen, err := reg.LinkSeen(); err != nil || seen[testLinkA].Connected {
		t.Fatalf("remote LinkSeen after reset = %v, %v", seen, err)
	}
	if fwds, err := reg.LinkForwards(testLinkA); err != nil || len(fwds) != 1 || fwds[0].Host != h {
		t.Fatalf("remote LinkForwards = %+v, %v", fwds, err)
	}
	if deleted, err := reg.DeleteLinkForward(h, testLinkA); err != nil || !deleted {
		t.Fatalf("remote DeleteLinkForward = %v, %v", deleted, err)
	}
	if revoked, err := reg.RevokeLinkChannel(testLinkA); err != nil || !revoked {
		t.Fatalf("remote RevokeLinkChannel = %v, %v", revoked, err)
	}
}

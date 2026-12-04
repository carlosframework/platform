package release

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// A scoped key signs for the one account its grant names (hunt H3-M2). These
// tests put on the bucket what a key HOLDER can sign, not what signPointer
// would write, so they witness the box's refusal rather than the signer's
// politeness.

// accountlessGrant is a genuine root-signed grant from before grants named
// an account, valid now: the shape every scoped key minted before the
// binding carries.
func accountlessGrant(t *testing.T, root ed25519.PrivateKey) (ed25519.PrivateKey, *signedGrant) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	return priv, forgeGrantSub(t, root, Grant{Schema: 1, Pub: base64.StdEncoding.EncodeToString(pub),
		Rungs: []string{RungCanary, RungEdge}, Name: "old-ci", MintedAt: now.Add(-time.Hour), ExpiresAt: now.Add(24 * time.Hour)})
}

// boundGrant is a grant minted today for acct.
func boundGrant(t *testing.T, root ed25519.PrivateKey, acct string) (ed25519.PrivateKey, *signedGrant) {
	t.Helper()
	key, blob := mintGrantFor(t, root, acct, "ci-for-"+acct, []string{RungCanary, RungEdge}, 30*24*time.Hour)
	sub, err := parseGrantBlob(blob, "test")
	if err != nil {
		t.Fatal(err)
	}
	return key, sub
}

// holderSigned wraps v as the key's holder can: any payload, signed by the
// scoped key, with its grant attached.
func holderSigned(t *testing.T, key ed25519.PrivateKey, sub *signedGrant, v any) []byte {
	t.Helper()
	payload, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.StdEncoding.EncodeToString(payload)
	return mustJSON(t, signedWrapper{Payload: b64, Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(b64))), Grant: sub})
}

// plantEdgeHead ships bab/web v1 and puts an edge pointer to it signed by
// key under sub. The pointer carries v1's digest, so the only thing a box
// can refuse it for is who signed it.
func plantEdgeHead(t *testing.T, s Store, key ed25519.PrivateKey, sub *signedGrant) {
	t.Helper()
	ctx := context.Background()
	shipRelease(t, s, "bab", "web", "v1", adoptPlatform, []byte("bab's build"))
	raw, _, err := s.Get(ctx, ManifestKey("bab", "web", "v1"))
	if err != nil {
		t.Fatal(err)
	}
	p := ChannelPointer{Schema: 1, Account: "bab", App: "web", Channel: "edge", Version: "v1",
		PromotedAt: time.Now().UTC().Truncate(pointerStampGrain), Digest: ManifestDigest(raw)}
	if _, err := s.Put(ctx, ChannelKey("bab", "web", "edge"), holderSigned(t, key, sub, p), ""); err != nil {
		t.Fatal(err)
	}
}

// boxAdopts runs a production adoption pass over a box routing bab/web edge
// and reports the version it went live on ("" for none) and the pass log.
func boxAdopts(t *testing.T, s Store, rootPub ed25519.PublicKey) (string, string) {
	t.Helper()
	opt := t.TempDir()
	reg := testRegistry(t)
	if err := reg.Upsert(registry.Route{Host: "web.example.com", Kind: "instance", App: "web", Channel: "edge", Account: "bab"}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	withCapturedStdout(t, &out, func() {
		if err := Pass(context.Background(), reg, s, rootPub, opt, func(string) error { return nil },
			BakeDir(t.TempDir()), WithDigestRatchet(NewDigestRatchet(t.TempDir(), nil, false))); err != nil {
			t.Fatalf("Pass: %v", err)
		}
	})
	live, _ := LiveVersion(opt, "web.example.com")
	return live, out.String()
}

// The box half: a pointer for bab signed under a grant for bab is adopted;
// the same pointer signed under a grant for another account, or under a
// grant that names none, is refused by Channel and never goes live.
//
// Mutation-mindedness: drop the allowsAccount call from verifyPointerBinding
// and both refusals go live as v1.
func TestBoxesRefuseAScopedPointerOutsideItsGrantsAccount(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		grant   func(t *testing.T, root ed25519.PrivateKey) (ed25519.PrivateKey, *signedGrant)
		refusal string // "" adopts
		unbound bool
	}{
		{"the grant's own account", func(t *testing.T, root ed25519.PrivateKey) (ed25519.PrivateKey, *signedGrant) {
			return boundGrant(t, root, "bab")
		}, "", false},
		{"another account's grant", func(t *testing.T, root ed25519.PrivateKey) (ed25519.PrivateKey, *signedGrant) {
			return boundGrant(t, root, "cdf")
		}, "is for account cdf and cannot sign for account bab", false},
		{"a grant that names no account", accountlessGrant, "minted before grants named an account", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, rootPub := testKeys(t)
			s := NewDirStore(t.TempDir())
			key, sub := tc.grant(t, root)
			plantEdgeHead(t, s, key, sub)

			_, cerr := Channel(ctx, s, rootPub, "bab", "web", "edge")
			live, log := boxAdopts(t, s, rootPub)
			if tc.refusal == "" {
				if cerr != nil || live != "v1" {
					t.Fatalf("in-account scoped pointer: Channel err = %v, live = %q; pass log:\n%s", cerr, live, log)
				}
				return
			}
			if cerr == nil || !strings.Contains(cerr.Error(), tc.refusal) {
				t.Fatalf("Channel err = %v, want it to say %q", cerr, tc.refusal)
			}
			if errors.Is(cerr, ErrGrantUnbound) != tc.unbound {
				t.Fatalf("Channel err = %v; errors.Is(ErrGrantUnbound) = %v, want %v", cerr, !tc.unbound, tc.unbound)
			}
			if live != "" {
				t.Fatalf("box went live on %q; pass log:\n%s", live, log)
			}
		})
	}
}

// A head under a grant that names no account is a repair, not a mystery:
// the listing names it, and promoting the same version again with the root
// key re-signs it (the write verbs read the head they replace with
// verifyPredecessor, which accepts it), after which boxes adopt it.
func TestAccountlessGrantHeadIsListedAndRepaired(t *testing.T) {
	ctx := context.Background()
	root, rootPub := testKeys(t)
	s := NewDirStore(t.TempDir())
	key, sub := accountlessGrant(t, root)
	plantEdgeHead(t, s, key, sub)

	report, _, err := DigestReport(ctx, s, rootPub, "bab", "web")
	if err != nil {
		t.Fatal(err)
	}
	if len(report) != 1 || report[0].Err != "" || !report[0].Unbound || !report[0].NeedsRepair() {
		t.Fatalf("report = %+v, want edge listed as an unbound head to repair", report)
	}
	// The grant is named with its mint date (fix round 2, Fable P2-a), so
	// the operator can tell the account's own builder from a planted head
	// before re-signing it.
	g, err := verifyGrant(rootPub, sub)
	if err != nil {
		t.Fatal(err)
	}
	if report[0].Grant != "old-ci" || !report[0].GrantMintedAt.Equal(g.MintedAt) {
		t.Fatalf("report names grant %q minted %s, want %q minted %s", report[0].Grant, report[0].GrantMintedAt, "old-ci", g.MintedAt)
	}

	// The account signs digests, as every deployment's does since #253, so
	// the re-signed head keeps the digest that binds its bytes.
	if err := WriteDigestMarker(ctx, s, RootSigner(root), "bab", "op"); err != nil {
		t.Fatal(err)
	}
	plan, err := RootSigner(root).PlanResign(ctx, s, "bab", "web", "edge")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Grant != "old-ci" || !plan.GrantMintedAt.Equal(g.MintedAt) {
		t.Fatalf("resign plan names grant %q minted %s, want %q minted %s", plan.Grant, plan.GrantMintedAt, "old-ci", g.MintedAt)
	}
	res, err := RootSigner(root).PromoteOnLadder(ctx, s, "bab", "web", "edge", "v1", PromoteOptions{Hotfix: true, Actor: "op"})
	if err != nil || res.NoOp {
		t.Fatalf("repeat root promote = %+v, %v; want a re-sign", res, err)
	}
	if p, err := Channel(ctx, s, rootPub, "bab", "web", "edge"); err != nil || p.Version != "v1" {
		t.Fatalf("after the repair Channel = %+v, %v", p, err)
	}
	if live, log := boxAdopts(t, s, rootPub); live != "v1" {
		t.Fatalf("after the repair the box is on %q; pass log:\n%s", live, log)
	}
}

// The signer half: a bound key refuses another account before writing, and
// a key whose grant names no account cannot be loaded at all.
func TestScopedSignerKeepsToItsAccount(t *testing.T) {
	ctx := context.Background()
	root, rootPub := testKeys(t)
	key, blob := mintGrantFor(t, root, "cdf", "ci-for-cdf", []string{RungEdge}, time.Hour)
	sg, err := ScopedSigner(key, blob, rootPub)
	if err != nil {
		t.Fatal(err)
	}
	s := NewDirStore(t.TempDir())
	shipRelease(t, s, "bab", "web", "v1", adoptPlatform, []byte("bab's build"))
	if _, err := sg.PromoteOnLadder(ctx, s, "bab", "web", "edge", "v1", PromoteOptions{Hotfix: true}); err == nil {
		t.Fatal("a key for cdf promoted bab's edge")
	}
	if _, _, err := s.Get(ctx, ChannelKey("bab", "web", "edge")); err == nil {
		t.Fatal("a refused cross-account promote wrote a pointer")
	}
	if _, err := signPointer(sg, &ChannelPointer{Account: "bab", App: "web", Channel: "edge", Version: "v1"}); err == nil {
		t.Fatal("signPointer signed for another account")
	}

	oldKey, oldSub := accountlessGrant(t, root)
	oldBlob := base64.StdEncoding.EncodeToString(mustJSON(t, oldSub))
	if _, err := ScopedSigner(oldKey, oldBlob, rootPub); !errors.Is(err, ErrGrantUnbound) {
		t.Fatalf("ScopedSigner over a grant naming no account = %v, want ErrGrantUnbound", err)
	}

	if _, _, err := MintKeyGrant(root, "", "ci", []string{RungEdge}, time.Hour); err == nil {
		t.Fatal("MintKeyGrant minted a grant for no account")
	}
	if _, _, err := MintKeyGrant(root, "../x", "ci", []string{RungEdge}, time.Hour); err == nil {
		t.Fatal("MintKeyGrant minted a grant for an invalid account")
	}
	pub, _, _ := ed25519.GenerateKey(nil)
	bad := Grant{Schema: 1, Pub: base64.StdEncoding.EncodeToString(pub), Account: "../x", Rungs: []string{RungEdge}, Name: "ci",
		MintedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(time.Hour)}
	if err := validateGrant(&bad); err == nil {
		t.Fatal("validateGrant accepted an invalid account")
	}
}

// The second kind a scoped key signs, the promotion record, follows the
// same rule on every reader: a record for bab under a grant for cdf, or
// under one that names none, does not verify, and neither reads as absent.
// A record binds a digestless head's bytes (hunt H3-M1), so a foreign one
// would choose what a box stages.
func TestPromotionRecordsKeepToTheGrantsAccount(t *testing.T) {
	ctx := context.Background()
	root, rootPub := testKeys(t)
	s := NewDirStore(t.TempDir())
	shipRelease(t, s, "bab", "web", "v1", adoptPlatform, []byte("bab's build"))
	raw, _, _ := s.Get(ctx, ManifestKey("bab", "web", "v1"))
	rec := PromotionRecord{Schema: 1, Account: "bab", App: "web", Version: "v1", ManifestDigest: ManifestDigest(raw),
		Channel: "edge", At: time.Now().UTC().Truncate(time.Second)}

	own, ownSub := boundGrant(t, root, "bab")
	foreign, foreignSub := boundGrant(t, root, "cdf")
	old, oldSub := accountlessGrant(t, root)
	for _, tc := range []struct {
		name    string
		key     ed25519.PrivateKey
		sub     *signedGrant
		ok      bool
		unbound bool
	}{
		{"own account", own, ownSub, true, false},
		{"another account's grant", foreign, foreignSub, false, false},
		{"a grant that names no account", old, oldSub, false, true},
	} {
		_, etag, _ := s.Get(ctx, PromotionRecordKey("bab", "web", "v1"))
		if _, err := s.Put(ctx, PromotionRecordKey("bab", "web", "v1"), holderSigned(t, tc.key, tc.sub, rec), etag); err != nil {
			t.Fatal(err)
		}
		_, err := ReadPromotionRecord(ctx, s, rootPub, "bab", "web", "v1")
		switch {
		case tc.ok && err != nil:
			t.Errorf("%s: %v", tc.name, err)
		case !tc.ok && (err == nil || errors.Is(err, ErrNoPromotionRecord)):
			t.Errorf("%s: record read = %v, want a refusal that is not 'absent'", tc.name, err)
		case !tc.ok && errors.Is(err, ErrGrantUnbound) != tc.unbound:
			t.Errorf("%s: %v; errors.Is(ErrGrantUnbound) want %v", tc.name, err, tc.unbound)
		}
	}

	key, blob := mintGrantFor(t, root, "cdf", "ci-for-cdf", []string{RungEdge}, time.Hour)
	sg, err := ScopedSigner(key, blob, rootPub)
	if err != nil {
		t.Fatal(err)
	}
	if err := sg.WritePromotionRecord(ctx, s, PromotionRecord{Account: "bab", App: "web", Version: "v1", ManifestDigest: rec.ManifestDigest, Channel: "edge"}); err == nil {
		t.Fatal("a key for cdf wrote a record for bab")
	}
}

// plantRecord puts a promotion record for bab/web version, naming the edge
// channel, signed by key under sub as its holder can sign one.
func plantRecord(t *testing.T, s Store, key ed25519.PrivateKey, sub *signedGrant, version string) {
	t.Helper()
	ctx := context.Background()
	raw, _, err := s.Get(ctx, ManifestKey("bab", "web", version))
	if err != nil {
		t.Fatal(err)
	}
	rec := PromotionRecord{Schema: 1, Account: "bab", App: "web", Version: version, ManifestDigest: ManifestDigest(raw),
		Channel: "edge", At: time.Now().UTC().Truncate(time.Second)}
	_, etag, _ := s.Get(ctx, PromotionRecordKey("bab", "web", version))
	if _, err := s.Put(ctx, PromotionRecordKey("bab", "web", version), holderSigned(t, key, sub, rec), etag); err != nil {
		t.Fatal(err)
	}
}

// Every promotion record a box refuses is listed, whatever the channel
// heads say (fix round 2; Astra P1, Fable P2-c and P2-d): a record behind a
// head that carries its digest, a record of a version no channel names, and
// a record that cannot be read at all. Promoting the head's version again
// re-signs the head but writes no record (a record is written only for a
// new head), so the record stays listed, and the version stays refused by
// AuthorizedManifest, until `carlos releases authorize` replaces it.
//
// Mutation-mindedness: inventory records only through the channel heads,
// as round 1 did, and v0 and v1 drop out of the first listing; take v1's
// line away once its head is bound, and the regression check fails.
func TestRecordReportListsEveryRecordABoxRefuses(t *testing.T) {
	ctx := context.Background()
	root, rootPub := testKeys(t)
	s := NewDirStore(t.TempDir())
	key, sub := accountlessGrant(t, root)
	g, err := verifyGrant(rootPub, sub)
	if err != nil {
		t.Fatal(err)
	}
	plantEdgeHead(t, s, key, sub) // ships v1; edge heads it with its digest
	for _, v := range []string{"v0", "v2", "v3"} {
		shipRelease(t, s, "bab", "web", v, adoptPlatform, []byte("bab's build "+v))
	}
	plantRecord(t, s, key, sub, "v1") // behind the head
	plantRecord(t, s, key, sub, "v0") // no channel names v0
	if _, err := s.Put(ctx, PromotionRecordKey("bab", "web", "v2"), []byte("junk"), ""); err != nil {
		t.Fatal(err)
	}
	own, ownSub := boundGrant(t, root, "bab")
	plantRecord(t, s, own, ownSub, "v3") // the account's own bound key: fine

	listed := func() map[string]RecordState {
		t.Helper()
		recs, err := RecordReport(ctx, s, rootPub, "bab", "web")
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]RecordState{}
		for _, r := range recs {
			out[r.Version] = r
		}
		return out
	}
	got := listed()
	if len(got) != 3 {
		t.Fatalf("records listed = %+v, want v0, v1 and v2", got)
	}
	for _, v := range []string{"v0", "v1"} {
		r := got[v]
		if r.Err != "" || r.Grant != "old-ci" || !r.GrantMintedAt.Equal(g.MintedAt) {
			t.Fatalf("%s listed as %+v, want grant old-ci minted %s and no error", v, r, g.MintedAt)
		}
	}
	if got["v2"].Err == "" || got["v2"].Grant != "" {
		t.Fatalf("the unreadable record is listed as %+v, want its read error", got["v2"])
	}

	// Repair the head as its line says: promote the same version again.
	if err := WriteDigestMarker(ctx, s, RootSigner(root), "bab", "op"); err != nil {
		t.Fatal(err)
	}
	if _, err := RootSigner(root).PromoteOnLadder(ctx, s, "bab", "web", "edge", "v1", PromoteOptions{Hotfix: true, Actor: "op"}); err != nil {
		t.Fatal(err)
	}
	report, _, err := DigestReport(ctx, s, rootPub, "bab", "web")
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range report {
		if st.NeedsRepair() || st.Err != "" || st.RecordErr != "" {
			t.Fatalf("after the head's repair it still reads %+v", st)
		}
	}
	// The regression: the head is bound, the record behind it is not.
	if r, ok := listed()["v1"]; !ok || r.Grant != "old-ci" {
		t.Fatalf("v1's record left the listing when its head was repaired: %+v", listed())
	}
	if _, err := AuthorizedManifest(ctx, s, rootPub, "bab", "web", "v1"); !errors.Is(err, ErrGrantUnbound) {
		t.Fatalf("control: v1's record still unbound, AuthorizedManifest = %v", err)
	}

	for _, v := range []string{"v0", "v1", "v2"} {
		plan, err := PlanAuthorize(ctx, s, "bab", "web", v)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := RootSigner(root).Authorize(ctx, s, plan, "op"); err != nil {
			t.Fatalf("authorize %s: %v", v, err)
		}
	}
	if got := listed(); len(got) != 0 {
		t.Fatalf("after authorizing every listed version: %+v", got)
	}
	if _, err := AuthorizedManifest(ctx, s, rootPub, "bab", "web", "v1"); err != nil {
		t.Fatalf("after authorize, v1: %v", err)
	}
}

// recordGetFails is a store whose Get of one key fails as a bucket outage
// would: the object exists, but this read of it did not happen.
type recordGetFails struct {
	Store
	key string
}

func (s recordGetFails) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key {
		return nil, "", errors.New("503 slow down")
	}
	return s.Store.Get(ctx, key)
}

// RecordReport tells the three kinds of failing record apart (fix round 2
// follow-up; Fable P2-c, Astra P2-3), since each has a different remedy:
// a record that was read and refused (here, signed under another account's
// grant, and junk) is replaced by `carlos releases authorize`; a record a
// store error kept from being read is unknown and needs the report run
// again; and a refused record whose build is gone (NoBuild) cannot be
// authorized at all, so it says so rather than offer a command that fails.
func TestRecordReportSplitsRefusedFromUnreadAndBuildless(t *testing.T) {
	ctx := context.Background()
	root, rootPub := testKeys(t)
	dir := NewDirStore(t.TempDir())
	for _, v := range []string{"v1", "v2", "v3", "v4"} {
		shipRelease(t, dir, "bab", "web", v, adoptPlatform, []byte("bab's build "+v))
	}
	foreign, foreignSub := boundGrant(t, root, "cdf")
	plantRecord(t, dir, foreign, foreignSub, "v1") // refused: another account's grant
	if _, err := dir.Put(ctx, PromotionRecordKey("bab", "web", "v2"), []byte("junk"), ""); err != nil {
		t.Fatal(err)
	}
	old, oldSub := accountlessGrant(t, root)
	plantRecord(t, dir, old, oldSub, "v3") // unread below
	plantRecord(t, dir, old, oldSub, "v4") // unbound, then its build is deleted
	if err := dir.Delete(ctx, ManifestKey("bab", "web", "v4")); err != nil {
		t.Fatal(err)
	}
	s := recordGetFails{Store: dir, key: PromotionRecordKey("bab", "web", "v3")}

	recs, err := RecordReport(ctx, s, rootPub, "bab", "web")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range recs {
		got[r.Version] = fmt.Sprintf("unread=%t refused=%t nobuild=%t grant=%s", r.Unread, r.Err != "" && !r.Unread, r.NoBuild, r.Grant)
	}
	want := map[string]string{
		"v1": "unread=false refused=true nobuild=false grant=",
		"v2": "unread=false refused=true nobuild=false grant=",
		"v3": "unread=true refused=false nobuild=false grant=",
		"v4": "unread=false refused=false nobuild=true grant=old-ci",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("records = %v\nwant      %v", got, want)
	}
	if _, err := ReadPromotionRecord(ctx, s, rootPub, "bab", "web", "v3"); !errors.Is(err, ErrRecordUnread) {
		t.Fatalf("a store error on the record read = %v, want ErrRecordUnread", err)
	}
	if _, err := ReadPromotionRecord(ctx, s, rootPub, "bab", "web", "v2"); err == nil || errors.Is(err, ErrRecordUnread) {
		t.Fatalf("junk record = %v, want a refusal that is not ErrRecordUnread", err)
	}
}

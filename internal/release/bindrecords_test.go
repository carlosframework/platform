package release

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"
)

// bindFixture ships bab/web v1..v8 and puts a record on each but v8, one of
// every kind the bulk bind meets (#1684):
//
//	v1, v2  unbound (old-ci), build present: to bind
//	v3      the account's own bound grant: no line
//	v4      root-signed: no line
//	v5      unbound, build gone: no-build
//	v6      unbound, manifest bytes swapped since: digest-mismatch
//	v7      another account's bound grant: refused
//	v8      no record: no line
func bindFixture(t *testing.T) (Store, Signer, *Grant) {
	t.Helper()
	ctx := context.Background()
	root, rootPub := testKeys(t)
	s := NewDirStore(t.TempDir())
	for i := 1; i <= 8; i++ {
		v := fmt.Sprintf("v%d", i)
		shipRelease(t, s, "bab", "web", v, adoptPlatform, []byte("bab's build "+v))
	}
	old, oldSub := accountlessGrant(t, root)
	g, err := verifyGrant(rootPub, oldSub)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"v1", "v2", "v5", "v6"} {
		plantRecord(t, s, old, oldSub, v)
	}
	own, ownSub := boundGrant(t, root, "bab")
	plantRecord(t, s, own, ownSub, "v3")
	raw, _, err := s.Get(ctx, ManifestKey("bab", "web", "v4"))
	if err != nil {
		t.Fatal(err)
	}
	if err := RootSigner(root).WritePromotionRecord(ctx, s, PromotionRecord{Account: "bab", App: "web", Version: "v4",
		ManifestDigest: ManifestDigest(raw), Channel: "edge"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, ManifestKey("bab", "web", "v5")); err != nil {
		t.Fatal(err)
	}
	m6, etag6, err := s.Get(ctx, ManifestKey("bab", "web", "v6"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, ManifestKey("bab", "web", "v6"), append(m6, '\n'), etag6); err != nil {
		t.Fatal(err)
	}
	foreign, foreignSub := boundGrant(t, root, "cdf")
	plantRecord(t, s, foreign, foreignSub, "v7")
	return s, RootSigner(root), g
}

func planAll(t *testing.T, s Store, sg Signer, limit int) []RecordBindLine {
	t.Helper()
	var all []RecordBindLine
	after := ""
	for range 20 {
		lines, next, err := PlanRecordBinds(context.Background(), s, sg.verifyPub(), "bab", "web", after, limit)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range lines {
			if len(all) > 0 && l.Version <= all[len(all)-1].Version {
				t.Fatalf("limit %d: %s after %s: lines out of order or repeated", limit, l.Version, all[len(all)-1].Version)
			}
			if l.Version <= after {
				t.Fatalf("limit %d: %s is not after the cursor %q", limit, l.Version, after)
			}
			all = append(all, l)
		}
		if next == "" {
			return all
		}
		if next <= after {
			t.Fatalf("cursor did not advance: %q after %q", next, after)
		}
		after = next
	}
	t.Fatal("paging did not end")
	return nil
}

func TestPlanRecordBindsListsUnboundAndSkipsTheRest(t *testing.T) {
	s, sg, g := bindFixture(t)
	for _, limit := range []int{500, 1, 3} {
		got := map[string]string{}
		for _, l := range planAll(t, s, sg, limit) {
			got[l.Version] = l.Skip + "|" + l.Grant
			if l.Grant == "old-ci" && (!l.GrantMintedAt.Equal(g.MintedAt) || l.Channel != "edge" || l.At.IsZero() || l.ManifestDigest == "") {
				t.Fatalf("limit %d: line %+v lacks the grant's mint time, channel, time or digest", limit, l)
			}
			if l.Skip == SkipRefused && l.Detail == "" {
				t.Fatalf("limit %d: refused line %+v carries no detail", limit, l)
			}
		}
		want := map[string]string{
			"v1": "|old-ci",
			"v2": "|old-ci",
			"v5": SkipNoBuild + "|old-ci",
			"v6": SkipDigestMismatch + "|old-ci",
			"v7": SkipRefused + "|",
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("limit %d: lines = %v\nwant          %v", limit, got, want)
		}
	}
}

func TestPlanRecordBindsMarksAnUnreadRecord(t *testing.T) {
	dir, sg, _ := bindFixture(t)
	s := recordGetFails{Store: dir, key: PromotionRecordKey("bab", "web", "v2")}
	for _, l := range planAll(t, s, sg, 500) {
		if l.Version == "v2" {
			if l.Skip != SkipUnread || l.Detail == "" {
				t.Fatalf("v2 = %+v, want unread with detail", l)
			}
			return
		}
	}
	t.Fatal("v2's unread record is missing from the plan")
}

func TestPlanRecordBindsRefusesABadLimit(t *testing.T) {
	s, sg, _ := bindFixture(t)
	for _, limit := range []int{0, -1} {
		if _, _, err := PlanRecordBinds(context.Background(), s, sg.verifyPub(), "bab", "web", "", limit); err == nil {
			t.Fatalf("limit %d accepted", limit)
		}
	}
}

// Binding re-signs the record's own payload with the root key: the strict
// reader then accepts it, nothing in it changed, and it carries no grant.
func TestBindRecordRebindsTheSamePayload(t *testing.T) {
	ctx := context.Background()
	s, sg, _ := bindFixture(t)
	before, _, err := s.Get(ctx, PromotionRecordKey("bab", "web", "v1"))
	if err != nil {
		t.Fatal(err)
	}
	var sw0 signedWrapper
	if err := json.Unmarshal(before, &sw0); err != nil {
		t.Fatal(err)
	}
	line := lineFor(t, s, sg, "v1")
	if _, err := AuthorizedManifest(ctx, s, sg.verifyPub(), "bab", "web", "v1"); !errors.Is(err, ErrGrantUnbound) {
		t.Fatalf("control: before the bind AuthorizedManifest = %v, want ErrGrantUnbound", err)
	}
	already, err := sg.BindRecord(ctx, s, "bab", "web", "v1", line.RecordDigest)
	if err != nil || already {
		t.Fatalf("BindRecord = %t, %v", already, err)
	}
	after, _, err := s.Get(ctx, PromotionRecordKey("bab", "web", "v1"))
	if err != nil {
		t.Fatal(err)
	}
	var sw signedWrapper
	if err := json.Unmarshal(after, &sw); err != nil {
		t.Fatal(err)
	}
	if sw.Grant != nil || sw.Payload != sw0.Payload {
		t.Fatalf("bound wrapper: grant=%v, payload changed=%t", sw.Grant, sw.Payload != sw0.Payload)
	}
	rec, err := ReadPromotionRecord(ctx, s, sg.verifyPub(), "bab", "web", "v1")
	if err != nil {
		t.Fatalf("strict read after the bind: %v", err)
	}
	if rec.Authorized || rec.Channel != "edge" || rec.ManifestDigest != line.ManifestDigest || !rec.At.Equal(line.At) {
		t.Fatalf("bound record %+v widened or moved from %+v", rec, line)
	}
	if _, err := AuthorizedManifest(ctx, s, sg.verifyPub(), "bab", "web", "v1"); err != nil {
		t.Fatalf("AuthorizedManifest after the bind: %v", err)
	}
	already, err = sg.BindRecord(ctx, s, "bab", "web", "v1", line.RecordDigest)
	if err != nil || !already {
		t.Fatalf("second BindRecord = %t, %v; want already", already, err)
	}
	for _, l := range planAll(t, s, sg, 500) {
		if l.Version == "v1" {
			t.Fatalf("v1 still planned after its bind: %+v", l)
		}
	}
}

func lineFor(t *testing.T, s Store, sg Signer, version string) RecordBindLine {
	t.Helper()
	for _, l := range planAll(t, s, sg, 500) {
		if l.Version == version {
			return l
		}
	}
	t.Fatalf("%s not planned", version)
	return RecordBindLine{}
}

func recordDigestOf(t *testing.T, s Store, version string) string {
	t.Helper()
	raw, _, err := s.Get(context.Background(), PromotionRecordKey("bab", "web", version))
	if err != nil {
		t.Fatal(err)
	}
	return etagOf(raw)
}

func TestBindRecordRefusals(t *testing.T) {
	ctx := context.Background()
	s, sg, _ := bindFixture(t)
	v1 := lineFor(t, s, sg, "v1")
	scopedKey, blob := mintGrantFor(t, sg.key, "bab", "ci-for-bab", []string{RungCanary, RungEdge}, time.Hour)
	scoped, err := ScopedSigner(scopedKey, blob, sg.verifyPub())
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name            string
		sg              Signer
		version, digest string
	}{
		{"a scoped signer", scoped, "v1", v1.RecordDigest},
		{"another record's digest", sg, "v1", lineFor(t, s, sg, "v2").RecordDigest},
		{"a gone build", sg, "v5", recordDigestOf(t, s, "v5")},
		{"a swapped manifest", sg, "v6", recordDigestOf(t, s, "v6")},
		{"another account's grant", sg, "v7", recordDigestOf(t, s, "v7")},
		{"no record", sg, "v8", v1.RecordDigest},
	}
	for _, c := range cases {
		before, _, _ := s.Get(ctx, PromotionRecordKey("bab", "web", c.version))
		if already, err := c.sg.BindRecord(ctx, s, "bab", "web", c.version, c.digest); err == nil || already {
			t.Fatalf("%s: BindRecord = %t, %v; want a refusal", c.name, already, err)
		}
		after, _, _ := s.Get(ctx, PromotionRecordKey("bab", "web", c.version))
		if string(before) != string(after) {
			t.Fatalf("%s: the refused bind wrote the record", c.name)
		}
	}
}

// Every check but the account binding still applies on the bind's path
// (Astra, Task 1 round 1, P2-3): each case below is an otherwise good
// unbound record, broken in one way, planned as refused and never bound.
func TestBindRecordSetsAsideOnlyTheAccountBinding(t *testing.T) {
	ctx := context.Background()
	s, sg, _ := bindFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	pub := priv.Public().(ed25519.PublicKey)
	grant := func(minted, expires time.Time) *signedGrant {
		return forgeGrantSub(t, sg.key, Grant{Schema: 1, Pub: base64.StdEncoding.EncodeToString(pub),
			Rungs: []string{RungCanary, RungEdge}, Name: "deploy.ci", MintedAt: minted, ExpiresAt: expires})
	}
	inWindow := grant(now.Add(-time.Hour), now.Add(time.Hour))
	raw8, _, err := s.Get(ctx, ManifestKey("bab", "web", "v8"))
	if err != nil {
		t.Fatal(err)
	}
	good := PromotionRecord{Schema: 1, Account: "bab", App: "web", Version: "v8", ManifestDigest: ManifestDigest(raw8),
		Channel: "edge", At: now}
	put := func(wire []byte) {
		t.Helper()
		_, etag, _ := s.Get(ctx, PromotionRecordKey("bab", "web", "v8"))
		if _, err := s.Put(ctx, PromotionRecordKey("bab", "web", "v8"), wire, etag); err != nil {
			t.Fatal(err)
		}
	}
	// The control: the good record is planned to bind.
	put(holderSigned(t, priv, inWindow, good))
	if l := lineFor(t, s, sg, "v8"); l.Skip != "" || l.Grant != "deploy.ci" {
		t.Fatalf("control: the good record planned as %+v", l)
	}

	early, late, authz := good, good, good
	early.At = now.Add(-2 * time.Hour)
	late.At = now.Add(2 * time.Hour)
	authz.Authorized = true
	noChannel := good
	noChannel.Channel = ""
	badSig := holderSigned(t, priv, inWindow, good)
	var sw signedWrapper
	if err := json.Unmarshal(badSig, &sw); err != nil {
		t.Fatal(err)
	}
	sw.Sig = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(sw.Payload+"x")))
	cases := []struct {
		name string
		wire []byte
	}{
		{"a record before its grant's window", holderSigned(t, priv, inWindow, early)},
		{"a record after its grant's window", holderSigned(t, priv, inWindow, late)},
		{"an authorization under a scoped key", holderSigned(t, priv, inWindow, authz)},
		{"a record naming no channel", holderSigned(t, priv, inWindow, noChannel)},
		{"a bad signature", mustJSON(t, sw)},
		{"a grant the root did not sign", holderSigned(t, priv, forgeGrantSub(t, priv, Grant{Schema: 1,
			Pub: base64.StdEncoding.EncodeToString(pub), Rungs: []string{RungEdge}, Name: "deploy.ci",
			MintedAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour)}), good)},
	}
	for _, c := range cases {
		put(c.wire)
		l := lineFor(t, s, sg, "v8")
		if l.Skip != SkipRefused || l.Detail == "" {
			t.Fatalf("%s: planned as %+v, want refused with detail", c.name, l)
		}
		before := recordDigestOf(t, s, "v8")
		if _, err := sg.BindRecord(ctx, s, "bab", "web", "v8", before); err == nil {
			t.Fatalf("%s: bound", c.name)
		}
		if recordDigestOf(t, s, "v8") != before {
			t.Fatalf("%s: the refused bind wrote the record", c.name)
		}
	}
}

// The bind signs only the record the plan showed (Astra, Task 1 round 1,
// P1-1): a record replaced after the plan by one with the same grant name
// and digest but another grant (here, minted at another time, which is
// what the console's credential check judged) is not bound.
func TestBindRecordBindsOnlyThePlannedBytes(t *testing.T) {
	ctx := context.Background()
	s, sg, _ := bindFixture(t)
	v1 := lineFor(t, s, sg, "v1")
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	later := forgeGrantSub(t, sg.key, Grant{Schema: 1, Pub: base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey)),
		Rungs: []string{RungCanary, RungEdge}, Name: v1.Grant, MintedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour)})
	rec := PromotionRecord{Schema: 1, Account: "bab", App: "web", Version: "v1", ManifestDigest: v1.ManifestDigest, Channel: "edge", At: now}
	_, etag, _ := s.Get(ctx, PromotionRecordKey("bab", "web", "v1"))
	if _, err := s.Put(ctx, PromotionRecordKey("bab", "web", "v1"), holderSigned(t, priv, later, rec), etag); err != nil {
		t.Fatal(err)
	}
	if now2 := lineFor(t, s, sg, "v1"); now2.Grant != v1.Grant || now2.ManifestDigest != v1.ManifestDigest || now2.GrantMintedAt.Equal(v1.GrantMintedAt) {
		t.Fatalf("control: the replacement planned as %+v, want the same grant name and digest, another mint time", now2)
	}
	before := recordDigestOf(t, s, "v1")
	if _, err := sg.BindRecord(ctx, s, "bab", "web", "v1", v1.RecordDigest); !errors.Is(err, ErrBindChanged) {
		t.Fatalf("binding the replaced record with the old plan = %v, want ErrBindChanged", err)
	}
	if recordDigestOf(t, s, "v1") != before {
		t.Fatal("the refused bind wrote the record")
	}
}

// A manifest that hashes to the record's digest but does not validate is
// its own line, not an unread one (Astra, Task 1 round 1, P2-1).
func TestPlanRecordBindsMarksAnInvalidManifest(t *testing.T) {
	ctx := context.Background()
	s, sg, _ := bindFixture(t)
	old, oldSub := accountlessGrant(t, sg.key)
	bad := []byte(`{"app":"web","version":"v8"}`)
	_, etag, _ := s.Get(ctx, ManifestKey("bab", "web", "v8"))
	if _, err := s.Put(ctx, ManifestKey("bab", "web", "v8"), bad, etag); err != nil {
		t.Fatal(err)
	}
	rec := PromotionRecord{Schema: 1, Account: "bab", App: "web", Version: "v8", ManifestDigest: ManifestDigest(bad),
		Channel: "edge", At: time.Now().UTC().Truncate(time.Second)}
	if _, err := s.Put(ctx, PromotionRecordKey("bab", "web", "v8"), holderSigned(t, old, oldSub, rec), ""); err != nil {
		t.Fatal(err)
	}
	if l := lineFor(t, s, sg, "v8"); l.Skip != SkipInvalidManifest || l.Detail == "" {
		t.Fatalf("v8 planned as %+v, want invalid-manifest with detail", l)
	}
}

// A grant that does not cover the record's channel is not bound: the bind
// sets aside the account binding only, never the rung.
func TestBindRecordKeepsTheRungCheck(t *testing.T) {
	ctx := context.Background()
	s, sg, _ := bindFixture(t)
	old, oldSub := accountlessGrant(t, sg.key) // canary and edge only
	raw, _, err := s.Get(ctx, ManifestKey("bab", "web", "v8"))
	if err != nil {
		t.Fatal(err)
	}
	rec := PromotionRecord{Schema: 1, Account: "bab", App: "web", Version: "v8", ManifestDigest: ManifestDigest(raw),
		Channel: "stable", At: time.Now().UTC().Truncate(time.Second)}
	if _, err := s.Put(ctx, PromotionRecordKey("bab", "web", "v8"), holderSigned(t, old, oldSub, rec), ""); err != nil {
		t.Fatal(err)
	}
	l := lineFor(t, s, sg, "v8")
	if l.Skip != SkipRefused {
		t.Fatalf("a stable record under an edge grant planned as %+v, want refused", l)
	}
	if _, err := sg.BindRecord(ctx, s, "bab", "web", "v8", recordDigestOf(t, s, "v8")); err == nil {
		t.Fatal("bound a record whose grant does not cover its channel")
	}
}

// The write is conditional on the record read: a record replaced between
// the bind's read and its write is not overwritten.
func TestBindRecordIsConditionalOnItsRead(t *testing.T) {
	ctx := context.Background()
	dir, sg, _ := bindFixture(t)
	v1 := lineFor(t, dir, sg, "v1")
	key := PromotionRecordKey("bab", "web", "v1")
	raced := false
	s := &hookStore{inner: dir, before: func(c storeCall) {
		if c.op == "put" && c.key == key && !raced {
			raced = true
			cur, etag, err := dir.Get(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := dir.Put(ctx, key, append(cur, ' '), etag); err != nil {
				t.Fatal(err)
			}
		}
	}}
	if _, err := sg.BindRecord(ctx, s, "bab", "web", "v1", v1.RecordDigest); err == nil {
		t.Fatal("the bind overwrote a record that changed after its read")
	}
	if _, err := ReadPromotionRecord(ctx, dir, sg.verifyPub(), "bab", "web", "v1"); !errors.Is(err, ErrGrantUnbound) {
		t.Fatalf("after the lost race the record reads %v, want still unbound", err)
	}
}

// The root signs a record's whole payload, so the bind signs only a payload
// that is exactly a record's canonical encoding (Astra, Task 1 round 2,
// P1-1): here, a good unbound record whose payload also carries a grant's
// fields. It is planned as non-canonical and never bound.
func TestBindRecordSignsOnlyACanonicalPayload(t *testing.T) {
	ctx := context.Background()
	s, sg, _ := bindFixture(t)
	old, oldSub := accountlessGrant(t, sg.key)
	raw8, _, err := s.Get(ctx, ManifestKey("bab", "web", "v8"))
	if err != nil {
		t.Fatal(err)
	}
	rec := PromotionRecord{Schema: 1, Account: "bab", App: "web", Version: "v8", ManifestDigest: ManifestDigest(raw8),
		Channel: "edge", At: time.Now().UTC().Truncate(time.Second)}
	// The control: the same record, canonical, is planned to bind.
	if _, err := s.Put(ctx, PromotionRecordKey("bab", "web", "v8"), holderSigned(t, old, oldSub, rec), ""); err != nil {
		t.Fatal(err)
	}
	if l := lineFor(t, s, sg, "v8"); l.Skip != "" {
		t.Fatalf("control: the canonical record planned as %+v", l)
	}
	padded := struct {
		PromotionRecord
		Pub   string   `json:"pub"`
		Rungs []string `json:"rungs"`
		Name  string   `json:"name"`
	}{rec, "AAAA", []string{RungBeta}, "x"}
	compact, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	for name, wire := range map[string][]byte{
		"extra fields":   holderSigned(t, old, oldSub, padded),
		"another layout": signedRaw(t, old, oldSub, compact),
	} {
		_, etag, _ := s.Get(ctx, PromotionRecordKey("bab", "web", "v8"))
		if _, err := s.Put(ctx, PromotionRecordKey("bab", "web", "v8"), wire, etag); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadPromotionRecord(ctx, s, sg.verifyPub(), "bab", "web", "v8"); !errors.Is(err, ErrGrantUnbound) {
			t.Fatalf("%s: control: the strict reader says %v, want ErrGrantUnbound only", name, err)
		}
		l := lineFor(t, s, sg, "v8")
		if l.Skip != SkipNonCanonical || l.Detail == "" {
			t.Fatalf("%s: planned as %+v, want non-canonical", name, l)
		}
		before := recordDigestOf(t, s, "v8")
		if _, err := sg.BindRecord(ctx, s, "bab", "web", "v8", l.RecordDigest); err == nil {
			t.Fatalf("%s: bound", name)
		}
		if recordDigestOf(t, s, "v8") != before {
			t.Fatalf("%s: the refused bind wrote the record", name)
		}
	}
}

// signedRaw is holderSigned for payload bytes given as they are.
func signedRaw(t *testing.T, key ed25519.PrivateKey, sub *signedGrant, payload []byte) []byte {
	t.Helper()
	b64 := base64.StdEncoding.EncodeToString(payload)
	return mustJSON(t, signedWrapper{Payload: b64, Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(b64))), Grant: sub})
}

package hostfiles

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/release"
)

const sealHost = "shop.test"

var shopBinding = appconfig.Binding{Account: "bab", App: "shop"}

// countingStore counts every request, as countingGets does for reads.
type countingStore struct {
	release.Store
	gets, puts, deletes int
}

func (c *countingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.gets++
	return c.Store.Get(ctx, key)
}

func (c *countingStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	c.puts++
	return c.Store.Put(ctx, key, body, ifMatch)
}

func (c *countingStore) Delete(ctx context.Context, key string) error {
	c.deletes++
	return c.Store.Delete(ctx, key)
}

func (c *countingStore) reset() { c.gets, c.puts, c.deletes = 0, 0, 0 }

func newKey(t *testing.T) *ecdh.PrivateKey {
	t.Helper()
	privB64, _, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := appconfig.ParsePrivateKey(privB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	return priv
}

func newSealer(t *testing.T, priv *ecdh.PrivateKey, b appconfig.Binding, host string) *ItemSealer {
	t.Helper()
	s, err := NewItemSealer(appconfigtest.Keys(t, priv, nil), b, host)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// sealedRel is the classifier's verdict for rel under sealHost.
func sealedRel(t *testing.T, rel string) pubclass.SealedRel {
	t.Helper()
	r, ok := pubclass.SealedPath(pubclass.Nested, sealHost, rel)
	if !ok {
		t.Fatalf("%s is not a sealed path", rel)
	}
	return r
}

func envRel(t *testing.T) pubclass.SealedRel { return sealedRel(t, sealHost+".env") }

func stageSealed(t *testing.T, p *Publisher, r pubclass.SealedRel, plain string, s *ItemSealer) {
	t.Helper()
	if err := p.StageSealed(context.Background(), r, []byte(plain), s); err != nil {
		t.Fatal(err)
	}
}

func loadM(t *testing.T, st release.Store) Manifest {
	t.Helper()
	m, found, err := Load(context.Background(), st, pfx)
	if err != nil || !found {
		t.Fatalf("load: %v (found %v)", err, found)
	}
	return m
}

// A sealed item reads back as its plaintext, and no object under the
// prefix (the manifest included) holds the secret: the object is a v2
// envelope, marked so in the manifest, beside the cutover marker.
func TestStageSealedRoundTripsAndNeverStoresPlaintext(t *testing.T) {
	ctx := context.Background()
	st := release.NewDirStore(t.TempDir())
	s := newSealer(t, newKey(t), shopBinding, sealHost)
	p := open(t, st)
	const plain = "CARLOS_ADMIN_TOKEN=tok-5f2e9c\n"
	stageSealed(t, p, envRel(t), plain, s)
	commit(t, p)

	m := loadM(t, st)
	got, err := ReadSealed(ctx, st, pfx, m, SealedEnvItem, nil, s)
	if err != nil || string(got) != plain {
		t.Fatalf("ReadSealed = %q, %v; want %q", got, err, plain)
	}
	e := m.Platform[SealedEnvItem]
	if e.Sealed != "v2" || e.PlainMAC != s.MAC(SealedEnvItem, []byte(plain)) {
		t.Fatalf("entry %+v: want Sealed v2 and the plaintext's MAC", e)
	}
	keys, err := st.List(ctx, pfx)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) < 3 { // the manifest, the envelope, the cutover marker
		t.Fatalf("listed %v", keys)
	}
	for _, k := range keys {
		body, _, err := st.Get(ctx, k)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(body, []byte("tok-5f2e9c")) {
			t.Fatalf("%s holds the plaintext secret", k)
		}
	}
	env, _, err := st.Get(ctx, e.Object)
	if err != nil || !appconfig.EnvelopeBound(string(env)) {
		t.Fatalf("the sealed object is not a v2 envelope: %v", err)
	}
	cut, err := ReadPlatform(ctx, st, pfx, m, CutoverItem, nil)
	if err != nil || string(cut) != `{"v":1}` {
		t.Fatalf("cutover marker %q, %v", cut, err)
	}
	if m.Platform[CutoverItem].Sealed != "" {
		t.Fatalf("the cutover marker is plaintext, not sealed: %+v", m.Platform[CutoverItem])
	}

	// The trio go the same way, under their own names.
	stageSealed(t, p, sealedRel(t, sealHost+"/instance.key"), "key-bytes", s)
	commit(t, p)
	m = loadM(t, st)
	if got, err := ReadSealed(ctx, st, pfx, m, "instance.key.sealed", nil, s); err != nil || string(got) != "key-bytes" {
		t.Fatalf("instance.key.sealed = %q, %v", got, err)
	}
}

// Sealing is randomized, so only the keyed digest can tell an unchanged
// item: the same plaintext again takes no sequence number and writes
// nothing. Other bytes, or another key, seal afresh.
func TestStageSealedUnchangedWritesNothing(t *testing.T) {
	ctx := context.Background()
	st := &countingStore{Store: release.NewDirStore(t.TempDir())}
	s := newSealer(t, newKey(t), shopBinding, sealHost)
	p := open(t, st)
	stageSealed(t, p, envRel(t), "A=1\n", s)
	commit(t, p)
	seq := p.pending()

	st.reset()
	stageSealed(t, p, envRel(t), "A=1\n", s)
	if st.puts != 0 || st.gets != 0 || p.Dirty() || p.pending() != seq {
		t.Fatalf("an unchanged item: %d puts, %d gets, dirty %v, seq %d -> %d", st.puts, st.gets, p.Dirty(), seq, p.pending())
	}
	if _, err := p.Commit(ctx); err != nil || st.puts != 0 {
		t.Fatalf("commit of nothing: %v, %d puts", err, st.puts)
	}

	stageSealed(t, p, envRel(t), "A=2\n", s)
	if st.puts != 1 || !p.Dirty() {
		t.Fatalf("a changed item: %d puts, dirty %v", st.puts, p.Dirty())
	}
	commit(t, p)

	// StageSealed under a different sealer reseals, though the plaintext did
	// not. The activator never does this for a box whose key changed: it
	// fails closed (TestABoxThatChangesKeyFailsClosed).
	st.reset()
	other := newSealer(t, newKey(t), shopBinding, sealHost)
	stageSealed(t, p, envRel(t), "A=2\n", other)
	commit(t, p)
	if got, err := ReadSealed(ctx, st, pfx, loadM(t, st), SealedEnvItem, nil, other); err != nil || string(got) != "A=2\n" {
		t.Fatalf("after a key change: %q, %v", got, err)
	}
}

// An envelope opens only for the binding, the key, the host and the item
// it was sealed for; a v1 envelope or an unmarked entry is refused.
func TestReadSealedRefusesAnotherAppAndAnotherKey(t *testing.T) {
	ctx := context.Background()
	st := release.NewDirStore(t.TempDir())
	priv := newKey(t)
	s := newSealer(t, priv, shopBinding, sealHost)
	p := open(t, st)
	stageSealed(t, p, envRel(t), "SECRET=1\n", s)
	if err := p.StagePlatform(ctx, EnvItem, []byte("SECRET=1\n")); err != nil {
		t.Fatal(err)
	}
	commit(t, p)
	m := loadM(t, st)

	for name, other := range map[string]*ItemSealer{
		"another app":     newSealer(t, priv, appconfig.Binding{Account: "bab", App: "other"}, sealHost),
		"another account": newSealer(t, priv, appconfig.Binding{Account: "cab", App: "shop"}, sealHost),
		"another key":     newSealer(t, newKey(t), shopBinding, sealHost),
		"another host":    newSealer(t, priv, shopBinding, "other.test"),
	} {
		if got, err := ReadSealed(ctx, st, pfx, m, SealedEnvItem, nil, other); err == nil {
			t.Errorf("%s opened the escrow: %q", name, got)
		}
	}

	// The env's envelope moved under the instance key's name opens under
	// the key, but its MAC names another item.
	moved := m
	moved.Platform = map[string]Entry{"instance.key.sealed": m.Platform[SealedEnvItem]}
	if _, err := ReadSealed(ctx, st, pfx, moved, "instance.key.sealed", nil, s); err == nil {
		t.Error("an envelope under another item's name was accepted")
	}

	// A raw item is not a sealed one, whatever its name.
	if _, err := ReadSealed(ctx, st, pfx, m, EnvItem, nil, s); err == nil {
		t.Error("ReadSealed read the raw env item")
	}
	if _, err := ReadSealed(ctx, st, pfx, m, "report.token.sealed", nil, s); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing item: %v, want os.ErrNotExist", err)
	}

	// A v1 envelope opens under any binding, so it is refused even when the
	// manifest marks it v2 and carries the right MAC.
	pub := priv.PublicKey()
	v1, err := appconfig.SealUnbound(pub, []byte("SECRET=1\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.StagePlatform(ctx, "v1.sealed", []byte(v1)); err != nil {
		t.Fatal(err)
	}
	commit(t, p)
	m = loadM(t, st)
	e := m.Platform["v1.sealed"]
	e.Sealed, e.PlainMAC = "v2", s.MAC(SealedEnvItem, []byte("SECRET=1\n"))
	m.Platform[SealedEnvItem] = e
	if _, err := ReadSealed(ctx, st, pfx, m, SealedEnvItem, nil, s); err == nil {
		t.Error("a v1 envelope was accepted as a sealed item")
	}
	if _, err := ReadSealed(ctx, st, pfx, m, SealedEnvItem, nil, nil); err == nil {
		t.Error("ReadSealed with no sealer answered")
	}
	if _, err := ReadSealed(ctx, st, pfx, m, SealedEnvItem, nil, &ItemSealer{}); err == nil {
		t.Error("ReadSealed with the zero sealer answered")
	}
}

// A tombstoned or skipped entry names no object (checkEntry admits it
// without an origin check), so ReadSealed refuses it before any read: the
// object it names, wherever that is, is never fetched, whichever marker it
// carries.
func TestReadSealedRefusesANonLiveEntryWithoutReading(t *testing.T) {
	ctx := context.Background()
	st := &countingStore{Store: release.NewDirStore(t.TempDir())}
	s := newSealer(t, newKey(t), shopBinding, sealHost)
	p := open(t, st)
	stageSealed(t, p, envRel(t), "SECRET=1\n", s)
	commit(t, p)
	m := loadM(t, st)
	live := m.Platform[SealedEnvItem]
	// An object outside every admitted origin, there to be read.
	const elsewhere = "apps/cab/other/escrow.sealed"
	if _, err := st.Put(ctx, elsewhere, []byte("not an envelope"), ""); err != nil {
		t.Fatal(err)
	}

	for name, mutate := range map[string]func(*Entry){
		"deleted":         func(e *Entry) { e.Deleted = true },
		"skipped":         func(e *Entry) { e.Skipped = "too large" },
		"deleted, moved":  func(e *Entry) { e.Deleted, e.Object = true, elsewhere },
		"skipped, moved":  func(e *Entry) { e.Skipped, e.Object = "too large", elsewhere },
		"deleted, v3":     func(e *Entry) { e.Deleted, e.Sealed, e.Object = true, "v3", elsewhere },
		"skipped, v3":     func(e *Entry) { e.Skipped, e.Sealed, e.Object = "too large", "v3", elsewhere },
		"deleted, no key": func(e *Entry) { e.Deleted, e.Object = true, "" },
	} {
		e := live
		mutate(&e)
		mm := m
		mm.Platform = map[string]Entry{SealedEnvItem: e}
		st.reset()
		if got, err := ReadSealed(ctx, st, pfx, mm, SealedEnvItem, nil, s); err == nil {
			t.Errorf("%s: ReadSealed answered %q", name, got)
		}
		if st.gets != 0 {
			t.Errorf("%s: ReadSealed made %d GETs, want none", name, st.gets)
		}
	}
}

// An acknowledgement compares the keyed digest, with no read.
func TestSealedAcknowledgedComparesTheMAC(t *testing.T) {
	ctx := context.Background()
	st := &countingStore{Store: release.NewDirStore(t.TempDir())}
	s := newSealer(t, newKey(t), shopBinding, sealHost)
	p := open(t, st)
	stageSealed(t, p, envRel(t), "A=1\n", s)
	if err := p.StagePlatform(ctx, EnvItem, []byte("A=1\n")); err != nil {
		t.Fatal(err)
	}
	commit(t, p)
	m := loadM(t, st)
	st.reset()
	if !SealedAcknowledged(m, SealedEnvItem, []byte("A=1\n"), s) {
		t.Error("the staged plaintext is not acknowledged")
	}
	if SealedAcknowledged(m, SealedEnvItem, []byte("A=2\n"), s) {
		t.Error("other bytes are acknowledged")
	}
	if SealedAcknowledged(m, EnvItem, []byte("A=1\n"), s) {
		t.Error("a raw env item is acknowledged as sealed")
	}
	if SealedAcknowledged(m, "instance.key.sealed", []byte("A=1\n"), s) {
		t.Error("a missing item is acknowledged")
	}
	if SealedAcknowledged(m, SealedEnvItem, []byte("A=1\n"), newSealer(t, newKey(t), shopBinding, sealHost)) {
		t.Error("another key's digest matched")
	}
	if SealedAcknowledged(m, SealedEnvItem, []byte("A=1\n"), nil) || SealedAcknowledged(m, SealedEnvItem, []byte("A=1\n"), &ItemSealer{}) {
		t.Error("no sealer, or the zero sealer, acknowledged")
	}
	if st.gets+st.puts+st.deletes != 0 {
		t.Errorf("SealedAcknowledged made %d requests", st.gets+st.puts+st.deletes)
	}
}

// The sealed item names are the classifier's, in both layouts.
func TestItemNamesMatchTheClassifier(t *testing.T) {
	want := []string{SealedEnvItem, "instance.key.sealed", "report.token.sealed"}
	for _, l := range []pubclass.Layout{pubclass.Nested, pubclass.Flat} {
		var got []string
		for _, r := range pubclass.SealedRels(l, sealHost) {
			got = append(got, r.Item())
		}
		if !slices.Equal(got, want) {
			t.Errorf("%v: the classifier's items are %v, want %v", l, got, want)
		}
	}
}

// EnvItem is the raw env item pubclass names ("host.env"): the predicate
// holds for it alone among this package's platform item names, so the two
// cannot drift apart.
func TestEnvItemIsTheClassifiersRawEnvItem(t *testing.T) {
	if !pubclass.IsRawSecretItem(pubclass.PlatformItems(), EnvItem) {
		t.Fatalf("pubclass does not take EnvItem %q for its raw env item", EnvItem)
	}
	for _, name := range []string{SealedEnvItem, "instance.key.sealed", "report.token.sealed", CutoverItem, WakeItem} {
		if pubclass.IsRawSecretItem(pubclass.PlatformItems(), name) {
			t.Errorf("pubclass takes %q for a raw secret item", name)
		}
	}
}

// DropRawSecrets edits the manifest only: the raw env item goes, a named
// live entry is tombstoned, and every old object stays readable for the
// manifest versions that name it.
func TestDropRawSecretsTouchesNoObject(t *testing.T) {
	ctx := context.Background()
	st := &countingStore{Store: release.NewDirStore(t.TempDir())}
	p := open(t, st)
	if err := p.StagePlatform(ctx, EnvItem, []byte("A=1\n")); err != nil {
		t.Fatal(err)
	}
	stage(t, p, "instance.key", "raw-key")
	stage(t, p, "app.txt", "app")
	commit(t, p)
	old := loadM(t, st)

	if err := p.DropRawSecrets([]string{"instance.key", "../x"}); err == nil {
		t.Fatal("an unclean path was accepted")
	}
	if p.Dirty() {
		t.Fatal("a refused drop changed the manifest")
	}

	st.reset()
	if err := p.DropRawSecrets([]string{"instance.key", "report.token"}); err != nil {
		t.Fatal(err)
	}
	commit(t, p)
	if st.deletes != 0 || st.gets != 0 || st.puts != 1 {
		t.Fatalf("drop and commit: %d deletes, %d gets, %d puts; want the manifest PUT alone", st.deletes, st.gets, st.puts)
	}
	m := loadM(t, st)
	if _, ok := m.Platform[EnvItem]; ok {
		t.Error("the raw env item is still in the manifest")
	}
	if e := m.Entries["instance.key"]; !e.Deleted {
		t.Errorf("instance.key is %+v, want a tombstone", e)
	}
	if _, ok := m.Entries["report.token"]; ok {
		t.Error("an entry the manifest never held was tombstoned")
	}
	if e := m.Entries["app.txt"]; e.Deleted || e.Object == "" {
		t.Errorf("app.txt is %+v", e)
	}
	for _, key := range []string{old.Platform[EnvItem].Object, old.Entries["instance.key"].Object} {
		if _, _, err := st.Get(ctx, key); err != nil {
			t.Errorf("old object %s: %v", key, err)
		}
	}

	// Nothing left to drop: no change.
	if err := p.DropRawSecrets([]string{"instance.key", "report.token"}); err != nil || p.Dirty() {
		t.Fatalf("a second drop: %v, dirty %v", err, p.Dirty())
	}
}

// The two fields are additive: a manifest with sealed items decodes and
// validates as any other, restores, and a manifest without them writes
// neither field.
func TestManifestWithSealedItemsStillValidates(t *testing.T) {
	ctx := context.Background()
	st := release.NewDirStore(t.TempDir())
	p := open(t, st)
	stage(t, p, "a.txt", "1")
	commit(t, p)
	raw, _, err := st.Get(ctx, ManifestKey(pfx))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(`"sealed"`)) || bytes.Contains(raw, []byte(`"plain_mac"`)) {
		t.Fatalf("a manifest without sealed items carries the new fields: %s", raw)
	}

	s := newSealer(t, newKey(t), shopBinding, sealHost)
	stageSealed(t, p, envRel(t), "A=1\n", s)
	commit(t, p)
	raw, _, err = st.Get(ctx, ManifestKey(pfx))
	if err != nil {
		t.Fatal(err)
	}
	m, err := decode(pfx, raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkManifest(m, []string{pfx}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateManifest(m, []string{pfx}); err != nil {
		t.Fatal(err)
	}
	var generic struct {
		Platform map[string]map[string]any `json:"platform"`
	}
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal(err)
	}
	if generic.Platform[SealedEnvItem]["sealed"] != "v2" || generic.Platform[SealedEnvItem]["plain_mac"] == "" {
		t.Fatalf("wire shape %v", generic.Platform[SealedEnvItem])
	}
	dir := t.TempDir()
	if _, rs, err := Restore(ctx, st, pfx, dir, nil); err != nil || rs.Written != 1 {
		t.Fatalf("restore: %v, %+v", err, rs)
	}
	if _, err := os.Stat(dir + "/" + SealedEnvItem); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a platform item was restored into the files directory: %v", err)
	}
}

// The sealer refuses what it cannot bind, and StageSealed refuses a
// SealedRel nobody got from the classifier or a missing sealer.
func TestSealedRefusesBadInput(t *testing.T) {
	ctx := context.Background()
	priv := newKey(t)
	for name, c := range map[string]struct {
		priv *ecdh.PrivateKey
		b    appconfig.Binding
		host string
	}{
		"no key":      {nil, shopBinding, sealHost},
		"no account":  {priv, appconfig.Binding{App: "shop"}, sealHost},
		"no app":      {priv, appconfig.Binding{Account: "bab"}, sealHost},
		"no host":     {priv, shopBinding, ""},
		"a slash":     {priv, shopBinding, "shop/test"},
		"a traversal": {priv, shopBinding, ".."},
	} {
		if _, err := NewItemSealer(appconfigtest.Keys(t, c.priv, nil), c.b, c.host); err == nil {
			t.Errorf("%s: NewItemSealer accepted it", name)
		}
	}
	st := &countingStore{Store: release.NewDirStore(t.TempDir())}
	p := open(t, st)
	s := newSealer(t, priv, shopBinding, sealHost)
	st.reset()
	if err := p.StageSealed(ctx, pubclass.SealedRel{}, []byte("x"), s); err == nil {
		t.Error("a zero SealedRel was staged")
	}
	if err := p.StageSealed(ctx, envRel(t), []byte("x"), nil); err == nil {
		t.Error("staged with no sealer")
	}
	if err := p.StageSealed(ctx, envRel(t), []byte("x"), &ItemSealer{}); err == nil {
		t.Error("staged with the zero sealer")
	}
	// A verdict for another host is not this sealer's to seal.
	r, _ := pubclass.SealedPath(pubclass.Nested, "other.test", "other.test.env")
	if err := p.StageSealed(ctx, r, []byte("x"), s); err == nil || !strings.Contains(err.Error(), "other.test") {
		t.Errorf("another host's path: %v", err)
	}
	if st.puts != 0 || p.Dirty() {
		t.Fatalf("refusals wrote: %d puts, dirty %v", st.puts, p.Dirty())
	}
}

package edge

import (
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/imageurl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// The key cache and the authorisation rule (edge image resize plan 1, Task
// 7). Not acceptance: the opener is a fake whose envelopes name their owner
// and plaintext; internal/host's opener is tested there over real envelopes.

const imgTestSource = "/media/a.jpg"

func imgNewKey(t *testing.T) imageurl.Key {
	t.Helper()
	k, err := imageurl.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// imgSeal is a fake bound envelope: the CSB2 prefix, the owner, the value.
// salt makes a second envelope of the same key.
func imgSeal(account, app, value, salt string) string {
	return base64.StdEncoding.EncodeToString([]byte("CSB2" + account + "\n" + app + "\n" + value + "\n" + salt))
}

// imgOpener opens imgSeal's envelopes, only for their owner, counting each.
type imgOpener struct {
	mu    sync.Mutex
	opens map[string]int
}

func (o *imgOpener) open(account, app, sealed string) ([]byte, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.opens == nil {
		o.opens = map[string]int{}
	}
	o.opens[sealed]++
	raw, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		return nil, err
	}
	f := strings.Split(strings.TrimPrefix(string(raw), "CSB2"), "\n")
	if len(f) != 4 || f[0] != account || f[1] != app {
		return nil, errors.New("not this owner's envelope")
	}
	return []byte(f[2]), nil
}

func (o *imgOpener) count(sealed string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.opens[sealed]
}

func imgEntry(k imageurl.Key, salt string) provision.ImageKey {
	return provision.ImageKey{Kid: k.Kid, Sealed: imgSeal("abc", "shop", k.Value(), salt)}
}

func imgRoute(entries ...provision.ImageKey) registry.Route {
	return registry.Route{Host: "shop.example.com", Account: "abc", App: "shop", ImageKeys: provision.EncodeImageKeys(entries)}
}

func imgRequireKids(t *testing.T, got []imageurl.Key, want ...imageurl.Key) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	for i := range want {
		if got[i].Value() != want[i].Value() {
			t.Fatalf("keys = %v, want %v", got, want)
		}
	}
}

// imgSigned is options carrying k's signature over them and imgTestSource.
func imgSigned(t *testing.T, k imageurl.Key, opts string) imageurl.Options {
	t.Helper()
	o, err := imageurl.ParseOptions(opts + ",s=" + imageurl.Sign(k, opts, imgTestSource, ""))
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestKeyCacheOpensOncePerEnvelope(t *testing.T) {
	t.Parallel()
	op := &imgOpener{}
	c := newImageKeyCache(op.open)
	cur, prev := imgNewKey(t), imgNewKey(t)
	e1, e2 := imgEntry(cur, "1"), imgEntry(prev, "1")
	rt := imgRoute(e1, e2)
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := c.keys(rt); len(got) != 2 {
				t.Errorf("keys = %v, want two", got)
			}
		}()
	}
	wg.Wait()
	imgRequireKids(t, c.keys(rt), cur, prev) // current first
	for _, e := range []provision.ImageKey{e1, e2} {
		if n := op.count(e.Sealed); n != 1 {
			t.Errorf("envelope of %s opened %d times, want once", e.Kid, n)
		}
	}
	// The same key under a new envelope is a fresh open.
	again := imgEntry(cur, "2")
	imgRequireKids(t, c.keys(imgRoute(again)), cur)
	if n := op.count(again.Sealed); n != 1 {
		t.Errorf("the new envelope opened %d times, want once", n)
	}
	if got := c.keys(imgRoute()); got != nil {
		t.Errorf("a row with no keys answered %v", got)
	}
}

// TestKeyCacheUsesOnlyTheRowsEnvelopes (spec §5): a key held in memory is
// not used for a row that no longer holds its envelope, nor for another
// owner's row that does.
func TestKeyCacheUsesOnlyTheRowsEnvelopes(t *testing.T) {
	log := captureLog(t)
	op := &imgOpener{}
	c := newImageKeyCache(op.open)
	old, cur := imgNewKey(t), imgNewKey(t)
	oldEntry := imgEntry(old, "1")
	imgRequireKids(t, c.keys(imgRoute(oldEntry)), old)
	imgRequireKids(t, c.keys(imgRoute(imgEntry(cur, "1"))), cur)

	for _, other := range []registry.Route{
		{Host: "blog.example.com", Account: "abc", App: "blog", ImageKeys: provision.EncodeImageKeys([]provision.ImageKey{oldEntry})},
		{Host: "shop.example.net", Account: "xyz", App: "shop", ImageKeys: provision.EncodeImageKeys([]provision.ImageKey{oldEntry})},
		{Host: "none.example.com", Account: "abc", ImageKeys: provision.EncodeImageKeys([]provision.ImageKey{oldEntry})},
	} {
		if got := c.keys(other); len(got) != 0 {
			t.Errorf("%s of %s/%s answered %v from shop's envelope", other.Host, other.Account, other.App, got)
		}
	}
	// A column that does not decode holds no key, even when what it starts
	// with is a list this cache has already opened.
	enc := provision.EncodeImageKeys([]provision.ImageKey{oldEntry})
	for _, column := range []string{`[{"kid":`, enc + "]", enc + "}", enc + "]" + enc} {
		for _, cache := range []*imageKeyCache{c, newImageKeyCache(op.open)} {
			if got := cache.keys(registry.Route{Account: "abc", App: "shop", ImageKeys: column}); got != nil {
				t.Errorf("the undecodable column %q answered %v", column, got)
			}
		}
	}
	if out := log.String(); strings.Contains(out, strings.SplitN(old.Value(), ".", 2)[1]) {
		t.Errorf("the log holds a key value:\n%s", out)
	}
}

func TestKeyCacheSkipsAMismatchedKid(t *testing.T) {
	log := captureLog(t)
	op := &imgOpener{}
	c := newImageKeyCache(op.open)
	good, named, held := imgNewKey(t), imgNewKey(t), imgNewKey(t)
	wrong := provision.ImageKey{Kid: named.Kid, Sealed: imgSeal("abc", "shop", held.Value(), "1")}
	garbled := provision.ImageKey{Kid: named.Kid, Sealed: imgSeal("abc", "shop", "SECRETVALUE", "1")}
	foreign := provision.ImageKey{Kid: named.Kid, Sealed: imgSeal("abc", "blog", named.Value(), "1")} // does not open for shop
	for _, bad := range []provision.ImageKey{wrong, garbled, foreign} {
		for range 3 {
			imgRequireKids(t, c.keys(imgRoute(bad, imgEntry(good, "1"))), good)
		}
		if n := op.count(bad.Sealed); n != 1 {
			t.Errorf("the bad envelope opened %d times, want once", n)
		}
	}
	out := log.String()
	if n := strings.Count(out, "image key "+named.Kid); n != 3 {
		t.Errorf("%d log lines for three bad envelopes, want one each:\n%s", n, out)
	}
	for _, secret := range []string{strings.SplitN(held.Value(), ".", 2)[1], "SECRETVALUE"} {
		if strings.Contains(out, secret) {
			t.Errorf("the log holds an opened value:\n%s", out)
		}
	}
}

func TestKeyCacheRetainDropsUnheld(t *testing.T) {
	t.Parallel()
	op := &imgOpener{}
	c := newImageKeyCache(op.open)
	a, b := imgNewKey(t), imgNewKey(t)
	ea, eb := imgEntry(a, "1"), imgEntry(b, "1")
	c.keys(imgRoute(ea, eb))
	c.retain(liveImageKeyIDs([]registry.Route{imgRoute(eb), {Host: "plain.example.com", Account: "abc", App: "plain"}}))
	if len(c.byID) != 1 {
		t.Fatalf("the cache holds %d envelopes, want the one a row holds", len(c.byID))
	}
	imgRequireKids(t, c.keys(imgRoute(eb)), b)
	if n := op.count(eb.Sealed); n != 1 {
		t.Errorf("the retained envelope opened %d times, want once", n)
	}
	// Dropped while a row still holds it: opened again, not refused.
	imgRequireKids(t, c.keys(imgRoute(ea)), a)
	if n := op.count(ea.Sealed); n != 2 {
		t.Errorf("the dropped envelope opened %d times, want twice", n)
	}
	c.retain(nil)
	if len(c.byID) != 0 {
		t.Errorf("retain(nil) left %d", len(c.byID))
	}
}

func TestAuthoriseTable(t *testing.T) {
	t.Parallel()
	cur, prev, retired := imgNewKey(t), imgNewKey(t), imgNewKey(t)
	keys := []imageurl.Key{cur, prev}
	sizes := []int{48, 80}
	parse := func(s string) imageurl.Options {
		o, err := imageurl.ParseOptions(s)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	// Signed for other options: the mac is valid, for w=81.
	moved := parse("w=80,h=80,fit=cover")
	moved.Sig = imageurl.Sign(cur, "w=81", imgTestSource, "")
	for _, c := range []struct {
		name       string
		o          imageurl.Options
		source     string
		query      string
		sizes      []int
		keys       []imageurl.Key
		signed, ok bool
	}{
		{"declared, unsigned", parse("w=80,h=80,fit=cover"), imgTestSource, "", sizes, keys, false, true},
		{"declared, unsigned, no keys", parse("w=80"), imgTestSource, "v=1", sizes, nil, false, true},
		{"undeclared, unsigned", parse("w=81"), imgTestSource, "", sizes, keys, false, false},
		{"quality, unsigned", parse("w=80,q=50"), imgTestSource, "", sizes, keys, false, false},
		{"no sizes, unsigned", parse("w=80"), imgTestSource, "", nil, keys, false, false},
		{"odd size, current key", imgSigned(t, cur, "w=81,q=50,f=png"), imgTestSource, "", sizes, keys, true, true},
		{"odd size, previous key", imgSigned(t, prev, "w=81"), imgTestSource, "", sizes, keys, true, true},
		{"signed, no sizes", imgSigned(t, cur, "w=81"), imgTestSource, "", nil, keys, true, true},
		{"odd size, retired key", imgSigned(t, retired, "w=81"), imgTestSource, "", sizes, keys, false, false},
		{"declared, retired key", imgSigned(t, retired, "w=80"), imgTestSource, "", sizes, keys, false, false},
		{"declared, no keys", imgSigned(t, cur, "w=80"), imgTestSource, "", sizes, nil, false, false},
		{"declared, signed for other options", moved, imgTestSource, "", sizes, keys, false, false},
		{"another source", imgSigned(t, cur, "w=80"), "/media/b.jpg", "", sizes, keys, false, false},
		{"another query", imgSigned(t, cur, "w=80"), imgTestSource, "v=2", sizes, keys, false, false},
	} {
		if signed, ok := authoriseImage(c.o, c.source, c.query, c.sizes, c.keys); signed != c.signed || ok != c.ok {
			t.Errorf("%s: (signed %v, ok %v), want (%v, %v)", c.name, signed, ok, c.signed, c.ok)
		}
	}
}

// TestRecreatedAppRefusesOldSignatures (spec §5): on a box that keeps
// running, an app deleted and made again under the same account and name
// takes none of the old app's signatures, its previous key's included.
func TestRecreatedAppRefusesOldSignatures(t *testing.T) {
	t.Parallel()
	op := &imgOpener{}
	c := newImageKeyCache(op.open)
	oldCur, oldPrev, fresh := imgNewKey(t), imgNewKey(t), imgNewKey(t)
	allowed := func(rt registry.Route, k imageurl.Key) bool {
		_, ok := authoriseImage(imgSigned(t, k, "w=81"), imgTestSource, "", nil, c.keys(rt))
		return ok
	}
	before := imgRoute(imgEntry(oldCur, "1"), imgEntry(oldPrev, "1"))
	if !allowed(before, oldCur) || !allowed(before, oldPrev) {
		t.Fatal("the old app's own signatures were refused")
	}
	for name, after := range map[string]registry.Route{
		"no key yet": imgRoute(), // also an app whose key was deleted
		"a new key":  imgRoute(imgEntry(fresh, "1")),
	} {
		if allowed(after, oldCur) || allowed(after, oldPrev) {
			t.Errorf("%s: the recreated app took an old signature", name)
		}
	}
	if !allowed(imgRoute(imgEntry(fresh, "1")), fresh) {
		t.Error("the recreated app's own signature was refused")
	}
}

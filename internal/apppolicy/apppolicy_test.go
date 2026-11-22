package apppolicy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func TestKeyShape(t *testing.T) {
	if got := Key("abc", "shop"); got != "control/app-policy/abc/shop.json" || got != release.AppPolicyKey("abc", "shop") {
		t.Fatalf("Key = %q, release.AppPolicyKey = %q", got, release.AppPolicyKey("abc", "shop"))
	}
	if Prefix != "control/app-policy/" {
		t.Fatalf("Prefix = %q", Prefix)
	}
}

func TestRoundTripAndCAS(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	pub, priv := newKey(t)

	if p, etag, err := Get(ctx, s, pub, "abc", "shop", testNow); p != nil || etag != "" || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Get on an empty store = %v, %q, %v; want nil, \"\", os.ErrNotExist", p, etag, err)
	}

	p := Policy{V: 1, Account: "abc", App: "shop", Revision: 1, SignedAt: testNow,
		EgressAllow: []string{"10.0.5.20"}, DefaultSize: "large"}
	etag1, err := PutIfMatchETag(ctx, s, priv, p, "")
	if err != nil || etag1 == "" {
		t.Fatalf("create: %q, %v", etag1, err)
	}
	if err := PutIfMatch(ctx, s, priv, p, ""); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("a second create: %v, want ErrCASConflict", err)
	}

	got, etag, err := Get(ctx, s, pub, "abc", "shop", testNow)
	if err != nil || etag != etag1 {
		t.Fatalf("Get = %v, %q, %v; want etag %q", got, etag, err, etag1)
	}
	samePolicy(t, *got, p)

	p2 := p
	p2.Revision, p2.DefaultSize = 2, "xlarge"
	if err := PutIfMatch(ctx, s, priv, p2, etag1); err != nil {
		t.Fatalf("replace at etag1: %v", err)
	}
	p3 := p2
	p3.Revision = 3
	if err := PutIfMatch(ctx, s, priv, p3, etag1); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("replace at a stale etag: %v, want ErrCASConflict", err)
	}

	if err := Delete(ctx, s, "abc", "shop"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Get(ctx, s, pub, "abc", "shop", testNow); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Get after Delete: %v, want os.ErrNotExist", err)
	}
	if err := Delete(ctx, s, "abc", "shop"); err != nil {
		t.Fatalf("a second Delete: %v", err)
	}
}

func TestValidate(t *testing.T) {
	t0 := testNow
	for _, p := range []Policy{
		{V: 1},
		{V: 1, AppID: "x", EgressAllow: []string{"10.0.5.20", "fd00:5::20"}, DefaultSize: "small",
			Sizes: map[string]SizeOverride{"shop-a.example.com": {"xlarge", t0}}},
		// Prefixes in their stored form and decision 6's order: address,
		// then prefix length, so a prefix sorts before its own first address.
		{V: 1, EgressAllow: []string{"10.0.5.20", "10.0.64.0/20", "10.0.64.0", "fd00:5::/64", "fd00:5::20"}},
	} {
		if err := p.Validate(); err != nil {
			t.Errorf("Validate(%+v) = %v", p, err)
		}
	}

	nine := make([]string, 9)
	for i := range nine {
		nine[i] = fmt.Sprintf("10.0.5.%d", 20+i)
	}
	for name, p := range map[string]Policy{
		"v 0":                     {V: 0},
		"v 2":                     {V: 2},
		"default medium":          {V: 1, DefaultSize: "medium"},
		"size default":            {V: 1, Sizes: map[string]SizeOverride{"shop-a.example.com": {"default", t0}}},
		"size zero created_at":    {V: 1, Sizes: map[string]SizeOverride{"shop-a.example.com": {"xlarge", time.Time{}}}},
		"size host upper case":    {V: 1, Sizes: map[string]SizeOverride{"Shop-A.example.com": {"xlarge", t0}}},
		"size host path":          {V: 1, Sizes: map[string]SizeOverride{"../x": {"xlarge", t0}}},
		"nine allows":             {V: 1, EgressAllow: nine},
		"unsorted allows":         {V: 1, EgressAllow: []string{"fd00:5::20", "10.0.5.20"}},
		"duplicate allows":        {V: 1, EgressAllow: []string{"10.0.5.20", "10.0.5.20"}},
		"allow with a port":       {V: 1, EgressAllow: []string{"10.0.5.20:80"}},
		"allow not in canon form": {V: 1, EgressAllow: []string{"::ffff:10.0.5.20"}},
		"single stored as /32":    {V: 1, EgressAllow: []string{"10.0.5.20/32"}},
		"single stored as /128":   {V: 1, EgressAllow: []string{"fd00:5::20/128"}},
		"prefix with host bits":   {V: 1, EgressAllow: []string{"10.0.64.5/20"}},
		"prefix not canonical":    {V: 1, EgressAllow: []string{"fd00:5:0::/64"}},
		"prefix with space":       {V: 1, EgressAllow: []string{" 10.0.64.0/20"}},
		"prefix after its first":  {V: 1, EgressAllow: []string{"10.0.64.0", "10.0.64.0/20"}},
		"duplicate prefixes":      {V: 1, EgressAllow: []string{"10.0.64.0/20", "10.0.64.0/20"}},
		"prefix too wide":         {V: 1, EgressAllow: []string{"10.0.0.0/8"}},
		"prefix public":           {V: 1, EgressAllow: []string{"8.8.8.0/24"}},
		"prefix holds metadata":   {V: 1, EgressAllow: []string{"fd00:ec2::/48"}},
		"single public":           {V: 1, EgressAllow: []string{"8.8.8.8"}},
	} {
		if err := p.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: Validate = %v, want ErrInvalid", name, err)
		}
	}
}

func TestGetRefusesWhatItCannotVerifyButReturnsItsETag(t *testing.T) {
	ctx := context.Background()
	pub, priv := newKey(t)
	key := Key("abc", "shop")

	seed := func(t *testing.T, body []byte) (release.Store, string) {
		t.Helper()
		s := release.NewDirStore(t.TempDir())
		etag, err := s.Put(ctx, key, body, "")
		if err != nil {
			t.Fatal(err)
		}
		return s, etag
	}

	for name, body := range map[string][]byte{
		"malformed": []byte(`{`),
		"unsigned":  []byte(`{"v":1,"account":"abc","app":"shop","egress_allow":["10.0.5.20"]}`),
	} {
		s, want := seed(t, body)
		p, etag, err := Get(ctx, s, pub, "abc", "shop", testNow)
		if p != nil || etag == "" || etag != want || !errors.Is(err, ErrUnverifiable) {
			t.Fatalf("%s: Get = %v, %q, %v; want nil, %q, ErrUnverifiable", name, p, etag, err, want)
		}
	}

	old := p1(testNow.Add(-73 * time.Hour))
	oldWire := mustSign(t, priv, old)
	s, want := seed(t, oldWire)
	if p, etag, err := Get(ctx, s, pub, "abc", "shop", testNow); p != nil || etag != want || !errors.Is(err, ErrExpired) {
		t.Fatalf("expired: Get = %v, %q, %v; want nil, %q, ErrExpired", p, etag, err, want)
	}
	p, body, etag, err := GetForUpdate(ctx, s, pub, "abc", "shop")
	if err != nil || etag != want || string(body) != string(oldWire) {
		t.Fatalf("expired: GetForUpdate = %v, %q, %q, %v; want the stored bytes at %q", p, body, etag, err, want)
	}
	samePolicy(t, *p, old)

	other := p1(testNow)
	other.App = "other"
	otherWire := mustSign(t, priv, other)
	s, want = seed(t, otherWire)
	if p, etag, err := Get(ctx, s, pub, "abc", "shop", testNow); p != nil || etag != want || !errors.Is(err, ErrUnverifiable) {
		t.Fatalf("another app's record: Get = %v, %q, %v; want nil, %q, ErrUnverifiable", p, etag, err, want)
	}
	p, body, etag, err = GetForUpdate(ctx, s, pub, "abc", "shop")
	if p != nil || etag != want || string(body) != string(otherWire) || !errors.Is(err, ErrUnverifiable) {
		t.Fatalf("another app's record: GetForUpdate = %v, %q, %q, %v; want nil, the bytes, %q, ErrUnverifiable", p, body, etag, err, want)
	}
}

func TestGetPassesStoreErrorsThrough(t *testing.T) {
	ctx := context.Background()
	pub, _ := newKey(t)
	s := failingStore{Store: release.NewDirStore(t.TempDir()), err: fmt.Errorf("door: %w", release.ErrRefused)}
	if p, etag, err := Get(ctx, s, pub, "abc", "shop", testNow); p != nil || etag != "" || !errors.Is(err, release.ErrRefused) || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Get = %v, %q, %v; want nil, \"\", ErrRefused", p, etag, err)
	}
	if p, body, etag, err := GetForUpdate(ctx, s, pub, "abc", "shop"); p != nil || body != nil || etag != "" || !errors.Is(err, release.ErrRefused) {
		t.Fatalf("GetForUpdate = %v, %q, %q, %v; want ErrRefused", p, body, etag, err)
	}
}

func TestSizeForHonoursTheBinding(t *testing.T) {
	t0 := time.Now()
	t1 := t0.Add(time.Hour)
	p := &Policy{V: 1, DefaultSize: "large", Sizes: map[string]SizeOverride{"shop-a.example.com": {"xlarge", t0}}}
	if got := p.SizeFor("shop-a.example.com", t0); got != "xlarge" {
		t.Fatalf("bound host: %q, want xlarge", got)
	}
	if got := p.SizeFor("shop-a.example.com", t0.Add(time.Second)); got != "large" {
		t.Fatalf("recreated host: %q, want large", got)
	}
	if got := p.SizeFor("shop-b.example.com", t1); got != "large" {
		t.Fatalf("other host: %q, want large", got)
	}
	if got := (&Policy{V: 1}).SizeFor("shop-a.example.com", t0); got != "" {
		t.Fatalf("no sizes: %q, want \"\"", got)
	}
	var nilp *Policy
	if got := nilp.SizeFor("shop-a.example.com", t0); got != "" {
		t.Fatalf("nil policy SizeFor: %q", got)
	}
	if got := nilp.EgressColumn(); got != "" {
		t.Fatalf("nil policy EgressColumn: %q", got)
	}
	if got := (&Policy{EgressAllow: []string{"10.0.5.20", "fd00:5::20"}}).EgressColumn(); got != "10.0.5.20 fd00:5::20" {
		t.Fatalf("EgressColumn = %q", got)
	}

	// The record's time arrives through JSON (the registry, the policy):
	// the monotonic reading and the location are gone, the instant is not.
	b, err := json.Marshal(t0)
	if err != nil {
		t.Fatal(err)
	}
	var parsed time.Time
	if err := json.Unmarshal(b, &parsed); err != nil {
		t.Fatal(err)
	}
	if got := p.SizeFor("shop-a.example.com", parsed); got != "xlarge" {
		t.Fatalf("after a JSON round trip: %q, want xlarge", got)
	}
	wire, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var back Policy
	if err := json.Unmarshal(wire, &back); err != nil {
		t.Fatal(err)
	}
	if got := back.SizeFor("shop-a.example.com", t0); got != "xlarge" {
		t.Fatalf("a policy after a JSON round trip: %q, want xlarge", got)
	}
}

func TestPresentListsPolicies(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	_, priv := newKey(t)
	for _, app := range []string{"shop", "web"} {
		p := p1(testNow)
		p.App = app
		if err := PutIfMatch(ctx, s, priv, p, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Put(ctx, "control/door-keys/abc/shop.json", []byte("{}"), ""); err != nil {
		t.Fatal(err)
	}
	got, err := Present(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{Key("abc", "shop"): true, Key("abc", "web"): true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Present = %v, want %v", got, want)
	}
}

// countingStore counts Get and ListETags and forwards ETagLister.
type countingStore struct {
	release.Store
	gets, listETags int
}

func (c *countingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.gets++
	return c.Store.Get(ctx, key)
}

func (c *countingStore) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	c.listETags++
	return c.Store.(release.ETagLister).ListETags(ctx, prefix)
}

// plainStore hides every optional interface of the store it wraps.
type plainStore struct{ release.Store }

// failingStore answers every Get with err.
type failingStore struct {
	release.Store
	err error
}

func (f failingStore) Get(context.Context, string) ([]byte, string, error) { return nil, "", f.err }

func TestListETagsIsOneListing(t *testing.T) {
	ctx := context.Background()
	dir := release.NewDirStore(t.TempDir())
	pub, priv := newKey(t)
	for _, app := range []string{"shop", "web"} {
		p := p1(testNow)
		p.App = app
		if err := PutIfMatch(ctx, dir, priv, p, ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, stray := range []string{"control/app-policy/abc/x.txt", "control/app-policy/abc/shop.json.bak",
		"control/app-policy/AB/shop.json", "control/app-policy/abc/sub/shop.json", "control/app-policy-lease/lock.json"} {
		if _, err := dir.Put(ctx, stray, []byte("{}"), ""); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]string{}
	for _, app := range []string{"shop", "web"} {
		_, etag, err := Get(ctx, dir, pub, "abc", app, testNow)
		if err != nil {
			t.Fatal(err)
		}
		want["abc/"+app] = etag
	}

	c := &countingStore{Store: dir}
	got, err := ListETags(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ListETags = %v, want %v", got, want)
	}
	if c.listETags != 1 || c.gets != 0 {
		t.Fatalf("ListETags made %d listings and %d gets, want 1 and 0", c.listETags, c.gets)
	}

	if got, err := ListETags(ctx, plainStore{dir}); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("a store without ETagLister: %v, %v; want ErrUnsupported", got, err)
	}
}

func TestPolicyJSONTags(t *testing.T) {
	// The record's wire keys are the pinned JSON tags, empty fields omitted.
	b, err := json.Marshal(Policy{V: 1, Account: "abc", App: "shop", Revision: 1, SignedAt: testNow, AppID: "x",
		EgressAllow: []string{"10.0.5.20"}, DefaultSize: "large",
		Sizes: map[string]SizeOverride{"shop-a.example.com": {"xlarge", testNow}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{`"v":`, `"account":`, `"app":`, `"revision":`, `"signed_at":`, `"app_id":`,
		`"egress_allow":`, `"default_size":`, `"sizes":`, `"size":`, `"created_at":`} {
		if !strings.Contains(string(b), k) {
			t.Errorf("%s lacks %s", b, k)
		}
	}
	b, _ = json.Marshal(Policy{V: 1})
	for _, k := range []string{"app_id", "egress_allow", "default_size", "sizes"} {
		if strings.Contains(string(b), k) {
			t.Errorf("an empty %s is written: %s", k, b)
		}
	}
}

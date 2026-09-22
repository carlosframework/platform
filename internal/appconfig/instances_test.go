package appconfig

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// putInstanceRaw writes an instance-layer object without going through the
// package's own writer, which does not exist until task 2. Tests in this
// file that only READ the layer use it, so task 1 can be verified on its
// own.
func putInstanceRaw(t *testing.T, ctx context.Context, s release.Store, acct, app, host string, m *Manifest) string {
	t.Helper()
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatalf("marshal instance manifest: %v", err)
	}
	etag, err := s.Put(ctx, InstanceConfigKey(acct, app, host), body, "")
	if err != nil {
		t.Fatalf("put instance manifest: %v", err)
	}
	return etag
}

// The layer sits under the app's own prefix, beside config.json and
// environments/, so release.PurgeApp's prefix sweep reaches it and a purged
// app leaves no instance overlay behind holding sealed secrets.
func TestInstanceConfigKeysSitUnderTheAppsOwnPrefix(t *testing.T) {
	if got, want := InstancesConfigPrefix("bab", "titogo"), "apps/bab/titogo/instances-config/"; got != want {
		t.Fatalf("InstancesConfigPrefix = %q, want %q", got, want)
	}
	if got, want := InstanceConfigKey("bab", "titogo", "book.customer.example.com"),
		"apps/bab/titogo/instances-config/book.customer.example.com.json"; got != want {
		t.Fatalf("InstanceConfigKey = %q, want %q", got, want)
	}
}

// A host becomes a bucket key segment here, so the one gate every caller
// passes through is where a separator, a traversal or an empty name is
// refused. The shape is a bare lowercase hostname, the same thing a route
// row's Host column holds and the same thing sync.go's own path guard
// (rt.Host != filepath.Base(rt.Host)) already insists on before it derives
// a file name from one.
func TestValidInstanceHostRefusesAnythingThatIsNotABareHost(t *testing.T) {
	for _, bad := range []string{
		"", ".", "..", "a/b", "../etc", "Book.example.com", "book..example.com",
		"-lead.example.com", "trail-.example.com", "book.example.com/",
		strings.Repeat("a", 254),
	} {
		if ValidInstanceHost(bad) {
			t.Errorf("ValidInstanceHost(%q) = true", bad)
		}
	}
	for _, good := range []string{"book.customer.example.com", "inst1", "a-b.c-d.example.com", "127-0-0-1.example.com"} {
		if !ValidInstanceHost(good) {
			t.Errorf("ValidInstanceHost(%q) = false", good)
		}
	}
}

// The reader answers three ways, and the caller needs all three apart: a
// manifest and the etag it was read at, "no object" without an error (an
// instance with no overlay is the normal case, not a fault), and an error
// for anything else. The etag is what the delivery ack carries (design §6.5),
// so a read that dropped it would leave the agent unable to say which
// version of the layer it rendered.
func TestLoadInstanceConfigReadsTheLayerAndItsETag(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())

	m, etag, found, err := LoadInstanceConfig(ctx, s, "bab", "titogo", "book.customer.example.com")
	if err != nil || found || m != nil || etag != "" {
		t.Fatalf("absent overlay = %+v %q %v %v, want (nil, \"\", false, nil)", m, etag, found, err)
	}

	want := putInstanceRaw(t, ctx, s, "bab", "titogo", "book.customer.example.com",
		&Manifest{Schema: 1, App: "titogo", Vars: map[string]Var{"TENANT_SMTP_USER": {Kind: "env", Value: "book"}}})
	m, etag, found, err = LoadInstanceConfig(ctx, s, "bab", "titogo", "book.customer.example.com")
	if err != nil || !found || m == nil {
		t.Fatalf("present overlay = %+v %v %v", m, found, err)
	}
	if etag == "" || etag != want {
		t.Fatalf("etag = %q, want the object's own %q", etag, want)
	}
	if m.Vars["TENANT_SMTP_USER"].Value != "book" {
		t.Fatalf("overlay lost its var: %+v", m.Vars)
	}

	// The same newer-schema refusal every other bundle read makes: acting on
	// a manifest whose unknown fields json.Unmarshal has already dropped
	// would silently discard whatever they meant.
	putInstanceRaw(t, ctx, s, "bab", "titogo", "newer.example.com", &Manifest{Schema: 2, App: "titogo"})
	if _, _, _, err := LoadInstanceConfig(ctx, s, "bab", "titogo", "newer.example.com"); err == nil {
		t.Fatal("a schema-2 overlay was accepted, want a refusal naming the upgrade")
	}

	// A host that is not a bare hostname never reaches the bucket at all.
	if _, _, _, err := LoadInstanceConfig(ctx, s, "bab", "titogo", "../config"); err == nil {
		t.Fatal("LoadInstanceConfig accepted a traversal host")
	}
}

// The write door. It returns the etag it wrote at, which is the whole
// mechanism behind the delivery check (design §6.5): the caller keeps that
// string and compares it with what an agent's ack says it rendered.
func TestApplyInstanceWritesTheLayerAndReturnsItsETag(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())

	removed, etag, err := ApplyInstance(ctx, s, "bab", "titogo", "book.customer.example.com",
		map[string]Var{"TENANT_SMTP_USER": {Kind: "env", Value: "book"}}, nil)
	if err != nil {
		t.Fatalf("ApplyInstance: %v", err)
	}
	if removed != 0 {
		t.Fatalf("removed = %d on a create, want 0", removed)
	}
	if etag == "" {
		t.Fatal("ApplyInstance returned an empty etag, so nothing can check delivery against it")
	}
	m, readETag, found, err := LoadInstanceConfig(ctx, s, "bab", "titogo", "book.customer.example.com")
	if err != nil || !found {
		t.Fatalf("LoadInstanceConfig after the write = %+v %v %v", m, found, err)
	}
	if readETag != etag {
		t.Fatalf("the reader saw etag %q, the writer returned %q — the delivery check compares these two", readETag, etag)
	}
	if m.Schema != 1 || m.App != "titogo" || m.Vars["TENANT_SMTP_USER"].Value != "book" {
		t.Fatalf("the written overlay is not a schema-1 manifest of this app: %+v", m)
	}

	// A second write moves the etag, which is what makes a stale ack
	// detectable at all.
	_, etag2, err := ApplyInstance(ctx, s, "bab", "titogo", "book.customer.example.com",
		map[string]Var{"TENANT_SMTP_USER": {Kind: "env", Value: "book2"}}, nil)
	if err != nil {
		t.Fatalf("ApplyInstance (second): %v", err)
	}
	if etag2 == etag {
		t.Fatalf("etag did not move on a changed write: %q", etag2)
	}

	// Unset reports how many of the keys were actually there, the same
	// contract every other bundle's unset has.
	removed, _, err = ApplyInstance(ctx, s, "bab", "titogo", "book.customer.example.com", nil,
		[]string{"TENANT_SMTP_USER", "NEVER_SET"})
	if err != nil || removed != 1 {
		t.Fatalf("unset = %d %v, want 1 and no error", removed, err)
	}

	// The var-name and var-value rules are the bundle's, not this layer's:
	// applyAt refuses before anything reaches the bucket.
	if _, _, err := ApplyInstance(ctx, s, "bab", "titogo", "book.customer.example.com",
		map[string]Var{"not a name": {Kind: "env", Value: "x"}}, nil); err == nil {
		t.Fatal("an invalid var name was accepted into the instance layer")
	}
	if _, _, err := ApplyInstance(ctx, s, "bab", "titogo", "../config", nil, nil); err == nil {
		t.Fatal("ApplyInstance accepted a traversal host")
	}
}

// An unset against an overlay that does not exist is refused rather than
// minting an empty one, the same refusal applyAt already makes for the
// other two bundles and for the same reason: an empty manifest that EXISTS
// means "configured, then fully unset" by this package's contract, which is
// a state the sweeps converge a file to.
func TestApplyInstanceRefusesUnsetOnlyAgainstAMissingOverlay(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	_, _, err := ApplyInstance(ctx, s, "bab", "titogo", "book.customer.example.com", nil, []string{"K"})
	if err == nil {
		t.Fatal("unsetting from a nonexistent overlay was turned into a create")
	}
	if !strings.Contains(err.Error(), "book.customer.example.com") {
		t.Fatalf("the refusal does not name the instance: %v", err)
	}
}

// Writing the layer bumps the app's generation object, the way
// SetExecDeliveryAt does. It has to: ConfigRouteFingerprints digests
// registry columns only (routefingerprint.go:58) and cannot see a
// bucket-side change, so without the bump an overlay would wait out the
// agent's hourly floor with nothing to signal it.
func TestWritingTheInstanceLayerBumpsTheGeneration(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	if err := SetEnv(ctx, s, "bab", "titogo", map[string]string{"LOG_LEVEL": "debug"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	genETag := func() string {
		t.Helper()
		_, etag, err := s.Get(ctx, GenKey("bab", "titogo"))
		if err != nil {
			t.Fatalf("read generation: %v", err)
		}
		return etag
	}
	before := genETag()
	if _, _, err := ApplyInstance(ctx, s, "bab", "titogo", "book.customer.example.com",
		map[string]Var{"TENANT_SMTP_USER": {Kind: "env", Value: "book"}}, nil); err != nil {
		t.Fatalf("ApplyInstance: %v", err)
	}
	afterWrite := genETag()
	if afterWrite == before {
		t.Fatal("writing the instance layer did not bump the generation, so the fast loop would never see it")
	}
	if err := DeleteInstanceConfig(ctx, s, "bab", "titogo", "book.customer.example.com"); err != nil {
		t.Fatalf("DeleteInstanceConfig: %v", err)
	}
	if genETag() == afterWrite {
		t.Fatal("removing the instance layer did not bump the generation, so the route would keep its last merge")
	}
	if _, _, found, err := LoadInstanceConfig(ctx, s, "bab", "titogo", "book.customer.example.com"); err != nil || found {
		t.Fatalf("the overlay survived its delete: found=%v err=%v", found, err)
	}
	// Deleting again is a no-op success, so a retried teardown converges.
	if err := DeleteInstanceConfig(ctx, s, "bab", "titogo", "book.customer.example.com"); err != nil {
		t.Fatalf("second DeleteInstanceConfig: %v", err)
	}
}

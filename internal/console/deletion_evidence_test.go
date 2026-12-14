package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// witnessDeletionEvidence checks, in every console fixture, the invariant
// the canary-retire guard rests on (#415): the console notes the deletion
// of an instance or sidecar record (noteRecordDeletion) before the delete
// reaches the bucket, whichever path deletes it. A delete the test itself
// makes (a frame in a _test.go file calls the store directly) is a delete
// behind the console's back and is not checked. A violation fails the test
// when it ends, naming the key and the console function that deleted it.
//
// It checks the hostname history's invariant there too (#1952,
// destroysEvidence): no record whose mark is missing goes while a history
// that has not passed its check still reads active.
func witnessDeletionEvidence(t *testing.T, srv *Server, rel release.Store) {
	t.Helper()
	ds, ok := rel.(*deletableStore)
	if !ok {
		return
	}
	var (
		mu         sync.Mutex
		done       bool
		violations []string
	)
	w := func(key string) {
		acct, app, ok := recordOwnerOfKey(key)
		if !ok {
			return
		}
		caller, console := deletingCaller()
		if !console {
			return
		}
		noted, evidence := witnessNoted(ds, acct, app), destroysEvidence(ds, key, nil)
		mu.Lock()
		defer mu.Unlock()
		if done {
			return
		}
		if !noted {
			violations = append(violations, key+" deleted by "+caller+" with no deletion evidence for "+acct+"/"+app)
		}
		if evidence {
			violations = append(violations, key+" deleted by "+caller+" with its mark missing and the history still active (#1952)")
		}
	}
	witnessServer(t, ds, srv)
	ds.witness.Store(&w)
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		done = true
		for _, v := range violations {
			t.Errorf("deletion evidence (#415): %s", v)
		}
	})
}

// destroysEvidence reports whether removing key's record, or writing its
// tombstone over it, would leave nothing to show that the hostname history
// lost its mark: a console over ds has not passed its start-up check, the
// stored mode is active, and the record may hold data and has no mark.
// record is the record's body, nil to read it.
func destroysEvidence(ds *deletableStore, key string, record []byte) bool {
	pending := false
	witnessServersMu.Lock()
	if v, ok := witnessServers.Load(ds); ok {
		for _, srv := range *v.(*[]*Server) {
			srv.hosts.mu.Lock()
			pending = pending || !srv.hosts.verified
			srv.hosts.mu.Unlock()
		}
	}
	witnessServersMu.Unlock()
	if !pending {
		return false
	}
	ctx := context.Background()
	if st, _, err := provision.ReadHostsState(ctx, ds.Store); err != nil || st.Mode != provision.HostsModeActive {
		return false
	}
	if record == nil {
		raw, _, err := ds.Store.Get(ctx, key)
		if err != nil {
			return false // nothing there to remove
		}
		record = raw
	}
	// An instance's hostname is its key's, whatever its body says.
	var body struct{ Host, Kind string }
	derr := json.Unmarshal(record, &body)
	parts := strings.Split(key, "/")
	instance := parts[3] == "instances"
	if instance {
		body.Host = strings.TrimSuffix(parts[4], ".json")
	}
	if used, err := provision.HostIsUsed(ctx, ds.Store, body.Host); err == nil && used && (instance || derr == nil) {
		return false
	}
	return !instance || derr != nil || body.Kind != "static" && body.Kind != "service"
}

// recordOwnerOfKey is the account and app of an instance or sidecar record
// key: apps/<acct>/<app>/{instances,sidecars}/<name>.json.
func recordOwnerOfKey(key string) (acct, app string, ok bool) {
	parts := strings.Split(key, "/")
	if len(parts) != 5 || parts[0] != "apps" || (parts[3] != "instances" && parts[3] != "sidecars") ||
		!strings.HasSuffix(parts[4], ".json") || parts[4] == ".json" {
		return "", "", false
	}
	return parts[1], parts[2], true
}

// witnessServers is every console a test built over a fixture's bucket:
// the fixture's own, and a second one (ltOn.restart) over the same bucket.
// A delete counts as noted when any of them noted its account and app,
// since the witness cannot tell which server made the delete.
var witnessServers sync.Map // *deletableStore -> *[]*Server, under witnessServersMu

var witnessServersMu sync.Mutex

// witnessServer adds srv to the servers rel's witness reads, until the
// test ends.
func witnessServer(t *testing.T, rel release.Store, srv *Server) {
	ds, ok := rel.(*deletableStore)
	if !ok {
		return
	}
	witnessServersMu.Lock()
	defer witnessServersMu.Unlock()
	v, _ := witnessServers.LoadOrStore(ds, &[]*Server{})
	list := v.(*[]*Server)
	*list = append(*list, srv)
	t.Cleanup(func() {
		witnessServersMu.Lock()
		defer witnessServersMu.Unlock()
		*list = slices.DeleteFunc(*list, func(x *Server) bool { return x == srv })
	})
}

// witnessNoted reports whether any console over ds noted a deletion of
// acct/app within the window.
func witnessNoted(ds *deletableStore, acct, app string) bool {
	witnessServersMu.Lock()
	defer witnessServersMu.Unlock()
	v, ok := witnessServers.Load(ds)
	if !ok {
		return false
	}
	for _, srv := range *v.(*[]*Server) {
		if srv.recentlyDeleted(acct, app, time.Now()) {
			return true
		}
	}
	return false
}

// deletingCaller walks the delete's stack, past the store doubles and any
// other package (release, provision, hostops), to the first frame in
// internal/console, and reports its function and whether it is console code.
// A _test.go frame reached first is the test deleting behind the console's
// back; a test wrapper's own Delete or DeleteIfMatch passes the console's
// delete on and is walked past.
func deletingCaller() (string, bool) {
	pcs := make([]uintptr, 64)
	n := runtime.Callers(3, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		switch {
		case strings.HasSuffix(f.File, "/internal/console/deletion_evidence_test.go"),
			strings.HasSuffix(f.File, "/internal/console/view_test.go"):
		case strings.HasSuffix(f.File, "_test.go") && isStoreMethod(f.Function):
			// A test's store wrapper passing the console's delete on.
		case strings.HasSuffix(f.File, "_test.go"):
			return f.Function, false
		case strings.Contains(f.File, "/internal/console/"):
			return f.Function, true
		}
		if !more {
			return "", false
		}
	}
}

// isStoreMethod reports whether fn is a delete method of some type (a
// test's wrapper around the fixture's bucket). Only the deletes: a
// wrapper's Get or List that deletes something is the test's own doing.
func isStoreMethod(fn string) bool {
	parts := strings.Split(fn[strings.LastIndex(fn, "/")+1:], ".")
	if len(parts) < 3 {
		return false // a plain function, not a method
	}
	switch parts[len(parts)-1] {
	case "Delete", "DeleteIfMatch":
		return true
	}
	return false
}

// lifetimeDetachedApp attaches ltDomain to shop as a first route with
// lifetimes on (a record of its own), ages every record past the window,
// forgets the console's deletion notes, checks the app reads as settled,
// then detaches the domain through the API door.
func lifetimeDetachedApp(t *testing.T) ltOn {
	t.Helper()
	l := newLtOn(t)
	l.fx.srv.cfg.Releases = ltModStore{l.bucket}
	ctx := context.Background()
	code, _, body := rawReq(t, http.MethodPost, domainsURL(l.fx, "bab", ltApp), l.operator,
		`{"host":"`+ltDomain+`","kind":"static","channel":"stable"}`)
	if code != http.StatusOK {
		t.Fatalf("attach = %d %s", code, body)
	}
	root := l.fx.rel.(*deletableStore).root
	old := time.Now().Add(-channelSettle - time.Minute)
	keys, err := l.fx.rel.List(ctx, provision.RecordsPrefix("bab", ltApp))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if err := os.Chtimes(filepath.Join(root, k), old, old); err != nil {
			t.Fatal(err)
		}
	}
	l.fx.srv.deletionsMu.Lock()
	l.fx.srv.deletions = nil
	l.fx.srv.deletionsMu.Unlock()
	if _, err := l.fx.srv.channelHosts(ctx, "bab", ltApp, "canary/x"); err != nil {
		t.Fatalf("fixture: a still app = %v", err)
	}
	if code, _, body := rawReq(t, http.MethodDelete, domainsURL(l.fx, "bab", ltApp)+"/"+ltDomain, l.operator, ""); code != http.StatusOK {
		t.Fatalf("detach = %d %s", code, body)
	}
	if raw, _ := rawOf(t, l.fx.rel, ltApp, ltDomain); raw != nil {
		t.Fatal("the record outlived the detach")
	}
	return l
}

// #415: a domain detach with lifetimes on removes its record through the
// lifetime retirement steps, not retireHostRecord. The canary-retire guard
// still waits out the window afterwards, with no audit row to lean on and
// nothing left in the bucket to date the deletion.
func TestRetireWaitsAfterLifetimeDetach(t *testing.T) {
	l := lifetimeDetachedApp(t)
	if _, err := l.fx.st.db.Exec(`DELETE FROM audit`); err != nil {
		t.Fatal(err)
	}
	_, err := l.fx.srv.channelHosts(context.Background(), "bab", ltApp, "canary/x")
	if !errorsIsUnsettled(err) || !strings.Contains(err.Error(), "deleted") {
		t.Fatalf("right after a lifetime detach = %v, want unsettled (deleted)", err)
	}
}

// #415: another console process over the same database has no notes in
// memory; the detach's audit row dates the deletion for it.
func TestRetireWaitsAfterLifetimeDetachOnAnotherConsole(t *testing.T) {
	l := lifetimeDetachedApp(t)
	srv := l.restart(t)
	srv.startedAt = time.Now().Add(-24 * time.Hour)
	_, err := srv.channelHosts(context.Background(), "bab", ltApp, "canary/x")
	if !errorsIsUnsettled(err) || !strings.Contains(err.Error(), "deleted") {
		t.Fatalf("a second console right after a lifetime detach = %v, want unsettled (deleted)", err)
	}
}

// ltModStore is the lifetimes bucket with the modification-time listing
// every production store offers, which the canary-retire guard needs.
type ltModStore struct{ *ltStore }

func (s ltModStore) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	ml, ok := s.ltStore.Store.(release.ModLister)
	if !ok {
		return nil, errors.New("ltModStore: the wrapped store has no ListMod")
	}
	return ml.ListMod(ctx, prefix)
}

// #415 review (Astra round 1, P2 1): the hourly trash sweep with lifetimes
// off purges an expired app's records through the release sweep; it notes
// the deletion first, like every other path.
func TestTrashSweepNotesTheRecordsItPurges(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	now := time.Now()
	rec := provision.Record{Schema: 1, Host: "one.kass.example.com", Slug: "one", App: "kass",
		Account: release.OpsAccount, Channel: "stable", CreatedAt: now.Add(-48 * time.Hour)}
	if err := provision.CreateRecord(ctx, fx.rel, rec); err != nil {
		t.Fatal(err)
	}
	if err := release.TrashApp(ctx, fx.rel, release.OpsAccount, "kass", "test", now.Add(-release.TrashCooloff-time.Hour)); err != nil {
		t.Fatal(err)
	}
	fx.srv.trashSweep(ctx, now)
	if _, _, err := fx.rel.Get(ctx, provision.RecordKey(release.OpsAccount, "kass", rec.Host)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the record after the sweep = %v, want it purged", err)
	}
	if !fx.srv.recentlyDeleted(release.OpsAccount, "kass", time.Now()) {
		t.Fatal("the sweep purged a record without noting the deletion")
	}
}

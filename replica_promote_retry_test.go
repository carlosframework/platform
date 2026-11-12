package main

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// dirSnapshot is every key in a local deployment bucket with its bytes.
func dirSnapshot(t *testing.T, s release.Store) map[string]string {
	t.Helper()
	keys, err := s.List(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, k := range keys {
		raw, _, err := s.Get(context.Background(), k)
		if err == nil {
			out[k] = string(raw)
		}
	}
	return out
}

// TestReplicaDirectPromoteRetry: direct-bucket `carlos promote --retry`
// refuses, writing nothing, when the channel has an instance with a copy
// assignment or a stateless replica deploy, and points at the console; it
// also refuses when any record of the app cannot be read. The same command
// still renews the pointer for a channel without one.
func TestReplicaDirectPromoteRetry(t *testing.T) {
	run, bucket := versioningCLI(t)
	if out, err := run("version", "target", "-app", "kass", "0.5.0"); err != nil {
		t.Fatalf("version target: %v\n%s", err, out)
	}
	if out, err := run("ship", "-app", "kass", versioningArtifact(t, "build one")); err != nil {
		t.Fatalf("ship: %v\n%s", err, out)
	}
	for _, ch := range []string{"edge", "beta"} {
		if out, err := run("promote", "-app", "kass", "0.5.0-1", ch); err != nil {
			t.Fatalf("promote %s: %v\n%s", ch, err, out)
		}
	}
	store := release.NewDirStore(bucket)
	ctx := provision.WithRecordSequence(context.Background())
	put := func(host string, f func(*provision.Record)) {
		t.Helper()
		rec := provision.Record{Schema: 1, Account: release.OpsAccount, App: "kass", Host: host, Slug: strings.SplitN(host, ".", 2)[0], Channel: "edge", CreatedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
		if err := provision.CreateRecord(ctx, store, rec); err != nil {
			t.Fatal(err)
		}
		key := provision.RecordKey(release.OpsAccount, "kass", host)
		raw, etag, err := store.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &rec); err != nil {
			t.Fatal(err)
		}
		f(&rec)
		raw, _ = json.Marshal(rec)
		if _, err := store.Put(ctx, key, raw, etag); err != nil {
			t.Fatal(err)
		}
	}
	put("a.kass.example.com", func(r *provision.Record) {
		r.ReplicaDeploy = &replicas.Deploy{ID: "deploy-a", Target: replicas.Build{Version: "0.5.0-1", Digest: "canonical"}, Phase: "failed", Term: "t", Revision: 3}
	})
	put("b.kass.example.com", func(r *provision.Record) {
		r.ReplicaAssignment = &replicas.Assignment{Revision: 1, Desired: 1, Boxes: []string{"pi-1"}}
	})
	for _, refused := range []string{"a.kass.example.com", "b.kass.example.com"} {
		before := dirSnapshot(t, store)
		out, err := run("promote", "-app", "kass", "-retry", "0.5.0-1", "edge")
		if err == nil || !strings.Contains(out, "retry it through the console: carlos instances retry <host>") {
			t.Fatalf("%s: direct retry was not refused: %v\n%s", refused, err, out)
		}
		if !reflect.DeepEqual(dirSnapshot(t, store), before) {
			t.Fatalf("%s: a refused retry wrote", refused)
		}
		if err := store.Delete(ctx, provision.RecordKey(release.OpsAccount, "kass", refused)); err != nil {
			t.Fatal(err)
		}
	}
	// A record that cannot be read could be a replicated one: refused, on
	// any channel, with nothing written.
	corrupt := provision.RecordKey(release.OpsAccount, "kass", "c.kass.example.com")
	if _, err := store.Put(ctx, corrupt, []byte("{not a record"), ""); err != nil {
		t.Fatal(err)
	}
	before := dirSnapshot(t, store)
	out, err := run("promote", "-app", "kass", "-retry", "0.5.0-1", "beta")
	if err == nil || !strings.Contains(out, "an instance record could not be read, so nothing was retried") {
		t.Fatalf("unreadable record: %v\n%s", err, out)
	}
	if !reflect.DeepEqual(dirSnapshot(t, store), before) {
		t.Fatal("a refused retry wrote")
	}
	if err := store.Delete(ctx, corrupt); err != nil {
		t.Fatal(err)
	}
	// beta has no replicated instance: the direct retry renews as before.
	if out, err := run("promote", "-app", "kass", "-retry", "0.5.0-1", "beta"); err != nil {
		t.Fatalf("plain retry: %v\n%s", err, out)
	}
}

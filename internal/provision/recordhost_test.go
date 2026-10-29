package provision

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// recordHostStore is a bucket-shaped store (so the walk takes the per-app
// listings production takes) that records every Get and can fail one Get
// or one List.
type recordHostStore struct {
	*bucketShaped
	mu       sync.Mutex
	gets     []string
	failGet  string
	failList string
}

func (s *recordHostStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	s.gets = append(s.gets, key)
	s.mu.Unlock()
	if key == s.failGet {
		return nil, "", errors.New("get refused")
	}
	return s.bucketShaped.Get(ctx, key)
}

func (s *recordHostStore) List(ctx context.Context, prefix string) ([]string, error) {
	if prefix == s.failList {
		return nil, errors.New("list refused")
	}
	return s.bucketShaped.List(ctx, prefix)
}

// TestRecordHostDeclared: the walk finds a record key at the host under any
// known account, reading keys only (never a record body), and is strict:
// an account manifest that does not read and an app listing that fails are
// errors, never "not declared".
func TestRecordHostDeclared(t *testing.T) {
	d := dirStore(t)
	mine := writeAccountManifest(t, d, acctID, "Mine")
	theirs := writeAccountManifest(t, d, acctID+1, "Theirs")
	for _, k := range []string{
		"apps/" + mine + "/shop/instances/shop-ie.example.net.json",
		"apps/" + theirs + "/blog/instances/taken.example.com.json",
		"apps/" + theirs + "/blog/instances.json",
		"apps/" + theirs + "/blog/logs/2026/10/29/taken.example.com.json",
		// An account with no manifest: invisible, as to every reader.
		"apps/zzzz/ghost/instances/ghost.example.com.json",
	} {
		if _, err := d.Put(ctx, k, []byte(`{}`), ""); err != nil {
			t.Fatal(err)
		}
	}
	s := &recordHostStore{bucketShaped: &bucketShaped{Store: d}}

	for host, want := range map[string]bool{
		"taken.example.com":   true, // another account's record
		"shop-ie.example.net": true, // the caller's own
		"free.example.com":    false,
		"ghost.example.com":   false,
		"blog":                false, // the manifest is not a record
	} {
		got, err := RecordHostDeclared(ctx, s, host)
		if err != nil || got != want {
			t.Errorf("RecordHostDeclared(%s) = %v, %v; want %v, nil", host, got, err, want)
		}
	}
	for _, k := range s.gets {
		if strings.Contains(k, "/instances/") {
			t.Errorf("the walk read %s; it reads keys only", k)
		}
	}
	if s.listedAllOfApps() {
		t.Error("the walk listed all of apps/ on a bucket-shaped store")
	}

	// An account manifest that does not read.
	s.failGet = "accounts/" + theirs + "/account.json"
	if got, err := RecordHostDeclared(ctx, s, "free.example.com"); err == nil {
		t.Errorf("a manifest that does not read = %v, nil; want an error", got)
	}
	s.failGet = ""

	// One app's listing fails: a partial walk is an error.
	s.failList = "apps/" + theirs + "/blog/instances/"
	if got, err := RecordHostDeclared(ctx, s, "free.example.com"); err == nil {
		t.Errorf("a failed app listing = %v, nil; want an error", got)
	}
	s.failList = ""

	// One account's app directories fail to list.
	s.bucketShaped.failDirs = "apps/" + theirs + "/"
	if got, err := RecordHostDeclared(ctx, s, "free.example.com"); err == nil {
		t.Errorf("a failed account listing = %v, nil; want an error", got)
	}
	s.bucketShaped.failDirs = ""

	// The accounts listing itself fails.
	s.failList = "accounts/"
	if got, err := RecordHostDeclared(ctx, s, "free.example.com"); err == nil {
		t.Errorf("a failed accounts listing = %v, nil; want an error", got)
	}
	s.failList = ""

	// A store that is not bucket-shaped is walked through the apps/
	// listing, with the same answers.
	if got, err := RecordHostDeclared(ctx, release.Store(d), "taken.example.com"); err != nil || !got {
		t.Errorf("on a plain store = %v, %v; want true, nil", got, err)
	}
}

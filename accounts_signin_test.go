package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// unreadableRecordStore fails the reads named of app bab/myapp's records.
type unreadableRecordStore struct {
	release.Store
	list, get bool
}

var errUnreadableRecord = errors.New("simulated unreadable record")

func (u unreadableRecordStore) List(ctx context.Context, prefix string) ([]string, error) {
	if u.list {
		return nil, errUnreadableRecord
	}
	return u.Store.List(ctx, prefix)
}

func (u unreadableRecordStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if u.get && provision.IsRecordKey(key) {
		return nil, "", errUnreadableRecord
	}
	return u.Store.Get(ctx, key)
}

// TestSigninHeadlessTrashRefused: headless `carlos apps delete` writes the
// trash marker itself, with no console to refuse it. An app with a record
// carrying signin gets the refusal and no marker, and so does one whose
// records cannot be read; with the gate gone from the record it is trashed.
func TestSigninHeadlessTrashRefused(t *testing.T) {
	store, _, pub := newHeadlessTestStore(t)
	ctx := context.Background()
	put := func(host, extra string) {
		t.Helper()
		key := provision.RecordKey("bab", "myapp", host)
		_, etag, err := store.Get(ctx, key)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if _, err := store.Put(ctx, key, []byte(`{"schema":1,"host":"`+host+`","app":"myapp","account":"bab"`+extra+`}`), etag); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(what string, st release.Store, want string) {
		t.Helper()
		if _, err := headlessTrash(ctx, st, pub, "bab", "myapp", time.Now()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", what, err, want)
		}
		if tomb, err := release.ReadAppTombstone(ctx, store, "bab", "myapp"); err != nil || tomb != nil {
			t.Fatalf("%s: a marker was written: %+v %v", what, tomb, err)
		}
	}
	put("a.example.com", "")
	put("myapp.bab.oncarlos.com", `,"signin":{"console":"https://console.test","gid":"g1"}`)
	refused("a gated record", store, "bab/myapp has a sign-in gate: turn the sign-in gate off first")
	put("myapp.bab.oncarlos.com", "")
	refused("an unreadable list", unreadableRecordStore{Store: store, list: true}, errUnreadableRecord.Error())
	refused("an unreadable record", unreadableRecordStore{Store: store, get: true}, errUnreadableRecord.Error())
	nullKey := provision.RecordKey("bab", "myapp", "null.example.com")
	nullTag, err := store.Put(ctx, nullKey, []byte("null"), "")
	if err != nil {
		t.Fatal(err)
	}
	refused("a null record", store, "a sign-in gate cannot be ruled out")
	if err := release.DeleteIfMatch(ctx, store, nullKey, nullTag); err != nil {
		t.Fatal(err)
	}
	if _, err := headlessTrash(ctx, store, pub, "bab", "myapp", time.Now()); err != nil {
		t.Fatalf("with no gate: %v", err)
	}
}

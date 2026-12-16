package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// TestSigninAccountsMigrateRefused: `carlos accounts migrate` of a plan
// whose records include one carrying signin exits non-zero with the
// refusal on stderr before any destination write, claims on and off, dry
// run or not; and still does when the destination already holds identical
// bytes of the plan's other record (the refusal is never "already
// copied"). Through the built binary: a refusal exits by log.Fatal.
func TestSigninAccountsMigrateRefused(t *testing.T) {
	gated := `{"schema":1,"host":"demo.` + release.OpsAccount + `.oncarlos.com","slug":"demo","app":"demo","account":"` + release.OpsAccount + `","channel":"stable","kind":"static","created_at":"2026-10-26T09:00:00Z","signin":{"console":"https://console.test","gid":"g1"}}`
	for _, claims := range []string{"", "1"} {
		for _, c := range []struct{ name, body, want string }{
			{"gated", gated, "turn the sign-in gate off first"},
			{"null", "null", "a sign-in gate cannot be ruled out"},
			{"corrupt", `{"schema":1,"signin":`, "a sign-in gate cannot be ruled out"},
		} {
			t.Run("claims="+claims+"/"+c.name, func(t *testing.T) { signinMigrateRefused(t, claims, []byte(c.body), c.want) })
		}
	}
}

func signinMigrateRefused(t *testing.T, claims string, refusedBody []byte, want string) {
	tmp := t.TempDir()
	carlosBin := sharedCarlos(t)
	storeDir := filepath.Join(tmp, "store")
	regPath := filepath.Join(tmp, "registry.db")
	store := release.NewDirStore(storeDir)
	ctx := context.Background()
	seed, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := release.ParseSigningKey(seed, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	// A multi-object plan: the release, its artifact and its channel
	// pointer, and two records, one the migration must refuse.
	m := release.Manifest{Schema: 1, App: "demo", Version: "v1", Kind: "static",
		Artifacts: map[string]release.Artifact{"static": {File: "site.tar.gz"}}}
	if err := release.Ship(ctx, store, release.OpsAccount, m, map[string][]byte{"static": []byte("site bytes")}); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(ctx, store, priv, release.OpsAccount, "demo", "stable", "v1"); err != nil {
		t.Fatal(err)
	}
	plainKey := provision.RecordKey(release.OpsAccount, "demo", "site.example.com")
	plainBody := []byte(`{"schema":1,"host":"site.example.com","slug":"site","app":"demo","account":"` + release.OpsAccount + `","channel":"stable","kind":"static","created_at":"2026-10-26T09:00:00Z"}`)
	gatedHost := "demo." + release.OpsAccount + ".oncarlos.com"
	for key, body := range map[string][]byte{plainKey: plainBody, provision.RecordKey(release.OpsAccount, "demo", gatedHost): refusedBody} {
		if _, err := store.Put(ctx, key, body, ""); err != nil {
			t.Fatal(err)
		}
	}
	env := carlosTestEnv(t, "CARLOS_DEPLOYMENT_DIR="+storeDir, "CARLOS_RELEASE_PUBKEY="+pubB64,
		"CARLOS_RELEASE_KEY="+seed, "HOME="+tmp, "CARLOS_CONSOLE=", "CARLOS_DESTINATION=", "CARLOS_HOST_CLAIM="+claims)
	run := func(args ...string) (stdout, stderr string, err error) {
		t.Helper()
		cmd := exec.Command(carlosBin, args...)
		cmd.Env = env
		cmd.Dir = tmp
		var o, e strings.Builder
		cmd.Stdout, cmd.Stderr = &o, &e
		err = cmd.Run()
		return o.String(), e.String(), err
	}
	out, errOut, err := run("accounts", "create", "-registry", regPath, "-name", "kass", "-owner", "paul@keymail.dev")
	if err != nil {
		t.Fatalf("accounts create: %v\n%s%s", err, out, errOut)
	}
	sqid := regexp.MustCompile(`(?m)^\s*sqid:\s*(\S+)`).FindStringSubmatch(out)[1]
	dst := release.AppPrefix(sqid, "demo")
	migrate := func(wantKeys []string) {
		t.Helper()
		for _, dry := range []bool{true, false} {
			args := []string{"accounts", "migrate", "-registry", regPath, "-app", "demo", "-to", sqid}
			if dry {
				args = append(args, "-dry-run")
			}
			out, errOut, err := run(args...)
			if err == nil || !strings.Contains(errOut, want) {
				t.Fatalf("migrate (dry run %v): %v\nstdout: %s\nstderr: %s", dry, err, out, errOut)
			}
			keys, err := store.List(ctx, dst)
			if err != nil || strings.Join(keys, ",") != strings.Join(wantKeys, ",") {
				t.Fatalf("destination after the refusal = %v %v, want %v", keys, err, wantKeys)
			}
		}
	}
	migrate(nil)
	// The other record's identical copy already at the destination: still
	// refused, and nothing else written.
	destPlain := provision.RecordKey(sqid, "demo", "site.example.com")
	if _, err := store.Put(ctx, destPlain, plainBody, ""); err != nil {
		t.Fatal(err)
	}
	migrate([]string{destPlain})
}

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

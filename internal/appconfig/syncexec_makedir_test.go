package appconfig

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// MakeInstanceDir is the option of the pass a wake runs before it plans: a
// nested row with a bundle to write and no instance directory gets the
// directory, with the mode the activator's prepare gives it, and its file.
// The same pass without the option names the row and leaves the directory
// to the activator, as every other pass does. Nothing is restarted or
// acknowledged twice for the write that needed a second try.
func TestSyncExecMakeInstanceDirWritesANestedRowWithNoDirectory(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	if err := SetEnv(ctx, s, "bab", "eleven", map[string]string{"LOG_LEVEL": "debug"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	host := "inst.example.com"
	if err := reg.Upsert(registry.Route{
		Host: host, Kind: "instance", App: "eleven", Account: "bab",
		Status: "ready", DBPath: provision.NestedDBPath(dd, host), Socket: provision.NestedSocket(host),
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	dir := provision.InstanceDir(dd, host)
	var bounced, absent, acks int
	bounce := func(string) error { bounced++; return nil }
	ack := func(ConfigAck) { acks++ }
	waits := WhenInstanceDirAbsent(func(string, string) { absent++ })

	if err := SyncExec(ctx, reg, s, testKeys(t, pk, nil), dd, bounce, "", ack, waits); err != nil {
		t.Fatalf("SyncExec: %v", err)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("a pass without the option made the instance directory (err %v)", err)
	}
	if absent != 1 || bounced != 0 || acks != 0 {
		t.Fatalf("without the option: absent %d, bounced %d, acks %d; want the row named once and nothing else", absent, bounced, acks)
	}

	absent = 0
	done := map[string]bool{}
	type pathDone struct {
		path string
		done bool
	}
	paths := map[string]pathDone{}
	if err := SyncExec(ctx, reg, s, testKeys(t, pk, nil), dd, bounce, "", ack, waits, MakeInstanceDir(),
		WithHostOutcome(func(h string, ok bool) { done[h] = ok }),
		WithHostPathOutcome(func(h, p string, ok bool) { paths[h] = pathDone{p, ok} })); err != nil {
		t.Fatalf("SyncExec: %v", err)
	}
	// The path outcome names the file the pass wrote, from the row it
	// delivered by: what the agent's settlement records (#2040).
	if want := (pathDone{filepath.Join(dir, host+".config.env"), true}); paths[host] != want {
		t.Fatalf("path outcome = %+v, want %+v", paths[host], want)
	}
	got, err := os.ReadFile(filepath.Join(dir, host+".config.env"))
	if err != nil || string(got) != "LOG_LEVEL=debug\n" {
		t.Fatalf("config env = %q, %v, want LOG_LEVEL=debug", got, err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("instance directory = %v, %v, want 0700", fi, err)
	}
	if absent != 0 || bounced != 1 || acks != 1 || !done[host] {
		t.Fatalf("with the option: absent %d, bounced %d, acks %d, done %v; want one delivery, reported done", absent, bounced, acks, done[host])
	}
}

// A bundle that renders nothing has nothing to put in a directory, so the
// option makes none: an instance of an app with no settings leaves no
// directory behind for a wake that may yet be refused.
func TestSyncExecMakeInstanceDirMakesNothingForAnEmptyBundle(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	host := "inst.example.com"
	if err := reg.Upsert(registry.Route{
		Host: host, Kind: "instance", App: "eleven", Account: "bab",
		Status: "ready", DBPath: provision.NestedDBPath(dd, host), Socket: provision.NestedSocket(host),
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if err := SyncExec(ctx, reg, s, testKeys(t, pk, nil), dd, nil, "", nil, MakeInstanceDir()); err != nil {
		t.Fatalf("SyncExec: %v", err)
	}
	if _, err := os.Lstat(provision.InstanceDir(dd, host)); !os.IsNotExist(err) {
		t.Fatalf("a directory was made with no bundle to put in it (err %v)", err)
	}
}

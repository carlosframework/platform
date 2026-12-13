package main

import (
	"context"
	"crypto/ecdh"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/release"
)

// The approved rows FSK-C48 to FSK-C50, FSK-C71 and FSK-C72, spelled out so a change to the
// constants in appconfig_cli.go cannot pass unnoticed.
const (
	wantDirectRefuseOwnsFleet = "this account owns a fleet, and a direct write cannot tell which key <app> needs. unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR in your terminal and run carlos secrets set through a signed-in console"
	wantDirectRefuseFleetKey  = "the CARLOS_SECRETS_PUBKEY in your terminal is a fleet's key, and a direct write must not seal to one. set it to the deployment's public key and run the command again"
	wantDirectRefuseNoCheck   = "cannot check this bucket for fleet keys, so nothing was set. check your access to the bucket and run the command again"

	wantDirectRefuseNotDeploymentKey = "the CARLOS_SECRETS_PUBKEY in your terminal is not this deployment's secrets key, so nothing was set. set it to the deployment's public key and run carlos secrets set again, or unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR and run carlos secrets set through a signed-in console"
	wantDirectRefuseNoPublishedKey   = "this deployment has fleets, but its console has not published its secrets key yet, so nothing was set. run systemctl restart console.service, then run carlos secrets set again, or unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR and run carlos secrets set through a signed-in console"
)

// Direct-bucket mode has no console to say which key an app needs, so it
// refuses wherever sealing could reach a fleet's key (fleet secrets key spec
// §5.3, I1).

func directFleetRecord(t *testing.T, st release.Store, acct, fleet string, fps ...string) {
	t.Helper()
	body, err := json.Marshal(release.FleetOwner{Fleet: fleet, Account: acct, SecretsKeyFPs: fps})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Put(context.Background(), release.FleetOwnerKey(acct, fleet), body, ""); err != nil {
		t.Fatal(err)
	}
}

func directKey(t *testing.T) (pubB64, fp string) {
	t.Helper()
	_, pubB64, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	fp, err = appconfig.PublicFingerprint(pubB64)
	if err != nil {
		t.Fatal(err)
	}
	return pubB64, fp
}

func directPub(t *testing.T, b64 string) *ecdh.PublicKey {
	t.Helper()
	k, err := appconfig.ParsePublicKey(b64, "test")
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// listFailStore is a store whose listing fails.
type listFailStore struct{ release.Store }

func (listFailStore) List(context.Context, string) ([]string, error) {
	return nil, errors.New("access denied")
}

// readFailStore lists fine and fails every read.
type readFailStore struct{ release.Store }

func (readFailStore) Get(context.Context, string) ([]byte, string, error) {
	return nil, "", errors.New("access denied")
}

func TestDirectSecretsSetRefusesAnAccountWithAFleet(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	directFleetRecord(t, st, "bab", "home")
	b64, _ := directKey(t)
	err := directSealRefusal(context.Background(), st, "bab", directPub(t, b64))
	if err == nil || err.Error() != wantDirectRefuseOwnsFleet {
		t.Fatalf("err = %v, want %q", err, wantDirectRefuseOwnsFleet)
	}
}

func TestDirectSecretsSetRefusesAnotherFleetsKey(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	b64, fp := directKey(t)
	// Account xyz's fleet carries the terminal's key; the target account
	// bab owns no fleet. I1: the terminal key still must not be sealed to.
	directFleetRecord(t, st, "xyz", "away", fp)
	err := directSealRefusal(context.Background(), st, "bab", directPub(t, b64))
	if err == nil || err.Error() != wantDirectRefuseFleetKey {
		t.Fatalf("err = %v, want %q", err, wantDirectRefuseFleetKey)
	}
}

func TestDirectSecretsSetRefusesOnListError(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	b64, _ := directKey(t)
	err := directSealRefusal(context.Background(), listFailStore{st}, "bab", directPub(t, b64))
	if err == nil || err.Error() != wantDirectRefuseNoCheck {
		t.Fatalf("list error: err = %v, want %q", err, wantDirectRefuseNoCheck)
	}
	// A record that lists but cannot be read is the same refusal.
	directFleetRecord(t, st, "xyz", "away")
	err = directSealRefusal(context.Background(), readFailStore{st}, "bab", directPub(t, b64))
	if err == nil || err.Error() != wantDirectRefuseNoCheck {
		t.Fatalf("read error: err = %v, want %q", err, wantDirectRefuseNoCheck)
	}
	// So is one that does not parse.
	bad := release.NewDirStore(t.TempDir())
	if _, err := bad.Put(context.Background(), release.FleetOwnerKey("xyz", "away"), []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	err = directSealRefusal(context.Background(), bad, "bab", directPub(t, b64))
	if err == nil || err.Error() != wantDirectRefuseNoCheck {
		t.Fatalf("malformed record: err = %v, want %q", err, wantDirectRefuseNoCheck)
	}
	// And a console record that does not parse: no deployment key is named.
	badConsole := release.NewDirStore(t.TempDir())
	if _, err := badConsole.Put(context.Background(), moves.ConsoleKey, []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	err = directSealRefusal(context.Background(), badConsole, "bab", directPub(t, b64))
	if err == nil || err.Error() != wantDirectRefuseNoCheck {
		t.Fatalf("malformed console record: err = %v, want %q", err, wantDirectRefuseNoCheck)
	}
}

func TestDirectSecretsSetRefusesAnyListedFingerprint(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	oldB64, oldFP := directKey(t)
	newB64, newFP := directKey(t)
	directFleetRecord(t, st, "xyz", "away", oldFP, newFP)
	for name, b64 := range map[string]string{"old": oldB64, "new": newB64} {
		err := directSealRefusal(context.Background(), st, "bab", directPub(t, b64))
		if err == nil || err.Error() != wantDirectRefuseFleetKey {
			t.Errorf("%s fingerprint: err = %v, want %q", name, err, wantDirectRefuseFleetKey)
		}
	}
	// A key no fleet ever carried passes when the console published it as
	// the deployment's key.
	otherB64, otherFP := directKey(t)
	directConsoleRecord(t, st, otherFP)
	if err := directSealRefusal(context.Background(), st, "bab", directPub(t, otherB64)); err != nil {
		t.Errorf("the published deployment key was refused: %v", err)
	}
}

// directSetEnv points the CLI at a DirStore with the given key as the
// terminal's CARLOS_SECRETS_PUBKEY.
func directSetEnv(t *testing.T, dir, pubB64 string) {
	t.Helper()
	useTempCredentials(t)
	clearDeploymentEnv(t)
	t.Setenv("CARLOS_DEPLOYMENT_DIR", dir)
	t.Setenv("CARLOS_SECRETS_PUBKEY", pubB64)
}

func TestDirectSecretsSetPlatformAppStillWorks(t *testing.T) {
	dir := t.TempDir()
	privB64, pubB64, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	directSetEnv(t, dir, pubB64)
	// Another account owns a fleet with some other key: no bearing. The
	// console published the terminal's key as the deployment's.
	_, otherFP := directKey(t)
	directFleetRecord(t, release.NewDirStore(dir), "xyz", "away", otherFP)
	deployFP, _ := appconfig.PublicFingerprint(pubB64)
	directConsoleRecord(t, release.NewDirStore(dir), deployFP)

	runCapturingRealStdout(t, func() {
		runSecretsSet([]string{"-account-id", "bab", "-app", "shop", "API_KEY=hunter2"})
	})
	m, err := appconfig.Get(context.Background(), release.NewDirStore(dir), "bab", "shop")
	if err != nil {
		t.Fatal(err)
	}
	v := m.Vars["API_KEY"]
	fp, _ := appconfig.PublicFingerprint(pubB64)
	if v.SealedTo != fp {
		t.Fatalf("sealed_to = %q, want the terminal key's %s", v.SealedTo, fp)
	}
	if !appconfig.EnvelopeBound(v.Envelope) {
		t.Fatal("direct mode sealed v1")
	}
	priv, _ := appconfig.ParsePrivateKey(privB64, "test")
	if got, err := appconfigtest.Open(t, priv, appconfig.Binding{Account: "bab", App: "shop"}, v.Envelope); err != nil || string(got) != "hunter2" {
		t.Fatalf("open = %q %v", got, err)
	}
}

// TestDirectSecretsSetRefusalWritesNothing runs the real command (a refusal
// is log.Fatal, so in a child process) and checks it names the fix and leaves
// the app's record alone.
func TestDirectSecretsSetRefusalWritesNothing(t *testing.T) {
	if dir := os.Getenv("DIRECT_REFUSAL_DIR"); dir != "" {
		runSecretsSet([]string{"-account-id", "bab", "-app", "shop", "API_KEY=hunter2"})
		return
	}
	dir := t.TempDir()
	_, pubB64, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	directFleetRecord(t, release.NewDirStore(dir), "bab", "home")
	cmd := exec.Command(os.Args[0], "-test.run=^TestDirectSecretsSetRefusalWritesNothing$")
	cmd.Env = append(os.Environ(),
		"DIRECT_REFUSAL_DIR="+dir,
		"CARLOS_DEPLOYMENT_DIR="+dir,
		"CARLOS_DEPLOYMENT_BUCKET=",
		"CARLOS_CONSOLE=",
		"CARLOS_SERVICE_TOKEN=",
		"CARLOS_SECRETS_PUBKEY="+pubB64,
		"HOME="+t.TempDir(),
		"CARLOS_CREDENTIALS="+filepath.Join(t.TempDir(), "credentials"),
	)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("the command succeeded:\n%s", out)
	}
	if !strings.Contains(string(out), strings.ReplaceAll(wantDirectRefuseOwnsFleet, "<app>", "shop")) {
		t.Fatalf("output = %q, want the refusal naming shop", out)
	}
	if m, err := appconfig.Get(context.Background(), release.NewDirStore(dir), "bab", "shop"); err == nil && len(m.Vars) != 0 {
		t.Fatalf("a refused set wrote the app's record: %+v", m)
	}
}

// Paul's ruling (2026-10-29, branch review R1): direct mode seals only to a
// terminal key that positively matches the deployment's own secrets key, as
// its console publishes it at control/moves-console.json. Fleet registration
// refuses that key (Task 3), so no registration racing the check can turn it
// into a fleet key.

// directConsoleRecord publishes the console record naming fp as the
// deployment's secrets key, as a console start does.
func directConsoleRecord(t *testing.T, st release.Store, fp string) {
	t.Helper()
	body, err := json.Marshal(moves.ConsoleRecord{V: 1, Protocol: moves.ProtocolVersion, SecretsKeyFP: fp, At: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Put(context.Background(), moves.ConsoleKey, body, ""); err != nil {
		t.Fatal(err)
	}
}

// directChildSet is the child half of directSetInChild: in the re-executed
// test binary it runs the real command and reports that it did.
func directChildSet() bool {
	if os.Getenv("DIRECT_REFUSAL_DIR") == "" {
		return false
	}
	runSecretsSet([]string{"-account-id", "bab", "-app", "shop", "API_KEY=hunter2"})
	return true
}

// directSetInChild runs the real direct-mode `secrets set` for bab/shop
// against dir with pubB64 as the terminal's key, in a child process (a
// refusal is log.Fatal). It fails the test if the command succeeded or wrote
// the app's record, and returns the command's output.
func directSetInChild(t *testing.T, test, dir, pubB64 string) string {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+test+"$")
	cmd.Env = append(os.Environ(),
		"DIRECT_REFUSAL_DIR="+dir,
		"CARLOS_DEPLOYMENT_DIR="+dir,
		"CARLOS_DEPLOYMENT_BUCKET=",
		"CARLOS_CONSOLE=",
		"CARLOS_SERVICE_TOKEN=",
		"CARLOS_SECRETS_PUBKEY="+pubB64,
		"HOME="+t.TempDir(),
		"CARLOS_CREDENTIALS="+filepath.Join(t.TempDir(), "credentials"),
	)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("the command succeeded:\n%s", out)
	}
	if m, err := appconfig.Get(context.Background(), release.NewDirStore(dir), "bab", "shop"); err == nil && len(m.Vars) != 0 {
		t.Fatalf("a refused set wrote the app's record: %+v", m)
	}
	return string(out)
}

// directSealedTo runs the real direct-mode `secrets set` in process and
// returns the fingerprint the value was sealed to.
func directSealedTo(t *testing.T, dir, pubB64 string) string {
	t.Helper()
	directSetEnv(t, dir, pubB64)
	runCapturingRealStdout(t, func() {
		runSecretsSet([]string{"-account-id", "bab", "-app", "shop", "API_KEY=hunter2"})
	})
	m, err := appconfig.Get(context.Background(), release.NewDirStore(dir), "bab", "shop")
	if err != nil {
		t.Fatal(err)
	}
	return m.Vars["API_KEY"].SealedTo
}

func TestDirectSecretsSetRequiresThePublishedDeploymentKey(t *testing.T) {
	if directChildSet() {
		return
	}
	deployB64, deployFP := directKey(t)

	// The terminal holds the deployment key the console published: sealed.
	dir := t.TempDir()
	directConsoleRecord(t, release.NewDirStore(dir), deployFP)
	if got := directSealedTo(t, dir, deployB64); got != deployFP {
		t.Fatalf("sealed_to = %q, want the deployment key's %s", got, deployFP)
	}

	// The terminal holds some other key that no fleet record lists: refused,
	// because it is not the deployment's.
	dir = t.TempDir()
	directConsoleRecord(t, release.NewDirStore(dir), deployFP)
	otherB64, _ := directKey(t)
	out := directSetInChild(t, "TestDirectSecretsSetRequiresThePublishedDeploymentKey", dir, otherB64)
	if !strings.Contains(out, wantDirectRefuseNotDeploymentKey) {
		t.Fatalf("output = %q, want %q", out, wantDirectRefuseNotDeploymentKey)
	}
}

// registerAfterReadStore is a fleet registration that lands between direct
// mode's read of a fleet owner record and its write: the read answers the
// record as it was, then the record gains fp.
type registerAfterReadStore struct {
	release.Store
	t      *testing.T
	key    string
	fp     string
	landed bool
}

func (s *registerAfterReadStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	body, etag, err := s.Store.Get(ctx, key)
	if err != nil || key != s.key || s.landed {
		return body, etag, err
	}
	var rec release.FleetOwner
	if err := json.Unmarshal(body, &rec); err != nil {
		s.t.Fatal(err)
	}
	rec.SecretsKeyFPs = append(rec.SecretsKeyFPs, s.fp)
	next, err := json.Marshal(rec)
	if err != nil {
		s.t.Fatal(err)
	}
	if _, err := s.Store.Put(ctx, key, next, etag); err != nil {
		s.t.Fatal(err)
	}
	s.landed = true
	return body, etag, nil
}

func TestDirectSecretsSetRaceRegistrationAfterCheck(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	_, deployFP := directKey(t)
	directConsoleRecord(t, st, deployFP)
	// Account xyz's fleet away is registering the terminal's key K; its
	// owner record does not list K yet when direct mode reads it.
	kB64, kFP := directKey(t)
	_, oldFP := directKey(t)
	directFleetRecord(t, st, "xyz", "away", oldFP)
	race := &registerAfterReadStore{Store: st, t: t, key: release.FleetOwnerKey("xyz", "away"), fp: kFP}

	err := directSealRefusal(context.Background(), race, "bab", directPub(t, kB64))
	if !race.landed {
		t.Fatal("the registration never landed: the check did not read away's owner record")
	}
	body, _, _ := st.Get(context.Background(), release.FleetOwnerKey("xyz", "away"))
	if !strings.Contains(string(body), kFP) {
		t.Fatalf("away's record does not list K after the registration: %s", body)
	}
	if err == nil || err.Error() != wantDirectRefuseNotDeploymentKey {
		t.Fatalf("a key registered to a fleet after the check was not refused: err = %v, want %q", err, wantDirectRefuseNotDeploymentKey)
	}
}

func TestDirectSecretsSetConsolelessNoFleets(t *testing.T) {
	b64, fp := directKey(t)
	if got := directSealedTo(t, t.TempDir(), b64); got != fp {
		t.Fatalf("sealed_to = %q, want the terminal key's %s", got, fp)
	}
}

func TestDirectSecretsSetNoConsoleRecordButFleets(t *testing.T) {
	if directChildSet() {
		return
	}
	dir := t.TempDir()
	_, otherFP := directKey(t)
	directFleetRecord(t, release.NewDirStore(dir), "xyz", "away", otherFP)
	b64, _ := directKey(t)
	out := directSetInChild(t, "TestDirectSecretsSetNoConsoleRecordButFleets", dir, b64)
	if !strings.Contains(out, wantDirectRefuseNoPublishedKey) {
		t.Fatalf("output = %q, want %q", out, wantDirectRefuseNoPublishedKey)
	}
}

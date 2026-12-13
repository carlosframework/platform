package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/secretstatus"
)

// statusFixture is a deployment directory holding app bab/shop, and the
// getenv that points direct mode at it.
type statusFixture struct {
	st  release.Store
	env map[string]string
	key *ecdh.PrivateKey
}

func newStatusFixture(t *testing.T) *statusFixture {
	t.Helper()
	t.Chdir(t.TempDir())
	dir := t.TempDir()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &statusFixture{
		st:  release.NewDirStore(dir),
		env: map[string]string{"CARLOS_DEPLOYMENT_DIR": dir},
		key: k,
	}
}

func (f *statusFixture) getenv(name string) string { return f.env[name] }

// put writes bab/shop's default bundle: each value an envelope, or
// "envelope|claim".
func (f *statusFixture) put(t *testing.T, vars map[string]string) {
	t.Helper()
	m := appconfig.Manifest{Schema: 1, App: "shop", Vars: map[string]appconfig.Var{}}
	for k, v := range vars {
		env, claim, _ := strings.Cut(v, "|")
		m.Vars[k] = appconfig.Var{Kind: "secret", Envelope: env, SealedTo: claim}
	}
	body, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.Put(context.Background(), appconfig.Key("bab", "shop"), body, ""); err != nil {
		t.Fatal(err)
	}
}

func (f *statusFixture) v1(t *testing.T) string {
	t.Helper()
	e, err := appconfig.SealUnbound(f.key.PublicKey(), []byte("old"))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (f *statusFixture) csb2(t *testing.T) string {
	t.Helper()
	e, err := appconfig.SealBound(f.key.PublicKey(), appconfig.Binding{Account: "bab", App: "shop"}, []byte("new"))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// run is secretsStatus against the fixture with no bucket opener.
func (f *statusFixture) run(t *testing.T, asJSON bool) string {
	t.Helper()
	var out bytes.Buffer
	noBucket := func(context.Context, string) (release.Store, error) {
		t.Fatal("opened a bucket with only CARLOS_DEPLOYMENT_DIR set")
		return nil, nil
	}
	if err := secretsStatus(context.Background(), &out, f.getenv, noBucket, asJSON); err != nil {
		t.Fatalf("secretsStatus: %v", err)
	}
	return out.String()
}

func (f *statusFixture) report(t *testing.T) secretstatus.Report {
	t.Helper()
	var r secretstatus.Report
	if err := json.Unmarshal([]byte(f.run(t, true)), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func outputLines(s string) []string {
	return strings.Split(strings.TrimRight(s, "\n"), "\n")
}

// notMeasuredItems is the human form's last line, split into its items.
func notMeasuredItems(t *testing.T, out string) []string {
	t.Helper()
	lines := outputLines(out)
	last, ok := strings.CutPrefix(lines[len(lines)-1], statusNotMeasuredHeading+" ")
	if !ok {
		t.Fatalf("last line %q is not the Not measured line", lines[len(lines)-1])
	}
	return strings.Split(last, ", ")
}

func TestSecretsStatusDirect(t *testing.T) {
	f := newStatusFixture(t)
	f.put(t, map[string]string{"OLD": f.v1(t), "NEW": f.csb2(t)})
	out := f.run(t, false)
	lines := outputLines(out)

	if want := fmt.Sprintf(statusSummaryFormat, 2, 1, 0, 1, 0); lines[0] != want {
		t.Errorf("first line = %q, want %q", lines[0], want)
	}
	if !slices.Contains(lines, statusVerifySkipped) {
		t.Errorf("no %q line:\n%s", statusVerifySkipped, out)
	}
	if !slices.Contains(lines, statusPlacement) {
		t.Errorf("no placement line:\n%s", out)
	}
	v1 := slices.Index(lines, statusV1Heading)
	if v1 < 0 || v1+1 >= len(lines) || strings.Join(strings.Fields(lines[v1+1]), " ") != "bab/shop default OLD" {
		t.Errorf("v1 var not listed by account, app, bundle and name:\n%s", out)
	}
	want := []string{
		secretstatus.NotMeasuredEscrow, secretstatus.NotMeasuredPlacement, secretstatus.NotMeasuredVersions,
		secretstatus.NotMeasuredDBR1, secretstatus.NotMeasuredKeymail,
	}
	if got := notMeasuredItems(t, out); !slices.Equal(got, want) {
		t.Errorf("Not measured = %q, want %q", got, want)
	}
	if strings.Contains(out, "NEW") {
		t.Errorf("a CSB2 var was listed:\n%s", out)
	}
}

func TestSecretsStatusJSONNotMeasured(t *testing.T) {
	f := newStatusFixture(t)
	f.put(t, map[string]string{"OLD": f.v1(t), "NEW": f.csb2(t)})
	r := f.report(t)
	if r.StaleWriters != "unknown" {
		t.Errorf("stale_writers = %q, want unknown", r.StaleWriters)
	}
	human := notMeasuredItems(t, f.run(t, false))
	if !slices.Equal(r.NotMeasured, human) {
		t.Errorf("not_measured = %q, the human form printed %q", r.NotMeasured, human)
	}
	if len(r.NotMeasured) == 0 || r.NotMeasured[0] != secretstatus.NotMeasuredEscrow || !slices.Contains(r.NotMeasured, secretstatus.NotMeasuredPlacement) {
		t.Errorf("not_measured = %q, want escrow first and fleet placement named", r.NotMeasured)
	}
	if r.Config != (secretstatus.Counts{V1: 1, CSB2: 1}) || r.Verified != nil {
		t.Errorf("report = %+v", r)
	}
}

func TestSecretsStatusFleetHistoryLabel(t *testing.T) {
	f := newStatusFixture(t)
	fp := appconfig.KeyFingerprint(f.key.PublicKey())
	directFleetRecord(t, f.st, "xyz", "away", fp)
	f.put(t, map[string]string{"NEW": f.csb2(t) + "|" + fp})
	out := f.run(t, false)

	const label = "matches a fingerprint in fleet registration history"
	found := false
	for _, l := range outputLines(out) {
		if rest, ok := strings.CutPrefix(l, label); ok {
			found = true
			if got := strings.Fields(rest); !slices.Equal(got, []string{"0", "1", "0", "0"}) {
				t.Errorf("row %q: counts %q, want 0 1 0 0", l, got)
			}
		}
	}
	if !found {
		t.Errorf("no row reads %q:\n%s", label, out)
	}
	if strings.Contains(strings.ToLower(out), "registered") || regexp.MustCompile(`\d+ fleets?\b`).MatchString(out) {
		t.Errorf("the output claims a registration or counts fleets:\n%s", out)
	}
}

func TestSecretsStatusReportsUnreadableFleetRecord(t *testing.T) {
	f := newStatusFixture(t)
	f.put(t, map[string]string{"NEW": f.csb2(t)})
	ctx := context.Background()
	if _, err := f.st.Put(ctx, release.FleetOwnerKey("bab", "home"), []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.Put(ctx, moves.ConsoleKey, []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}

	out := f.run(t, false)
	for _, n := range []secretstatus.NotRead{
		{What: "bab/home", Reason: secretstatus.ReasonFleetRecord},
		{What: moves.ConsoleKey, Reason: secretstatus.ReasonConsoleRec},
	} {
		if line := "  " + notReadLine(n); !slices.Contains(outputLines(out), line) {
			t.Errorf("no not-read line %q:\n%s", line, out)
		}
	}
	if !slices.Contains(outputLines(out), fmt.Sprintf(statusNotReadFormat, 2)) {
		t.Errorf("Not read count is not 2:\n%s", out)
	}

	r := f.report(t)
	want := []secretstatus.NotRead{
		{What: "bab/home", Reason: secretstatus.ReasonFleetRecord},
		{What: moves.ConsoleKey, Reason: secretstatus.ReasonConsoleRec},
	}
	if !slices.Equal(r.NotRead, want) {
		t.Errorf("not_read = %+v, want %+v", r.NotRead, want)
	}
}

func TestSecretsStatusDirectVerifies(t *testing.T) {
	f := newStatusFixture(t)
	f.put(t, map[string]string{"OLD": f.v1(t), "NEW": f.csb2(t)})
	f.env["CARLOS_SECRETS_KEY"] = base64.StdEncoding.EncodeToString(f.key.Bytes())
	out := f.run(t, false)
	if want := fmt.Sprintf(statusVerifyResultFormat, 2, 0, 0); !slices.Contains(outputLines(out), want) {
		t.Errorf("no %q line:\n%s", want, out)
	}
	if strings.Contains(out, statusVerifySkipped) {
		t.Errorf("says unverified with a key held:\n%s", out)
	}
}

// The human form lists failed and mismatched secrets apart, each under its
// own heading, as the JSON keeps them; a mismatched secret is not counted
// as failed.
func TestSecretsStatusListsMismatchedApartFromFailed(t *testing.T) {
	r := secretstatus.Report{
		Config: secretstatus.Counts{CSB2: 1, CSB3: 2},
		Verified: &secretstatus.Verified{
			Opened:     1,
			Failed:     []secretstatus.VarRef{{Account: "bab", App: "shop", Bundle: "default", Var: "BROKEN"}},
			Mismatched: []secretstatus.VarRef{{Account: "bab", App: "shop", Bundle: "environment crew", Var: "ELSEWHERE"}},
		},
		NotRead:      []secretstatus.NotRead{},
		StaleWriters: secretstatus.StaleWritersUnknown,
		NotMeasured:  []string{secretstatus.NotMeasuredEscrow},
	}
	var out bytes.Buffer
	if err := writeSecretsStatus(&out, r, false); err != nil {
		t.Fatal(err)
	}
	lines := outputLines(out.String())
	want := []string{
		"Verified with the keys in this terminal: 1 open, 1 failed, 0 have no key here.",
		"These did not open with the key here:",
		"  bab/shop  default  BROKEN",
		"These say they were sealed to a different key from the one here, so they weren't opened:",
		"  bab/shop  environment crew  ELSEWHERE",
	}
	i := slices.Index(lines, want[0])
	if i < 0 || i+len(want) > len(lines) || !slices.Equal(lines[i:i+len(want)], want) {
		t.Errorf("verification block:\n%s\nwant these lines in order:\n%s", out.String(), strings.Join(want, "\n"))
	}
}

// Each Not read line, with the What internal/secretstatus builds, reads as
// the approved copy with its placeholders filled.
func TestSecretsStatusNotReadLinesReadAsApproved(t *testing.T) {
	for _, c := range []struct {
		n    secretstatus.NotRead
		want string
	}{
		{secretstatus.NotRead{What: `bab/shop environment "staging"`, Reason: secretstatus.ReasonEnvNoJSON},
			`bab/shop environment "staging" is stored without .json`},
		{secretstatus.NotRead{What: "bab/shop default", Reason: secretstatus.ReasonBadVar},
			"bab/shop default: a secret whose stored name isn't a valid variable name"},
		{secretstatus.NotRead{What: "bab/shop environment crew", Reason: secretstatus.ReasonUnreadable},
			"bab/shop environment crew: could not be read"},
		{secretstatus.NotRead{What: "bab/home", Reason: secretstatus.ReasonFleetRecord},
			"fleet record for bab/home: could not be read, so its keys aren't recognised above"},
		{secretstatus.NotRead{Reason: secretstatus.ReasonFleetRecord},
			"a fleet record could not be read, so its keys aren't recognised above"},
		{secretstatus.NotRead{What: moves.ConsoleKey, Reason: secretstatus.ReasonConsoleRec},
			"the deployment's key record could not be read, so its key isn't recognised above"},
		{secretstatus.NotRead{Reason: secretstatus.ReasonNotAppPath},
			"a folder under apps/ that isn't an account and an app"},
		{secretstatus.NotRead{What: "bab/shop", Reason: secretstatus.ReasonNotEnvBundle},
			"bab/shop: an object under environments/ that isn't an environment bundle"},
		{secretstatus.NotRead{What: "bab/shop", Reason: secretstatus.ReasonNotOverlay},
			"bab/shop: an object under instances-config/ that isn't an instance overlay"},
	} {
		if got := notReadLine(c.n); got != c.want {
			t.Errorf("notReadLine(%+v) = %q, want %q", c.n, got, c.want)
		}
	}
}

func TestSecretsStatusNoStore(t *testing.T) {
	t.Chdir(t.TempDir())
	var out bytes.Buffer
	open := func(context.Context, string) (release.Store, error) {
		t.Fatal("opened a bucket with no store variables")
		return nil, nil
	}
	env := map[string]string{"CARLOS_SECRETS_KEY": "", "CARLOS_CONSOLE": "https://console.example.com"}
	err := secretsStatus(context.Background(), &out, func(n string) string { return env[n] }, open, false)
	if !errors.Is(err, errStatusNoStore) {
		t.Errorf("err = %v, want the no deployment store refusal", err)
	}
	if out.Len() != 0 {
		t.Errorf("printed %q", out.String())
	}
}

func TestSecretsStatusStoreOpenFails(t *testing.T) {
	t.Chdir(t.TempDir())
	errOpen := errors.New("no credentials for this bucket")
	open := func(_ context.Context, bucket string) (release.Store, error) {
		if bucket != "carlos-deploy" {
			t.Errorf("opened %q", bucket)
		}
		return nil, errOpen
	}
	env := map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "carlos-deploy"}
	var out bytes.Buffer
	err := secretsStatus(context.Background(), &out, func(n string) string { return env[n] }, open, true)
	if !errors.Is(err, errOpen) {
		t.Errorf("err = %v, want the opener's error", err)
	}
	if out.Len() != 0 {
		t.Errorf("printed %q", out.String())
	}
}

// A CARLOS_DEPLOYMENT_DIR that is missing or not a directory (a typo, an
// absent mount) is refused before anything is listed, rather than read as
// an empty deployment with nothing in it; an existing empty directory is
// still a deployment with no secrets.
func TestSecretsStatusRefusesAMissingDeploymentDir(t *testing.T) {
	t.Chdir(t.TempDir())
	noBucket := func(context.Context, string) (release.Store, error) {
		t.Fatal("opened a bucket with only CARLOS_DEPLOYMENT_DIR set")
		return nil, nil
	}
	file := filepath.Join(t.TempDir(), "deploy")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{
		"missing":        filepath.Join(t.TempDir(), "no-such-deploy"),
		"a regular file": file,
	} {
		env := map[string]string{"CARLOS_DEPLOYMENT_DIR": dir}
		var out bytes.Buffer
		err := secretsStatus(context.Background(), &out, func(n string) string { return env[n] }, noBucket, true)
		if !errors.Is(err, errStatusNoDir) {
			t.Errorf("%s: err = %v, want the deployment directory refusal", name, err)
		}
		if err != nil && strings.Contains(err.Error(), dir) {
			t.Errorf("%s: the refusal echoes the path: %v", name, err)
		}
		if out.Len() != 0 {
			t.Errorf("%s: printed %q", name, out.String())
		}
	}
	empty := map[string]string{"CARLOS_DEPLOYMENT_DIR": t.TempDir()}
	var out bytes.Buffer
	if err := secretsStatus(context.Background(), &out, func(n string) string { return empty[n] }, noBucket, true); err != nil {
		t.Fatalf("an existing empty directory: %v", err)
	}
	var r secretstatus.Report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if r.Config.Total() != 0 {
		t.Errorf("an empty directory counted %+v", r.Config)
	}
}

// Direct mode on a deployment directory lists it once (Source.LocalStore);
// a bucket, listed by prefix, does not.
func TestSecretsStatusListsADirectoryOnce(t *testing.T) {
	if !statusLocalStore(release.NewDirStore(t.TempDir())) {
		t.Error("a deployment directory is not a local store")
	}
	if statusLocalStore(statusListFailStore{Store: release.NewDirStore(t.TempDir())}) {
		t.Error("another store is a local store")
	}
}

// statusListFailStore fails every List with err.
type statusListFailStore struct {
	release.Store
	err error
}

func (s statusListFailStore) List(context.Context, string) ([]string, error) {
	return nil, s.err
}

// statusAppsListFailStore fails only the top listing of apps/.
type statusAppsListFailStore struct {
	release.Store
	err error
}

func (s statusAppsListFailStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	if prefix == "apps/" {
		return nil, s.err
	}
	return s.Store.ListDirs(ctx, prefix)
}

// A listing the report cannot go on without fails with fixed words naming
// the folder it listed. The store's own error, which can carry a stored
// path (a directory store's walk error names the file it stopped at), is
// never printed; errors.Is still finds it.
func TestSecretsStatusFatalListingPrintsNoStoredName(t *testing.T) {
	t.Chdir(t.TempDir())
	cause := errors.New("open apps/\x1b[2Jbab/shop/x: permission denied")
	var logged bytes.Buffer
	logOut, logFlags := log.Writer(), log.Flags()
	log.SetOutput(&logged)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(logOut)
		log.SetFlags(logFlags)
	})
	for _, c := range []struct {
		name string
		st   release.Store
		want string
	}{
		{"the fleet records", statusListFailStore{Store: release.NewDirStore(t.TempDir()), err: cause}, "carlos secrets status: accounts/: could not be read\n"},
		{"apps/", statusAppsListFailStore{Store: release.NewDirStore(t.TempDir()), err: cause}, "carlos secrets status: apps/: could not be read\n"},
	} {
		open := func(context.Context, string) (release.Store, error) { return c.st, nil }
		env := map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "carlos-deploy"}
		var out bytes.Buffer
		err := secretsStatus(context.Background(), &out, func(n string) string { return env[n] }, open, false)
		if !errors.Is(err, cause) {
			t.Errorf("%s: err = %v, want the store's error kept underneath", c.name, err)
		}
		if out.Len() != 0 {
			t.Errorf("%s: printed a report %q", c.name, out.String())
		}
		logged.Reset()
		if code := exitStatus([]string{"secrets", "status"}, err); code != 1 {
			t.Errorf("%s: exit status %d, want 1", c.name, code)
		}
		if got := logged.String(); got != c.want {
			t.Errorf("%s: printed %q, want %q", c.name, got, c.want)
		}
	}
}

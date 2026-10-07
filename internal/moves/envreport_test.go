package moves

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestEnvReportRevealsNamesAndEqualityOnly(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	src := ReportEnv(key, map[string]string{"DATABASE_URL": "sqlite:a", "CARLOS_REGION": "ie", "CARLOS_CONTROL_SOCKET": "/run/x", "INVOCATION_ID": "1", "SECRET": "s3"})
	if src.Vars["SECRET"] == "s3" || len(src.Vars["SECRET"]) != 64 {
		t.Fatal("a value leaked or the mac is not hex sha256")
	}
	same := ReportEnv(key, map[string]string{"DATABASE_URL": "sqlite:a", "CARLOS_REGION": "uk", "CARLOS_CONTROL_SOCKET": "/run/y", "INVOCATION_ID": "2", "SECRET": "s3"})
	if diffs := CompareEnv(src, same, true); len(diffs) != 0 {
		t.Fatalf("a matching target reported %v", diffs)
	}
	// Region must differ; layout vars are present iff flat provides them;
	// box vars are never compared; everything else equal.
	sameRegion := ReportEnv(key, map[string]string{"DATABASE_URL": "sqlite:a", "CARLOS_REGION": "ie", "CARLOS_CONTROL_SOCKET": "/run/y", "SECRET": "s3"})
	diffs := CompareEnv(src, sameRegion, true)
	if len(diffs) != 1 || diffs[0].Name != "CARLOS_REGION" || diffs[0].Kind != "region-same" {
		t.Fatalf("same region: %v", diffs)
	}
	noRegion := ReportEnv(key, map[string]string{"DATABASE_URL": "sqlite:a", "CARLOS_CONTROL_SOCKET": "/run/y", "SECRET": "s3"})
	if diffs := CompareEnv(src, noRegion, true); len(diffs) != 1 || diffs[0].Kind != "region-missing" {
		t.Fatalf("missing region: %v", diffs)
	}
	// the layout variable absent from both: still required of a flat landing
	srcNoLayout := ReportEnv(key, map[string]string{"DATABASE_URL": "sqlite:a", "CARLOS_REGION": "ie"})
	if diffs := CompareEnv(srcNoLayout, ReportEnv(key, map[string]string{"DATABASE_URL": "sqlite:a", "CARLOS_REGION": "uk"}), true); len(diffs) != 1 || diffs[0].Name != "CARLOS_CONTROL_SOCKET" || diffs[0].Kind != "layout-missing" {
		t.Fatalf("layout name absent from both: %v", diffs)
	}
	// CARLOS_PURGE is advisory (set iff the box has a cache): a presence
	// difference is a note, never a failure; main omits the variable on a
	// box without a cache (backend_exec.go agentOwnedVars), so neither
	// example above carries it and they compare clean.
	purge := ReportEnv(key, map[string]string{"DATABASE_URL": "sqlite:a", "CARLOS_REGION": "uk", "CARLOS_CONTROL_SOCKET": "/run/y", "SECRET": "s3", "CARLOS_PURGE": "header"})
	if diffs := CompareEnv(src, purge, true); len(diffs) != 1 || diffs[0].Name != "CARLOS_PURGE" || diffs[0].Kind != "advisory-differs" || !diffs[0].Note() {
		t.Fatalf("purge presence: %v", diffs)
	}
	drift := ReportEnv(key, map[string]string{"DATABASE_URL": "sqlite:b", "CARLOS_REGION": "uk", "EXTRA": "x"})
	kinds := map[string]string{}
	for _, d := range CompareEnv(src, drift, false) {
		kinds[d.Name] = d.Kind
	}
	if kinds["DATABASE_URL"] != "differs" || kinds["SECRET"] != "missing" || kinds["EXTRA"] != "extra" || kinds["CARLOS_CONTROL_SOCKET"] != "" {
		t.Fatalf("drift: %v", kinds)
	}
	if ReportEnv([]byte("another-key-another-key-another!"), map[string]string{"SECRET": "s3"}).Vars["SECRET"] == src.Vars["SECRET"] {
		t.Fatal("the mac does not depend on the key")
	}
	if src.Digest == "" || src.Digest == same.Digest {
		t.Fatal("digest")
	}
}

func TestEnvReportClassesAndNotes(t *testing.T) {
	for name, want := range map[string]string{
		"CARLOS_REGION": "region", "CARLOS_CONTROL_SOCKET": "layout", "CARLOS_PURGE": "advisory",
		"INVOCATION_ID": "box", "JOURNAL_STREAM": "box", "HOSTNAME": "box", "PWD": "box", "OLDPWD": "box", "SHLVL": "box", "_": "box",
		"DATABASE_URL": "equal", "CARLOS_ADMIN_TOKEN": "equal",
	} {
		if got := Class(name); got != want {
			t.Errorf("Class(%q) = %q, want %q", name, got, want)
		}
	}
	if len(LayoutVars) != 1 || !LayoutVars["CARLOS_CONTROL_SOCKET"] || len(AdvisoryVars) != 1 || !AdvisoryVars["CARLOS_PURGE"] {
		t.Fatalf("layout %v advisory %v", LayoutVars, AdvisoryVars)
	}
	for _, k := range []string{"missing", "extra", "differs", "region-missing", "region-same", "layout-missing", "layout-present"} {
		if (EnvDiff{"X", k}).Note() {
			t.Errorf("%s is a note", k)
		}
	}
	if !(EnvDiff{"X", "advisory-differs"}).Note() {
		t.Error("advisory-differs is not a note")
	}
}

func TestCompareEnvNestedLayout(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	src := ReportEnv(key, map[string]string{"A": "1", "CARLOS_REGION": "ie"})
	tgt := ReportEnv(key, map[string]string{"A": "1", "CARLOS_REGION": "uk", "CARLOS_CONTROL_SOCKET": "/run/y"})
	// T3's "present iff the flat layout provides it": a layout variable
	// only the target carries is a diff on a non-flat landing, and
	// nothing on a flat one.
	if diffs := CompareEnv(src, tgt, false); len(diffs) != 1 || diffs[0].Name != "CARLOS_CONTROL_SOCKET" || diffs[0].Kind != "layout-present" {
		t.Fatalf("target-only layout var, non-flat: %v", diffs)
	}
	if diffs := CompareEnv(src, tgt, true); len(diffs) != 0 {
		t.Fatalf("target-only layout var, flat: %v", diffs)
	}
	src2 := ReportEnv(key, map[string]string{"A": "1", "CARLOS_REGION": "ie", "CARLOS_CONTROL_SOCKET": "/run/x"})
	if diffs := CompareEnv(src2, tgt, false); len(diffs) != 1 || diffs[0].Kind != "layout-present" {
		t.Fatalf("layout-present: %v", diffs)
	}
	// neither side carries it, non-flat: clean
	none := ReportEnv(key, map[string]string{"A": "1", "CARLOS_REGION": "uk"})
	if diffs := CompareEnv(src, none, false); len(diffs) != 0 {
		t.Fatalf("no layout var anywhere, non-flat: %v", diffs)
	}
	// the advisory exception holds: a target-only CARLOS_PURGE is a note
	purge := ReportEnv(key, map[string]string{"A": "1", "CARLOS_REGION": "uk", "CARLOS_PURGE": "header"})
	if diffs := CompareEnv(src, purge, false); len(diffs) != 1 || !diffs[0].Note() {
		t.Fatalf("target-only purge, non-flat: %v", diffs)
	}
}

func TestReportEnvIsDeterministicAndDigestCoversNamesAndValues(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	a := ReportEnv(key, map[string]string{"A": "1", "B": "2"})
	b := ReportEnv(key, map[string]string{"B": "2", "A": "1"})
	if a.Digest != b.Digest || a.V != 1 || !strings.HasPrefix(a.Digest, "sha256:") {
		t.Fatalf("%v %v", a, b)
	}
	// the mac binds the name: the same value under another name differs
	c := ReportEnv(key, map[string]string{"A": "2", "B": "1"})
	if c.Digest == a.Digest || c.Vars["A"] == a.Vars["B"] {
		t.Fatal("the mac does not bind the name")
	}
	// name/value boundary: "AB"+"" is not "A"+"B"
	if ReportEnv(key, map[string]string{"AB": ""}).Vars["AB"] == ReportEnv(key, map[string]string{"A": "B"}).Vars["A"] {
		t.Fatal("name and value run together")
	}
}

func TestReportKeyFromSecrets(t *testing.T) {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(i + 1)
	}
	good := base64.StdEncoding.EncodeToString(raw)
	k1, err := ReportKeyFromSecrets(good)
	if err != nil || len(k1) != 32 {
		t.Fatalf("%v %d", err, len(k1))
	}
	k2, _ := ReportKeyFromSecrets(good)
	if string(k1) != string(k2) {
		t.Fatal("not deterministic")
	}
	if string(k1) == string(raw) {
		t.Fatal("the report key is the raw secret")
	}
	raw[0] ^= 1
	k3, err := ReportKeyFromSecrets(base64.StdEncoding.EncodeToString(raw))
	if err != nil || string(k3) == string(k1) {
		t.Fatalf("key does not depend on the secret: %v", err)
	}
	for name, in := range map[string]string{
		"malformed base64": "not base64!!",
		"empty":            "",
		"short":            base64.StdEncoding.EncodeToString(raw[:31]),
		"long":             base64.StdEncoding.EncodeToString(append(append([]byte{}, raw...), 0)),
	} {
		if k, err := ReportKeyFromSecrets(in); err == nil || k != nil {
			t.Errorf("%s: key %v err %v", name, k, err)
		} else if strings.Contains(err.Error(), in) && in != "" {
			t.Errorf("%s: the error echoes the input: %v", name, err)
		}
	}
}

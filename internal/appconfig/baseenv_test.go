package appconfig

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnvFileNamesReadsNamesOnly(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := baseEnvPath(dir, "console.service")
	if names, err := envFileNames(&UnitOps{BaseEnvDir: dir, trustedRoot: dir}, path); err != nil || names != nil {
		t.Fatalf("absent file: names=%v err=%v, want none and no error", names, err)
	}
	body := "# provisioned by root\n\nCONSOLE_DB=/data/console.db\nCARLOS_REGISTRY=/data/registry.db\nEMPTY=\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	names, err := envFileNames(&UnitOps{BaseEnvDir: dir, trustedRoot: dir}, path)
	if err != nil || strings.Join(names, ",") != "CONSOLE_DB,CARLOS_REGISTRY,EMPTY" {
		t.Fatalf("names = %v, %v", names, err)
	}
	if err := os.Mkdir(filepath.Join(dir, "dir.service.base.env"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := envFileNames(&UnitOps{BaseEnvDir: dir, trustedRoot: dir}, baseEnvPath(dir, "dir.service")); err == nil {
		t.Fatal("a base file that cannot be read must be an error, not an empty list")
	}
}

// Invariant B: the grammar is a strict subset systemd and this guard cannot
// read differently; everything else is refused with the line named and
// its content never echoed.
func TestBaseFileNamesGrammar(t *testing.T) {
	for _, tc := range []struct{ in, names string }{
		{"", ""},
		{"A=1\n", "A"},
		{"A=1", "A"},
		{"# c\n\nA_1=x y z\n_B=\n", "A_1,_B"},
		{"A=a=b\n", "A"},
		{"A=#notacomment\n", "A"},
	} {
		got, err := baseFileNames([]byte(tc.in))
		if err != nil || strings.Join(got, ",") != tc.names {
			t.Errorf("%q: names=%v err=%v, want %q", tc.in, got, err, tc.names)
		}
	}
	for name, in := range map[string]string{
		"comment with backslash": "# comment\\\nCONSOLE_DB=/data/base.db\n",
		"CR line ending":         "A=1\r\n",
		"bare CR":                "A=1\rB=2\n",
		"NUL":                    "A=1\x00\n",
		"invalid UTF-8":          "A=\xff\n",
		"export prefix":          "export A=1\n",
		"space before name":      " A=1\n",
		"space before equals":    "A =1\n",
		"digit-leading name":     "1A=1\n",
		"hyphen in name":         "A-B=1\n",
		"no equals":              "A\n",
		"semicolon comment":      "; c\n",
		"double quote in value":  "A=\"x\"\n",
		"single quote in value":  "A='x'\n",
		"backslash in value":     "A=x\\y\n",
		"continued value":        "A=x\\\nB=2\n",
		"line too long":          "A=" + strings.Repeat("x", baseFileLineLimit) + "\n",
		// Printable ASCII only (round 3 P1-4): systemd rejects a whole file
		// over a Unicode noncharacter, and a tab is not in the subset.
		"U+FDD0 noncharacter":  "A=1\nB=\xef\xb7\x90\n",
		"U+FFFE noncharacter":  "A=\xef\xbf\xbe\n",
		"U+FFFF noncharacter":  "A=\xef\xbf\xbf\n",
		"U+1FFFF noncharacter": "A=\xf0\x9f\xbf\xbf\n",
		"tab":                  "A=x\ty\n",
		"non-ASCII letter":     "A=caf\xc3\xa9\n",
		"DEL":                  "A=x\x7fy\n",
	} {
		got, err := baseFileNames([]byte(in))
		if err == nil {
			t.Errorf("%s: %q accepted as %v, want refused", name, in, got)
			continue
		}
		if !strings.Contains(err.Error(), "line ") && !strings.Contains(err.Error(), "larger") {
			t.Errorf("%s: the error names no line: %v", name, err)
		}
		if strings.Contains(err.Error(), "/data/base.db") || strings.Contains(err.Error(), "x\\y") {
			t.Errorf("%s: the error echoes content: %v", name, err)
		}
	}
	if _, err := baseFileNames(bytes.Repeat([]byte("A=1\n"), baseFileLimit/4+1)); err == nil {
		t.Error("a file over the size cap was accepted")
	}
}

func TestOverlappingNames(t *testing.T) {
	rendered := []byte("LOG_LEVEL=debug\nTOKEN=x\nCARLOS_PURGE=header\n")
	got := overlappingNames([]string{"TOKEN", "CONSOLE_DB", "LOG_LEVEL", "CARLOS_PURGE"}, rendered)
	if strings.Join(got, ",") != "CARLOS_PURGE,LOG_LEVEL,TOKEN" {
		t.Fatalf("overlap = %v", got)
	}
	if got := overlappingNames(nil, rendered); len(got) != 0 {
		t.Fatalf("no base names, overlap = %v", got)
	}
	if got := overlappingNames([]string{"OTHER"}, rendered); len(got) != 0 {
		t.Fatalf("disjoint, overlap = %v", got)
	}
}

func TestUnmanagedEnvFiles(t *testing.T) {
	base, bundle := "/etc/carlos/units/u.service.base.env", "/etc/carlos/apps/h.env"
	if got := unmanagedEnvFiles([]string{base, bundle}, base, bundle); len(got) != 0 {
		t.Fatalf("the two managed paths reported as foreign: %v", got)
	}
	if got := unmanagedEnvFiles(nil, base, bundle); len(got) != 0 {
		t.Fatalf("an empty list reported as foreign: %v", got)
	}
	got := unmanagedEnvFiles([]string{"/etc/x.env", bundle, "/data/y.env"}, base, bundle)
	if strings.Join(got, ",") != "/etc/x.env,/data/y.env" {
		t.Fatalf("foreign = %v", got)
	}
}

func TestCarriageReturnVar(t *testing.T) {
	if got := carriageReturnVar([]byte("A=1\nEXTRA=ok\rB=2\nC=3\n")); got != "EXTRA" {
		t.Fatalf("got %q, want EXTRA", got)
	}
	if got := carriageReturnVar([]byte("A=1\nB=2\n")); got != "" {
		t.Fatalf("got %q, want none", got)
	}
}

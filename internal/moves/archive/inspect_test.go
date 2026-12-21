package archive

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The files tree's own digest, from Inspect over what Build wrote and from
// VerifyInspect over the sealed archive, is PlainDigest of the files
// directory without the env file: an Inspection can say a target's files
// directory is already the archive's while its env file is not.
func TestInspectFilesPlainIsTheFilesTreeAlone(t *testing.T) {
	dir, env := filesFixture(t)
	var tarz bytes.Buffer
	plain, entries, n, err := Build(dir, env, &tarz)
	if err != nil {
		t.Fatal(err)
	}
	want, _, _, err := PlainDigest(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if want == plain {
		t.Fatal("the fixture's env file does not change the digest")
	}
	ins, err := Inspect(bytes.NewReader(tarz.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if ins.FilesPlain != want || !ins.Env || ins.Unreadable != nil {
		t.Fatalf("Inspect: %+v, want files %s with env", ins, want)
	}
	pub, priv, b := keys(t)
	var sealed bytes.Buffer
	key, sealedSHA, err := Seal(bytes.NewReader(tarz.Bytes()), pub, b, &sealed)
	if err != nil {
		t.Fatal(err)
	}
	m := Manifest{V: ManifestVersion, Op: "mv_x", Incarnation: "i", Plain: plain, Sealed: sealedSHA, Bytes: n, Entries: entries, SealedDataKey: key, Chunk: ChunkSize}
	vins, err := VerifyInspect(bytes.NewReader(sealed.Bytes()), m, priv, b)
	if err != nil {
		t.Fatal(err)
	}
	if vins != ins {
		t.Fatalf("VerifyInspect %+v, Inspect %+v", vins, ins)
	}
}

// Extraction makes the landing agent the owner of every entry with its
// archived mode, so only the owner's bits decide whether the landing can
// read it back. Each case is a hand-built stream, since a source agent
// reading through a group bit is not something a test running as the
// owner can build.
func TestInspectRefusesWhatItsOwnerCouldNotRead(t *testing.T) {
	file := func(name string, mode int64) rawEntry {
		return rawEntry{hdr: tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: mode, Size: 1}, body: []byte("x")}
	}
	dir := func(name string, mode int64) rawEntry {
		return rawEntry{hdr: tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: mode}}
	}
	for _, c := range []struct {
		name    string
		entries []rawEntry
		refused string // the path the refusal names, "" for none
		env     bool   // the refusal names the env entry, not a files path
	}{
		{"a file readable by its group only", []rawEntry{file("files/a", 0o040)}, "a", false},
		{"an env file readable by its group only", []rawEntry{file("env", 0o044)}, "env", true},
		{"a file called env in the files directory", []rawEntry{file("files/env", 0o040), file("env", 0o600)}, "env", false},
		{"a directory its owner cannot list", []rawEntry{dir("files/d/", 0o300)}, "d", false},
		{"a file in a directory its owner cannot search", []rawEntry{dir("files/d/", 0o600), file("files/d/f", 0o600)}, "d", false},
		{"a directory in a directory its owner cannot search", []rawEntry{dir("files/d/", 0o655), dir("files/d/e/", 0o755)}, "d", false},
		{"owner-readable entries", []rawEntry{dir("files/d/", 0o500), file("files/d/f", 0o400), file("env", 0o600)}, "", false},
		{"an empty directory its owner can list but not search", []rawEntry{dir("files/d/", 0o400)}, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			raw := tarZst(t, c.entries, nil)
			ins, err := Inspect(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			if c.refused == "" {
				if ins.Unreadable != nil {
					t.Fatalf("refused: %v", ins.Unreadable)
				}
				return
			}
			var pe *PathError
			if !errors.Is(ins.Unreadable, ErrOwnerUnreadable) || !errors.As(ins.Unreadable, &pe) || pe.Path != c.refused || pe.Env != c.env {
				t.Fatalf("Unreadable %#v, want %s (env %v) refused", ins.Unreadable, c.refused, c.env)
			}
			// The same verdict from the landing's pass over the sealed
			// archive.
			decoded, err := io.ReadAll(mustDecode(t, raw))
			if err != nil {
				t.Fatal(err)
			}
			var entries []Entry
			var n int64
			for _, e := range c.entries {
				if e.hdr.Typeflag == tar.TypeReg {
					entries = append(entries, Entry{Path: e.hdr.Name, Size: e.hdr.Size, SHA256: digestBytes(e.body)})
					n += e.hdr.Size
				}
			}
			pub, priv, b := keys(t)
			var sealed bytes.Buffer
			key, sha, err := Seal(bytes.NewReader(raw), pub, b, &sealed)
			if err != nil {
				t.Fatal(err)
			}
			m := Manifest{V: ManifestVersion, Plain: digestBytes(decoded), Sealed: sha, Bytes: n, Entries: entries, SealedDataKey: key, Chunk: ChunkSize}
			vins, err := VerifyInspect(bytes.NewReader(sealed.Bytes()), m, priv, b)
			if err != nil {
				t.Fatal(err)
			}
			if !errors.Is(vins.Unreadable, ErrOwnerUnreadable) {
				t.Fatalf("VerifyInspect: %+v", vins)
			}
		})
	}
}

// ExtractKeepEnv's last act is the sync of the env file's directory, and by
// then the published env file has one name: the staged name was removed
// first, so the directory entry the sync makes durable is the final one. A
// failure of that sync is the call's failure.
func TestExtractKeepEnvSyncsTheEnvDirectoryAfterRemovingTheStagedName(t *testing.T) {
	dir, srcEnv := filesFixture(t)
	var tarz bytes.Buffer
	if _, _, _, err := Build(dir, srcEnv, &tarz); err != nil {
		t.Fatal(err)
	}
	orig := fsyncFile
	t.Cleanup(func() { fsyncFile = orig })
	for _, fail := range []bool{false, true} {
		out := filepath.Join(t.TempDir(), "out")
		env := filepath.Join(t.TempDir(), "out.env")
		envDir := filepath.Dir(env)
		var syncs int
		var problem string
		injected := errors.New("injected sync failure")
		fsyncFile = func(f *os.File) error {
			if f.Name() != envDir {
				return orig(f)
			}
			syncs++
			st, err := os.Lstat(env)
			if err != nil || linkCount(st) != 1 {
				problem = "the published env file does not have one name at its directory's sync"
			}
			ents, _ := os.ReadDir(envDir)
			for _, e := range ents {
				if strings.HasPrefix(e.Name(), EnvStagingPrefix(env)) {
					problem = "the staged name is still there at the directory's sync: " + e.Name()
				}
			}
			if fail {
				return injected
			}
			return orig(f)
		}
		err := ExtractKeepEnv(bytes.NewReader(tarz.Bytes()), out, env)
		fsyncFile = orig
		if fail {
			if !errors.Is(err, injected) {
				t.Fatalf("a failed sync of the env directory: ExtractKeepEnv returned %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if syncs != 1 || problem != "" {
			t.Fatalf("%d syncs of the env directory; %s", syncs, problem)
		}
	}
}

// ExtractEnvOnly lands the env file alone: no files directory is made or
// touched, the env file is published with one name and no staging name
// left, and an entry already at the env path is left as it was.
func TestExtractEnvOnlyWritesTheEnvFileAlone(t *testing.T) {
	dir, srcEnv := filesFixture(t)
	var tarz bytes.Buffer
	if _, _, _, err := Build(dir, srcEnv, &tarz); err != nil {
		t.Fatal(err)
	}
	envDir := t.TempDir()
	env := filepath.Join(envDir, "out.env")
	if err := ExtractEnvOnly(bytes.NewReader(tarz.Bytes()), env); err != nil {
		t.Fatal(err)
	}
	if got, want := mustReadFile(t, env), mustReadFile(t, srcEnv); !bytes.Equal(got, want) {
		t.Fatalf("env %q, want %q", got, want)
	}
	ents, _ := os.ReadDir(envDir)
	if len(ents) != 1 {
		t.Fatalf("beside the env file: %v", ents)
	}
	if st, err := os.Lstat(env); err != nil || linkCount(st) != 1 || st.Mode().Perm() != 0o600 {
		t.Fatalf("the published env file: %v %v", st, err)
	}
	before, _ := os.Lstat(env)
	if err := ExtractEnvOnly(bytes.NewReader(tarz.Bytes()), env); !errors.Is(err, ErrEnvOccupied) {
		t.Fatalf("over an entry: %v", err)
	}
	if after, err := os.Lstat(env); err != nil || !os.SameFile(before, after) {
		t.Fatalf("the entry changed: %v", err)
	}
	if ents, _ := os.ReadDir(envDir); len(ents) != 1 {
		t.Fatalf("a refused publication left %v", ents)
	}
}

func mustReadFile(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A staging name is its prefix and one to ten digits (a decimal uint32),
// nothing longer; and an env file's staging names never collide with the
// files staging names of a host named after it (<host>.env).
func TestStagingNames(t *testing.T) {
	p := EnvStagingPrefix("/d/h.env")
	for name, want := range map[string]bool{
		p + "0":           true,
		p + "4294967295":  true,
		p + "12345678901": false,
		p:                 false,
		p + "12a":         false,
		p + "-1":          false,
	} {
		if got := IsStagingName(name, p); got != want {
			t.Errorf("IsStagingName(%q) = %v", name, got)
		}
	}
	files := FilesStagingPrefix("/d/h.env") // a host named h.env
	if strings.HasPrefix(p, files) || strings.HasPrefix(files, p) {
		t.Fatalf("env staging %q and files staging %q overlap", p, files)
	}
}

// EnvStagingTwins finds only a staging name that is a second name of the
// env file's own inode, and only one with at most ten digits.
func TestEnvStagingTwins(t *testing.T) {
	d := t.TempDir()
	env := filepath.Join(d, "h.env")
	mustWrite(t, env, []byte("E=1\n"), 0o600)
	if got, err := EnvStagingTwins(env); err != nil || got != nil {
		t.Fatalf("one name: %v %v", got, err)
	}
	p := EnvStagingPrefix(env)
	twin := filepath.Join(d, p+"42")
	for _, name := range []string{twin, filepath.Join(d, p+"12345678901"), filepath.Join(d, "other")} {
		if err := os.Link(env, name); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(t, filepath.Join(d, p+"43"), []byte("E=1\n"), 0o600)
	got, err := EnvStagingTwins(env)
	if err != nil || len(got) != 1 || got[0] != twin {
		t.Fatalf("twins %v %v, want [%s]", got, err, twin)
	}
	if got, err := EnvStagingTwins(filepath.Join(d, "absent.env")); err != nil || got != nil {
		t.Fatalf("absent: %v %v", got, err)
	}
}

// Staging names do not grow with the host: for any legal host (up to 253
// bytes) a staging name with CreateTemp's ten digits fits in 255, and with
// the longest host whose <host>.env is still a directory entry (251
// bytes) both extraction paths stage and publish. That is all it proves:
// names the platform builds elsewhere from the host (the rendered
// config's <host>.config.env.tmp, for one) have their own, lower, limits.
func TestStagingNamesFitTheLongestHost(t *testing.T) {
	for _, n := range []int{251, 253} {
		base := strings.Repeat("h", n)
		for _, p := range []string{EnvStagingPrefix("/d/" + base + ".env"), FilesStagingPrefix("/d/" + base)} {
			if len(p)+10 > 255 {
				t.Fatalf("a %d-byte host stages under %q, %d bytes with ten digits", n, p, len(p)+10)
			}
		}
	}
	host := strings.Repeat("h", 251)
	dir, srcEnv := filesFixture(t)
	var tarz bytes.Buffer
	if _, _, _, err := Build(dir, srcEnv, &tarz); err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	files, env := filepath.Join(parent, host), filepath.Join(parent, host+".env")
	if err := ExtractKeepEnv(bytes.NewReader(tarz.Bytes()), files, env); err != nil {
		t.Fatalf("ExtractKeepEnv for a %d-byte host: %v", len(host), err)
	}
	if err := os.Remove(env); err != nil {
		t.Fatal(err)
	}
	if err := ExtractEnvOnly(bytes.NewReader(tarz.Bytes()), env); err != nil {
		t.Fatalf("ExtractEnvOnly for a %d-byte host: %v", len(host), err)
	}
	if got, want := mustReadFile(t, env), mustReadFile(t, srcEnv); !bytes.Equal(got, want) {
		t.Fatalf("env %q", got)
	}
}

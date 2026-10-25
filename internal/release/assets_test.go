package release

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// A manifest with no assets block marshals byte-for-byte as it did before
// the field existed: the golden labeled manifest carries no "assets" key, and
// a nil Assets must not add one. This is what keeps an idempotent re-ship of
// an old release working.
func TestManifestWithoutAssetsIsByteIdentical(t *testing.T) {
	m := goldenLabeledManifestValue()
	if m.Assets != nil {
		t.Fatalf("fixture has Assets = %+v, want nil", m.Assets)
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(raw) != goldenLabeledManifest {
		t.Fatalf("manifest without assets =\n%s\nwant golden\n%s", raw, goldenLabeledManifest)
	}
	if strings.Contains(string(raw), `"assets"`) {
		t.Fatalf("nil Assets leaked an assets key:\n%s", raw)
	}
}

func TestManifestAssetsRoundTrip(t *testing.T) {
	m := goldenLabeledManifestValue()
	m.Assets = &Assets{Paths: []string{"/assets/"}}

	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(raw), `"assets":{"paths":["/assets/"]}`) {
		t.Fatalf("marshaled manifest lacks the assets block:\n%s", raw)
	}
	var got Manifest
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !reflect.DeepEqual(&got, m) {
		t.Fatalf("round trip decoded as\n%+v\nwant\n%+v", got, m)
	}

	// An old manifest, written before the field existed, parses with nil.
	var old Manifest
	if err := json.Unmarshal([]byte(goldenLabeledManifest), &old); err != nil {
		t.Fatalf("unmarshal old: %v", err)
	}
	if old.Assets != nil {
		t.Fatalf("old manifest parsed with Assets = %+v, want nil", old.Assets)
	}
}

// The approved refusal texts (copy record EAC-3 to EAC-8), written out here
// independently of the code so a rewording in assets.go fails a test.
const (
	eac3 = "asset path %s must start and end with /. name the folder your build writes to, for example /assets/."
	eac4 = "asset path / would cache every page on the site. name the folder your build writes to, for example /assets/."
	eac5 = `asset path %s cannot contain %%, ?, #, * or "..". write a plain folder path such as /assets/.`
	eac6 = "asset path %s must be at most 128 bytes, with no doubled slashes and no . parts. write it the way a clean folder path reads, for example /_app/immutable/."
	eac7 = "declare at most 8 asset paths, and none inside another, such as /a/ and /a/b/. drop the extras and try again."
	eac8 = "a static site is already served from every region, so it has no asset folders to declare. leave --assets off."
)

func TestValidAssetPathsTable(t *testing.T) {
	eight := []string{"/a/", "/b/", "/c/", "/d/", "/e/", "/f/", "/g/", "/h/"}
	long128 := "/" + strings.Repeat("a", 126) + "/"
	long129 := "/" + strings.Repeat("a", 127) + "/"
	if len(long128) != 128 || len(long129) != 129 {
		t.Fatalf("fixture lengths %d, %d", len(long128), len(long129))
	}
	cases := []struct {
		name  string
		paths []string
		want  string // "" accepts
	}{
		{"nil", nil, ""},
		{"empty", []string{}, ""},
		{"assets", []string{"/assets/"}, ""},
		{"immutable", []string{"/_app/immutable/"}, ""},
		{"two", []string{"/assets/", "/_app/immutable/"}, ""},
		{"eight siblings", eight, ""},
		{"case distinct", []string{"/Assets/", "/assets/"}, ""},
		{"128 bytes", []string{long128}, ""},
		{"similar names not nested", []string{"/a/", "/ab/"}, ""},

		{"empty string", []string{""}, fmt.Sprintf(eac3, "")},
		{"no leading slash", []string{"assets/"}, fmt.Sprintf(eac3, "assets/")},
		{"no trailing slash", []string{"/assets"}, fmt.Sprintf(eac3, "/assets")},
		{"root", []string{"/"}, eac4},
		{"doubled slash", []string{"/a//b/"}, fmt.Sprintf(eac6, "/a//b/")},
		{"only slashes", []string{"//"}, fmt.Sprintf(eac6, "//")},
		{"trailing dot part", []string{"/a/./"}, fmt.Sprintf(eac6, "/a/./")},
		{"dot part", []string{"/a/./b/"}, fmt.Sprintf(eac6, "/a/./b/")},
		{"dot dot part", []string{"/a/../b/"}, fmt.Sprintf(eac5, "/a/../b/")},
		{"percent", []string{"/a%2f/"}, fmt.Sprintf(eac5, "/a%2f/")},
		{"query", []string{"/a?/"}, fmt.Sprintf(eac5, "/a?/")},
		{"fragment", []string{"/a#/"}, fmt.Sprintf(eac5, "/a#/")},
		{"star", []string{"/a*/"}, fmt.Sprintf(eac5, "/a*/")},
		{"129 bytes", []string{long129}, fmt.Sprintf(eac6, long129)},
		{"nine entries", append(append([]string{}, eight...), "/i/"), eac7},
		{"nested", []string{"/a/", "/a/b/"}, eac7},
		{"nested reversed", []string{"/a/b/", "/a/"}, eac7},
		{"duplicate", []string{"/a/", "/a/"}, eac7},
		{"bad entry reports the entry", []string{"/ok/", "bad"}, fmt.Sprintf(eac3, "bad")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := ValidAssetPaths(c.paths)
			if c.want == "" {
				if err != nil {
					t.Fatalf("ValidAssetPaths(%q) = %v, want nil", c.paths, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("ValidAssetPaths(%q) = nil, want %q", c.paths, c.want)
			}
			if err.Error() != c.want {
				t.Fatalf("ValidAssetPaths(%q) =\n%q\nwant\n%q", c.paths, err.Error(), c.want)
			}
		})
	}
}

func TestValidateManifestRefusesBadAssets(t *testing.T) {
	m := goldenLabeledManifestValue()
	m.Assets = &Assets{Paths: []string{"/assets/", "/_app/immutable/"}}
	if err := validateManifest(m); err != nil {
		t.Fatalf("a good assets block was refused: %v", err)
	}
	m.Assets = &Assets{}
	if err := validateManifest(m); err != nil {
		t.Fatalf("an empty assets block on a binary was refused: %v", err)
	}
	for name, paths := range map[string][]string{
		"root":   {"/"},
		"nested": {"/a/", "/a/b/"},
		"clean":  {"/a/./b/"},
	} {
		m.Assets = &Assets{Paths: paths}
		err := validateManifest(m)
		if err == nil {
			t.Fatalf("%s: validateManifest accepted assets %q", name, paths)
		}
		if want := ValidAssetPaths(paths); want == nil || err.Error() != want.Error() {
			t.Fatalf("%s: validateManifest = %v, want the grammar's own refusal %v", name, err, want)
		}
	}
}

func TestValidateManifestRefusesAssetsOnStatic(t *testing.T) {
	m := goldenLabeledManifestValue()
	m.Kind = "static"
	if err := validateManifest(m); err != nil {
		t.Fatalf("static without assets was refused: %v", err)
	}
	for name, a := range map[string]*Assets{
		"with paths": {Paths: []string{"/assets/"}},
		"empty":      {},
	} {
		m.Assets = a
		err := validateManifest(m)
		if err == nil || err.Error() != eac8 {
			t.Fatalf("%s: validateManifest = %v, want %q", name, err, eac8)
		}
	}
}

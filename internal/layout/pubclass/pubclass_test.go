package pubclass

import (
	"testing"

	"github.com/carlosframework/platform/internal/instancekey"
)

func TestOfClassifiesEveryPlatformName(t *testing.T) {
	const h = "shop.example.com"
	for _, l := range []Layout{Flat, Nested} {
		for rel, want := range map[string]Class{
			h + ".env": Sealed, h + "/instance.key": Sealed, h + "/report.token": Sealed,
			h + ".config.env": Regenerated, h + "-sidecar.env": Regenerated,
			h + ".db": Replicated, h + ".db-wal": Replicated, h + ".db-shm": Replicated,
			h + ".db.corrupt": Replicated, ".activator-" + h + ".db-litestream/0001": Replicated,
			h + ".db-litestream/x": Replicated,
			h + ".db.gen":          Never, h + ".db.seed": Never, h + ".db.release.files.json": Never,
			h + ".restore/a": Never, h + ".anything": Never,
			h + "/a.txt": App, h + "/sub/instance.key": App, h + "/Gemfile.lock": App,
			h + "-blobs/x/y":        App,
			"other.example.com.env": Never,
		} {
			if got := Of(l, h, rel, false); got != want {
				t.Errorf("%v %s: %v, want %v", l, rel, got, want)
			}
		}
	}
	// Astra R1 P1-6: these reach rule 5 before the nested fallback.
	for _, rel := range []string{".files-gen", "launch.run.json", "launch.seed.json", "launch.gen.7.json", h + instancekey.AdoptionSuffix} {
		if got := Of(Nested, h, rel, false); got != Never {
			t.Errorf("nested %s: %v, want never", rel, got)
		}
	}
	if got := Of(Nested, h, "notes.txt", false); got != App {
		t.Errorf("nested notes.txt: %v, want app", got)
	}
	if got := Of(Flat, h, "blobs/x", false); got != Never {
		t.Errorf("flat blobs/x: %v, want never (not the host's)", got)
	}
}

// A directory at a reserved name is refused like a file there, the files
// directory itself is the app's, and a path that is not clean is never
// trusted to be what its first element says.
func TestOfJudgesByNameAndRefusesUncleanPaths(t *testing.T) {
	const h = "shop.example.com"
	for _, l := range []Layout{Flat, Nested} {
		for rel, want := range map[string]Class{
			h:                    App,
			h + "/instance.key":  Sealed,
			h + ".env":           Sealed,
			h + ".config.env":    Regenerated,
			ShadowName(h):        Replicated,
			h + "-sidecar.env/x": Never,
			".instances":         Never,
		} {
			if got := Of(l, h, rel, true); got != want {
				t.Errorf("%v dir %s: %v, want %v", l, rel, got, want)
			}
		}
		for _, rel := range []string{"", ".", "/" + h + "/a", h + "/../" + h + ".env", h + "/./a", h + "//a", h + "/", "../x", h + "/a/.."} {
			if got := Of(l, h, rel, false); got != Never {
				t.Errorf("%v unclean %q: %v, want never", l, rel, got)
			}
		}
	}
	if got := Of(Layout(0), h, h+"/a.txt", false); got != Never {
		t.Errorf("unknown layout: %v, want never", got)
	}
}

func TestClassAndLayoutStrings(t *testing.T) {
	for c, want := range map[Class]string{App: "app", Sealed: "sealed", Regenerated: "regenerated", Replicated: "replicated", Never: "never"} {
		if c.String() != want {
			t.Errorf("%d: %q, want %q", c, c.String(), want)
		}
	}
}

func TestSealedPathIsTheOnlyWayToASealedRel(t *testing.T) {
	const h = "shop.example.com"
	if r, ok := SealedPath(Nested, h, h+".env"); !ok || r.Item() != "env.sealed" || r.Rel() != h+".env" {
		t.Fatalf("env: %+v %v", r, ok)
	}
	for _, rel := range []string{h + ".config.env", h + "/a.txt", "launch.run.json"} {
		if _, ok := SealedPath(Nested, h, rel); ok {
			t.Errorf("%s made a SealedRel", rel)
		}
	}
}

func TestSealedRelsAreTheTrioInBothLayouts(t *testing.T) {
	const h = "shop.example.com"
	want := [][2]string{
		{h + ".env", "env.sealed"},
		{h + "/instance.key", "instance.key.sealed"},
		{h + "/report.token", "report.token.sealed"},
	}
	for _, l := range []Layout{Flat, Nested} {
		got := SealedRels(l, h)
		if len(got) != len(want) {
			t.Fatalf("%v: %d sealed rels, want %d", l, len(got), len(want))
		}
		for i, r := range got {
			if r.Rel() != want[i][0] || r.Item() != want[i][1] {
				t.Errorf("%v %d: %s %s, want %s %s", l, i, r.Rel(), r.Item(), want[i][0], want[i][1])
			}
			if Of(l, h, r.Rel(), false) != Sealed {
				t.Errorf("%v %s: not sealed", l, r.Rel())
			}
			if again, ok := SealedPath(l, h, r.Rel()); !ok || again != r {
				t.Errorf("%v %s: SealedPath gives %+v %v", l, r.Rel(), again, ok)
			}
		}
	}
}

func TestFilesDirSkipLeavesOnlyAppFiles(t *testing.T) {
	const h = "shop.example.com"
	for _, l := range []Layout{Flat, Nested} {
		skip := FilesDirSkip(l, h)
		for _, tc := range []struct {
			rel   string
			isDir bool
			want  bool
		}{
			{"instance.key", false, true},
			{"report.token", false, true},
			{"a.txt", false, false},
			{"sub/instance.key", false, false},
			{"sub", true, false},
			{"Gemfile.lock", false, false},
			{"config/production.env", false, false},
			{"../" + h + ".env", false, true},
		} {
			if got := skip(tc.rel, tc.isDir); got != tc.want {
				t.Errorf("%v skip(%q, %v) = %v, want %v", l, tc.rel, tc.isDir, got, tc.want)
			}
		}
	}
}

func TestIsRawSecretItem(t *testing.T) {
	const h = "shop.example.com"
	for _, tc := range []struct {
		ctx  string
		c    ItemContext
		name string
		want bool
	}{
		{"platform", PlatformItems(), "host.env", true},
		{"platform", PlatformItems(), "env.sealed", false},
		{"platform", PlatformItems(), "instance.key.sealed", false},
		{"platform", PlatformItems(), "report.token.sealed", false},
		{"platform", PlatformItems(), "wake.json", false},
		{"platform", PlatformItems(), "sealed.cutover", false},

		{"files", FilesDirEntries(), "instance.key", true},
		{"files", FilesDirEntries(), "report.token", true},
		{"files", FilesDirEntries(), "./instance.key", true},
		{"files", FilesDirEntries(), "sub/../report.token", true},
		{"files", FilesDirEntries(), "sub/instance.key", false},
		{"files", FilesDirEntries(), "host.env", false},
		{"files", FilesDirEntries(), "shop.example.com.env", false},
		{"files", FilesDirEntries(), "config/production.env", false},

		{"inventory", InventoryEntries(Nested, h), h + ".env", true},
		{"inventory", InventoryEntries(Nested, h), h + "/instance.key", true},
		{"inventory", InventoryEntries(Nested, h), h + "/report.token", true},
		{"inventory", InventoryEntries(Nested, h), h + ".config.env", true},
		{"inventory", InventoryEntries(Nested, h), h + "-sidecar.env", true},
		{"inventory", InventoryEntries(Nested, h), h + "/x/../instance.key", true},
		{"inventory", InventoryEntries(Nested, h), h + "/x.env", false},
		{"inventory", InventoryEntries(Nested, h), h + "-blobs/a.env", false},
		{"inventory", InventoryEntries(Nested, h), "notes.env", false},
		{"inventory", InventoryEntries(Nested, h), h + ".db", false},
		{"inventory", InventoryEntries(Flat, h), h + ".env", true},
		{"inventory", InventoryEntries(Flat, h), h + "-sidecar.env", true},
		{"inventory", InventoryEntries(Flat, h), h + "/a.env", false},

		// A context nobody made answers true: a caller that forgot to say
		// where a name sits is refused, not waved through.
		{"zero", ItemContext{}, "a.txt", true},
	} {
		if got := IsRawSecretItem(tc.c, tc.name); got != tc.want {
			t.Errorf("%s %q: %v, want %v", tc.ctx, tc.name, got, tc.want)
		}
	}
}

func TestFileBasesAreTheEightNonSocketArtifacts(t *testing.T) {
	const h = "shop.example.com"
	want := map[string]string{
		"db": h + ".db", "db-wal": h + ".db-wal", "db-shm": h + ".db-shm",
		"env": h + ".env", "sidecar-env": h + "-sidecar.env", "config-env": h + ".config.env",
		"litestream-shadow": ".activator-" + h + ".db-litestream", "corrupt": h + ".db.corrupt",
	}
	got := FileBases(h)
	if len(got) != len(want) {
		t.Fatalf("FileBases: %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("FileBases[%s] = %q, want %q", k, got[k], v)
		}
	}
	if ShadowName(h) != want["litestream-shadow"] {
		t.Errorf("ShadowName: %q", ShadowName(h))
	}
}

func TestFixedShapeHostReadsEveryPlatformShape(t *testing.T) {
	for name, want := range map[string]string{
		"a.example.com.env":                      "a.example.com",
		"a.example.com.db":                       "a.example.com",
		"a.example.com.db-wal":                   "a.example.com",
		"a.example.com.db-shm":                   "a.example.com",
		"a.example.com.config.env":               "a.example.com",
		"a.example.com-sidecar.env":              "a.example.com",
		"a.example.com.db.corrupt":               "a.example.com",
		".activator-a.example.com.db-litestream": "a.example.com",
		"a.example.com":                          "",
		"a.example.com-blobs":                    "",
		"litestream.env":                         "",
		"registry.db":                            "",
		".env":                                   "",
	} {
		got, ok := FixedShapeHost(name)
		if got != want || ok != (want != "") {
			t.Errorf("FixedShapeHost(%q) = %q %v, want %q", name, got, ok, want)
		}
	}
}

func TestFilesDirSkipCombinesExtraExclusions(t *testing.T) {
	skip := FilesDirSkip(Nested, "shop.example.com", nil, func(rel string, isDir bool) bool { return rel == "private" })
	for _, tc := range []struct {
		rel  string
		want bool
	}{{"instance.key", true}, {"report.token", true}, {"private", true}, {"tenant.txt", false}} {
		if got := skip(tc.rel, false); got != tc.want {
			t.Errorf("%s: skip %v, want %v", tc.rel, got, tc.want)
		}
	}
}

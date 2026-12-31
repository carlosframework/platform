package pubclass

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/controlname"
)

// Two hosts that may both be made never share one of the names the layout
// tracks, in one data directory.
func TestNoTwoHostsShareAName(t *testing.T) {
	const a = "shop.example.com"
	names := func(host string) []string {
		out := []string{host} // its files directory
		for n := range NestedPlatformNames(host) {
			if strings.Contains(n, host) { // launch.*.json and .files-gen name no host
				out = append(out, n)
			}
		}
		return out
	}
	shared := 0
	for _, one := range names(a) {
		for _, shape := range names("H") {
			pre, post, _ := strings.Cut(shape, "H")
			b := strings.TrimSuffix(strings.TrimPrefix(one, pre), post)
			if pre+b+post != one || b == a || !controlname.ValidHostShape(b) {
				continue
			}
			shared++
			if ReservedEnding(b) == "" || !SharesNames(a, b) {
				t.Errorf("%s is a name of %s's and of %s's, and %s is not refused", one, a, b, b)
			}
		}
	}
	if shared < 12 {
		t.Errorf("only %d names compared; the test no longer proves its claim", shared)
	}
}

// elsewhere are the endings the scan below finds that name no host's file in
// a data directory. A name added beside an instance's database never goes
// here: its words go in reservedWords.
var elsewhere = map[string]string{
	".":                 "a separator inside a longer name",
	"-":                 "a separator inside a longer name",
	"..":                "a parent directory",
	"...":               "words cut short",
	"-wal":              "goes after a database's name, which is reserved",
	"-shm":              "goes after a database's name, which is reserved",
	"-journal":          "goes after a database's name, which is reserved",
	"-litestream":       "goes after a database's name, which is reserved",
	".activator-":       "starts a name, as no host does",
	".blocker-":         "ends a name that starts with a dot",
	".carlos-restore-":  "starts a name, as no host does",
	".carlos-removing-": "starts a name, as no host does",
	".fence-":           "starts a name, as no host does",
	".permit-":          "starts a name, as no host does",
	".receipt-":         "starts a name, as no host does",
	".aside-":           "in the layout pass's own directory",
	".q-":               "in the layout pass's own directory",
	"-plan":             "a step in a move's journal",
	"-apply":            "a receipt in a maintenance run's own directory",
	"-sd_":              "a bucket key",
	"-2":                "a test's bucket",

	".serving-parked-quarantine-": "starts a name, as no host does",
	".serving-parked-unrecorded-": "starts a name, as no host does",
	".carlos-edge.service.mask-":  "starts a name, as no host does",

	".*":                "a temporary name that starts with a dot, which no host does",
	".escrow-restore":   "a temporary name that starts with a dot",
	".parked-":          "in a move's park directory",
	".partial":          "in the set-aside directory, and a landing's own directory",
	".conflict":         "in .escrow",
	".hold":             "in the layout pass's own directory",
	".absent":           "an item in a files manifest",
	".sealed":           "an item in a sealed set",
	".lnk":              "in the socket directory",
	".sock":             "in the socket directory",
	".run.sock":         "in the socket directory",
	".worker.sock":      "in the socket directory",
	".control":          "in the socket directory",
	".lock":             "root's state, and a lock beside one file of the box's own",
	".attempt":          "root's state, named by a digest",
	".cap":              "root's state, named by a digest",
	".previous":         "root's state, named by a digest",
	".recovery":         "root's state, named by a digest",
	".next":             "a helper binary",
	".prev":             "the console's binary",
	".sig":              "a bucket key",
	".base.env":         "in the units' base env directory",
	".unit.json":        "in root's own directory",
	".manifest.json":    "beside a release's binary",
	".d":                "a systemd unit",
	".service":          "a systemd unit",
	".slice":            "a systemd unit",
	".s3.":              "an address",
	".amazonaws.com":    "an address",
	".sidecar.internal": "a sidecar's hostname",
}

// Every ending the code puts after a name, in the packages that name an
// instance's files, is reserved or listed above. A new one fails here until
// somebody decides which it is. It sees an ending written out after a "+" or
// in a Sprintf, not the directory the name is used in.
func TestEveryFileNameIsReserved(t *testing.T) {
	found := map[string]string{} // ending: where
	consts := map[string][]string{}
	type use struct{ name, at string }
	var uses []use
	fset := token.NewFileSet()
	for _, dir := range []string{"activator", "appconfig", "crashcopy", "host", "hostfiles", "instancefs", "instancekey", "layout", "lease", "provision"} {
		err := filepath.WalkDir(filepath.Join("..", "..", dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == "testdata" {
				return filepath.SkipDir
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.ValueSpec:
					for i, id := range n.Names {
						if i < len(n.Values) {
							if s, ok := text(n.Values[i]); ok {
								consts[id.Name] = append(consts[id.Name], s)
							}
						}
					}
				case *ast.CallExpr: // fmt.Sprintf("%s.aside-%d", name, n)
					if f, ok := n.Fun.(*ast.SelectorExpr); ok && f.Sel.Name == "Sprintf" {
						if s, ok := text(n.Args[0]); ok && !strings.ContainsAny(s, " /:") {
							if _, end, ok := strings.Cut(s, "%s"); ok {
								end, _, _ = strings.Cut(end, "%")
								found[end] = fset.Position(n.Pos()).String()
							}
						}
					}
				case *ast.BinaryExpr:
					if n.Op != token.ADD {
						return true
					}
					at := fset.Position(n.OpPos).String()
					for _, side := range []ast.Expr{n.X, n.Y} { // ".crash-" + n is one too
						if s, ok := text(side); ok {
							found[s] = at
						}
					}
					switch y := n.Y.(type) {
					case *ast.Ident:
						uses = append(uses, use{y.Name, at})
					case *ast.SelectorExpr:
						uses = append(uses, use{y.Sel.Name, at})
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range uses {
		for _, s := range consts[u.name] {
			found[s] = u.at
		}
	}
	seen := 0
	for s, at := range found {
		if !strings.HasPrefix(s, ".") && !strings.HasPrefix(s, "-") || strings.ContainsAny(s, " /:%") {
			continue // words of a sentence, a path, an address
		}
		if SharesNames("shop.example.com", "shop.example.com"+s) { // every part of it, not only the last
			seen++
			continue
		}
		if elsewhere[s] == "" {
			t.Errorf("%s: %q goes after a name. if it names an instance's file, reserve its words (reservedWords); if not, say so in elsewhere", at, s)
		}
	}
	for s := range elsewhere {
		if found[s] == "" {
			t.Errorf("elsewhere has %q, which nothing uses", s)
		}
	}
	for _, s := range []string{".db", ".config.env", ".stale", ".restore", ".seed-unproven", ".release.files.json", ".crash-", ".aside-"} {
		if found[s] == "" {
			t.Errorf("the scan did not find %q", s)
		}
	}
	t.Logf("%d reserved endings in the code", seen)
}

func text(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

func TestReservedEndings(t *testing.T) {
	const a = "shop.example.com"
	for x, want := range map[string]string{
		".db": ".db", ".db-wal": ".db-wal", ".db-litestream": ".db-litestream", ".db.corrupt": ".corrupt", ".db.gen": ".gen",
		".db.seed": ".seed", ".db.seed-unproven": ".seed-unproven", ".db.release.json": ".json", ".db.stale-wal": ".stale-wal",
		".db.tmp-shm": ".tmp-shm", ".db.assigned": ".assigned", ".db.demo-init-pending": ".demo-init-pending", ".env": ".env", ".config": ".config", ".config.env.tmp": ".tmp", "-sidecar": "-sidecar",
		"-sidecar.env": ".env", ".instance-key-adoption.json": ".json", ".db-sidecar": ".db-sidecar", ".stale": ".stale", ".restore": ".restore", ".crash-3-0a1b2c3d4e5f": ".crash-3-0a1b2c3d4e5f",
	} {
		if got := ReservedEnding(a + x); got != want {
			t.Errorf("%s: ending %q, want %q", a+x, got, want)
		}
		if !SharesNames("shop", "shop"+x) || !SharesNames(a, a+x) || SharesNames(a, a+".au"+x) || SharesNames(a, a+".config.example"+x) || SharesNames(a, "other"+a+x) || SharesNames(a, a+"x"+x) {
			t.Errorf("SharesNames is wrong for %s", a+x)
		}
	}
	if got := ReservedEnding("shop-sidecar"); got != "-sidecar" { // no dot in it
		t.Errorf("shop-sidecar: ending %q, want -sidecar", got)
	}
	for _, host := range []string{a, "db.example.com", "env.example.com", "my-sidecar.example.com", "x.config.example.com", "crash-1.example.com",
		"a.localhost", "a.internal", "a.test", "bot.sidecar.internal", "example.dev", "x.dbs", "x.database", "x.demo", "db", ".env", ""} {
		if got := ReservedEnding(host); got != "" {
			t.Errorf("%s is refused for %q", host, got)
		}
		if SharesNames(a, host) {
			t.Errorf("%s and %s share no name", a, host)
		}
	}
}

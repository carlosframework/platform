package demobuild

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"path"
	"slices"
	"strings"

	"golang.org/x/mod/module"
)

const (
	ToolchainVersion = "1.26.10"
	rastrilloPath    = "amadan.net/rastrillo/rastrillo"
	rastrilloVersion = "v0.30.2"
)

type ModulePin struct {
	Path    string `json:"path"`
	Version string `json:"version"`
}

type Module struct {
	Path     string `json:"path"`
	Version  string `json:"version"`
	Sum      string `json:"sum"`
	GoModSum string `json:"go_mod_sum"`
}

// Lock is trusted operator input, never part of a submitted archive. The
// generator resolves the complete graph; ReadLock checks its shape and pins.
// The worker separately verifies its compiler/cache bundle against this lock.
type Lock struct {
	GoVersion      string    `json:"go_version"`
	Rastrillo      ModulePin `json:"rastrillo"`
	Modules        []Module  `json:"modules"`
	ImportPrefixes []string  `json:"import_prefixes"`
	EntryPackage   string    `json:"entry_package"`
}

// ModulesDigest returns lowercase hex SHA-256 of compact UTF-8 JSON with no
// trailing newline. Keys occur in this order: go_version, rastrillo, modules,
// import_prefixes, entry_package. The rastrillo object has path, version; each
// module has path, version, sum, go_mod_sum, in that order. Modules sort by path,
// then version, sum, go_mod_sum; import prefixes sort lexicographically. Arrays
// are always JSON arrays (including when empty). Strings use encoding/json's
// escaping. The digest covers exactly these dependency fields, never bundle
// files or a bundle digest. It does not mutate or validate the lock.
func (l Lock) ModulesDigest() string {
	l.Modules = append([]Module{}, l.Modules...)
	l.ImportPrefixes = append([]string{}, l.ImportPrefixes...)
	slices.SortFunc(l.Modules, func(a, b Module) int {
		for _, pair := range [][2]string{{a.Path, b.Path}, {a.Version, b.Version}, {a.Sum, b.Sum}, {a.GoModSum, b.GoModSum}} {
			if c := strings.Compare(pair[0], pair[1]); c != 0 {
				return c
			}
		}
		return 0
	})
	slices.Sort(l.ImportPrefixes)
	b, _ := json.Marshal(l) // This struct contains only strings and slices.
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func ReadLock(r io.Reader) (Lock, error) {
	b, err := io.ReadAll(io.LimitReader(r, 1<<20+1))
	if err != nil || len(b) > 1<<20 || !uniqueJSONKeys(json.NewDecoder(bytes.NewReader(b))) {
		return Lock{}, ErrLock
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	var l Lock
	if err := d.Decode(&l); err != nil || l.validate() != nil {
		return Lock{}, ErrLock
	}
	if d.Decode(new(any)) != io.EOF {
		return Lock{}, ErrLock
	}
	return l, nil
}

// encoding/json otherwise silently accepts repeated keys, including in modules.
func uniqueJSONKeys(d *json.Decoder) bool {
	t, err := d.Token()
	if err != nil {
		return false
	}
	delim, ok := t.(json.Delim)
	if !ok {
		return true
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for d.More() {
			k, err := d.Token()
			key, ok := k.(string)
			key = strings.ToLower(key) // JSON struct-field matching also ignores case.
			if err != nil || !ok || seen[key] {
				return false
			}
			seen[key] = true
			if !uniqueJSONKeys(d) {
				return false
			}
		}
	case '[':
		for d.More() {
			if !uniqueJSONKeys(d) {
				return false
			}
		}
	default:
		return false
	}
	_, err = d.Token()
	return err == nil
}

func (l Lock) validate() error {
	if l.GoVersion != ToolchainVersion || l.EntryPackage != "." || l.Rastrillo != (ModulePin{rastrilloPath, rastrilloVersion}) || !slices.Equal(l.ImportPrefixes, []string{rastrilloPath}) || len(l.Modules) == 0 {
		return ErrLock
	}
	seen := map[string]bool{}
	found := false
	for _, m := range l.Modules {
		if seen[m.Path] || module.Check(m.Path, m.Version) != nil || module.CanonicalVersion(m.Version) != m.Version || !validH1(m.Sum) || !validH1(m.GoModSum) {
			return ErrLock
		}
		seen[m.Path] = true
		if m.Path == l.Rastrillo.Path {
			if m.Version != l.Rastrillo.Version {
				return ErrLock
			}
			found = true
		}
	}
	if !found {
		return ErrLock
	}
	return nil
}

func validH1(s string) bool {
	if !strings.HasPrefix(s, "h1:") {
		return false
	}
	b, err := base64.StdEncoding.Strict().DecodeString(s[3:])
	return err == nil && len(b) == sha256.Size && base64.StdEncoding.EncodeToString(b) == s[3:]
}

//go:embed stdlib_linux_arm64.txt
var stdlibInventory string

var stdlibPackages = func() map[string]bool {
	m := map[string]bool{}
	for _, p := range strings.Fields(stdlibInventory) {
		m[p] = true
	}
	return m
}()

func (l Lock) allowsImport(p string, files map[string][]byte) bool {
	if module.CheckImportPath(p) != nil || p == "C" {
		return false
	}
	if stdlibPackages[p] {
		return true
	}
	if p == "demo.local/app" || strings.HasPrefix(p, "demo.local/app/") {
		dir := strings.TrimPrefix(p, "demo.local/app")
		dir = strings.TrimPrefix(dir, "/")
		if dir == "" {
			dir = "."
		}
		for file := range files {
			if path.Dir(file) == dir && strings.HasSuffix(file, ".go") && !strings.HasSuffix(file, "_test.go") {
				return true
			}
		}
		return false
	}
	// A nested transitive module owns its packages even beneath an allowed
	// prefix. In particular, Rastrillo's money module is not a direct import.
	owner := ""
	for _, m := range l.Modules {
		if (p == m.Path || strings.HasPrefix(p, m.Path+"/")) && len(m.Path) > len(owner) {
			owner = m.Path
		}
	}
	if owner != l.Rastrillo.Path {
		return false
	}
	for _, prefix := range l.ImportPrefixes {
		if p == prefix || strings.HasPrefix(p, prefix+"/") {
			return true
		}
	}
	return false
}

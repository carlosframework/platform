package provision

// The census's scope (C2; Paul's ruling 2 on #280, 2026-10-25, and his
// option A after Astra round 2, 2026-10-26): the root-read census covers
// the packages the root carlos binary links, whole files. That is every
// package in `go list -deps .` from the module root for GOOS=linux on
// amd64 and on arm64 (boxes run arm64), every file either architecture
// compiles into it, every file those packages embed, the non-Go files
// beside them, and infra/. The console binary's own packages and code
// built only for other systems are out. Complete by construction: an
// edit anywhere in an in-scope file (an import, a directive, a var
// initializer, a comment) moves its directory's envelope.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// rootArchitectures are the architectures the root binary is built for:
// boxes run arm64 (infra/modules/region-host), and amd64 is supported.
var rootArchitectures = []string{"amd64", "arm64"}

// rootScope is the root binary's own source: Packages holds the directory
// of each package it links from this module, Files every file one of them
// compiles or embeds under either architecture (slash-relative to root).
type rootScope struct {
	Packages map[string]bool
	Files    map[string]bool
}

type rootListedPackage struct {
	Dir, ImportPath                       string
	Standard                              bool
	GoFiles, CgoFiles, SFiles, EmbedFiles []string
}

// rootScopeOf lists the root binary's packages for each root architecture
// and joins them.
func rootScopeOf(root string) (rootScope, error) {
	s := rootScope{Packages: map[string]bool{}, Files: map[string]bool{}}
	for _, arch := range rootArchitectures {
		cmd := exec.Command("go", "list", "-deps", "-json", ".")
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		raw, err := cmd.Output()
		if err != nil {
			return s, fmt.Errorf("census scope: go list -deps (linux/%s): %w: %s", arch, err, stderr.String())
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		for {
			var p rootListedPackage
			if err := dec.Decode(&p); err == io.EOF {
				break
			} else if err != nil {
				return s, err
			}
			rel, err := filepath.Rel(root, p.Dir)
			if err != nil || p.Standard || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				continue
			}
			dir := filepath.ToSlash(rel)
			s.Packages[dir] = true
			for _, list := range [][]string{p.GoFiles, p.CgoFiles, p.SFiles, p.EmbedFiles} {
				for _, f := range list {
					s.Files[filepath.ToSlash(filepath.Join(rel, f))] = true
				}
			}
		}
	}
	if !s.Packages["."] {
		return s, fmt.Errorf("census scope: the module root builds no binary")
	}
	return s, nil
}

// rootReadScoped scans the tree at root and narrows the scan to the root
// binary's source (rootReadScope).
func rootReadScoped(root string) (rootReadScan, error) {
	raw, err := rootReadProduction(root)
	if err != nil {
		return raw, err
	}
	s, err := rootScopeOf(root)
	if err != nil {
		return raw, err
	}
	return rootReadScope(root, raw, s)
}

// rootReadScopedShared is rootReadScoped for the repository, scanned once
// per test process: the census, census-propose and J4 share it.
var rootReadScopedOnce sync.Map

type rootReadScopedResult struct {
	once sync.Once
	scan rootReadScan
	err  error
}

func rootReadScopedShared(root string) (rootReadScan, error) {
	v, _ := rootReadScopedOnce.LoadOrStore(root, &rootReadScopedResult{})
	r := v.(*rootReadScopedResult)
	r.once.Do(func() { r.scan, r.err = rootReadScoped(root) })
	return r.scan, r.err
}

// rootExecDirs hold what root installs and runs that is not Go: every
// regular file in them is in scope, Markdown aside.
var rootExecDirs = []string{"infra", "internal/host/units"}

// rootReadScope narrows a scan of the whole tree to the root binary's
// source. In scope: every file s lists, the non-Go files the scanner
// takes (units, shell, tf and the like) in a directory of one of its
// packages, and every regular file under infra/ and internal/host/units
// but Markdown (user_data and the units and scripts it installs run as
// root at boot; its IAM decides who writes what root reads). Go
// units come from the scanner, cut to in-scope files; every in-scope
// non-Go file is an external unit, read here, so a file only arm64 embeds
// is fingerprinted too. An envelope is one per directory holding an
// in-scope file, over those files' whole bytes, plus go.mod and go.sum
// for ".".
func rootReadScope(root string, raw rootReadScan, s rootScope) (rootReadScan, error) {
	out := raw
	out.Entries = nil
	out.Declarations = map[string]string{}
	out.Outside = map[string]bool{}
	out.Coverage = map[string]string{}
	files := map[string]bool{}
	for f := range s.Files {
		if strings.HasSuffix(f, ".go") && !raw.Files[f] {
			return out, fmt.Errorf("census scope: the root binary compiles %s, which the census does not scan", f)
		}
		files[f] = true
	}
	for f := range raw.Externals {
		if f == "go.mod" || f == "go.sum" {
			continue
		}
		if s.Packages[filepath.ToSlash(filepath.Dir(f))] {
			files[f] = true
		}
	}
	// Whatever infra installs and whatever a unit runs is root's, whatever
	// its extension (scanner-selftest has none): every regular file under
	// infra/ and the units directory, documentation aside.
	for _, dir := range rootExecDirs {
		err := filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if os.IsNotExist(err) && p == filepath.Join(root, dir) {
				return filepath.SkipDir
			}
			if err != nil {
				return err
			}
			if !d.Type().IsRegular() || strings.HasSuffix(d.Name(), ".md") {
				return nil
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			files[filepath.ToSlash(rel)] = true
			return nil
		})
		if err != nil {
			return out, err
		}
	}
	digests := map[string]string{}
	for f := range files {
		body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f)))
		if err != nil {
			return out, err
		}
		sum := sha256.Sum256(body)
		digests[f] = hex.EncodeToString(sum[:])
	}
	for _, e := range raw.Entries {
		if e.Unit != "external" && files[e.File] {
			out.Entries = append(out.Entries, e)
		}
	}
	for f, digest := range digests {
		if !strings.HasSuffix(f, ".go") {
			out.Entries = append(out.Entries, rootReadEntry{f, "external", "file:external@0", digest})
			out.Declarations[f+":external"] = digest
		}
	}
	for key, digest := range raw.Declarations {
		file, _, _ := strings.Cut(key, ":")
		if strings.HasSuffix(file, ".go") && files[file] {
			out.Declarations[key] = digest
		}
	}
	for key := range raw.Declarations {
		if _, ok := out.Declarations[key]; !ok {
			out.Outside[key] = true
		}
	}
	sort.Slice(out.Entries, func(i, j int) bool {
		a, b := out.Entries[i], out.Entries[j]
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Unit < b.Unit
	})
	rows := map[string][]string{}
	for f, digest := range digests {
		dir := filepath.ToSlash(filepath.Dir(f))
		rows[dir] = append(rows[dir], f+"\x00"+digest)
	}
	if s.Packages["."] {
		for _, f := range []string{"go.mod", "go.sum"} {
			if digest, ok := raw.Externals[f]; ok {
				rows["."] = append(rows["."], f+"\x00"+digest)
			}
		}
	}
	for dir, lines := range rows {
		sort.Strings(lines)
		sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
		out.Coverage[dir] = hex.EncodeToString(sum[:])
	}
	return out, nil
}

// checkRootScopeIsBinary is the guard: asked independently (go list's
// template output, per architecture), every package the root binary links
// from this module has an envelope, every file it embeds is a census
// unit, and every Go envelope belongs to such a package.
func checkRootScopeIsBinary(root string, scan rootReadScan) ([]string, error) {
	var errs []string
	listed := map[string]bool{}
	for _, arch := range rootArchitectures {
		cmd := exec.Command("go", "list", "-deps", "-f", `{{if not .Standard}}{{.Dir}}|{{join .EmbedFiles ","}}{{end}}`, ".")
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		raw, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("go list (linux/%s): %w: %s", arch, err, stderr.String())
		}
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			dir, embeds, _ := strings.Cut(line, "|")
			if dir == "" {
				continue
			}
			rel, err := filepath.Rel(root, dir)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				continue
			}
			rel = filepath.ToSlash(rel)
			listed[rel] = true
			if _, ok := scan.Coverage[rel]; !ok {
				errs = append(errs, fmt.Sprintf("the root binary (linux/%s) links %s, which has no census envelope", arch, rel))
			}
			for _, e := range strings.Split(embeds, ",") {
				if e == "" {
					continue
				}
				f := filepath.ToSlash(filepath.Join(rel, e))
				if !rootReadScanned(scan, f+":external") {
					errs = append(errs, fmt.Sprintf("%s embeds %s (linux/%s), which the census does not fingerprint", rel, f, arch))
				}
			}
		}
	}
	goDirs := map[string]bool{}
	for _, e := range scan.Entries {
		if strings.HasSuffix(e.File, ".go") {
			goDirs[filepath.ToSlash(filepath.Dir(e.File))] = true
		}
	}
	for dir := range goDirs {
		if !listed[dir] {
			errs = append(errs, "census Go units in "+dir+", which the root binary does not link")
		}
	}
	sort.Strings(errs)
	return errs, nil
}

// rootExecRef finds a repository file a terraform file installs.
var rootExecRef = regexp.MustCompile(`\$\{path\.module\}/([^"}\s)]+)`)

// checkRootExecInputs is the guard on what root executes outside Go: a
// file a terraform file under infra/ reads by ${path.module}, and a
// repository file whose name a unit's Exec line runs (by base name, as
// infra installs scanner-selftest to /usr/local/sbin), must each be a
// fingerprinted census unit.
func checkRootExecInputs(root string, scan rootReadScan) ([]string, error) {
	var errs []string
	byName := map[string][]string{}
	var units, tf []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		byName[d.Name()] = append(byName[d.Name()], rel)
		switch {
		case strings.HasSuffix(rel, ".service") && (strings.HasPrefix(rel, "infra/") || strings.HasPrefix(rel, "internal/host/units/")):
			units = append(units, rel)
		case strings.HasPrefix(rel, "infra/") && (strings.HasSuffix(rel, ".tf") || strings.HasSuffix(rel, ".tftpl")):
			tf = append(tf, rel)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	printed := func(f string) bool { return rootReadScanned(scan, f+":external") }
	for _, f := range tf {
		body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f)))
		if err != nil {
			return nil, err
		}
		for _, m := range rootExecRef.FindAllStringSubmatch(string(body), -1) {
			target := filepath.ToSlash(filepath.Join(filepath.Dir(f), m[1]))
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(target))); err == nil && !printed(target) {
				errs = append(errs, f+" installs "+target+", which has no census fingerprint")
			}
		}
	}
	for _, f := range units {
		body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f)))
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(string(body), "\n") {
			key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
			if !ok || !(strings.HasPrefix(key, "ExecStart") || strings.HasPrefix(key, "ExecStop") || key == "ExecReload" || key == "ExecCondition") {
				continue
			}
			for _, tok := range strings.Fields(value) {
				tok = strings.TrimLeft(tok, "-@:+!")
				if !strings.HasPrefix(tok, "/") {
					continue
				}
				for _, target := range byName[filepath.Base(tok)] {
					if !printed(target) {
						errs = append(errs, f+" runs "+target+" ("+tok+"), which has no census fingerprint")
					}
				}
			}
		}
	}
	sort.Strings(errs)
	return errs, nil
}

// checkRootNoCgo refuses cgo: the census lists the root binary with cgo
// off, as releases build it, so a package of the root binary that holds
// cgo files on a linux build with cgo on would be source the census does
// not see.
func checkRootNoCgo(root string) ([]string, error) {
	var errs []string
	for _, arch := range rootArchitectures {
		cmd := exec.Command("go", "list", "-deps", "-f", `{{if not .Standard}}{{.Dir}}|{{join .CgoFiles ","}}{{end}}`, ".")
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=1")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		raw, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("go list (linux/%s, cgo on): %w: %s", arch, err, stderr.String())
		}
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			dir, cgo, _ := strings.Cut(line, "|")
			rel, err := filepath.Rel(root, dir)
			if dir == "" || err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || cgo == "" {
				continue
			}
			errs = append(errs, fmt.Sprintf("%s holds cgo files (linux/%s): %s; the census scans the root binary with cgo off", filepath.ToSlash(rel), arch, cgo))
		}
	}
	sort.Strings(errs)
	return errs, nil
}

func removeFile(root, rel string) error {
	return os.Remove(filepath.Join(root, filepath.FromSlash(rel)))
}

func sortedStrings(s []string) []string {
	out := append([]string(nil), s...)
	sort.Strings(out)
	return out
}

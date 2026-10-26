package provision

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

type rootReadEntry struct{ File, Unit, Kinds, Digest string }
type rootReadScan struct {
	Declarations map[string]string
	Entries      []rootReadEntry
	Coverage     map[string]string
	Fields       []string
	// Dirs is every directory the scan walked, holding scanned source or
	// not, and Files every file it read. Root is the tree scanned, for the
	// Lstat proof in absent; an in-memory fixture leaves it empty.
	Dirs  map[string]bool
	Files map[string]bool
	Root  string
	// Outside is every declaration in the tree that root does not run, in
	// a scan narrowed to the census's scope (rootReadScope); nil in a scan
	// of the whole tree.
	Outside map[string]bool
	// Externals is each non-Go file's digest (go.mod and go.sum too).
	Externals map[string]string
}

// absent reports whether the scan proves a path (slash-relative) gone: not
// a walked directory or a read file, and, for a real tree, absent by Lstat
// with no symlinked ancestor (rootReadPathAbsent). WalkDir does not follow
// a directory symlink, so a walk alone cannot see a retired directory
// brought back as one (Astra review of R0, P1). A scan with no directory
// list proves nothing.
func (s rootReadScan) absent(rel string) bool {
	if s.Dirs == nil || s.Dirs[rel] || s.Files[rel] {
		return false
	}
	return s.Root == "" || rootReadPathAbsent(s.Root, rel)
}

// rootReadPathAbsent walks rel's components below root by Lstat: absent
// once a component does not exist, provided every component before it is
// a real directory. A symlink, a file where a directory should be, an
// Lstat error or a malformed path is not proof of absence.
func rootReadPathAbsent(root, rel string) bool {
	if rel == "" || strings.HasPrefix(rel, "/") {
		return false
	}
	parts := strings.Split(rel, "/")
	p := root
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	for _, part := range parts {
		p = filepath.Join(p, part)
		fi, err := os.Lstat(p)
		if os.IsNotExist(err) {
			return true
		}
		if err != nil || fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() {
			return false
		}
	}
	return false
}

// Match names conservatively, including method values, aliases and writes.
// Scanning all production packages avoids an unsound static call graph for
// callbacks, interfaces, root CLI invocations, and build-tagged root helpers.
var rootReadIO = strings.Fields(`Open OpenFile OpenRoot OpenInRoot Openat Openat2 Openat64 OpenByHandleAt OpenTree Fdopen Create CreateTemp ReadFile ReadDir Readlink Readlinkat Read ReadAt ReadFrom ReadAll ReadBytes ReadString Readdir Readdirnames Stat Lstat Fstat Fstatat Statx Statfs Fstatfs Access Faccessat Faccessat2 EvalSymlinks Glob Walk WalkDir Mmap Sendfile CopyFileRange Splice Query QueryContext QueryRow QueryRowContext Prepare PrepareContext Syscall Syscall6 RawSyscall RawSyscall6 Command CommandContext StartProcess Exec LoadLibrary LoadDLL NewLazyDLL NewLazySystemDLL`)

type rootReadPackage struct {
	Dir, ImportPath, Export       string
	GoFiles, CgoFiles, EmbedFiles []string
}

func rootReadTyped(root string) (map[string]string, map[string]bool, error) {
	cmd := exec.Command("go", "list", "-deps", "-export", "-json", "./...")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil {
		return nil, nil, fmt.Errorf("census package exports: %w: %s", err, stderr.String())
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var packages []rootReadPackage
	exports := map[string]string{}
	for {
		var p rootReadPackage
		err = dec.Decode(&p)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		packages = append(packages, p)
		exports[p.ImportPath] = p.Export
	}
	sites := map[string]string{}
	active := map[string]bool{}
	for _, p := range packages {
		rel, err := filepath.Rel(root, p.Dir)
		if err != nil {
			return nil, nil, err
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		fset := token.NewFileSet()
		var files []*ast.File
		for _, name := range append(p.GoFiles, p.CgoFiles...) {
			path := filepath.Join(p.Dir, name)
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return nil, nil, err
			}
			files = append(files, f)
			active[path] = true
		}
		for _, name := range p.EmbedFiles {
			path := filepath.Join(p.Dir, name)
			if _, ok := active[path]; !ok {
				active[path] = false
			}
		}
		if len(files) == 0 {
			continue
		}
		imp := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
			if exports[path] == "" {
				return nil, fmt.Errorf("no export for %s", path)
			}
			return os.Open(exports[path])
		})
		cfg := types.Config{Importer: imp, GoVersion: "go1.26", Sizes: types.SizesFor("gc", "amd64")}
		info := types.Info{Selections: map[*ast.SelectorExpr]*types.Selection{}, Uses: map[*ast.Ident]types.Object{}}
		if _, err := cfg.Check(p.ImportPath, fset, files, &info); err != nil {
			return nil, nil, fmt.Errorf("census types %s: %w", p.ImportPath, err)
		}
		selectorBases := map[ast.Node]bool{}
		for _, f := range files {
			ast.Inspect(f, func(n ast.Node) bool {
				if s, ok := n.(*ast.SelectorExpr); ok {
					selectorBases[s.X] = true
				}
				return true
			})
		}
		for id, obj := range info.Uses {
			v, ok := obj.(*types.Var)
			if !ok || selectorBases[id] {
				continue
			}
			typ := types.Unalias(v.Type())
			for {
				switch t := types.Unalias(typ).(type) {
				case *types.Pointer:
					typ = t.Elem()
				case *types.Slice:
					typ = t.Elem()
				case *types.Array:
					typ = t.Elem()
				case *types.Map:
					typ = t.Elem()
				default:
					goto peeled
				}
			}
		peeled:
			n, ok := types.Unalias(typ).(*types.Named)
			if !ok || n.Obj().Pkg() == nil || n.Obj().Pkg().Path() != "github.com/carlosframework/platform/internal/registry" || n.Obj().Name() == "Registry" {
				continue
			}
			if _, ok = n.Underlying().(*types.Struct); !ok {
				continue
			}
			pos := fset.Position(id.Pos())
			sites[fmt.Sprintf("%s@%d:%d", pos.Filename, pos.Offset, fset.Position(id.End()).Offset)] = "whole:" + n.Obj().Name()
		}
		for expr, sel := range info.Selections {
			field, ok := sel.Obj().(*types.Var)
			if !ok || !field.IsField() || field.Pkg() == nil || field.Pkg().Path() != "github.com/carlosframework/platform/internal/registry" {
				continue
			}
			pos := fset.Position(expr.Pos())
			sites[fmt.Sprintf("%s@%d:%d", pos.Filename, pos.Offset, fset.Position(expr.End()).Offset)] = "registry:" + field.Name()
		}
	}
	return sites, active, nil
}

func rootReadProduction(root string) (rootReadScan, error) {
	out := rootReadScan{Coverage: map[string]string{}, Declarations: map[string]string{}, Dirs: map[string]bool{}, Files: map[string]bool{}, Root: root, Externals: map[string]string{}}
	typed, active, err := rootReadTyped(root)
	if err != nil {
		return out, err
	}
	files := map[string][]byte{}
	extra := map[string][]byte{}
	for path, compiled := range active {
		if compiled {
			continue
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return out, err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return out, err
		}
		extra[filepath.ToSlash(rel)] = body
	}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && (strings.HasPrefix(d.Name(), ".") || strings.HasPrefix(d.Name(), "_") || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			rel, e := filepath.Rel(root, p)
			if e != nil {
				return e
			}
			out.Dirs[filepath.ToSlash(rel)] = true
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			if strings.HasSuffix(p, ".s") || strings.HasSuffix(p, ".sh") || strings.HasSuffix(p, ".service") || strings.HasSuffix(p, ".path") || strings.HasSuffix(p, ".socket") || strings.HasSuffix(p, ".timer") || strings.HasSuffix(p, ".conf") || strings.HasSuffix(p, ".tf") || strings.HasSuffix(p, ".tftpl") || strings.HasSuffix(p, ".tmpl") || d.Name() == "go.mod" || d.Name() == "go.sum" {
				b, e := os.ReadFile(p)
				if e != nil {
					return e
				}
				rel, e := filepath.Rel(root, p)
				if e != nil {
					return e
				}
				extra[filepath.ToSlash(rel)] = b
			}
			return nil
		}
		b, e := os.ReadFile(p)
		if e != nil {
			return e
		}
		rel, e := filepath.Rel(root, p)
		if e != nil {
			return e
		}
		files[filepath.ToSlash(rel)] = b
		return nil
	})
	if err != nil {
		return out, err
	}
	for path, compiled := range active {
		if !compiled {
			continue
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return out, err
		}
		if _, ok := files[filepath.ToSlash(rel)]; !ok {
			return out, fmt.Errorf("production input source excluded from census: %s", path)
		}
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
		out.Files[p] = true
	}
	for p := range extra {
		out.Files[p] = true
	}
	sort.Strings(paths)
	fields := map[string]bool{}
	// Derive names from ALL registry structs, including embedded ownership,
	// timers, archives, and the typed registry-child transport. No field list
	// in the test can silently omit a newly added registry column.
	for _, p := range paths {
		if filepath.ToSlash(filepath.Dir(p)) != "internal/registry" {
			continue
		}
		f, e := parser.ParseFile(token.NewFileSet(), p, files[p], 0)
		if e != nil {
			return out, e
		}
		ast.Inspect(f, func(n ast.Node) bool {
			s, ok := n.(*ast.StructType)
			if !ok {
				return true
			}
			for _, f := range s.Fields.List {
				for _, n := range f.Names {
					fields[n.Name] = true
				}
				if len(f.Names) == 0 {
					fields[censusRecvName(f.Type)] = true
				}
			}
			return true
		})
	}
	for f := range fields {
		out.Fields = append(out.Fields, f)
	}
	sort.Strings(out.Fields)
	ioNames := map[string]bool{}
	for _, n := range rootReadIO {
		ioNames[n] = true
	}
	coverage := map[string][]string{}
	for _, p := range paths {
		src := files[p]
		sum := sha256.Sum256(src)
		dir := filepath.ToSlash(filepath.Dir(p))
		coverage[dir] = append(coverage[dir], p+"\x00"+hex.EncodeToString(sum[:]))
		fset := token.NewFileSet()
		f, e := parser.ParseFile(fset, p, src, 0)
		if e != nil {
			return out, e
		}
		grouped := map[string]int{}
		for _, decl := range f.Decls {
			name, ok := rootReadDeclName(decl, grouped)
			if !ok {
				continue
			}
			start, end := fset.Position(decl.Pos()).Offset, fset.Position(decl.End()).Offset
			var kinds []string
			done := map[*ast.Ident]bool{}
			ast.Inspect(decl, func(n ast.Node) bool {
				mark := func(kind string, pos token.Pos) {
					kinds = append(kinds, fmt.Sprintf("%s@%d", kind, fset.Position(pos).Offset-start))
				}
				switch n := n.(type) {
				case *ast.SelectorExpr:
					if field := typed[fmt.Sprintf("%s@%d:%d", filepath.Join(root, filepath.FromSlash(p)), fset.Position(n.Pos()).Offset, fset.Position(n.End()).Offset)]; field != "" {
						mark(field, n.Pos())
					} else if !active[filepath.Join(root, filepath.FromSlash(p))] && fields[n.Sel.Name] {
						mark("candidate:"+n.Sel.Name, n.Pos())
					}
					if ioNames[n.Sel.Name] {
						mark("file:"+n.Sel.Name, n.Pos())
					}
					done[n.Sel] = true
				case *ast.Ident:
					if kind := typed[fmt.Sprintf("%s@%d:%d", filepath.Join(root, filepath.FromSlash(p)), fset.Position(n.Pos()).Offset, fset.Position(n.End()).Offset)]; strings.HasPrefix(kind, "whole:") {
						mark(kind, n.Pos())
					}
					// Includes unqualified functions, function-field declarations, dot
					// imports, and aliases of an input primitive. Definitions overcount.
					if !done[n] && ioNames[n.Name] {
						mark("file:"+n.Name, n.Pos())
					}
				case *ast.BasicLit:
					if n.Kind == token.STRING && (strings.Contains(n.Value, "/data") || strings.Contains(n.Value, "CARLOS_DATA") || strings.Contains(n.Value, "DATA_DIR")) {
						mark("data-literal", n.Pos())
					}
				}
				return true
			})
			sum := sha256.Sum256(src[start:end])
			out.Declarations[p+":"+name] = hex.EncodeToString(sum[:])
			if len(kinds) == 0 {
				continue
			}
			sort.Strings(kinds)
			s := sha256.Sum256(src[start:end])
			out.Entries = append(out.Entries, rootReadEntry{p, name, strings.Join(kinds, ","), hex.EncodeToString(s[:])})
		}
	}
	// A source envelope pins even declarations that use a previously unknown
	// input primitive, indirect reflection, inline assembly or a wrapper. A
	// changed/new source cannot disappear through a scanner naming blind spot.
	for p, body := range extra {
		sum := sha256.Sum256(body)
		dir := filepath.ToSlash(filepath.Dir(p))
		coverage[dir] = append(coverage[dir], p+"\x00"+hex.EncodeToString(sum[:]))
		out.Externals[p] = hex.EncodeToString(sum[:])
		// A shell command or unit can read data via a variable. Review the
		// complete file as authority, rather than matching only literal /data.
		if p != "go.mod" && p != "go.sum" {
			out.Declarations[p+":external"] = hex.EncodeToString(sum[:])
			out.Entries = append(out.Entries, rootReadEntry{p, "external", "file:external@0", hex.EncodeToString(sum[:])})
		}
	}
	sort.Slice(out.Entries, func(i, j int) bool {
		a, b := out.Entries[i], out.Entries[j]
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Unit < b.Unit
	})
	for dir, rows := range coverage {
		sort.Strings(rows)
		s := sha256.Sum256([]byte(strings.Join(rows, "\n")))
		out.Coverage[dir] = hex.EncodeToString(s[:])
	}
	return out, nil
}

// rootReadDeclName names a top-level declaration as the census keys it:
// a func or method ("T.M"), "type T", "var x" or "const x", or "var#N" for
// the Nth grouped declaration of its token in the file (grouped counts
// them). Imports and anything else are not units.
func rootReadDeclName(decl ast.Decl, grouped map[string]int) (string, bool) {
	var name string
	switch d := decl.(type) {
	case *ast.FuncDecl:
		name = d.Name.Name
		if d.Recv != nil {
			name = censusRecvName(d.Recv.List[0].Type) + "." + name
		}
	case *ast.GenDecl:
		if d.Tok == token.IMPORT {
			return "", false
		}
		if d.Lparen.IsValid() {
			grouped[d.Tok.String()]++
			name = fmt.Sprintf("%s#%d", d.Tok, grouped[d.Tok.String()])
		} else {
			switch s := d.Specs[0].(type) {
			case *ast.ValueSpec:
				name = d.Tok.String() + " " + s.Names[0].Name
			case *ast.TypeSpec:
				name = "type " + s.Name.Name
			}
		}
	default:
		return "", false
	}
	return name, true
}

type classifiedRootRead struct {
	rootReadEntry
	Class, Task, Basis string
}

type rootReadInventory struct {
	Frozen   map[string]classifiedRootRead
	Removed  map[string]string
	Entries  map[string]classifiedRootRead
	Coverage map[string]string
	// Retired is every envelope a "@coverage <dir> -" retired: its
	// directory must stay out of the tree.
	Retired map[string]bool
	Fields  string
	Legacy  map[string]bool
}

func loadRootReadInventory(path string, inv *rootReadInventory, delta bool) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for i, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		col := strings.Split(line, "\t")
		key := ""
		switch col[0] {
		case "@legacy":
			if len(col) != 9 || len(col[1]) != 64 {
				return fmt.Errorf("%s:%d: legacy fingerprint", path, i+1)
			}
			if _, err := hex.DecodeString(col[1]); err != nil {
				return err
			}
			e := classifiedRootRead{rootReadEntry: rootReadEntry{File: col[2], Unit: col[3], Kinds: col[7], Digest: col[8]}, Class: col[4], Task: col[5], Basis: col[6]}
			if e.Class != "legacy" || rootReadLegacyFingerprint(e) != col[1] {
				return fmt.Errorf("invalid frozen declaration %s:%s", e.File, e.Unit)
			}
			if inv.Frozen == nil {
				inv.Frozen = map[string]classifiedRootRead{}
			}
			identity := e.File + ":" + e.Unit
			if _, exists := inv.Frozen[identity]; exists && !delta {
				return fmt.Errorf("duplicate frozen declaration %s", identity)
			}
			inv.Frozen[identity] = e
			key = "@legacy:" + col[1]
			if inv.Legacy == nil {
				inv.Legacy = map[string]bool{}
			}
			if inv.Legacy[col[1]] {
				return fmt.Errorf("duplicate legacy fingerprint %s", col[1])
			}
			inv.Legacy[col[1]] = true
		case "@removed":
			// H3 may own a removal only under a recorded census ruling (census
			// ruling zddr3); it never becomes a kept owner for an authority,
			// hint or diagnostic row, so rootReadKeptTask stays unchanged.
			owned := rootReadKeptTask(col[3]) || (len(col) == 5 && col[3] == "H3" && strings.HasPrefix(col[4], "census-ruling-"))
			if len(col) != 5 || !owned || strings.TrimSpace(col[4]) == "" {
				return fmt.Errorf("%s:%d: removal needs owner and basis", path, i+1)
			}
			key = col[1] + ":" + col[2]
			if inv.Removed == nil {
				inv.Removed = map[string]string{}
			}
			inv.Removed[key] = col[3] + ";" + col[4]
			key = "@removed:" + key
		case "@fields":
			if len(col) != 2 {
				return fmt.Errorf("%s:%d: fields", path, i+1)
			}
			key = "@fields"
			inv.Fields = col[1]
		case "@coverage":
			if len(col) != 3 {
				return fmt.Errorf("%s:%d: coverage", path, i+1)
			}
			key = "@coverage:" + col[1]
			if col[2] == censusLeftMark {
				// The directory left the census's scope (C2): its envelope
				// goes; back in scope it is an envelope nobody pinned.
				if !delta {
					return fmt.Errorf("%s:%d: an envelope leaves scope only by an overlay", path, i+1)
				}
				if _, ok := inv.Coverage[col[1]]; !ok {
					return fmt.Errorf("%s:%d: unknown envelope %s left scope", path, i+1, col[1])
				}
				delete(inv.Coverage, col[1])
				break
			}
			if col[2] == "-" {
				// A retired envelope (claims cleanup R0): the directory is
				// gone, which compareRootReads checks against the scan.
				if !delta {
					return fmt.Errorf("%s:%d: an envelope is retired only by an overlay", path, i+1)
				}
				if _, ok := inv.Coverage[col[1]]; !ok {
					return fmt.Errorf("%s:%d: retirement of unknown envelope %s", path, i+1, col[1])
				}
				delete(inv.Coverage, col[1])
				if inv.Retired == nil {
					inv.Retired = map[string]bool{}
				}
				inv.Retired[col[1]] = true
				break
			}
			inv.Coverage[col[1]] = col[2]
			delete(inv.Retired, col[1])
		case "@remove":
			if !delta || len(col) != 3 {
				return fmt.Errorf("%s:%d: removal", path, i+1)
			}
			key = col[1] + ":" + col[2]
			if _, ok := inv.Entries[key]; !ok {
				return fmt.Errorf("removal of unknown %s", key)
			}
			delete(inv.Entries, key)
		default:
			if len(col) != 7 {
				return fmt.Errorf("%s:%d: entry", path, i+1)
			}
			entry := classifiedRootRead{rootReadEntry: rootReadEntry{File: col[0], Unit: col[1], Kinds: col[5], Digest: col[6]}, Class: col[2], Task: col[3], Basis: col[4]}
			key = entry.File + ":" + entry.Unit
			if entry.Class != "authority" && entry.Class != "hint" && entry.Class != "diagnostic" && entry.Class != "legacy" {
				return fmt.Errorf("unclassified %s", key)
			}
			if entry.Class == "legacy" && (entry.Task != "accepted-legacy" || !strings.HasPrefix(entry.Basis, "accepted-legacy;rev3=")) {
				return fmt.Errorf("invalid legacy disposition %s", key)
			}
			if entry.Class == "authority" && !rootReadKeptTask(entry.Task) {
				return fmt.Errorf("authority without kept-family owner %s", key)
			}
			if entry.Task == "" || entry.Basis == "" {
				return fmt.Errorf("no disposition for %s", key)
			}
			if !delta {
				if _, ok := inv.Entries[key]; ok {
					return fmt.Errorf("duplicate %s", key)
				}
			}
			inv.Entries[key] = entry
		}
		if seen[key] {
			return fmt.Errorf("duplicate inventory row %s", key)
		}
		seen[key] = true
	}
	return nil
}

func rootReadKeptTask(tasks string) bool {
	for _, task := range strings.Split(tasks, ",") {
		switch task {
		case "A", "B", "B2", "B3", "B4", "C", "D", "E1", "E2", "E3", "E4", "F", "G":
			return true
		}
	}
	return false
}

func rootReadLegacyFingerprint(e classifiedRootRead) string {
	line := strings.Join([]string{e.File, e.Unit, e.Class, e.Task, e.Basis, e.Kinds, e.Digest}, "\t")
	sum := sha256.Sum256([]byte(line))
	return hex.EncodeToString(sum[:])
}

func rootReadLegacySeal(inv rootReadInventory) string {
	var frozen []string
	for hash := range inv.Legacy {
		frozen = append(frozen, hash)
	}
	sort.Strings(frozen)
	sum := sha256.Sum256([]byte(strings.Join(frozen, "\n")))
	return hex.EncodeToString(sum[:])
}

func checkRootReadLegacy(inv rootReadInventory, seal string) []string {
	var errs []string
	if rootReadLegacySeal(inv) != seal {
		errs = append(errs, "changed legacy freeze; separate scope ruling required")
	}
	for key, e := range inv.Entries {
		if e.Class == "legacy" && !inv.Legacy[rootReadLegacyFingerprint(e)] {
			errs = append(errs, "changed legacy root read "+key+"; reclassify before changing source or disposition")
		}
	}
	sort.Strings(errs)
	return errs
}

func compareRootReads(got rootReadScan, want rootReadInventory) []string {
	var errs []string
	seen := map[string]bool{}
	for _, g := range got.Entries {
		key := g.File + ":" + g.Unit
		if seen[key] {
			errs = append(errs, "duplicate scanned unit "+key)
		}
		seen[key] = true
		w, ok := want.Entries[key]
		if !ok {
			errs = append(errs, "unclassified root read "+key+" "+g.Kinds)
			continue
		}
		if w.Kinds != g.Kinds || w.Digest != g.Digest {
			errs = append(errs, "changed root read "+key+"; review class, task, sites and digest")
		}
	}
	for key := range want.Entries {
		if !seen[key] && !(want.Entries[key].Class != "legacy" && want.Entries[key].Kinds == "" && got.Declarations[key] == want.Entries[key].Digest) {
			errs = append(errs, "stale root read "+key)
		}
	}
	for dir, hash := range got.Coverage {
		if want.Coverage[dir] != hash {
			errs = append(errs, "changed root source envelope "+dir)
		}
	}
	for dir := range want.Coverage {
		if _, ok := got.Coverage[dir]; !ok {
			errs = append(errs, "stale root source envelope "+dir)
		}
	}
	// The directory must stay absent by Lstat, symlinks included.
	for dir := range want.Retired {
		if !got.absent(dir) {
			errs = append(errs, "retired root source envelope still present "+dir)
		}
	}
	if strings.Join(got.Fields, ",") != want.Fields {
		errs = append(errs, "changed registry schema")
	}
	sort.Strings(errs)
	return errs
}

func TestPlan14RootReadCensus(t *testing.T) {
	// Reads the source tree and testdata only (go list writes nothing
	// here but the build cache), so it runs in parallel.
	t.Parallel()
	root := censusRoot(t)
	got, err := rootReadScopedShared(root)
	if err != nil {
		t.Fatal(err)
	}
	inv, seal := rootReadChain(t, root)
	errs := append(compareRootReads(got, inv), checkRootReadLegacy(inv, seal)...)
	errs = append(errs, checkRootReadDeclarations(got, inv)...)
	if len(errs) > 0 {
		t.Fatalf("root read census: %d discrepancies\n%s\n\nmake census-card shows what changed; make census-propose NAME=<branch> CLAIMS=<file> writes the overlay and its approval card (AGENTS.md, The census)", len(errs), strings.Join(errs, "\n"))
	}
	counts := map[string]int{}
	sites := 0
	for _, e := range inv.Entries {
		counts[e.Class]++
		sites += len(strings.Split(e.Kinds, ","))
	}
	t.Logf("%d units, %d sites, %d source envelopes; classes %v", len(inv.Entries), sites, len(inv.Coverage), counts)
}

// rootReadChain loads the census inventory: the base (C2's re-base,
// census-base.tsv) under its seal, then the overlays the chain manifest
// lists, each loaded only after its predecessor's seal is checked
// (rootReadManifestIn). It returns the inventory and the seal the last
// overlay leaves.
func rootReadChain(t testing.TB, root string) (rootReadInventory, string) {
	t.Helper()
	return rootReadChainBefore(t, root, "")
}

// rootReadBase is the census's base since the re-base (C2): the archived
// chain's effective inventory narrowed to code root runs, dispositions
// unchanged (TestCensusRebaseCarriesDispositions), sealed by
// rootReadBaseSeal.
const rootReadBase = "internal/provision/testdata/census-base.tsv"

const rootReadBaseSeal = "cde7633fb2f680b355d65b17a1e21333754c675f672178d5e80902506c83b40c"

// rootReadChainBefore is rootReadChain without the manifest's last overlay
// when that overlay is the file named last (a census-propose re-run
// proposing against the chain before its own overlay); "" loads it all.
func rootReadChainBefore(t testing.TB, root, last string) (rootReadInventory, string) {
	t.Helper()
	inv := rootReadInventory{Entries: map[string]classifiedRootRead{}, Coverage: map[string]string{}}
	if err := loadRootReadInventory(filepath.Join(root, rootReadBase), &inv, false); err != nil {
		t.Fatal(err)
	}
	return rootReadManifestIn(t, root, "internal/provision/testdata", inv, rootReadBaseSeal, last)
}

// rootReadArchive holds the census before the re-base (C2): the old base,
// its 117 overlays and their manifest. J4's inventory and the re-base's
// own check (TestCensusRebaseCarriesDispositions) read it.
const rootReadArchive = "internal/provision/testdata/archive"

// rootReadArchivedChain replays the archived chain: the old base and every
// overlay in order, each loaded only after its predecessor's seal is
// checked, then the archived manifest's overlays.
func rootReadArchivedChain(t testing.TB, root string) (rootReadInventory, string) {
	t.Helper()
	var err error
	inv := rootReadInventory{Entries: map[string]classifiedRootRead{}, Coverage: map[string]string{}}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads.tsv"), &inv, false); err != nil {
		t.Fatal(err)
	}
	// This is the explicitly pinned integrated variant, not a generic waiver.
	// Its exact full production envelope still has to match.
	seal := "eded8ea32c869352dd0f15b20e817ff91bdb45844c97b9c72883e603a0b1ec16"
	_, err = os.Stat(filepath.Join(root, "internal/host/movesheldrelease_production.go"))
	if err == nil {
		seal = "fddd1cfd0391db80770074c47156dca161c5618d0d92da08669aea2cc22dcf9e"
		if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-moves.tsv"), &inv, true); err != nil {
			t.Fatal(err)
		}
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-merge.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "c88a37629c95dd397beeb95f5ef101438fa884ac04dc4435aa55387b897d393c"
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-fix1.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "c3351f27f6467fc33b319b36a7e64b75b2d992232f956d9c6243cc49e0c05396"
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-fix2.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-merge3.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "65dba959f80cc47e9fd99be145ba8b24bb3b37ffaf77b47d1b9cc3e01da14b47"
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-fix4.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-fix5.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-fix6.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-zddr3.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census ruling zddr3 (#272): the exec shim's accepted-legacy rows and the
	// three refreshed legacy rows add thirteen frozen declarations.
	seal = "c748e02bfe907a009ef42eb544b1a44fe813f4f7c13e454be3980aec4fade568"
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-hotfix281.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "6da50872e15f7f396d23e5b1b2e044a73cd9e5c07d85c8e22252b0a1a5304bbd"
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-zddr4.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census ruling zddr4 (zero-downtime rev 19, Gate F, #272): ten changed
	// activator rows and four new ones (generation socket directories) add
	// fourteen frozen declarations.
	seal = "e736a5e2652cc546db02c5a385ae7da9fa8a4313d3064f6b431642431974d65d"
	// Census overlay reserved285 (#285): envelope-only, for the reserved-sqid
	// skip in the account allocator and its materialization log line. No
	// root-read unit changes, so the legacy seal above stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-reserved285.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-292.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census ruling 292 (amadan #292, platform-1e, extended): the agent's
	// shutdown gates, the legacy run unit's termination proof, the retried
	// conditional lease release, and root's per-host ordering of legacy run
	// starts against stops (type Server, J2,J4). Eight changed activator
	// rows, three new proof units and the reclassified instance-control
	// Server declaration add twelve frozen declarations.
	seal = "3b2506dd2ab3986d0df0ceda7f596e5a46ea4d1dfbc17b1d0fd8d5f176e8038d"
	// Census ruling 275 (amadan #275, platform-1e): envelope-only, for the SDK
	// clients held as method values in awsinv, alerting, host, edge and
	// steering. No root-read unit changed or was added, so the legacy seal
	// above stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-census-ruling-275.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-census-ruling-owed.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census ruling owed (amadan #272, zdd-owed-items, platform-1e): a cold
	// wake's build-state record is written at its first exec, after the
	// replica-key gate and the cgroup refusals, and the exec is decided
	// again after the write. Four changed activator rows add four frozen
	// declarations.
	seal = "79db70c4c396457e563bf792027f98eeed7cef3dc54fff8abedb025e7db1dfbb"
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	// Census ruling carlos-run (Plan 14 controller, 2026-10-14): the
	// carlos-run branch's overlay (carlos run, #259), loaded last, after
	// census ruling owed. It adds 59 frozen declarations: the 58 it was ruled
	// with, and instance control's type Server, which census ruling 292 made
	// accepted-legacy and which this overlay re-digests as main classed it.
	// Its four instance-control rows are accepted legacy on two conditions,
	// recorded in the overlay's header: the cmd template-equality test
	// stays, and the cmd verb stays on refuseStagedExe.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-carlos-run.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "96e521e60dfc0b55e2bc08adbb7a7682a607a30599a8cf66e7c5689d6cf7fe5a"
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	// Census ruling seeded-instances (Plan 14 controller, 2026-10-14): the
	// seeded-instances branch's overlay (seeded instances, #260 and #261),
	// loaded last, after carlos-run's. It adds 98 frozen declarations. The
	// seeds floor's root readers are authority F,J4 and deny-only;
	// CollectCensusSeeds and ImportJournalHosts are authority G on the
	// condition, recorded in the overlay's header, that they only ever feed
	// a refusal. Its last block is census ruling 292fix (Plan 14 controller,
	// 2026-10-15), an extension of census ruling 292 for the seeded pre-land
	// review's P2: doWake, cleanupFailedWake and reapUnprovenWake, accepted
	// legacy as on main.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-seeded-instances.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "10e024eccd584f40b64e959a105c551302585e3e14e55104fc250dae5960898a"
	// Census overlay hostfiles-cap-236 (amadan #236): envelope-only, for
	// hostfiles exporting its cap rule as RestorableWithinCap. No root-read
	// unit changed or was added, so the legacy seal above stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-hostfiles-cap-236.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	// Census overlay moves-overcap-cut-236 (#236, moves' part of Paul's
	// ruling of 2026-10-15), loaded last: the moves source round's files
	// manifest preflight, under census ruling moves-overcap-cut-236
	// (platform-1e, 2026-10-15). sourceRefusal and sourceRound stay
	// accepted-legacy with the ruling's lines, on the binding condition that
	// the preflight is deny-only (the overlay's header). The ruling's
	// extension (fix round 1) covers archive.walk, buildPrepared and
	// readFileBounded for the files tree's cap, on the binding condition that
	// no read falls back to a path-based open when a root open fails. The
	// seal moves; the internal/host and internal/moves/archive envelopes are
	// re-pinned.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-moves-overcap-cut-236.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "fc38db001ebd8825709a8ca9c41cc0e8f165c1b1967e5967347dc9bd3556afec"
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-seed.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// FS-R6 preserves three legacy readers; FS-R10 re-digests the test-only S3 server. Other proposals remain unapproved.
	seal = "624e96c0f0fd397d09575e807f7347f86cbcb109b4b713eb8369f0b64622e483"
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	// Census overlay home-part2 (amadan #236, moves into home part 2): T3's
	// home rule (moves.CompareEnv's targetHome) and the move-portable env
	// pin (moves.Pinned, ReportLaunch, LocalDigest; ExecBackend.LaunchLayers).
	// Twelve changed or new units re-frozen at main's dispositions, ten of
	// them legacy, add ten frozen declarations; Task 4's revert fix adds
	// revertRun.probing, frozen at its sibling units' disposition, an
	// eleventh. Task 5's move door (a home target under host claims)
	// re-freezes Server.handleAPIInstanceMoveRequest and
	// Server.startClaimModeMove at main's dispositions, read sets
	// unchanged, two more. Ruled 2026-10-16 as census-ruling-home-part2
	// (the overlay's header), on the condition that revertRun.probing's
	// re-read accepts only the probe wake's own writes; that check
	// re-pinned revertRun.probing at the same disposition, so the seal moved.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-home-part2.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay fix-empty-app-key (RULING OWED, platform-1e), loaded
	// last: envelope-only, at main's dispositions. The apps/<sqid>/<app>/
	// family key builders refuse an empty or invalid segment, and the box
	// shippers skip a refused app. No root-read unit changed or was added, so
	// the seal below is home-part2's.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-fix-empty-app-key.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "5d1b9b6addf6c9964ed18b417ee5b3d0d49fd43e1acabb775e054bba4b6e314e"
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	// Census overlay region-ha-2a (region HA spec 2, plan 2a), loaded last.
	// Its header says what each plan task added. The accepted-legacy rows
	// it adds are census ruling region-ha-2a's (platform-1e), and move the
	// seal.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-region-ha-2a.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "8198674d8809ef90ecebac55324bfd75e69fb3d73bc27b942f29ca2f43e3fe8d"
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	// Track E precedes Part 3, which records their merged declarations.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-e.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-p3.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-activation-tools.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay region-ha-2b (region HA spec 2, plan 2b), loaded last.
	// Its header says what each plan task added. The rows it adds are
	// census ruling region-ha-2b's (platform-1e); its accepted-legacy rows
	// move the seal.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-region-ha-2b.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "fc584e113d0c6786bdeb3344354ae567c112c607e68f85056352545557a91b5d"
	// Census overlay box-publish-record (carlos system box publish-record),
	// loaded last, under census-ruling-box-publish-record (platform-1e,
	// R1-R4): root unreachable, the verb refuses euid 0 (R1). Envelope-only:
	// it re-pins the internal/host and root package envelopes, adds and
	// changes no root-read unit, and the seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-box-publish-record.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claim-step6-artifacts (claim trial step 6: sign-policy,
	// publish-identity, install-console and guard-arm's parse), loaded last.
	// Ruled by the controller, accepted as proposed
	// (docs/superpowers/notes/census-proposal-claim-step6-artifacts.md). It
	// adds no accepted-legacy row, so the seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-step6-artifacts.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claim-step6-artifacts-fix1 (fix round 1: F1 bounded ELF
	// pre-check, F3 sums bound to the tag, F4 --out reserved before the
	// phase), loaded last, under census-ruling-claim-step6-artifacts-fix1
	// (platform-1e, accepted as proposed). It adds no accepted-legacy row, so
	// the seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-step6-artifacts-fix1.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claim-step6-artifacts-fix2 (fix round 2: F1 name caps,
	// F5 a reserved --out file is never removed), loaded last, under
	// census-ruling-claim-step6-artifacts-fix2 (platform-1e, accepted as
	// proposed). It adds no accepted-legacy row, so the seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-step6-artifacts-fix2.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claim-prev-rehearsal (install-channel --policy: arm an
	// updater-installed box, controller ruling R1), loaded last, under
	// census-ruling-claim-prev-rehearsal (platform-1e, accepted as proposed;
	// docs/superpowers/notes/census-proposal-claim-prev-rehearsal.md). It
	// adds no accepted-legacy row, so the seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-prev-rehearsal.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claim-prev-rehearsal-fix1 (fix round 1: mandatory
	// carlos.prev record, unfinished-update refusal, the census branch for
	// --policy, the hardened policy read), loaded last, under
	// census-ruling-claim-prev-rehearsal-fix1 (platform-1e, accepted as
	// proposed; docs/superpowers/notes/census-proposal-claim-prev-rehearsal.md,
	// "Fix round 1"). It adds no accepted-legacy row, so the seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-prev-rehearsal-fix1.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claim-prev-rehearsal-fix2 (fix round 2: carlos.prev's
	// judgement always finished on --policy's already-installed path),
	// loaded last. Envelope only. Under census-ruling-claim-prev-rehearsal-fix2
	// (platform-1e, accepted as proposed;
	// docs/superpowers/notes/census-proposal-claim-prev-rehearsal.md,
	// "Fix round 2"). The seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-prev-rehearsal-fix2.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay console-invite-delivery (console invite delivery),
	// loaded last, under census-ruling-console-invite-delivery (platform-1e,
	// R1-R5): seven units accepted legacy under the console (carlos-console)
	// or tofu on an operator's machine, since the root carlos binary links
	// neither internal/console nor internal/mail (R1, pinned by
	// TestRootBinaryLinksNoConsoleOrMail); Keymail.SendApp retired by an H3
	// census-ruling removal (R2); the rev3 tag rewritten to the ruling's
	// name (R4). The ruling is the scope ruling the freeze needs, and the
	// seal moves.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-console-invite-delivery.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claim-untagged-pointer (install-channel --policy takes
	// --identity, the published release identity, because the channel
	// pointer carlos system update writes before a floor is published
	// carries no release tag; controller ruling R1), loaded last, under
	// census-ruling-claim-untagged-pointer (platform-1e, accepted as
	// proposed; docs/superpowers/notes/census-proposal-claim-untagged-pointer.md):
	// channelInstall.run and openChannelPolicy re-pinned with corrected
	// bases at unchanged digests, sites and class F,J4, and the internal/host
	// envelope re-pinned. It adds no accepted-legacy row, so the seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-untagged-pointer.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claim-untagged-pointer-fix1 (review fix round 1: a
	// missing identity object gets its own refusal; openChannelPolicy's
	// comment names both files), loaded last. Envelope only. Under
	// census-ruling-claim-untagged-pointer-fix1 (platform-1e, accepted as
	// proposed; docs/superpowers/notes/census-proposal-claim-untagged-pointer.md,
	// "Fix round 1"). The seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-untagged-pointer-fix1.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claim-untagged-pointer-fix2 (Paul's copy approval
	// applied: the re-approved RHB-C19 usage), loaded last. Envelope only.
	// Under census-ruling-claim-untagged-pointer-fix2 (platform-1e, accepted
	// as proposed; docs/superpowers/notes/census-proposal-claim-untagged-pointer.md,
	// "Fix round 2"). The seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-untagged-pointer-fix2.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claim-guard-umask (guard-arm's directories ignore the
	// caller's umask), loaded last, under census-ruling-claim-guard-umask
	// (platform-1e): RunSystemGuardArm re-pinned at its class F,J4, the new
	// mkdirAllExact classified G,J4, and the internal/host envelope
	// re-pinned. It adds no accepted-legacy row, so the seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-guard-umask.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay adopt-unit-root-pass-315 (amadan #315: a non-root agent
	// hands a named unit's routes to the root pass), loaded last. Ruled by the census owner on #280
	// (census-ruling-315, accepted as proposed): adoptHost re-pinned at its
	// class, type passConfig gains a bool, and unitServed (new) classified
	// with processGroup, whose membership it inverts. Both envelopes
	// re-pinned. It adds no accepted-legacy row, so the seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-adopt-unit-root-pass-315.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay bootstrap-carlos-follows-316 (amadan #316: system status
	// compares bootstrap/carlos with stable's build), loaded last. Envelope
	// only, ruled accepted by the census owner on #280. The seal
	// stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-bootstrap-carlos-follows-316.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "53b3cbb6f46d657ce32f49dad84dae79316c80da949ccf37273833eef5c5b2d7"
	// Census overlay claim-step8-readiness (dev cohort-1 step 8: the backfill
	// phases, leo's migration census classes and window masks, the floor and
	// retry directories' umask, and the absent legacy journal directory),
	// loaded last. RULED (platform-1e, 2026-10-20): accepted as proposed
	// (docs/superpowers/notes/census-proposal-claim-step8-readiness.md),
	// marked rev3=census-ruling-claim-step8-readiness. It adds no accepted-legacy
	// row, so the seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-step8-readiness.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claim-empty-cohort-fix1 (fix round 1 for
	// claim-empty-cohort-done: Backfill.Done lists the records again before
	// and after its write; the root migration repairs its floor directories
	// before the first floor read), loaded last. Ruled by platform-1e, accepted as
	// proposed (docs/superpowers/notes/census-proposal-claim-step8-readiness.md,
	// "Fix round 1"). It adds no accepted-legacy row, so the seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-empty-cohort-fix1.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claim-empty-cohort-fix2 (fix round 2: the floor repair
	// walks from / by descriptor and checks every ancestor before it makes
	// or changes anything, through walkNoFollowDir, consoleDir's walk
	// factored out unchanged), loaded last. Ruled by platform-1e, accepted as proposed
	// (docs/superpowers/notes/census-proposal-claim-step8-readiness.md,
	// "Fix round 2"). It adds no accepted-legacy row, so the seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-empty-cohort-fix2.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claim-rootaws-sentinel (rootaws's scrub treats its own
	// inherited disabled-file sentinels as no override, so a guard-armed
	// box's updater can read a candidate's version), loaded last. Envelope
	// only, ruled by platform-1e. The seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-rootaws-sentinel.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claim-harness-census (the migration census keeps both
	// pointer-digest ratchets and install-control's activation lock, the
	// deployment harness's 8.2 stops), loaded last. Ruled by platform-d8,
	// accepted as proposed; no accepted-legacy row, so the seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-harness-census.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claim-own-child (the generation census accepts
	// journal-migrate's own registry child past the root-task rule, untrusted),
	// loaded last. Ruled by platform-d8, accepted as proposed; no
	// accepted-legacy row, so the seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-own-child.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claim-ack-refresh (G10: the box refreshes its own
	// execution acknowledgement while the op waits on the console, and the
	// regional enrollment check ignores the roster-wide revision but carries
	// the row's quarantine revision), loaded last.
	// census-ruling-claim-ack-refresh: Ruled by platform-d8, accepted
	// (docs/superpowers/notes/census-proposal-claim-step8-readiness.md,
	// "Ack refresh"); no accepted-legacy row, so the seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-ack-refresh.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	// Census overlay moves-offline (the offline operator move), loaded last.
	// census-ruling-moves-offline: RULED by the census owner (platform-1c,
	// 2026-10-20), accepted as proposed
	// (docs/superpowers/notes/census-proposal-moves-offline.md). Its 39 new
	// units run as the agent, the console or the CLI and make no root
	// decision, so they are proposed accepted legacy at their moves
	// siblings' dispositions; four changed legacy units are re-frozen and
	// two authority units re-pinned at main's class. 43 frozen declarations
	// are added, so the seal moves. The ruling's extension (platform-1c,
	// for 8dc2a544's release item) re-freezes landRun.release at its
	// disposition and accepts landRun.liveNotSealed as legacy, on the
	// condition that it compares the live link's Readlink target string and
	// follows nothing beyond the link; 44 frozen declarations in all.
	// OfflineStart re-pinned for a text-only helper extraction (copy gate),
	// 2026-10-20; no read, class or behaviour change.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-moves-offline.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "393e7f456d8f02b2eee0c683880e5f7bf696b6ee0c87f20e5c113434065bec29"
	// Census overlay armed-box-updates (cherry-picked from the claim branch
	// for v0.28.5): rootaws's scrub treats its own inherited disabled-file
	// sentinels as no override, and hostfloor's guarded run returns stdout
	// only, so a guard-armed box's updater can read a candidate's version and
	// plan. Loaded last, under census-ruling-claim-rootaws-sentinel
	// (platform-1c). No legacy row; the seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-armed-box-updates.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay install-console-upgrade (claims install-console
	// --upgrade --from: a guard-armed box's protected console can be
	// replaced, not only installed once), loaded last.
	// census-ruling-install-console-upgrade: RULED by platform-d8, accepted as proposed at da0a33b7 and b913bb65
	// (docs/superpowers/notes/census-proposal-install-console-upgrade.md).
	// runSystemClaims is re-pinned at its class, consoleSlotHolds's read
	// moves into consoleSlotSHA, and upgradeProtectedConsole and
	// writeConsoleTemp are new, all authority G,J4. Round 2 (Astra's
	// review): readConsoleSource's read moves into readConsoleSourceFile,
	// and consoleDigest and consoleCounter.Read are new, also G,J4. No
	// legacy row; the seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-install-console-upgrade.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay moves-offline-fixes (harness Run 9's defects 6 to 8 in
	// the offline operator move), loaded last, under
	// census-ruling-moves-offline-fixes (platform-1c, 2026-10-20); the
	// proposal names each unit's executing identity
	// (docs/superpowers/notes/census-proposal-moves-offline-fixes.md). Every
	// unit runs in the agent and makes no root decision: changed legacy
	// units re-frozen at main's disposition, new ones proposed accepted
	// legacy at their siblings'. Frozen declarations are added, so the seal
	// moves; main's is checked first.
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-moves-offline-fixes.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "826c54be9447f0a7c42386dba6be5888fc5a708bf1e5a57f2a6de6da4662a62f"
	// Census overlay console-switcher-filter (the console's account switcher
	// gains a client-side filter box and a scrolling list), loaded last.
	// PROPOSED-console-switcher-filter, asked of the census owner on #280.
	// layout.html is a legacy UI template re-frozen at its main disposition;
	// only browser-side CSS and script change. One frozen declaration is
	// added, so the seal moves; moves-offline-fixes' is checked first.
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-console-switcher-filter.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "a42b90d7a5c440ae8d94981fa3d80f46891e676ed0783574e193afc3534fef1a"
	// Paul approved this scoped inventory update on 2026-10-21. The final
	// independent branch review remains pending. Preserve the prior freeze
	// before adding the five console entries and six source envelopes.
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-scan-demand-revival.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "a21dba12b0f3cd0811c624ec352d6ff5c46936ef0da1d4ce9d31cdd13cc0f262"
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	// Census overlay run-lifecycle-logs-325 (amadan #325: the box's carlos
	// run worker emits run started and run ended as member log events
	// through the agent's EventSink), loaded last, after scan-demand-revival. Proposed; ruling asked of
	// the census owner on #280. No root read, file read or record write is
	// added: runAgent and runsWorker.execute are re-pinned at their class and
	// task, and the internal/host envelope is re-pinned. The seal moves
	// because execute's legacy declaration was re-pinned.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-run-lifecycle-logs-325.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "cf0a526b5f7c913160b1e6a76fa34c34dacd60cbacfd8019e736c2ab852399e3"
	// Census overlay design-plans-and-caps (plans 1: plan catalog, account
	// plans, limits record publisher and operator door), loaded last.
	// PROPOSED-design-plans-and-caps, asked of the census owner on #280.
	// New console store methods, LoadCatalog and the CLI's --sponsored read
	// are accepted legacy at their siblings' disposition; serve and
	// Store.migrate are re-frozen. Frozen declarations are added, so the
	// seal moves; run-lifecycle-logs-325's is checked first.
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-design-plans-and-caps.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "4f5e0ed6adf7d6bcefdfc9ce50599a21adb06ae3e6d49cab71835e116968df17"
	// Census overlay moves-offline-precopy (parallel copies in
	// lease.MirrorPrefix and the carlos move offline stage door), loaded
	// last, after design-plans-and-caps, under
	// census-ruling-moves-offline-precopy (the coordinator, as census owner,
	// 2026-10-21); the ruling names each unit's executing identity
	// (docs/superpowers/notes/census-proposal-moves-offline-precopy.md).
	// offlineSourceRevert is re-frozen at its disposition, offlineBegin
	// (OfflineStart's body) is new accepted legacy, and OfflineStart is
	// retired by an H3 census-ruling removal; offlineTakeSeal is re-frozen
	// for Astra's round 2. Three frozen declarations are added, so the seal
	// moves; design-plans-and-caps' is checked first.
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-moves-offline-precopy.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "940ed1bba8d911e0f57af83ecac253c77ba5e14dad590258e0ee03ec98ccb818"
	// Census overlay ci-speed-activator (amadan #291: CI speed), loaded last,
	// after moves-offline-precopy, under census-ruling-ci-speed-activator
	// (Paul, as census owner, 2026-10-21, accepted as proposed). Four
	// activator timings become package vars with the same values and
	// moveprobe gains a link-time grace override; only tests change them.
	// ExecBackend.waitRoleCgroupEmpty and
	// Service.startAdmitted run in the agent (user carlos), make no root
	// decision and are re-frozen at main's class and task with new digests;
	// their sites are unchanged. The internal/activator and cmd/moveprobe
	// envelopes are re-pinned. Two frozen declarations are added, so the seal
	// moves; moves-offline-precopy's is checked first.
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-ci-speed-activator.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "3737ebbd0ee87811839624724e552e0af02f63d70baaa0516a024440d848fdae"
	// Census overlay securelisten-337 (amadan #337: edge.SecureUnixListen
	// makes its socket owner-only with fchmod before bind instead of setting
	// the process umask around it), loaded last, after ci-speed-activator,
	// under census-ruling-securelisten-337 (Paul, as census owner,
	// 2026-10-21, accepted as proposed). SecureUnixListen in purge_listen_linux.go is new
	// accepted legacy at J4 root-input (as pendingDirs.appeared and its
	// caller ListenControl): one Lstat of the socket the agent has just
	// bound for itself to serve. The internal/edge envelope is re-pinned.
	// One frozen declaration is added, so the seal moves;
	// ci-speed-activator's is checked first.
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-securelisten-337.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "33a8ff46dd9fcf85664c42c42eaf01585af6c92806cb7830fa8f30fd0950c430"
	// Census overlay claims-on-gate-recover (a claims-on box's update gate
	// waits 120 s and fails fast; carlos-system-recover defers a refused
	// census with no journal open, accepts a service still running the
	// signed current or previous router build it was renamed over, retries
	// task-level refusals for at most 20 s and names each refusal's check,
	// unit, cgroup and exe), loaded last. PROPOSED-claims-on-gate-recover,
	// to be asked of the census owner on #280
	// (docs/superpowers/notes/census-proposal-claims-on-gate-recover.md).
	// Changed authority units re-pinned at their class and task; the
	// service reader's reads move into three new units at its class (E2);
	// the deleted-exe image proof is a new root read at F,J4, as the
	// guard's own image proof. No legacy row; the seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claims-on-gate-recover.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claims-on-gate-recover-merge-main (the branch merged
	// with main at 521c6ee9), loaded last: envelope only, internal/host
	// re-pinned over both branches' code. The seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claims-on-gate-recover-merge-main.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claim-merge-main (claim-empty-cohort-done merged with
	// main after moves-offline, 7af8815), loaded last: envelope only, the
	// internal/host re-pin over both branches' code. The seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-merge-main.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay roster-binding (design-roster-revision-holds.md rev 3
	// and section 7: installed state binds to hostactors.BoxBinding, not the
	// roster write counter), loaded last. Ruled by platform-d8
	// (docs/superpowers/notes/census-proposal-claim-step8-readiness.md,
	// "Roster binding"), marked rev3=census-ruling-roster-binding (RULED by platform-d8, 2026-10-20, accepted with conditions, all met). Changed units
	// are re-pinned at their existing classes, new units take their callers'
	// classes, servingPriorRevision is removed, and claim-ack-refresh's
	// productionClaimRoster.Actor row is folded in. It adds no accepted-legacy
	// row, so the seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-roster-binding.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claim-merge-main-2 (claim-empty-cohort-done merged with
	// main at e0986eab), loaded last: envelope only, internal/host re-pinned
	// over both branches' code. The seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-merge-main-2.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claim-router-cache (the migration census keeps the
	// agent's router update cache, harness G10 re-run 8.2), loaded last:
	// envelope only. Ruled by platform-d8, accepted as proposed; the seal
	// stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-router-cache.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claim-fresh-install (harness G10, 2026-10-21: the
	// unit-shape refusal refused every fresh claim install, which has no
	// registry row until its own row write; fix round 2 after Astra on
	// 4dd4c436), loaded last. Only the installation's own work
	// (Reconciler.installWithWork's marked selection) may go on without a
	// row, checked as an empty route for the host; claimUnitShapePolicy's
	// reads move to claimUnitShapeCheck at the same class, and
	// installWithWork is re-pinned at its own. Marked
	// rev3=PROPOSED-claim-fresh-install; envelopes re-pinned; the seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-fresh-install.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claim-merge-main-3 (claim-empty-cohort-done merged with
	// main at 6da1cd0f), loaded last: envelope only, internal/host and
	// internal/hostops re-pinned over both branches' code. The seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-merge-main-3.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay claim-merge-main-4 (claim-empty-cohort-done merged with
	// main at abcdd577, which carries claims-on-gate-recover), loaded last:
	// the three generation-census units both branches changed are re-pinned
	// at E2 over the merged code, carrying both bases; internal/host
	// re-pinned. The seal stands.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-claim-merge-main-4.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay design-fleet-internal-engines (amadan #335 plan 1: the
	// test-only internal/sim/engines simulation package), loaded last, after
	// claim-merge-main-4. RULED as census-ruling-design-fleet-internal-engines
	// (Paul, as census owner, 2026-10-21), accepted as proposed
	// (docs/superpowers/notes/census-proposal-design-fleet-internal-engines.md).
	// No production code changes. Its mutation harness mutate.sh is
	// classified as internal/sim/hostlife/mutate.sh is: accepted legacy, a
	// test harness pinned by the conservative external envelope, run by a
	// developer or CI and never by root. The internal/sim/engines envelope is
	// pinned. One frozen declaration is added, so the seal moves;
	// securelisten-337's, which every later overlay left standing, is checked
	// first.
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-design-fleet-internal-engines.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "ca73eb766db03c4820076a28e84bbf15b61135a284294feaea78ae14b9b55071"
	// Census overlay email-signin (the console's email sign-in: an address
	// with no Keymail mailbox signs in by an emailed link and code, an email
	// session re-confirms by email, and the Apps-inbox confirmation link is
	// retired), loaded last, after design-fleet-internal-engines. Proposed; every row
	// carries rev3=PROPOSED-email-signin and the ruling is asked of the census
	// owner on #280 (docs/superpowers/notes/census-proposal-email-signin.md).
	// Every unit runs in the console (cmd/console serve under
	// console.service, user carlos-console), and the root carlos binary links
	// neither internal/console nor internal/mail
	// (TestRootBinaryLinksNoConsoleOrMail). Ten changed legacy units are
	// re-frozen at their main disposition, eighteen new ones are accepted
	// legacy at their siblings' class (console SQL on its own database,
	// crypto/rand for an in-memory key, request URL query reads, embedded
	// templates), and handleConfirm, TakePendingAction and CreateSession,
	// which read nothing now, are retired by H3 removals. Frozen declarations
	// are added, so the seal moves; design-fleet-internal-engines' is checked first.
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-email-signin.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "b25dfda5a68d2183af759b42398f79bb471749d46e68d267545647d1a2e6046b"
	// Census overlay plans-2-box-limits (boxes read account limits behind the
	// console's plans marker; the activator's idle hook), loaded last, after
	// plans-2-box-limits. PROPOSED-plans-2-box-limits, asked of the census owner on
	// #280. The new agent units read routes and two bucket objects and only
	// narrow idle windows. Frozen declarations are added, so the seal moves;
	// email-signin's is checked first.
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-plans-2-box-limits.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "d044224434b0b375599a076e573c7c4164e3777ae6295abf95d9d9b9ed69e482"
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	// Census overlay console-brand-name (the console's chrome and welcome name
	// the deployment from CARLOS_CONSOLE_NAME), loaded last, after
	// plans-2-box-limits. Proposed; ruling asked of the census owner on #280. Three
	// templates change text only; envelopes re-pinned; no read is added. The
	// seal moves because the three templates' legacy declarations are
	// re-pinned.
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-console-brand-name.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "78e18e222a8178bbe16b638c5e3811b8f64c4c2664ffd6649eb4273e72fae24e"
	// Census overlay db-region-forward-1 (db region forward plan 1: the box
	// side and the wire, dark), loaded last, after console-brand-name.
	// census-ruling-db-region-forward-1: accepted in full by the census
	// owner on #280, 2026-10-22
	// (docs/superpowers/notes/census-proposal-db-region-forward-1.md).
	// db.go runQueryContext is retired by an H3 removal; its body is
	// internal/dbquery RunContext, accepted legacy at the same J4 footing
	// with both callers named; the agent's db-reads units are accepted
	// legacy at J1 and J4, the worker's at J4, the probe is diagnostic, and
	// the two carlos-dbread units join as external units. Frozen
	// declarations are added, so the seal moves; console-brand-name's is
	// checked first.
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-db-region-forward-1.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "fc73854854f9e75d122ebd0eacf330d126201aa9d5c4295c634cc1c204a9168d"
	// Census overlay s3-change-index (amadan #336: the deployment stores bump
	// control/changes.json after each mutation; readers armed by
	// CARLOS_CHANGE_INDEX=read read records through a record view snapshot,
	// gate unchanged reads up to the backstop's age and run scoped passes),
	// loaded last, after db-region-forward-1. Proposed; rows carry
	// rev3=PROPOSED-s3-change-index and the ruling,
	// census-ruling-s3-change-index, is asked of the census owner on #280.
	// The units run in the agent (user carlos) or the console, or are store
	// methods shared as their siblings; root's carlos adopt reaches only
	// PassFilter's pointer gate, which it never arms. Four frozen units that
	// now read nothing (DirStore.Put, PutFrom and DeleteIfMatch, whose bodies
	// moved into raw methods, and telemetrySwitches) are retired by H3
	// removals. Frozen declarations are added, so the seal moves;
	// db-region-forward-1's is checked first.
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-s3-change-index.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "e7c6062c0e1d29833edda7bd9953282a52edbb45ddbe3cd00a447ec5d61d9b8a"
	// Census overlay db-region-forward-2 (db region forward plan 2: the
	// console and CLI for carlos db query and query --at), loaded last,
	// after s3-change-index. census-ruling-db-region-forward-2: accepted in
	// full by the census owner on #280, 2026-10-22
	// (docs/superpowers/notes/census-proposal-db-region-forward-2.md). The
	// CLI's read of a refused reads-route answer (dbforward.go
	// dbQueryForward) and the console's read of the request body to EOF
	// (readDBReadBody) are accepted legacy at J4 as main's units are;
	// cmd/console serve, NewServer, dbdoor doorError and the
	// deployment-buckets module are re-frozen at main's disposition with
	// this branch's change appended. Frozen declarations change, so the
	// seal moves; s3-change-index's is checked first.
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-db-region-forward-2.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "bd4cc1909225cd574c2c609f0cd02177076ddb5c1476d9cf5e178be05acccae1"
	// Census overlay plans-3a-creation-caps (the console refuses creates past
	// an account's plan limits), loaded last, after db-region-forward-2.
	// PROPOSED-plans-3a-creation-caps, asked of the census owner on #280. Two
	// new console store counts, handleAPICreateApp re-frozen, the console
	// envelope re-pinned. Frozen declarations are added, so the seal moves;
	// db-region-forward-2's is checked first.
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-plans-3a-creation-caps.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "dc7dbb4f562fe31556e7ed1e09fcfb380f551b45a444e94e72662f0b202c605b"
	// Census overlay db-region-forward-copy (Luna's approved copy for the
	// forwarded db read, 2026-10-23), loaded last, after
	// plans-3a-creation-caps. Envelope re-pins only (. and internal/console:
	// changed sentence constants); no read is added, removed or changed, so
	// the seal does not move. census-ruling-db-region-forward-copy, accepted
	// on #280, 2026-10-23
	// (docs/superpowers/notes/census-proposal-db-region-forward-copy.md).
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-db-region-forward-copy.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	// Census overlay static-redirects (static sites honour a _redirects
	// file), loaded last, after db-region-forward-copy. Proposed; ruling
	// asked of the census owner on #280. PackDir and staticSite.serveTree are
	// re-frozen; staticSite.serveFile takes serveTree's Open, and
	// staticSite.loadRedirects reads the tree's _redirects once per version
	// swap. Every read stays inside the extracted, verified tree. Frozen
	// declarations are added, so the seal moves; plans-3a-creation-caps's
	// (unchanged by db-region-forward-copy) is checked first.
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-static-redirects.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "65857c29501dc7676f52921bea79d08217542ecb1d775c67d20a3460c851d831"
	// Census overlay db-region-forward-3 (db region forward plan 3: carlos
	// db pull and pull --at for an instance in another region), loaded last,
	// after static-redirects. census-ruling-db-region-forward-3, accepted in
	// full by the census owner on #280, 2026-10-23
	// (docs/superpowers/notes/census-proposal-db-region-forward-3.md). The
	// worker's pull units (holdAndSend, verifyLTX) are accepted legacy at J4
	// inside its sandbox, the CLI's (dbPullForward, fileSink.chunk,
	// openDBPull) at J4 as the person, RestoreLocal's context-checked reads
	// (ctxReadCloser.Read, round 1) at J4 as downloaded.Read is;
	// ServeWorker and dbQueryForward are re-frozen with the pull appended. Frozen declarations are added, so
	// the seal moves; static-redirects' is checked first.
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-db-region-forward-3.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "79cb56b4c7d3a8e155d1eff1902715d818fcf4c09b1d8a82921c413b116938a9"
	// Census overlay wake-latency-1 (wake latency pass 1), loaded last,
	// after db-region-forward-3. census-ruling-wake-latency-1, accepted as
	// proposed by the census owner on #280, 2026-10-24
	// (docs/superpowers/notes/census-proposal-wake-latency-1.md). doWake,
	// wake and startUnitAt are re-frozen with per-step wake timing appended:
	// clock reads and journal lines, no read added. The internal/activator
	// and internal/instancectl envelopes are re-pinned. Frozen declarations
	// are added, so the seal moves; db-region-forward-3's is checked first.
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err = loadRootReadInventory(filepath.Join(root, rootReadArchive+"/plan14-root-reads-wake-latency-1.tsv"), &inv, true); err != nil {
		t.Fatal(err)
	}
	seal = "09e20ea4bbc534710334e632e903878656dabfb5817d4d96c6e7c56508172148"
	return rootReadManifestIn(t, root, rootReadArchive, inv, seal, "")
}

func TestPlan14RootReadCensusRejectsDrift(t *testing.T) {
	entry := rootReadEntry{File: "internal/host/new.go", Unit: "rootPass", Kinds: "registry:Caps@10", Digest: strings.Repeat("a", 64)}
	base := rootReadInventory{Entries: map[string]classifiedRootRead{}, Coverage: map[string]string{}}
	if got := compareRootReads(rootReadScan{Entries: []rootReadEntry{entry}}, base); len(got) == 0 {
		t.Fatal("unclassified read accepted")
	}
	base.Entries[entry.File+":"+entry.Unit] = classifiedRootRead{rootReadEntry: entry, Class: "authority", Task: "E4", Basis: "root-route"}
	if got := compareRootReads(rootReadScan{Entries: []rootReadEntry{entry}}, base); len(got) != 0 {
		t.Fatal(got)
	}
	for _, what := range []string{"body", "site", "removed", "source"} {
		t.Run(what, func(t *testing.T) {
			changed := entry
			scan := rootReadScan{Entries: []rootReadEntry{changed}}
			switch what {
			case "body":
				scan.Entries[0].Digest = strings.Repeat("b", 64)
			case "site":
				scan.Entries[0].Kinds += ";registry:Unit@25"
			case "removed":
				scan.Entries = nil
			case "source":
				scan.Coverage = map[string]string{"internal/host": "new primitive"}
			}
			if got := compareRootReads(scan, base); len(got) == 0 {
				t.Fatal("changed read accepted")
			}
		})
	}
}

// Census ruling zddr3: H3 owns a removal only with a census-ruling basis,
// and never owns an authority row.
func TestPlan14RemovedH3NeedsCensusRuling(t *testing.T) {
	for name, tc := range map[string]struct {
		row  string
		load bool
	}{
		"ruling":      {"@removed\tinternal/cgroup/cgroup.go\tManager.startIn\tH3\tcensus-ruling-zddr3: placement moved into the shim.", true},
		"no ruling":   {"@removed\tinternal/cgroup/cgroup.go\tManager.startIn\tH3\tplacement moved into the shim.", false},
		"inner":       {"@removed\tinternal/cgroup/cgroup.go\tManager.startIn\tH3\tsee census-ruling-zddr3", false},
		"authority":   {"internal/cgroup/cgroup.go\tManager.startIn\tauthority\tH3\tcensus-ruling-zddr3\tfile:Open@1\t" + strings.Repeat("a", 64), false},
		"other owner": {"@removed\tinternal/cgroup/cgroup.go\tManager.startIn\tH4\tcensus-ruling-zddr3: placement moved into the shim.", false},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "overlay.tsv")
			if err := os.WriteFile(path, []byte(tc.row+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			inv := rootReadInventory{Entries: map[string]classifiedRootRead{}, Coverage: map[string]string{}}
			err := loadRootReadInventory(path, &inv, true)
			if tc.load && err != nil {
				t.Fatal(err)
			}
			if !tc.load && err == nil {
				t.Fatal("row loaded without a census-ruling basis or kept owner")
			}
		})
	}
}

// Census ruling zddr3: an H3 census-ruling removal retires a still-declared
// unit only while the scan finds no read in it. Every other removal of a
// still-declared unit fails as before, and a retired unit that reads again
// is an unclassified root read that needs a fresh classification.
func TestPlan14RetiredDeclarationNeedsNoReads(t *testing.T) {
	e := classifiedRootRead{rootReadEntry: rootReadEntry{File: "internal/cgroup/cgroup.go", Unit: "Manager.startIn", Kinds: "file:Open@40", Digest: strings.Repeat("a", 64)}, Class: "legacy", Task: "accepted-legacy", Basis: "accepted-legacy;rev3=J1;basis=placement"}
	key := e.File + ":" + e.Unit
	body := strings.Repeat("b", 64)
	inv := rootReadInventory{Entries: map[string]classifiedRootRead{}, Coverage: map[string]string{}, Legacy: map[string]bool{rootReadLegacyFingerprint(e): true}, Frozen: map[string]classifiedRootRead{key: e}, Removed: map[string]string{key: "H3;census-ruling-zddr3: no longer reads"}}
	present := []string{"removed legacy declaration still present " + key}

	// Still declared, no reads: retired.
	quiet := rootReadScan{Declarations: map[string]string{key: body}}
	if errs := checkRootReadDeclarations(quiet, inv); len(errs) != 0 {
		t.Fatal(errs)
	}
	if errs := compareRootReads(quiet, inv); len(errs) != 0 {
		t.Fatal(errs)
	}

	// (a) Still declared and still reading: the census-ruling basis does not help.
	reading := rootReadScan{Entries: []rootReadEntry{{File: e.File, Unit: e.Unit, Kinds: "file:Open@40", Digest: body}}, Declarations: map[string]string{key: body}}
	if errs := checkRootReadDeclarations(reading, inv); !reflect.DeepEqual(errs, present) {
		t.Fatalf("retired unit with reads: %v", errs)
	}
	// Re-reading: the retired entry gives no silent pass.
	if errs := compareRootReads(reading, inv); !reflect.DeepEqual(errs, []string{"unclassified root read " + key + " file:Open@40"}) {
		t.Fatalf("retired unit reading again: %v", errs)
	}

	// (b) Any removal that is not H3 with a census-ruling basis fails as before.
	for _, removal := range []string{"C; removed obsolete delegate after reviewed root authority conversion", "E4;census-ruling-zddr3: no longer reads", "H3;no longer reads", "H3; census-ruling-zddr3: no longer reads"} {
		inv.Removed[key] = removal
		if errs := checkRootReadDeclarations(quiet, inv); !reflect.DeepEqual(errs, present) {
			t.Fatalf("%q retired a still-declared unit: %v", removal, errs)
		}
	}

	// Still classified: fails even with no reads.
	inv.Removed[key] = "H3;census-ruling-zddr3: no longer reads"
	inv.Entries[key] = e
	if errs := checkRootReadDeclarations(quiet, inv); !reflect.DeepEqual(errs, present) {
		t.Fatalf("classified unit retired: %v", errs)
	}
}

func TestPlan14LegacyFreezeRequiresReclassification(t *testing.T) {
	e := classifiedRootRead{rootReadEntry: rootReadEntry{File: "internal/host/old.go", Unit: "oldRootRead", Kinds: "registry:Unit@10", Digest: strings.Repeat("a", 64)}, Class: "legacy", Task: "accepted-legacy", Basis: "accepted-legacy;rev3=J1;basis=root-route"}
	key := e.File + ":" + e.Unit
	inv := rootReadInventory{Entries: map[string]classifiedRootRead{key: e}, Legacy: map[string]bool{rootReadLegacyFingerprint(e): true}}
	seal := rootReadLegacySeal(inv)
	if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
		t.Fatal(errs)
	}
	for _, change := range []string{"body", "site", "basis", "task", "new"} {
		t.Run(change, func(t *testing.T) {
			changed := e
			switch change {
			case "body":
				changed.Digest = strings.Repeat("b", 64)
			case "site":
				changed.Kinds = "registry:Caps@10"
			case "basis":
				changed.Basis += ";excuse"
			case "task":
				changed.Task = "J4"
			case "new":
				changed.File = "internal/host/new.go"
			}
			inv.Entries[key] = changed
			// Even a fully refreshed source inventory must fail while legacy.
			if errs := compareRootReads(rootReadScan{Entries: []rootReadEntry{changed.rootReadEntry}}, rootReadInventory{Entries: map[string]classifiedRootRead{changed.File + ":" + changed.Unit: changed}}); len(errs) != 0 {
				t.Fatal(errs)
			}
			if errs := checkRootReadLegacy(inv, seal); len(errs) == 0 {
				t.Fatal("changed legacy accepted")
			}
			inv.Legacy[rootReadLegacyFingerprint(changed)] = true
			if errs := checkRootReadLegacy(inv, seal); len(errs) == 0 {
				t.Fatal("refreshed freeze accepted")
			}
			delete(inv.Legacy, rootReadLegacyFingerprint(changed))
			for _, class := range []string{"authority", "hint", "diagnostic"} {
				promoted := changed
				promoted.Class = class
				promoted.Task = "E4"
				promoted.Basis = "reviewed independent grant binding"
				inv.Entries[key] = promoted
				if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
					t.Fatal(errs)
				}
			}
			inv.Entries[key] = e
		})
	}
}

// Frozen identities survive removal of every recognized input primitive.
func checkRootReadDeclarations(scan rootReadScan, inv rootReadInventory) []string {
	var errs []string
	for key, frozen := range inv.Frozen {
		digest, exists := scan.Declarations[key]
		current, classified := inv.Entries[key]
		removal := inv.Removed[key]
		// A unit that left scope (C2) is re-admitted by a later row that
		// classifies it again; it is then checked as any frozen unit is.
		if removal != "" && !(classified && rootReadLeftRemoval(removal)) {
			// A deletion (;absent;) must stay out of the tree, inside the
			// census's scope or outside it; only a left removal is
			// scope-only (Astra round 3 on C2).
			if rootReadAbsentRemoval(removal) && scan.Outside[key] {
				exists = true
			}
			// Census ruling zddr3: an H3 census-ruling removal may retire a
			// unit that is still declared only when this scan finds no read in
			// it. The basis text is never evidence; the scan is.
			// A removal census-propose wrote for a deleted unit holds only
			// while the declaration stays gone (claims cleanup R0).
			// A removal written for a unit that left scope holds only while
			// it stays out of scope.
			retired := exists && strings.HasPrefix(removal, "H3;census-ruling-") && !rootReadScanned(scan, key) && !rootReadAbsentRemoval(removal) && !rootReadLeftRemoval(removal)
			if (exists && !retired) || classified {
				errs = append(errs, "removed legacy declaration still present "+key)
			}
			continue
		}
		if !exists || !classified {
			errs = append(errs, "legacy declaration needs explicit reclassification or removal "+key)
			continue
		}
		if current.Class == "legacy" && (digest != frozen.Digest || rootReadLegacyFingerprint(current) != rootReadLegacyFingerprint(frozen)) {
			errs = append(errs, "changed legacy declaration "+key)
		}
		if current.Class != "legacy" && current.Digest != digest {
			errs = append(errs, "changed reclassified declaration "+key)
		}
	}
	for key, removal := range inv.Removed {
		if strings.HasSuffix(removal, ";census-ruling-J4") || strings.HasSuffix(removal, ";census-ruling-activation-tools-removal") {
			if _, exists := scan.Declarations[key]; exists || inv.Entries[key].Class != "" {
				errs = append(errs, "removed declaration still present "+key)
			}
			continue
		}
		if _, ok := inv.Frozen[key]; !ok {
			errs = append(errs, "removal of unfrozen declaration "+key)
		}
	}
	sort.Strings(errs)
	return errs
}

// rootReadScanned reports whether the scan has a read entry for the unit.
func rootReadScanned(scan rootReadScan, key string) bool {
	for _, e := range scan.Entries {
		if e.File+":"+e.Unit == key {
			return true
		}
	}
	return false
}

func TestPlan14J4RemovalRequiresAbsentDeclaration(t *testing.T) {
	key := "root.go:dead"
	scan := rootReadScan{Declarations: map[string]string{}}
	inv := rootReadInventory{Entries: map[string]classifiedRootRead{}, Removed: map[string]string{key: "E2;census-ruling-J4"}}
	if errs := checkRootReadDeclarations(scan, inv); len(errs) != 0 {
		t.Fatal(errs)
	}
	scan.Declarations[key] = "digest"
	if len(checkRootReadDeclarations(scan, inv)) == 0 {
		t.Fatal("live removed declaration accepted")
	}
	delete(scan.Declarations, key)
	inv.Entries[key] = classifiedRootRead{Class: "authority"}
	if len(checkRootReadDeclarations(scan, inv)) == 0 {
		t.Fatal("retained removed row accepted")
	}
	delete(inv.Entries, key)
	inv.Removed[key] = "E2;unruled"
	if len(checkRootReadDeclarations(scan, inv)) == 0 {
		t.Fatal("unruled removal accepted")
	}
}

func TestPlan14ActivationToolsRemovalRequiresAbsentDeclaration(t *testing.T) {
	key := "root.go:dead"
	scan := rootReadScan{Declarations: map[string]string{}}
	inv := rootReadInventory{Entries: map[string]classifiedRootRead{}, Removed: map[string]string{key: "G,J4;census-ruling-activation-tools-removal"}}
	if errs := checkRootReadDeclarations(scan, inv); len(errs) != 0 {
		t.Fatal(errs)
	}
	scan.Declarations[key] = "digest"
	if len(checkRootReadDeclarations(scan, inv)) == 0 {
		t.Fatal("live removed declaration accepted")
	}
	delete(scan.Declarations, key)
	inv.Entries[key] = classifiedRootRead{Class: "authority"}
	if len(checkRootReadDeclarations(scan, inv)) == 0 {
		t.Fatal("retained removed row accepted")
	}
	delete(inv.Entries, key)
	inv.Removed[key] = "E2;unruled"
	if len(checkRootReadDeclarations(scan, inv)) == 0 {
		t.Fatal("unruled removal accepted")
	}
}

// rootReadChainManifest lists the overlays loaded after the chain written
// out in rootReadChain, in order, one per line: the overlay's file name
// under testdata and the seal it leaves. census-propose appends to it
// (rootReadPropose), so a new overlay needs no edit to this file.
const rootReadChainManifest = "internal/provision/testdata/plan14-root-reads-chain.tsv"

type rootReadChainLink struct{ File, Seal string }

func readRootReadChainManifest(path string) ([]rootReadChainLink, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var links []rootReadChainLink
	for i, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		col := strings.Split(line, "\t")
		if len(col) != 2 || len(col[1]) != 64 || strings.ContainsAny(col[0], "/\\") {
			return nil, fmt.Errorf("%s:%d: want <overlay file name>\\t<seal>", path, i+1)
		}
		if _, err := hex.DecodeString(col[1]); err != nil {
			return nil, fmt.Errorf("%s:%d: seal: %v", path, i+1, err)
		}
		links = append(links, rootReadChainLink{col[0], col[1]})
	}
	return links, nil
}

// rootReadManifestIn loads the overlays the manifest in dir lists onto inv,
// each after the seal before it is checked. A non-empty last leaves that
// overlay out, and only when it is the last.
func rootReadManifestIn(t testing.TB, root, dir string, inv rootReadInventory, seal, last string) (rootReadInventory, string) {
	t.Helper()
	manifest := filepath.Join(dir, filepath.Base(rootReadChainManifest))
	links, err := readRootReadChainManifest(filepath.Join(root, manifest))
	if err != nil {
		t.Fatal(err)
	}
	for i, l := range links {
		if last != "" && l.File == last {
			if i != len(links)-1 {
				t.Fatalf("%s is not the last overlay in %s: propose under a new name", last, manifest)
			}
			break
		}
		if errs := checkRootReadLegacy(inv, seal); len(errs) != 0 {
			t.Fatalf("before overlay %s: %v", l.File, errs)
		}
		if err := loadRootReadInventory(filepath.Join(root, dir, l.File), &inv, true); err != nil {
			t.Fatal(err)
		}
		seal = l.Seal
	}
	return inv, seal
}

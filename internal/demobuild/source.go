// Package demobuild validates anonymous source before an isolated offline build.
package demobuild

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"go/parser"
	"go/token"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/demo"
	"golang.org/x/mod/modfile"
)

const (
	// ExpandedMaxBytes limits file contents; tar framing has a separate bound.
	ExpandedMaxBytes = 20_000_000
	FileMaxBytes     = 2_000_000
	MaxFiles         = 256
	BinaryMaxBytes   = 33_554_432
	// Directories are separately bounded, as is all tar framing and padding.
	maxDirectories = 256
	tarMaxBytes    = ExpandedMaxBytes + (MaxFiles*2+maxDirectories+2)*512
)

type Source struct {
	Archive []byte
	SHA256  string
	Files   []SourceFile
}

type SourceFile struct {
	Path   string
	Size   int64
	SHA256 string
}

func ValidateArchive(r io.Reader) (Source, error) {
	src, _, err := validateSource(r, Lock{}, true)
	return src, err
}

// ValidateSource never extracts files or executes tools. Archive contains the
// accepted original gzip bytes. Files is a sorted inventory of regular files;
// consumers must revalidate stored bytes before extracting in their sandbox.
// Extraction must use fixed safe modes and ownership, ignoring tar metadata.
func ValidateSource(r io.Reader, lock Lock) (Source, []Diagnostic, error) {
	return validateSource(r, lock, false)
}

func validateSource(r io.Reader, lock Lock, archiveOnly bool) (Source, []Diagnostic, error) {
	refuse := func(file string, line int) (Source, []Diagnostic, error) {
		if !safeDiagnosticFile(file) {
			file, line = "", 0
		}
		return Source{}, []Diagnostic{{File: file, Line: line, Message: "DEMO-SOURCE"}}, ErrSource
	}
	if err := lock.validate(); !archiveOnly && err != nil {
		return Source{}, nil, ErrLock
	}
	original, err := io.ReadAll(io.LimitReader(r, demo.SourceMaxBytes+1))
	if err != nil || len(original) > demo.SourceMaxBytes {
		return refuse("", 0)
	}
	compressed := bytes.NewReader(original)
	gz, err := gzip.NewReader(compressed)
	if err != nil {
		return refuse("", 0)
	}
	gz.Multistream(false)
	expanded, readErr := io.ReadAll(io.LimitReader(gz, tarMaxBytes+1))
	closeErr := gz.Close()
	if readErr != nil || closeErr != nil || len(expanded) > tarMaxBytes || compressed.Len() != 0 {
		return refuse("", 0)
	}
	// Check physical records before archive/tar can hide GNU/PAX extension or
	// sparse headers. Only ordinary file/directory records are in this contract.
	if !plainTar(expanded) {
		return refuse("", 0)
	}
	tr := tar.NewReader(bytes.NewReader(expanded))
	entries := map[string]bool{} // true means directory
	files := map[string][]byte{}
	total, dirs := int64(0), 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return refuse("", 0)
		}
		name := h.Name
		if h.Typeflag == tar.TypeDir {
			name = strings.TrimSuffix(name, "/")
		}
		if !validPath(name) {
			return refuse("", 0)
		}
		if _, exists := entries[name]; exists {
			return refuse(name, 0)
		}
		isDir := h.Typeflag == tar.TypeDir
		if !archiveOnly && forbiddenFile(name, isDir) {
			return refuse(name, 0)
		}
		entries[name] = isDir
		if isDir {
			dirs++
			if dirs > maxDirectories || h.Size != 0 {
				return refuse(name, 0)
			}
			continue
		}
		if len(files) >= MaxFiles || h.Size < 0 || h.Size > FileMaxBytes || total+h.Size > ExpandedMaxBytes {
			return refuse(name, 0)
		}
		body, err := io.ReadAll(tr)
		if err != nil || int64(len(body)) != h.Size {
			return refuse(name, 0)
		}
		files[name] = body
		total += h.Size
	}
	for name := range entries {
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			if isDir, exists := entries[dir]; exists && !isDir {
				return refuse(name, 0)
			}
		}
	}
	if archiveOnly {
		digest := sha256.Sum256(original)
		return Source{Archive: original, SHA256: hex.EncodeToString(digest[:])}, nil, nil
	}
	if !validModule(files["go.mod"], files["go.sum"], lock) {
		return refuse("go.mod", 0)
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	inventory := make([]SourceFile, 0, len(names))
	hasMain := false
	for _, name := range names {
		body := files[name]
		if strings.HasSuffix(name, ".go") {
			fs := token.NewFileSet()
			f, err := parser.ParseFile(fs, name, body, parser.ParseComments|parser.AllErrors)
			if err != nil {
				return refuse(name, 1)
			}
			if path.Dir(name) == "." && f.Name.Name == "main" && !strings.HasSuffix(name, "_test.go") {
				hasMain = true
			}
			for _, imp := range f.Imports {
				p, err := strconv.Unquote(imp.Path.Value)
				if err != nil || !lock.allowsImport(p, files) {
					return refuse(name, fs.PositionFor(imp.Pos(), false).Line)
				}
			}
			for _, group := range f.Comments {
				for _, comment := range group.List {
					text := comment.Text
					if strings.HasPrefix(text, "//line ") || strings.HasPrefix(text, "/*line ") {
						return refuse(name, fs.PositionFor(comment.Pos(), false).Line)
					}
					if !strings.HasPrefix(text, "//go:") {
						continue
					}
					switch {
					case strings.HasPrefix(text, "//go:build "):
					case strings.HasPrefix(text, "//go:embed ") || strings.HasPrefix(text, "//go:embed\t"):
						if !validEmbeds(strings.TrimSpace(text[len("//go:embed"):]), path.Dir(name), files) {
							return refuse(name, fs.PositionFor(comment.Pos(), false).Line)
						}
					default:
						return refuse(name, fs.PositionFor(comment.Pos(), false).Line)
					}
				}
			}
		}
		digest := sha256.Sum256(body)
		inventory = append(inventory, SourceFile{Path: name, Size: int64(len(body)), SHA256: hex.EncodeToString(digest[:])})
	}
	if !hasMain {
		return refuse("", 0)
	}
	digest := sha256.Sum256(original)
	return Source{Archive: original, SHA256: hex.EncodeToString(digest[:]), Files: inventory}, nil, nil
}

func validPath(name string) bool {
	if name == "" || name == "." || strings.HasPrefix(name, "/") || strings.ContainsAny(name, "\\:\x00") || path.Clean(name) != name || !utf8.ValidString(name) {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	for _, part := range strings.Split(name, "/") {
		if part == "." || part == ".." || part == "" {
			return false
		}
	}
	return true
}

func forbiddenFile(name string, isDir bool) bool {
	for _, part := range strings.Split(name, "/") {
		if part == "vendor" || part == ".git" || part == ".hg" || part == ".svn" || part == ".bzr" {
			return true
		}
	}
	base := path.Base(name)
	if base == "go.work" || base == "go.work.sum" || ((base == "go.mod" || base == "go.sum") && (name != base || isDir)) {
		return true
	}
	if isDir {
		return false
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".s", ".syso", ".c", ".h", ".cc", ".cpp", ".cxx", ".m", ".mm", ".f", ".for", ".f90", ".o", ".a", ".swig", ".swigcxx", ".pgo":
		return true
	}
	return false
}

// tarTypeRegNUL is the typeflag old tar writers use for a regular file.
// plainTar reads raw records, before archive/tar turns it into TypeReg.
const tarTypeRegNUL = '\x00'

func plainTar(b []byte) bool {
	for len(b) >= 512 {
		h := b[:512]
		if bytes.Equal(h, make([]byte, 512)) {
			// Require the two terminating blocks, and allow only zero record padding.
			if len(b) < 1024 || len(b)%512 != 0 {
				return false
			}
			for _, v := range b {
				if v != 0 {
					return false
				}
			}
			return true
		}
		if h[156] != tar.TypeReg && h[156] != tarTypeRegNUL && h[156] != tar.TypeDir {
			return false
		}
		// NUL is a terminator in USTAR, never a way to smuggle another name.
		for _, field := range [][]byte{h[:100], h[345:500]} {
			if i := bytes.IndexByte(field, 0); i >= 0 {
				for _, v := range field[i:] {
					if v != 0 {
						return false
					}
				}
			}
		}
		// Let archive/tar validate checksums and formats, but don't accept numeric
		// extensions which could make the physical and logical parsers disagree.
		size, err := strconv.ParseInt(strings.Trim(string(h[124:136]), " \x00"), 8, 64)
		if err != nil || size < 0 || size > FileMaxBytes {
			return false
		}
		if h[156] == tar.TypeDir && size != 0 {
			return false
		}
		n := int64(512) + (size+511)/512*512
		if n > int64(len(b)) {
			return false
		}
		b = b[n:]
	}
	return false
}

func validModule(mod, sum []byte, lock Lock) bool {
	f, err := modfile.Parse("go.mod", mod, nil)
	if err != nil || f.Module == nil || f.Module.Mod.Path != "demo.local/app" || f.Go == nil || f.Go.Version != lock.GoVersion {
		return false
	}
	// Permit only these grammar productions, including in block syntax.
	for _, stmt := range f.Syntax.Stmt {
		switch s := stmt.(type) {
		case *modfile.Line:
			if len(s.Token) == 0 || !moduleDirective(s.Token[0]) {
				return false
			}
		case *modfile.LineBlock:
			if len(s.Token) != 1 || s.Token[0] != "require" {
				return false
			}
		default:
			return false
		}
	}
	if len(f.Require) != len(lock.Modules) {
		return false
	}
	modules := map[string]Module{}
	for _, m := range lock.Modules {
		modules[m.Path] = m
	}
	seen := map[string]bool{}
	for _, req := range f.Require {
		m, ok := modules[req.Mod.Path]
		if !ok || seen[m.Path] || req.Mod.Version != m.Version {
			return false
		}
		seen[m.Path] = true
	}
	expected := map[string]string{}
	for _, m := range lock.Modules {
		expected[m.Path+" "+m.Version] = m.Sum
		expected[m.Path+" "+m.Version+"/go.mod"] = m.GoModSum
	}
	seen = map[string]bool{}
	for _, line := range strings.Split(string(sum), "\n") {
		parts := strings.Fields(line)
		if len(parts) == 0 {
			continue
		}
		if len(parts) != 3 {
			return false
		}
		key := parts[0] + " " + parts[1]
		if seen[key] || expected[key] != parts[2] {
			return false
		}
		seen[key] = true
	}
	return len(seen) == len(expected)
}
func moduleDirective(s string) bool { return s == "module" || s == "go" || s == "require" }

func validEmbeds(text, dir string, files map[string][]byte) bool {
	patterns, ok := embedPatterns(text)
	if !ok || len(patterns) == 0 {
		return false
	}
	for _, pattern := range patterns {
		all := strings.HasPrefix(pattern, "all:")
		pattern = strings.TrimPrefix(pattern, "all:")
		if !validPath(pattern) {
			return false
		}
		if _, err := path.Match(pattern, ""); err != nil {
			return false
		}
		matched := false
		for file := range files {
			rel := file
			if dir != "." {
				if !strings.HasPrefix(file, dir+"/") {
					continue
				}
				rel = strings.TrimPrefix(file, dir+"/")
			}
			if !all {
				hidden := false
				for _, part := range strings.Split(rel, "/") {
					if strings.HasPrefix(part, ".") || strings.HasPrefix(part, "_") {
						hidden = true
					}
				}
				if hidden {
					continue
				}
			}
			for candidate := rel; candidate != "."; candidate = path.Dir(candidate) {
				if yes, _ := path.Match(pattern, candidate); yes {
					matched = true
					break
				}
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func embedPatterns(text string) ([]string, bool) {
	var out []string
	for text = strings.TrimSpace(text); text != ""; text = strings.TrimSpace(text) {
		if text[0] == '"' || text[0] == '`' {
			quote := text[0]
			end := 1
			for end < len(text) {
				if quote == '"' && text[end] == '\\' {
					end += 2
					continue
				}
				if text[end] == quote {
					break
				}
				end++
			}
			if end >= len(text) {
				return nil, false
			}
			value, err := strconv.Unquote(text[:end+1])
			if err != nil {
				return nil, false
			}
			out = append(out, value)
			text = text[end+1:]
			if text != "" && !unicode.IsSpace(rune(text[0])) {
				return nil, false
			}
		} else {
			end := strings.IndexFunc(text, unicode.IsSpace)
			if end < 0 {
				end = len(text)
			}
			out = append(out, text[:end])
			text = text[end:]
		}
	}
	return out, true
}

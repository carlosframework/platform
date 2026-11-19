package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	// errBadLock is a lock file that does not have the lock's shape.
	errBadLock = errors.New("bad lock file")
	// errUnresolved is a dependency no package in the snapshot satisfies.
	errUnresolved = errors.New("unresolved dependency")
)

const defaultArchive = "https://snapshot.debian.org/archive"

// lockRoot is the package whose dependencies the lock pins.
const lockRoot = "ffmpeg"

// suites are the indexes a lock reads, each in its archive on
// snapshot.debian.org.
var suites = []struct{ archive, suite string }{
	{"debian", "trixie"},
	{"debian", "trixie-updates"},
	{"debian-security", "trixie-security"},
}

var (
	snapshotPattern = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z$`)
	sha256Pattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// lockEntry is one pinned package.
type lockEntry struct {
	Package, Version, URL, SHA256 string
	Size                          int64
}

// lockFile is deploy/media-image/debs.lock.
type lockFile struct {
	Snapshot, Base string
	Entries        []lockEntry
}

// render writes the lock in its one canonical form, sorted by package.
func (l lockFile) render() []byte {
	entries := slices.Clone(l.Entries)
	slices.SortFunc(entries, func(a, b lockEntry) int { return strings.Compare(a.Package, b.Package) })
	var b strings.Builder
	fmt.Fprintf(&b, "# snapshot %s\n# base %s\n", l.Snapshot, l.Base)
	for _, e := range entries {
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t%d\n", e.Package, e.Version, e.URL, e.SHA256, e.Size)
	}
	return []byte(b.String())
}

// version returns the pinned version of a package.
func (l lockFile) version(name string) (string, bool) {
	for _, e := range l.Entries {
		if e.Package == name {
			return e.Version, true
		}
	}
	return "", false
}

// parseLock reads a lock, refusing anything render would not have written.
func parseLock(data []byte) (lockFile, error) {
	var l lockFile
	for i, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		bad := func(why string) (lockFile, error) {
			return lockFile{}, fmt.Errorf("%w: line %d: %s", errBadLock, i+1, why)
		}
		if rest, ok := strings.CutPrefix(line, "# snapshot "); ok && i == 0 {
			if !snapshotPattern.MatchString(rest) {
				return bad("the snapshot is not YYYYMMDDTHHMMSSZ")
			}
			l.Snapshot = rest
			continue
		}
		if rest, ok := strings.CutPrefix(line, "# base "); ok && i == 1 {
			if _, err := parseImageRef(rest); err != nil {
				return bad("the base is not pinned by digest")
			}
			l.Base = rest
			continue
		}
		if i < 2 {
			return bad("the lock starts with # snapshot and # base")
		}
		e, why := parseLockRow(line)
		if why != "" {
			return bad(why)
		}
		if n := len(l.Entries); n > 0 && l.Entries[n-1].Package >= e.Package {
			return bad("packages are not sorted")
		}
		l.Entries = append(l.Entries, e)
	}
	if l.Snapshot == "" || l.Base == "" {
		return lockFile{}, fmt.Errorf("%w: the lock starts with # snapshot and # base", errBadLock)
	}
	if len(l.Entries) == 0 {
		return lockFile{}, fmt.Errorf("%w: no packages", errBadLock)
	}
	return l, nil
}

// parseLockRow reads one package line; why is empty when it is valid.
func parseLockRow(line string) (e lockEntry, why string) {
	f := strings.Split(line, "\t")
	if len(f) != 5 {
		return e, "a package line has five columns"
	}
	size, err := strconv.ParseInt(f[4], 10, 64)
	if err != nil || size <= 0 {
		return e, "the size is not a positive number"
	}
	if !sha256Pattern.MatchString(f[3]) {
		return e, "the sha256 is not 64 hex digits"
	}
	u, err := url.Parse(f[2])
	if err != nil || (u.Scheme != "https" && !(u.Scheme == "http" && isLoopback(u.Host))) {
		return e, "the url is not https"
	}
	if f[0] == "" || f[1] == "" {
		return e, "the package or version is empty"
	}
	return lockEntry{Package: f[0], Version: f[1], URL: f[2], SHA256: f[3], Size: size}, ""
}

// depAtom is one alternative of a dependency.
type depAtom struct{ Name, Rel, Version string }

// debPackage is one stanza of a Packages index.
type debPackage struct {
	Name, Version, URL, SHA256 string
	Size                       int64
	Depends                    [][]depAtom
	Provides                   map[string]string // name to provided version, "" for none
}

// stanzas calls f with the fields of each RFC 822 stanza in r.
func stanzas(r io.Reader, f func(fields map[string]string) error) error {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 0, 1<<16), 1<<24)
	fields := map[string]string{}
	last := ""
	flush := func() error {
		if len(fields) == 0 {
			return nil
		}
		err := f(fields)
		fields, last = map[string]string{}, ""
		return err
	}
	for s.Scan() {
		line := s.Text()
		switch {
		case line == "":
			if err := flush(); err != nil {
				return err
			}
		case line[0] == ' ' || line[0] == '\t':
			if last != "" {
				fields[last] += " " + strings.TrimSpace(line)
			}
		default:
			name, value, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			last = name
			fields[name] = strings.TrimSpace(value)
		}
	}
	if err := s.Err(); err != nil {
		return err
	}
	return flush()
}

// parsePackages reads a Packages index whose Filename paths are relative
// to origin.
func parsePackages(r io.Reader, origin string) ([]debPackage, error) {
	var out []debPackage
	err := stanzas(r, func(fields map[string]string) error {
		if arch := fields["Architecture"]; arch != "arm64" && arch != "all" {
			return nil
		}
		size, err := strconv.ParseInt(fields["Size"], 10, 64)
		if err != nil {
			return fmt.Errorf("package %s: size: %w", fields["Package"], err)
		}
		p := debPackage{
			Name: fields["Package"], Version: fields["Version"], Size: size,
			URL: origin + fields["Filename"], SHA256: fields["SHA256"],
			Provides: map[string]string{},
		}
		for _, field := range []string{"Pre-Depends", "Depends"} {
			p.Depends = append(p.Depends, parseDepends(fields[field])...)
		}
		for _, group := range parseDepends(fields["Provides"]) {
			for _, a := range group {
				p.Provides[a.Name] = a.Version
			}
		}
		out = append(out, p)
		return nil
	})
	return out, err
}

var depPattern = regexp.MustCompile(`^([^\s(:]+)(?::[a-z0-9-]+)?\s*(?:\(\s*(<<|<=|=|>=|>>|<|>)\s*([^\s)]+)\s*\))?`)

// parseDepends reads a Depends-style field.
func parseDepends(field string) [][]depAtom {
	var out [][]depAtom
	for _, group := range strings.Split(field, ",") {
		var atoms []depAtom
		for _, alt := range strings.Split(group, "|") {
			m := depPattern.FindStringSubmatch(strings.TrimSpace(alt))
			if m != nil {
				atoms = append(atoms, depAtom{Name: m[1], Rel: m[2], Version: m[3]})
			}
		}
		if len(atoms) > 0 {
			out = append(out, atoms)
		}
	}
	return out
}

// parseStatus reads a dpkg status file: installed package to version.
func parseStatus(r io.Reader) (map[string]string, error) {
	out := map[string]string{}
	err := stanzas(r, func(fields map[string]string) error {
		if fields["Status"] == "install ok installed" {
			out[fields["Package"]] = fields["Version"]
		}
		return nil
	})
	return out, err
}

// satisfies reports whether version meets the relation.
func satisfies(version, rel, want string) bool {
	if rel == "" {
		return true
	}
	c := compareVersions(version, want)
	switch rel {
	case "=":
		return c == 0
	case ">=", ">":
		return c >= 0
	case "<=", "<":
		return c <= 0
	case ">>":
		return c > 0
	case "<<":
		return c < 0
	}
	return false
}

// resolveClosure walks root's Pre-Depends and Depends through index, taking
// each dependency's first available alternative and the newest version of
// each package across the suites. A virtual name resolves to the first
// package, by name, that provides it. It returns the closure sorted by
// name, without the packages base already holds at the same version.
func resolveClosure(index []debPackage, base map[string]string, root string) ([]debPackage, error) {
	newest := map[string]*debPackage{}
	for i := range index {
		p := &index[i]
		if cur, ok := newest[p.Name]; !ok || compareVersions(p.Version, cur.Version) > 0 {
			newest[p.Name] = p
		}
	}
	providers := map[string][]*debPackage{}
	for _, p := range newest {
		for name := range p.Provides {
			providers[name] = append(providers[name], p)
		}
	}
	for _, list := range providers {
		slices.SortFunc(list, func(a, b *debPackage) int { return strings.Compare(a.Name, b.Name) })
	}
	pick := func(a depAtom) *debPackage {
		if p, ok := newest[a.Name]; ok && satisfies(p.Version, a.Rel, a.Version) {
			return p
		}
		for _, p := range providers[a.Name] {
			if a.Rel == "" || (p.Provides[a.Name] != "" && satisfies(p.Provides[a.Name], a.Rel, a.Version)) {
				return p
			}
		}
		return nil
	}

	first, ok := newest[root]
	if !ok {
		return nil, fmt.Errorf("%w: no package %s in the snapshot", errUnresolved, root)
	}
	seen := map[string]bool{root: true}
	queue := []*debPackage{first}
	var out []debPackage
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		if base[p.Name] != p.Version {
			out = append(out, *p)
		}
		for _, group := range p.Depends {
			var chosen *debPackage
			for _, atom := range group {
				if chosen = pick(atom); chosen != nil {
					break
				}
			}
			if chosen == nil {
				return nil, fmt.Errorf("%w: %s depends on %s", errUnresolved, p.Name, group[0].Name)
			}
			if !seen[chosen.Name] {
				seen[chosen.Name] = true
				queue = append(queue, chosen)
			}
		}
	}
	slices.SortFunc(out, func(a, b debPackage) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// compareVersions orders two Debian versions as dpkg does.
func compareVersions(a, b string) int {
	ae, au, ar := splitVersion(a)
	be, bu, br := splitVersion(b)
	if ae != be {
		if ae < be {
			return -1
		}
		return 1
	}
	if c := compareVersionPart(au, bu); c != 0 {
		return c
	}
	return compareVersionPart(ar, br)
}

func splitVersion(v string) (epoch int, upstream, revision string) {
	if e, rest, ok := strings.Cut(v, ":"); ok {
		if n, err := strconv.Atoi(e); err == nil {
			epoch, v = n, rest
		}
	}
	if i := strings.LastIndexByte(v, '-'); i >= 0 {
		return epoch, v[:i], v[i+1:]
	}
	return epoch, v, ""
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// versionOrder is dpkg's weight of a character outside a number: tilde
// sorts before the end of the string, letters before everything else.
func versionOrder(c byte) int {
	switch {
	case isDigit(c), c == 0:
		return 0
	case c == '~':
		return -1
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		return int(c)
	}
	return int(c) + 256
}

func compareVersionPart(a, b string) int {
	at := func(s string, i int) byte {
		if i < len(s) {
			return s[i]
		}
		return 0
	}
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		for (i < len(a) && !isDigit(a[i])) || (j < len(b) && !isDigit(b[j])) {
			if x, y := versionOrder(at(a, i)), versionOrder(at(b, j)); x != y {
				return sign(x - y)
			}
			i++
			j++
		}
		for at(a, i) == '0' {
			i++
		}
		for at(b, j) == '0' {
			j++
		}
		first := 0
		for isDigit(at(a, i)) && isDigit(at(b, j)) {
			if first == 0 {
				first = int(a[i]) - int(b[j])
			}
			i++
			j++
		}
		if isDigit(at(a, i)) {
			return 1
		}
		if isDigit(at(b, j)) {
			return -1
		}
		if first != 0 {
			return sign(first)
		}
	}
	return 0
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}

// lockOptions are the lock command's flags. Keyring holds the Debian
// archive keys that authenticate the snapshot. Archive replaces
// snapshot.debian.org's archive root in tests.
type lockOptions struct {
	Snapshot, Base, Out, Cache, Keyring, Archive string
}

// writeLock resolves the closure at a snapshot and writes the lock.
func writeLock(ctx context.Context, o lockOptions) error {
	if _, err := exec.LookPath("gpgv"); err != nil {
		return fmt.Errorf("%w: %w", errNoGPGV, err)
	}
	snapshot, err := time.Parse("20060102T150405Z", o.Snapshot)
	if err != nil || !snapshotPattern.MatchString(o.Snapshot) {
		return fmt.Errorf("%w: --snapshot is not YYYYMMDDTHHMMSSZ", errBadLock)
	}
	if _, err := os.Stat(o.Keyring); err != nil {
		return fmt.Errorf("%w: --keyring must name a keyring file: %w", errBadLock, err)
	}
	if o.Out == "" {
		return fmt.Errorf("%w: --out is required", errBadLock)
	}
	ref, err := parseImageRef(o.Base)
	if err != nil {
		return err
	}
	cache := o.Cache
	if cache == "" {
		if cache, err = os.MkdirTemp("", "mediaimage-lock-"); err != nil {
			return err
		}
		defer os.RemoveAll(cache)
	}
	store, err := openStore(cache)
	if err != nil {
		return err
	}
	base, err := loadBase(ctx, store, ref)
	if err != nil {
		return err
	}
	status, err := baseStatus(store, base)
	if err != nil {
		return err
	}
	archive := o.Archive
	if archive == "" {
		archive = defaultArchive
	}
	var index []debPackage
	for _, s := range suites {
		origin := archive + "/" + s.archive + "/" + o.Snapshot + "/"
		packages, err := fetchPackages(ctx, origin, s.suite, o.Keyring, snapshot)
		if err != nil {
			return fmt.Errorf("%s: %w", s.suite, err)
		}
		index = append(index, packages...)
	}
	closure, err := resolveClosure(index, status, lockRoot)
	if err != nil {
		return err
	}
	l := lockFile{Snapshot: o.Snapshot, Base: o.Base}
	for _, p := range closure {
		l.Entries = append(l.Entries, lockEntry{Package: p.Name, Version: p.Version, URL: p.URL, SHA256: p.SHA256, Size: p.Size})
	}
	data := l.render()
	if _, err := parseLock(data); err != nil {
		return err
	}
	return writeFileAtomic(o.Out, data)
}

// baseStatus reads the base image's installed packages.
func baseStatus(store blobStore, base baseImage) (map[string]string, error) {
	data, err := baseStatusFile(store, base)
	if err != nil {
		return nil, err
	}
	return parseStatus(bytes.NewReader(data))
}

// baseStatusFile returns var/lib/dpkg/status from the base image's layers;
// the last layer that holds it wins.
func baseStatusFile(store blobStore, base baseImage) ([]byte, error) {
	var status []byte
	for _, layer := range base.Manifest.Layers {
		found, err := layerStatus(store.path(layer.Digest))
		if err != nil {
			return nil, fmt.Errorf("base layer %s: %w", layer.Digest, err)
		}
		if found != nil {
			status = found
		}
	}
	if status == nil {
		return nil, fmt.Errorf("%w: the base image has no var/lib/dpkg/status", errBadBase)
	}
	return status, nil
}

func layerStatus(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	r := tar.NewReader(gz)
	var status []byte
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return status, nil
		}
		if err != nil {
			return nil, err
		}
		if strings.TrimPrefix(h.Name, "./") == "var/lib/dpkg/status" {
			if status, err = io.ReadAll(r); err != nil {
				return nil, err
			}
		}
	}
}

// writeFileAtomic replaces path in one step.
func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".mediaimage-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

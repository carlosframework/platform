package rootfsimage

import (
	"archive/tar"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
)

// maxArchiveEntries bounds the entries of a save archive's outer tar.
const maxArchiveEntries = 1 << 16

// OpenArchive flattens the image of a docker save or podman save archive
// into a new tree spooled under spool. The archive is indexed once (each
// regular entry's name, data offset and size) and its files are then read
// in place as sections of the one file: nothing is extracted, so no name in
// the archive ever reaches the disk. With oci-layout and index.json it is an
// OCI layout in a tar (Docker 25 and later); otherwise its manifest.json is
// the legacy form, whose layers carry no digests.
func OpenArchive(archivePath, spool string) (*Tree, error) {
	fi, err := os.Stat(archivePath)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, NotAnImageError{Source: archivePath}
	}
	f, err := os.Open(archivePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := indexArchive(f, archivePath)
	if err != nil {
		return nil, err
	}
	switch {
	case st.has("oci-layout") && st.has("index.json"):
		return openOCI(st, archivePath, spool)
	case st.has("manifest.json"):
		return openLegacy(st, archivePath, spool)
	}
	return nil, NotAnImageError{Source: archivePath}
}

type section struct{ off, size int64 }

// archiveStore serves an archive's regular entries as sections of the file.
type archiveStore struct {
	f     *os.File
	files map[string]section
}

func (a *archiveStore) open(name string) (io.ReadCloser, int64, error) {
	s, ok := a.files[name]
	if !ok {
		return nil, 0, fmt.Errorf("the archive is missing %s", shown(name))
	}
	return io.NopCloser(io.NewSectionReader(a.f, s.off, s.size)), s.size, nil
}

func (a *archiveStore) has(name string) bool {
	_, ok := a.files[name]
	return ok
}

// indexArchive reads the outer tar's headers once. tar.Reader reads the
// file in whole blocks with no read-ahead and seeks past each entry's data,
// so the file offset after Next is where that entry's data starts. A file
// that is not a tar at all is NotAnImageError.
func indexArchive(f *os.File, source string) (*archiveStore, error) {
	st := &archiveStore{f: f, files: map[string]section{}}
	tr := tar.NewReader(f)
	for n := 0; ; n++ {
		hdr, err := tr.Next()
		if err == io.EOF {
			if n == 0 {
				return nil, NotAnImageError{Source: source}
			}
			return st, nil
		}
		if err != nil {
			if n == 0 {
				return nil, NotAnImageError{Source: source}
			}
			return nil, fmt.Errorf("rootfsimage: reading %s: %w", shown(source), err)
		}
		if n >= maxArchiveEntries {
			return nil, archiveTooManyEntriesError(maxArchiveEntries)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		off, err := f.Seek(0, io.SeekCurrent)
		if err != nil {
			return nil, err
		}
		name := archiveName(hdr.Name)
		if _, dup := st.files[name]; dup {
			return nil, fmt.Errorf("rootfsimage: %s holds %s twice", shown(source), shown(name))
		}
		st.files[name] = section{off: off, size: hdr.Size}
	}
}

// archiveName is an entry's name as a key of the index. It is only ever
// compared with the names a manifest gives (through the same function),
// never opened.
func archiveName(name string) string {
	return path.Clean(strings.TrimLeft(name, "/"))
}

// openLegacy flattens the one image of a legacy save archive's
// manifest.json: [{"Config": "<hash>.json", "Layers": ["<id>/layer.tar", ...]}].
func openLegacy(st *archiveStore, source, spool string) (*Tree, error) {
	raw, err := readFile(st, "manifest.json")
	if err != nil {
		return nil, err
	}
	var ms []struct {
		Config string
		Layers []string
	}
	if err := json.Unmarshal(raw, &ms); err != nil {
		return nil, NotAnImageError{Source: source}
	}
	switch {
	case len(ms) == 0:
		return nil, NotAnImageError{Source: source}
	case len(ms) > 1:
		return nil, ManyImagesError{N: len(ms)}
	}
	raw, err = readFile(st, archiveName(ms[0].Config))
	if err != nil {
		return nil, err
	}
	var cfg imageConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("rootfsimage: %s: config: %w", shown(source), err)
	}
	t := NewTree(spool)
	if t.Config, err = checkConfig(cfg, source); err != nil {
		return nil, err
	}
	for _, l := range ms[0].Layers {
		rc, _, err := st.open(archiveName(l))
		if err != nil {
			return nil, err
		}
		err = applyStream(t, rc, nil)
		rc.Close()
		if err != nil {
			return nil, err
		}
	}
	return t, nil
}

package archive

import (
	"archive/tar"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"path"
)

// ErrOwnerUnreadable is an archive entry whose archived mode its owner
// could not read once it lands: a regular file without the owner's read
// bit, a directory without the owner's read bit, or anything inside a
// directory without the owner's search bit. Extraction creates every entry
// as the landing agent and gives it the archived mode, so the agent then
// owns it and only the owner's bits apply: such an entry lands, and the
// digest that checks the landing cannot read it back. A source agent could
// read it through a group or other bit, which is why Build alone does not
// see it.
var ErrOwnerUnreadable = errors.New("archive: an entry its owner cannot read does not move")

func ownerUnreadableError(name string, env bool, mode fs.FileMode) error {
	return &PathError{Err: ErrOwnerUnreadable, Path: name, Env: env, msg: fmt.Sprintf("archive: an entry its owner cannot read does not move: %s has mode %#o", name, mode)}
}

// Inspection is what an archive's stream says beyond its own validity.
type Inspection struct {
	// FilesPlain is PlainDigest(filesDir, "") of a files directory equal
	// to the archive's files entries, names, types, modes and bytes: the
	// files tree alone, without the env entry.
	FilesPlain string
	// Env is whether the archive carries an env entry.
	Env bool
	// Unreadable is the first entry ErrOwnerUnreadable refuses, nil when
	// there is none. The stream is valid either way; this is a verdict on
	// whether it can land.
	Unreadable error
}

// entryHeader is the tar header Build writes for one entry, and the one
// inspector rebuilds, so the two digests are of the same bytes.
func entryHeader(name string, mode fs.FileMode, dir bool, size int64) *tar.Header {
	hdr := &tar.Header{Name: name, Mode: int64(mode.Perm()), Format: tar.FormatPAX}
	if dir {
		hdr.Typeflag = tar.TypeDir
		hdr.Name += "/"
	} else {
		hdr.Typeflag = tar.TypeReg
		hdr.Size = size
	}
	return hdr
}

// inspector watches one stream's admitted entries and builds its
// Inspection: it rebuilds the files entries' tar, as Build would write it
// for the files directory alone, and checks each entry's mode against its
// owner's bits.
type inspector struct {
	h          hash.Hash
	tw         *tar.Writer
	noSearch   map[string]fs.FileMode // directories (rel) without the owner's search bit, and their modes
	env        bool
	unreadable error
}

func newInspector() *inspector {
	in := &inspector{h: sha256.New(), noSearch: map[string]fs.FileMode{}}
	in.tw = tar.NewWriter(in.h)
	return in
}

// entry records one admitted header and returns where its content goes:
// the rebuilt files tar for a files entry, nowhere for env.
func (in *inspector) entry(hdr *tar.Header, rel string, isEnv bool) (io.Writer, error) {
	mode := fs.FileMode(hdr.Mode).Perm()
	dir := hdr.Typeflag == tar.TypeDir
	name := EnvEntry
	if !isEnv {
		name = rel
	}
	if in.unreadable == nil {
		pm, inBlind := in.noSearch[path.Dir(rel)]
		switch {
		case !isEnv && inBlind:
			in.unreadable = ownerUnreadableError(path.Dir(rel), false, pm)
		case mode&0o400 == 0:
			in.unreadable = ownerUnreadableError(name, isEnv, mode)
		}
	}
	if isEnv {
		in.env = true
		return io.Discard, nil
	}
	if dir && mode&0o100 == 0 {
		in.noSearch[rel] = mode
	}
	if err := in.tw.WriteHeader(entryHeader(FilesPrefix+rel, mode, dir, hdr.Size)); err != nil {
		return nil, err
	}
	return in.tw, nil
}

func (in *inspector) finish() (Inspection, error) {
	if err := in.tw.Close(); err != nil {
		return Inspection{}, err
	}
	return Inspection{FilesPlain: digestString(in.h), Env: in.env, Unreadable: in.unreadable}, nil
}

// Inspect reads a plaintext archive (Build's output, before Seal) to its
// end under the rules every reader enforces, and returns its Inspection.
// It writes nothing. A sealer runs it on the archive it built, so an entry
// the target could not read back is refused before anything moves.
func Inspect(r io.Reader) (Inspection, error) {
	zr, err := newDecoder(r)
	if err != nil {
		return Inspection{}, err
	}
	defer zr.Close()
	dec := &boundedReader{r: zr, left: decodedLimit}
	tr := tar.NewReader(dec)
	rules := newStreamRules()
	in := newInspector()
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return Inspection{}, err
		}
		_, rel, isEnv, err := rules.admit(hdr)
		if err != nil {
			return Inspection{}, err
		}
		w, err := in.entry(hdr, rel, isEnv)
		if err != nil {
			return Inspection{}, err
		}
		if hdr.Typeflag == tar.TypeReg {
			if _, err := io.CopyN(w, tr, hdr.Size); err != nil {
				return Inspection{}, err
			}
		}
	}
	if _, err := io.Copy(io.Discard, dec); err != nil {
		return Inspection{}, err
	}
	if err := requireEOF(r); err != nil {
		return Inspection{}, err
	}
	return in.finish()
}

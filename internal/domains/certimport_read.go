package domains

import (
	"crypto/tls"
	"io"
	"os"
	"path/filepath"
	"time"
)

// maxImportEntry bounds an import cache entry: a binding, a key and at most
// five certificates fit in a fraction of it.
const maxImportEntry = 64 << 10

// ReadImportedCert reads host's import from the cache directory acmeDir
// once, and reports it only when it would serve right now. The file is
// opened once, without following a symlink and (where the system allows)
// without blocking on a FIFO; the descriptor must be a regular file of at
// most 64 KiB; and the binding, the key pair and the usability checks all
// come from the bytes read through that one descriptor. A caller that
// needs more (the binding's account or app) checks the binding returned
// here, never a second read of the file.
func ReadImportedCert(acmeDir, host string, now time.Time) (ImportBinding, *tls.Certificate, bool) {
	if acmeDir == "" || !validHostShape(host) {
		return ImportBinding{}, nil, false
	}
	f, ok := openImportEntry(filepath.Join(acmeDir, ImportName(host)))
	if !ok {
		return ImportBinding{}, nil, false
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxImportEntry+1))
	if err != nil || len(raw) > maxImportEntry {
		return ImportBinding{}, nil, false
	}
	b, cert, err := ParseImport(raw)
	if err != nil || !ImportUsable(b, cert, host, now) {
		return ImportBinding{}, nil, false
	}
	return b, cert, true
}

// importEntryOK is the descriptor check the opener applies: a regular file
// no larger than the bound.
func importEntryOK(fi os.FileInfo) bool {
	return fi.Mode().IsRegular() && fi.Size() <= maxImportEntry
}

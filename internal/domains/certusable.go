package domains

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"os"
	"path/filepath"
	"time"
)

// maxCertEntry bounds one cache entry read: a key and a chain are a few KB.
const maxCertEntry = 64 << 10

// UsablePerHostCert reports whether acmeDir holds a per-host certificate
// entry for host that would serve right now: a regular file (a symlink is
// not followed) named exactly host, whose private key matches its leaf, whose
// leaf names host and is inside its validity window. It is the readiness test
// for publishing an alias before its DNS points here (#1293): unlike the
// cert_expires_at stamp (hostCertExpiry), which reads the first certificate
// in a file by name, this proves the material is usable for the name.
//
// Read in the same place, and by the same process, as hostCertExpiry's
// existing read of this directory; host must already have a hostname's
// shape, so it names one file directly under acmeDir and nothing else.
func UsablePerHostCert(acmeDir, host string, now time.Time) bool {
	if acmeDir == "" || !validHostShape(host) {
		return false
	}
	p := filepath.Join(acmeDir, host)
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxCertEntry {
		return false
	}
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxCertEntry))
	if err != nil {
		return false
	}
	pair, err := tls.X509KeyPair(raw, raw)
	if err != nil || len(pair.Certificate) == 0 {
		return false
	}
	leaf := pair.Leaf
	if leaf == nil {
		if leaf, err = x509.ParseCertificate(pair.Certificate[0]); err != nil {
			return false
		}
	}
	return !now.Before(leaf.NotBefore) && now.Before(leaf.NotAfter) && leaf.VerifyHostname(host) == nil
}

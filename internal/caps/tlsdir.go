package caps

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
)

const (
	// TLSRoot holds one folder per route granted tls-cert, named for the
	// route's host. Root owns TLSRoot and makes the folders; the agent owns
	// each folder and writes the certificate into it. Root never opens a
	// certificate, and the agent can never choose what root binds into a
	// unit, because it cannot create or replace an entry here.
	TLSRoot = "/etc/carlos/tls"

	// TLSFileName is the one file in a host's folder: the private key, then
	// the certificate chain, PEM. One file, replaced by rename, so one read
	// always gets a matching pair.
	TLSFileName = "tls.pem"

	// TLSOwner is the user the agent runs as (host.serviceUser).
	TLSOwner = "carlos"

	// tlsMountDir is where the app's unit sees its folder.
	tlsMountDir = "/opt/carlos/tls"
)

// ensureTLS makes the route's certificate folder, idempotently. The folder is
// left in place when the grant goes: the agent empties it, and an empty
// folder nobody mounts gives nothing away.
func (o Ops) ensureTLS(host string) error {
	if o.EnsureTLS != nil {
		return o.EnsureTLS(host)
	}
	u, err := user.Lookup(TLSOwner)
	if err != nil {
		return fmt.Errorf("look up user %s: %w", TLSOwner, err)
	}
	uid, uerr := strconv.Atoi(u.Uid)
	gid, gerr := strconv.Atoi(u.Gid)
	if err := errors.Join(uerr, gerr); err != nil {
		return fmt.Errorf("user %s: %w", TLSOwner, err)
	}
	return makeTLSDir(TLSRoot, host, uid, gid)
}

// tlsHostRe is a hostname: labels of a-z, 0-9 and inner hyphens. Every label
// starts and ends with a letter or digit, so a match is one path element
// that is neither "." nor "..", and base/host is always a child of base.
var tlsHostRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

// makeTLSDir makes base/host, owned by uid:gid. It checks host itself, before
// it touches anything: this is root changing an owner, on a name that comes
// from a registry row the agent can write.
//
// base must be this process's own and writable by nobody else. That is what
// makes the steps after the Lstat safe: no other user can swap base/host for
// a link between them.
func makeTLSDir(base, host string, uid, gid int) error {
	if len(host) > 253 || !tlsHostRe.MatchString(host) {
		return fmt.Errorf("%q is not a hostname", host)
	}
	fi, err := os.Lstat(base)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s does not exist; a system update or carlos bootstrap makes it: %w", base, err)
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() || !ownedByUs(fi) || fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s must be a directory only its owner, uid %d, can write (it is %s)", base, os.Geteuid(), fi.Mode())
	}
	dir := filepath.Join(base, host)
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if fi, err = os.Lstat(dir); err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory (it is %s)", dir, fi.Mode())
	}
	// Explicit, because Mkdir's mode is cut by the umask. The app reads as
	// its own uid through the bind; base keeps every other user out.
	if err := os.Chmod(dir, 0o755); err != nil {
		return err
	}
	return os.Lchown(dir, uid, gid)
}

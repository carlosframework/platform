// Invariant A of named-unit delivery (#114 spec §12, Paul's ruling of
// 2026-10-28): a root-owned declaration decides. Root writes, replaces or
// removes a carlos drop-in or env file for a unit only when
// /etc/carlos/named-units.json has an entry naming that unit, host, account
// and app, and the registry row's host, account and app equal the entry's.
// The registry selects which rows to consider; it never authorises. The
// provisioning record, the console guard marker and every other local or
// bucket evidence authorise nothing here, and nothing here reads the bucket.
//
// The file is the one the release path already reads
// (internal/host/proofnamed.go, rootNamedUnits), in its current shape:
// {"schema":1,"units":[{"host","account","app","unit","addr","health"}]}.
// This reader takes host, account, app and unit and ignores the rest, so a
// file the release path accepts is accepted as it stands and nothing was
// added to the shape.
package appconfig

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"sort"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// DefaultNamedUnitsPath is the declaration file in production; the release
// path's rootNamedUnits is the same path (pinned by a test in
// internal/host).
const DefaultNamedUnitsPath = "/etc/carlos/named-units.json"

// Declaration is one entry of the file: the unit root may deliver to, and
// the route (host, account, app) whose config it takes. An empty account in
// the file is the ops account, as the release path reads it.
type Declaration struct {
	Host    string `json:"host"`
	Account string `json:"account,omitempty"`
	App     string `json:"app"`
	Unit    string `json:"unit"`
}

func (d Declaration) account() string {
	if d.Account == "" {
		return release.OpsAccount
	}
	return d.Account
}

// declarations is the loaded file: one entry per unit and one per host, or
// the file is invalid and nothing is declared.
type declarations struct {
	path   string
	byUnit map[string]Declaration
	byHost map[string]Declaration
	// present and digest are the snapshot the tripwire compares against:
	// whether the file existed, and sha256 of its bytes.
	present bool
	digest  [32]byte
}

// readDeclarationBytes is the one read of the file: absent is no bytes.
func readDeclarationBytes(ops *UnitOps) ([]byte, error) {
	if ops.NamedUnitsPath == "" {
		return nil, fmt.Errorf("no named-units declaration path on this pass")
	}
	raw, err := rootRead(ops, ops.NamedUnitsPath)
	if err != nil {
		if err == errNoFile {
			return nil, nil
		}
		return nil, fmt.Errorf("declarations: %w", err)
	}
	return raw, nil
}

// loadDeclarations reads the file ONCE per pass, under the config-sync
// flock SyncUnits holds (Paul's ruling of 2026-10-28, serialisation: every
// carlos writer of the file takes the same lock, InstallNamedUnits in
// internal/host), and the snapshot serves the whole pass. An absent file
// declares nothing; an empty or invalid file is an error, and the pass
// then delivers nothing and reaps nothing (round 4 P2: absent and empty
// are distinct states).
func loadDeclarations(ops *UnitOps) (*declarations, error) {
	raw, err := readDeclarationBytes(ops)
	if err != nil {
		return nil, err
	}
	d, err := parseDeclarations(ops.NamedUnitsPath, raw)
	if err != nil {
		return nil, err
	}
	d.present = raw != nil
	d.digest = sha256.Sum256(raw)
	return d, nil
}

// ValidateDeclarations is the decoder the installer runs on a file before
// it replaces the live one: the same grammar loadDeclarations reads, so a
// file the installer accepts is one the pass accepts.
func ValidateDeclarations(raw []byte) error {
	if raw == nil {
		raw = []byte{}
	}
	_, err := parseDeclarations("declarations", raw)
	return err
}

// DeclaredUnits is the unit names a declaration file declares, read with
// the same decoder the pass uses; nil raw (an absent file) declares none.
// A managed box conditions each of them on root's admission before the
// file goes live (internal/host ensureManagedUnitDropIns).
func DeclaredUnits(raw []byte) ([]string, error) {
	d, err := parseDeclarations("declarations", raw)
	if err != nil {
		return nil, err
	}
	units := make([]string, 0, len(d.byUnit))
	for u := range d.byUnit {
		units = append(units, u)
	}
	sort.Strings(units)
	return units, nil
}

// parseDeclarations is the one decoder: schema 1, one JSON document with
// nothing after it (as the release path reads the file), valid names,
// one entry per host and one per unit. raw nil is an absent file and
// declares nothing; raw empty is an invalid file.
func parseDeclarations(path string, raw []byte) (*declarations, error) {
	d := &declarations{path: path, byUnit: map[string]Declaration{}, byHost: map[string]Declaration{}}
	if raw == nil {
		return d, nil
	}
	var file struct {
		Schema int           `json:"schema"`
		Units  []Declaration `json:"units"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&file); err != nil {
		return nil, fmt.Errorf("declarations: %s: %w", path, err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("declarations: %s: bytes after the JSON document", path)
	}
	if file.Schema != 1 {
		return nil, fmt.Errorf("declarations: %s: schema %d, want 1", path, file.Schema)
	}
	byHost := map[string]bool{}
	for _, u := range file.Units {
		switch {
		case !controlname.ValidHostShape(u.Host):
			return nil, fmt.Errorf("declarations: %s: %q is not a hostname", path, u.Host)
		case !release.ValidApp(u.App):
			return nil, fmt.Errorf("declarations: %s: %q is not an app name", path, u.App)
		case u.Account != "" && !release.ValidAccount(u.Account):
			return nil, fmt.Errorf("declarations: %s: %q is not an account", path, u.Account)
		case !registry.ValidUnitName(u.Unit):
			return nil, fmt.Errorf("declarations: %s: %q is not a unit name", path, u.Unit)
		case byHost[u.Host]:
			return nil, fmt.Errorf("declarations: %s: %s is declared twice", path, u.Host)
		}
		if _, dup := d.byUnit[u.Unit]; dup {
			return nil, fmt.Errorf("declarations: %s: %s is declared for two hosts", path, u.Unit)
		}
		byHost[u.Host] = true
		d.byUnit[u.Unit] = u
		d.byHost[u.Host] = u
	}
	return d, nil
}

// tripwire is the one check the lock leaves worth keeping: just before the
// pass commits its first mutation, the file is read again and its presence
// and digest compared with the snapshot. Under the flock no carlos writer
// can have changed it, so a difference means a hand edit while carlos
// runs, which is unsupported; the pass reports it and abandons every
// mutation rather than act on a snapshot that is no longer the file.
func (d *declarations) tripwire(ops *UnitOps) error {
	raw, err := readDeclarationBytes(ops)
	if err != nil {
		return fmt.Errorf("the declaration file could not be re-read (%v); this pass mutates nothing", err)
	}
	if (raw != nil) != d.present || sha256.Sum256(raw) != d.digest {
		return fmt.Errorf("the declaration file changed during this pass (a hand edit while carlos runs is unsupported; use carlos system named-units install); this pass mutates nothing, the next plans afresh")
	}
	return nil
}

// DeclaredBinding is THE decider: the declaration that authorises root to
// deliver rt's config to rt.Unit, or the reason there is none. Every path
// that writes, replaces or restarts for a stamped route asks it (plan,
// prepare, apply); reaping asks declares.
func (d *declarations) DeclaredBinding(rt registry.Route) (Declaration, error) {
	e, ok := d.byUnit[rt.Unit]
	if !ok {
		return Declaration{}, fmt.Errorf("no entry in %s names %s", d.path, rt.Unit)
	}
	if e.Host != rt.Host || e.App != rt.App || e.account() != release.RouteAccount(rt) {
		return Declaration{}, fmt.Errorf("%s declares %s for %s (%s/%s), not for this route (%s, %s/%s)",
			d.path, rt.Unit, e.Host, e.account(), e.App, rt.Host, release.RouteAccount(rt), rt.App)
	}
	return e, nil
}

// declares reports whether any entry names unit: the only authority to keep
// or remove its drop-in.
func (d *declarations) declares(unit string) bool {
	_, ok := d.byUnit[unit]
	return ok
}

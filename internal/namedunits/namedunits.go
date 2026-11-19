// Package namedunits is the one reading of /etc/carlos/named-units.json that
// both of its consumers agree on: the release path (internal/host) and config
// delivery (internal/appconfig). ValidateStrict accepts a file only if both
// would.
package namedunits

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// MaxBytes is the largest declaration file ValidateStrict accepts.
const MaxBytes = 4096

// Entry is one named-unit declaration.
type Entry struct {
	Host    string            `json:"host"`
	Account string            `json:"account,omitempty"`
	App     string            `json:"app"`
	Unit    string            `json:"unit"`
	Addr    string            `json:"addr"`
	Health  *provision.Health `json:"health"`
}

// Decode is the release path's reading: DisallowUnknownFields, one JSON
// document then EOF, schema 1, every entry's host/app/account valid.
func Decode(raw []byte) ([]Entry, error) {
	var list struct {
		Schema int     `json:"schema"`
		Units  []Entry `json:"units"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&list); err != nil {
		return nil, fmt.Errorf("named units: %w", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("named units: more than one JSON document")
	}
	if list.Schema != 1 {
		return nil, errors.New("named units: schema must be 1")
	}
	for _, u := range list.Units {
		if !controlname.ValidHostShape(u.Host) {
			return nil, fmt.Errorf("named units: host %q is not a valid host name", u.Host)
		}
		if !controlname.ValidApp(u.App) {
			return nil, fmt.Errorf("named units: host %s: app %q is not valid", u.Host, u.App)
		}
		if u.Account != "" && !controlname.ValidAccount(u.Account) {
			return nil, fmt.Errorf("named units: host %s: account %q is not valid", u.Host, u.Account)
		}
	}
	return list.Units, nil
}

// ValidateStrict is Decode plus, for every entry: the file is at most
// MaxBytes, the unit is non-empty, valid and not a carlos-app@ unit, addr is
// set, health.path is set, and no host or unit appears twice.
func ValidateStrict(raw []byte) error {
	if len(raw) > MaxBytes {
		return fmt.Errorf("named units: file is %d bytes, the limit is %d", len(raw), MaxBytes)
	}
	entries, err := Decode(raw)
	if err != nil {
		return err
	}
	hosts := map[string]bool{}
	units := map[string]bool{}
	for _, u := range entries {
		if u.Unit == "" {
			return fmt.Errorf("named units: host %s: unit is required", u.Host)
		}
		if !registry.ValidUnitName(u.Unit) {
			return fmt.Errorf("named units: host %s: unit %q is not a valid unit name", u.Host, u.Unit)
		}
		if strings.HasPrefix(u.Unit, "carlos-app@") {
			return fmt.Errorf("named units: host %s: unit %q is a carlos-app@ unit, which cannot be declared", u.Host, u.Unit)
		}
		if u.Addr == "" {
			return fmt.Errorf("named units: host %s: addr is required", u.Host)
		}
		if u.Health == nil || u.Health.Path == "" {
			return fmt.Errorf("named units: host %s: health.path is required", u.Host)
		}
		if hosts[u.Host] {
			return fmt.Errorf("named units: host %s is declared twice", u.Host)
		}
		hosts[u.Host] = true
		if units[u.Unit] {
			return fmt.Errorf("named units: unit %s is declared twice", u.Unit)
		}
		units[u.Unit] = true
	}
	return nil
}

// Hosts returns the hosts a decoded file names, in file order.
func Hosts(entries []Entry) []string {
	out := make([]string, 0, len(entries))
	for _, u := range entries {
		out = append(out, u.Host)
	}
	return out
}

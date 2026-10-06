package activator

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/carlosframework/platform/internal/provision"
)

// InstallMarker is a box's own record that it finished installing one
// generation of a host: the database restored and synced, the files
// applied, the wake state imported (region HA spec 1 §5.5). It is written
// last, so its presence vouches for all of them.
//
// It is evidence, not authority. Authority is the claim naming this box,
// which the box holds as its active stamp. A box that crashed mid-install
// has authority and no marker, and must restore.
type InstallMarker struct {
	Incarnation string `json:"incarnation"`
	Generation  string `json:"generation"`
	Stamp       int64  `json:"stamp"`
	DBMarker    string `json:"db_marker"`
	FilesSeq    int64  `json:"files_seq"`
}

// Installation is what the claim says is current for a host.
type Installation struct {
	Incarnation string
	Generation  string
	Stamp       int64
}

func InstallMarkerPath(dataDir, host string) string {
	return filepath.Join(dataDir, ".installed", provision.InstanceID(host)+".json")
}

// WriteInstallMarker replaces the marker atomically and syncs both the
// file and its directory, so a marker that is read back was fully written.
func WriteInstallMarker(dataDir, host string, m InstallMarker) error {
	path := InstallMarkerPath(dataDir, host)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".marker-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// ReadInstallMarker returns the marker and whether there is one. A marker
// that exists but cannot be parsed is an error, never "absent": the caller
// restores either way, but it must not mistake damage for a clean slate.
func ReadInstallMarker(dataDir, host string) (InstallMarker, bool, error) {
	body, err := os.ReadFile(InstallMarkerPath(dataDir, host))
	if errors.Is(err, os.ErrNotExist) {
		return InstallMarker{}, false, nil
	}
	if err != nil {
		return InstallMarker{}, false, err
	}
	var m InstallMarker
	if err := json.Unmarshal(body, &m); err != nil {
		return InstallMarker{}, false, fmt.Errorf("activator: install marker for %s: %w", host, err)
	}
	return m, true, nil
}

func RemoveInstallMarker(dataDir, host string) error {
	err := os.Remove(InstallMarkerPath(dataDir, host))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// WarmCopyTrusted is invariant HA3: a box may skip restore and serve its
// local copy only when it has authority for the current installation
// (activeStamp equals the claim's stamp) AND evidence that it finished
// installing exactly that one (the marker matches the claim, and the
// database on disk is the one the marker was written for).
//
// dbMarker is the generation marker read from beside the local database.
// Every empty value fails: nothing matches by being absent on both sides.
func WarmCopyTrusted(want Installation, activeStamp int64, m InstallMarker, found bool, dbMarker string) bool {
	if !found || want.Stamp == 0 || want.Incarnation == "" || want.Generation == "" || dbMarker == "" {
		return false
	}
	return activeStamp == want.Stamp &&
		m.Stamp == want.Stamp &&
		m.Incarnation == want.Incarnation &&
		m.Generation == want.Generation &&
		m.DBMarker == dbMarker
}

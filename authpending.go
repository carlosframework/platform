package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// pendingLogin is a login started with --no-wait and not yet finished. It
// records the console it was started against so --wait goes back to the same
// place whatever -console or the defaults say by then.
type pendingLogin struct {
	Console    string    `json:"console"`
	DeviceCode string    `json:"device_code"`
	UserCode   string    `json:"user_code"`
	Label      string    `json:"label"`
	ExpiresAt  time.Time `json:"expires_at"`
	Interval   int       `json:"interval"`
}

// pendingLoginPath is a directory beside the credentials file (so one
// override, CARLOS_CREDENTIALS, moves both) holding one file per attempt.
// One file per attempt means no process ever rewrites or removes another
// attempt's file: a finishing --wait removes only its own exact path, so it
// cannot take a newer --no-wait with it, and no OS lock is needed.
func pendingLoginPath() string {
	return filepath.Join(filepath.Dir(credentialsPath()), "login-pending.d")
}

// pendingLoginFile is the exact path for one attempt, named by a short hash
// of its device code so the secret itself is not in a file name.
func pendingLoginFile(deviceCode string) string {
	sum := sha256.Sum256([]byte(deviceCode))
	return filepath.Join(pendingLoginPath(), hex.EncodeToString(sum[:16])+".json")
}

// savePendingLogin writes this attempt's own file, 0600 through a temp file
// in the same directory, and deletes no other live attempt: several can sit side by side. The device code is a secret until the login is claimed.
func savePendingLogin(p pendingLogin) error {
	dir := pendingLoginPath()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	body, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	body = append(body, '\n')
	tmp, err := os.CreateTemp(dir, ".pending-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), pendingLoginFile(p.DeviceCode)); err != nil {
		return err
	}
	// Nothing else is touched except attempts that have already expired.
	_, err = readPendingLogins(true)
	return err
}

// readPendingLogins lists every attempt file. With sweep set it also removes
// the expired ones, by exact path: an expired attempt is dead, so anyone may.
// It never removes an unexpired file. The result holds unexpired attempts only.
func readPendingLogins(sweep bool) ([]pendingLogin, error) {
	dir := pendingLoginPath()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	now := time.Now()
	var live []pendingLogin
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var p pendingLogin
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, errors.New(path + " is not readable as a pending login; delete it and run carlos auth login --no-wait again")
		}
		if !p.ExpiresAt.IsZero() && !now.Before(p.ExpiresAt) {
			if sweep {
				if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
					return nil, err
				}
			}
			continue
		}
		live = append(live, p)
	}
	return live, nil
}

// loadPendingLogin returns the newest unexpired attempt (latest ExpiresAt),
// or nil, nil when none is waiting. Expired files met on the way are removed.
func loadPendingLogin() (*pendingLogin, error) {
	live, err := readPendingLogins(true)
	if err != nil || len(live) == 0 {
		return nil, err
	}
	best := live[0]
	for _, p := range live[1:] {
		if p.ExpiresAt.After(best.ExpiresAt) {
			best = p
		}
	}
	return &best, nil
}

// clearPendingLoginIf removes the file for exactly this attempt, by its own
// path. It never reads or removes another attempt's file, so a --wait that
// finishes late cannot delete a login a newer --no-wait started. The name is
// kept from the single-file version; the "if" is now the path itself.
func clearPendingLoginIf(deviceCode string) error {
	if err := os.Remove(pendingLoginFile(deviceCode)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

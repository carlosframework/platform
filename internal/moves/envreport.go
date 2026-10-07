package moves

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"golang.org/x/crypto/hkdf"
)

const RegionVar = "CARLOS_REGION"

// secretsKeyLen is the length of CARLOS_SECRETS_KEY's raw bytes: a P-256
// private scalar (internal/appconfig GenerateKey).
const secretsKeyLen = 32

var (
	// LayoutVars name a channel the flat layout always provides: present
	// on both sides of a flat move, values not compared (they are paths
	// on each box).
	LayoutVars = map[string]bool{"CARLOS_CONTROL_SOCKET": true}
	// AdvisoryVars follow a box fact (CARLOS_PURGE is set iff the box has
	// a response cache, ExecBackend.agentOwnedVars): a presence difference
	// is reported as a note, never a failure (round-4 finding 10). The
	// spec's T3 table puts CARLOS_PURGE in the layout class; the plan
	// deliberately makes it advisory, and the spec ledger records that.
	AdvisoryVars = map[string]bool{"CARLOS_PURGE": true}
	// BoxVars are the per-process variables of a box's own shell or
	// systemd unit, never compared. systemd may inject others
	// (SYSTEMD_EXEC_PID, MEMORY_PRESSURE_WATCH); the rehearsal checks the
	// real box.
	BoxVars = map[string]bool{"INVOCATION_ID": true, "JOURNAL_STREAM": true, "HOSTNAME": true, "PWD": true, "OLDPWD": true, "SHLVL": true, "_": true}
)

// ReportKeyFromSecrets derives the report's HMAC key from
// CARLOS_SECRETS_KEY (HKDF-SHA256), so the report reveals names and
// equality only and only to boxes holding the deployment's key (§7.3).
// The input must be the base64 of exactly 32 raw bytes; anything else is
// an error, and the error never carries the input.
func ReportKeyFromSecrets(secretsKeyB64 string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(secretsKeyB64))
	if err != nil {
		return nil, fmt.Errorf("moves: secrets key: %w", err)
	}
	if len(raw) != secretsKeyLen {
		return nil, errors.New("moves: secrets key: not a 32-byte key")
	}
	key := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, raw, nil, []byte("carlos-move-env-report-v1")), key); err != nil {
		return nil, err
	}
	return key, nil
}

type EnvReport struct {
	V      int               `json:"v"`
	Vars   map[string]string `json:"vars"`
	Digest string            `json:"digest"`
}

// ReportEnv HMACs every value (bound to its name); Digest identifies the
// whole report. Raw values never appear in the result.
func ReportEnv(key []byte, env map[string]string) EnvReport {
	r := EnvReport{V: 1, Vars: make(map[string]string, len(env))}
	names := make([]string, 0, len(env))
	for k, v := range env {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(k))
		mac.Write([]byte{0})
		mac.Write([]byte(v))
		r.Vars[k] = hex.EncodeToString(mac.Sum(nil))
		names = append(names, k)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, k := range names {
		fmt.Fprintf(h, "%s=%s\n", k, r.Vars[k])
	}
	r.Digest = "sha256:" + hex.EncodeToString(h.Sum(nil))
	return r
}

// Class is T3's variable class.
func Class(name string) string {
	switch {
	case name == RegionVar:
		return "region"
	case LayoutVars[name]:
		return "layout"
	case AdvisoryVars[name]:
		return "advisory"
	case BoxVars[name]:
		return "box"
	default:
		return "equal"
	}
}

type EnvDiff struct {
	Name, Kind string
}

// Note reports a diff T3 records without failing.
func (d EnvDiff) Note() bool { return d.Kind == "advisory-differs" }

// CompareEnv is T3: region must differ, layout variables must be present
// iff the flat layout provides them (value not compared), advisory
// variables report a presence difference as a note (EnvDiff.Note), box
// variables are not compared, everything else must be equal by HMAC. T3
// fails on any diff that is not a note.
func CompareEnv(source, target EnvReport, flatLayout bool) []EnvDiff {
	var diffs []EnvDiff
	seen := map[string]bool{}
	for name, s := range source.Vars {
		seen[name] = true
		tv, ok := target.Vars[name]
		switch Class(name) {
		case "region":
			if !ok {
				diffs = append(diffs, EnvDiff{name, "region-missing"}) // the target must set its own region
			} else if tv == s {
				diffs = append(diffs, EnvDiff{name, "region-same"})
			}
		case "layout":
			if flatLayout && !ok {
				diffs = append(diffs, EnvDiff{name, "layout-missing"})
			}
			if !flatLayout && ok {
				diffs = append(diffs, EnvDiff{name, "layout-present"})
			}
		case "advisory":
			if !ok {
				diffs = append(diffs, EnvDiff{name, "advisory-differs"})
			}
		case "box":
		default:
			if !ok {
				diffs = append(diffs, EnvDiff{name, "missing"})
			} else if tv != s {
				diffs = append(diffs, EnvDiff{name, "differs"})
			}
		}
	}
	for name := range target.Vars {
		if seen[name] {
			continue
		}
		switch Class(name) {
		case "equal":
			diffs = append(diffs, EnvDiff{name, "extra"})
		case "advisory":
			diffs = append(diffs, EnvDiff{name, "advisory-differs"})
		case "layout":
			// present iff the flat layout provides it: a target-only
			// layout variable is wrong on a non-flat landing
			if !flatLayout {
				diffs = append(diffs, EnvDiff{name, "layout-present"})
			}
		}
	}
	// layout names absent from BOTH reports are still checked: a flat
	// landing must provide every layout variable the flat layout provides
	for name := range LayoutVars {
		if _, inSrc := source.Vars[name]; inSrc {
			continue // handled above
		}
		if _, inTgt := target.Vars[name]; flatLayout && !inTgt {
			diffs = append(diffs, EnvDiff{name, "layout-missing"})
		}
	}
	sort.Slice(diffs, func(i, j int) bool { return diffs[i].Name < diffs[j].Name })
	return diffs
}

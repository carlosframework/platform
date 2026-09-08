// Package maintenanceguard stores denial state and lifecycle exclusion. Its
// records do not prove human approval, process health, or lease ownership.
package maintenanceguard

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/carlosframework/platform/internal/controlname"
	"regexp"
	"sort"
	"strings"
	"time"
)

const Version = 1
const MaxContracts = 16
const MaxReferenceBytes = 2 << 20

var (
	ErrUnavailable = errors.New("maintenance guard: unavailable")
	ErrConflict    = errors.New("maintenance guard: conflict")
	ErrBusy        = errors.New("maintenance guard: lifecycle claimed")
	ErrDenied      = errors.New("maintenance guard: serving denied")
	atomRE         = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)
	contractRE     = regexp.MustCompile(`^[a-z][a-z0-9]*([.-][a-z0-9]+)*$`)
)

func ValidID(s string) bool {
	if len(s) != 43 {
		return false
	}
	b, e := base64.RawURLEncoding.Strict().DecodeString(s)
	return e == nil && len(b) == 32 && base64.RawURLEncoding.EncodeToString(b) == s
}
func ValidDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	b, e := hex.DecodeString(s)
	return e == nil && len(b) == 32 && hex.EncodeToString(b) == s
}
func ValidContract(s string) bool { return len(s) > 0 && len(s) <= 64 && contractRE.MatchString(s) }
func ValidContracts(set []string) bool {
	if len(set) > MaxContracts {
		return false
	}
	for i, s := range set {
		if !ValidContract(s) || (i > 0 && set[i-1] >= s) {
			return false
		}
	}
	return true
}
func atom(s string) bool { return s != "." && s != ".." && atomRE.MatchString(s) }
func revision(s string) bool {
	if s == "" || len(s) > 256 {
		return false
	}
	for _, c := range []byte(s) {
		if c <= 32 || c > 126 || c == '*' {
			return false
		}
	}
	return true
}
func digest(raw []byte) string { sum := sha256.Sum256(raw); return hex.EncodeToString(sum[:]) }

// RecordIdentity binds immutable creation fields. It is continuity metadata,
// not proof against a privileged writer restoring or forging those fields.
func RecordIdentity(account, app, host string, created time.Time) (string, error) {
	if !controlname.ValidAccount(account) || !controlname.ValidApp(app) || !controlname.ValidHostShape(host) || created.IsZero() {
		return "", ErrInvalid
	}
	stamp := created.UTC().Format(time.RFC3339Nano)
	if parsed, e := time.Parse(time.RFC3339Nano, stamp); e != nil || !parsed.Equal(created) {
		return "", ErrInvalid
	}
	raw := []byte("carlos-maintenance-record-identity-v1\x00")
	for _, s := range []string{account, app, host, stamp} {
		raw = binary.BigEndian.AppendUint32(raw, uint32(len(s)))
		raw = append(raw, s...)
	}
	return digest(raw), nil
}

type Identity struct {
	Account string `json:"account"`
	App     string `json:"app"`
	Host    string `json:"host"`
	Record  string `json:"record"`
}

func (i Identity) valid() bool {
	return i.locationValid() && ValidDigest(i.Record)
}
func (i Identity) locationValid() bool {
	return controlname.ValidAccount(i.Account) && controlname.ValidApp(i.App) && controlname.ValidHostShape(i.Host)
}

type Reference struct {
	ID     string `json:"id"`
	Digest string `json:"digest"`
}

func (r Reference) valid() bool { return ValidID(r.ID) && ValidDigest(r.Digest) }

type Phase string

const (
	Requested       Phase = "requested"
	Quiescing       Phase = "quiescing"
	Fenced          Phase = "fenced"
	Executing       Phase = "executing"
	Succeeded       Phase = "succeeded"
	Failed          Phase = "failed"
	Ambiguous       Phase = "ambiguous"
	ResumeRequested Phase = "resume-requested"
	Resumed         Phase = "resumed"
)

func (p Phase) valid() bool {
	switch p {
	case Requested, Quiescing, Fenced, Executing, Succeeded, Failed, Ambiguous, ResumeRequested, Resumed:
		return true
	}
	return false
}

type Guard struct {
	Version           int        `json:"version"`
	Identity          Identity   `json:"identity"`
	Generation        int64      `json:"generation"`
	Phase             Phase      `json:"phase"`
	OperationID       string     `json:"operation_id"`
	OwnerBox          string     `json:"owner_box"`
	RecordRevision    string     `json:"record_revision"`
	Request           Reference  `json:"request"`
	Attempt           Reference  `json:"attempt"`
	ArtifactVersion   string     `json:"artifact_version"`
	ArtifactDigest    string     `json:"artifact_digest"`
	ConfigDigest      string     `json:"config_digest"`
	RequiredContracts []string   `json:"required_contracts"`
	Evidence          *Reference `json:"evidence,omitempty"`
}

func (g Guard) valid() bool {
	if g.Version != Version || !g.Identity.valid() || g.Generation <= 0 || !g.Phase.valid() || !ValidID(g.OperationID) || !atom(g.OwnerBox) || !revision(g.RecordRevision) || !g.Request.valid() || !g.Attempt.valid() || !atom(g.ArtifactVersion) || !ValidDigest(g.ArtifactDigest) || !ValidDigest(g.ConfigDigest) || !ValidContracts(g.RequiredContracts) {
		return false
	}
	if g.Evidence != nil && !g.Evidence.valid() {
		return false
	}
	return (g.Phase != Resumed && g.Phase != Succeeded) || (g.Evidence != nil && (g.Phase != Resumed || len(g.RequiredContracts) > 0))
}
func cloneGuard(g Guard) Guard {
	g.RequiredContracts = append([]string{}, g.RequiredContracts...)
	if g.Evidence != nil {
		r := *g.Evidence
		g.Evidence = &r
	}
	return g
}
func guardBytes(g Guard) ([]byte, error) {
	if !g.valid() {
		return nil, ErrInvalid
	}
	return json.Marshal(cloneGuard(g))
}

type Projection struct {
	Version     int    `json:"version"`
	Generation  int64  `json:"generation"`
	GuardDigest string `json:"guard_digest"`
}

func (p Projection) valid() bool {
	return p.Version == Version && p.Generation > 0 && ValidDigest(p.GuardDigest)
}
func EncodeProjection(p Projection) ([]byte, error) {
	if !p.valid() {
		return nil, ErrInvalid
	}
	return json.Marshal(p)
}
func DecodeProjection(raw []byte) (Projection, error) {
	var p Projection
	if decode(raw, &p) != nil || !p.valid() {
		return Projection{}, ErrInvalid
	}
	return p, nil
}
func containsAll(superset, subset []string) bool {
	for _, s := range subset {
		i := sort.SearchStrings(superset, s)
		if i == len(superset) || superset[i] != s {
			return false
		}
	}
	return true
}
func hostBase(host string) (string, error) {
	if !controlname.ValidHostShape(host) {
		return "", ErrInvalid
	}
	return "control/maintenance/hosts/" + host + "/", nil
}
func GuardKey(host string) (string, error) {
	p, e := hostBase(host)
	if e != nil {
		return "", e
	}
	return p + "guard.json", nil
}
func refKey(host, kind, id string) (string, error) {
	p, e := hostBase(host)
	if e != nil || !ValidID(id) {
		return "", ErrInvalid
	}
	return p + kind + "/" + id + ".json", nil
}
func RequestKey(host, id string) (string, error) { return refKey(host, "requests", id) }
func AttemptKey(host, id string) (string, error) { return refKey(host, "attempts", id) }
func ReceiptKey(host, id string) (string, error) { return refKey(host, "receipts", id) }
func appBase(account, app string) (string, error) {
	if !controlname.ValidAccount(account) || !controlname.ValidApp(app) {
		return "", ErrInvalid
	}
	return "control/maintenance/apps/" + account + "/" + app + "/", nil
}
func LifecycleKey(account, app string) (string, error) {
	p, e := appBase(account, app)
	if e != nil {
		return "", e
	}
	return p + "lifecycle.json", nil
}
func cleanETag(s string) bool { return s != "" && len(s) <= 512 && !strings.ContainsAny(s, "\r\n\x00") }

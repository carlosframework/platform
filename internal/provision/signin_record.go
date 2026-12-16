package provision

// The sign-in gate's record half (#852; spec
// docs/superpowers/specs/2026-12-07-signin-gate-design.md §4.1, §4.2, §5.1):
// the signin field and its shape, the write rule WriteRecord applies to every
// writer (signinFixed), and the password-gate evidence (gate_since,
// gate_index_gen) that WriteRecord alone keeps (gateEvidence).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// SignInGate is a record's sign-in gate: the console that issues its passes
// and the signin_gates row generation the record reflects.
type SignInGate struct {
	Console string `json:"console"` // the console's https origin
	Gen     int64  `json:"gen"`     // signin_gates.gen this record reflects
	GID     string `json:"gid"`     // signin_gates.gid: 32 hex, random per generation
}

// SignInColumn is the registry's signin column for the record:
// "<console origin> <gid>", or "" for a record with no sign-in gate.
func (r Record) SignInColumn() string {
	if r.SignIn == nil {
		return ""
	}
	return r.SignIn.Console + " " + r.SignIn.GID
}

// ParseSignInColumn reads a registry signin column, "<console origin> <gid>"
// (SignInColumn's output), exactly: one space, an https origin with only a
// host, a 32-hex gid. ok is false for anything else, "" included; the edge
// then offers no sign-in and admits nobody (fail closed).
func ParseSignInColumn(col string) (console, gid string, ok bool) {
	console, gid, ok = strings.Cut(col, " ")
	if !ok || !validConsoleOrigin(console) || !validGID(gid) {
		return "", "", false
	}
	return console, gid, true
}

// ErrSigninProtected refuses a record write that would break a sign-in
// record's shape, or add, change or remove its gate, outside the console's
// converge.
var ErrSigninProtected = errors.New("provision: the record carries a sign-in gate; turn the sign-in gate off first")

// ErrGateEvidence refuses a touch write (WithGateReset, WithGateSince) that
// the evidence rule does not accept.
var ErrGateEvidence = errors.New("provision: gate evidence can only be reset or stamped on a record whose gate is unchanged and set")

type signinConvergeKey struct{}
type gateResetKey struct{}
type gateSinceKey struct{}

type gateStamp struct {
	since int64
	gen   uint64
}

// WithSigninConverge marks the console's converge write (convergeSigninGate,
// its one caller): the only write that may add, change or remove signin, or
// change Gate on a record carrying it. It never permits a create or a
// tombstone.
func WithSigninConverge(ctx context.Context) context.Context {
	return context.WithValue(ctx, signinConvergeKey{}, true)
}

// WithGateReset marks a touch's reset: the write sets gate_since and
// gate_index_gen to 0. Accepted only when before and body carry the same
// non-empty Gate.
func WithGateReset(ctx context.Context) context.Context {
	return context.WithValue(ctx, gateResetKey{}, true)
}

// WithGateSince marks a touch's stamp: the write sets gate_since to since
// (unix seconds) and gate_index_gen to gen. Accepted only when before and
// body carry the same non-empty Gate and before has both at 0, so a stamp
// always follows a reset or a Gate change.
func WithGateSince(ctx context.Context, since int64, gen uint64) context.Context {
	return context.WithValue(ctx, gateSinceKey{}, gateStamp{since, gen})
}

// validSignInShape is the v1 sign-in shape (§4.1): a gate whose hash nobody
// knows, a generation, a 32-hex gid, an https console origin with nothing
// but a host, a host under <app>.<account>., and no upstream, fleet,
// replica or HA field.
func validSignInShape(rec Record) error {
	g := rec.SignIn
	if g == nil {
		return errors.New("signin: missing")
	}
	if rec.Gate == "" {
		return errors.New("signin: a sign-in record keeps a gate hash, so a box that predates sign-in stays closed")
	}
	if g.Gen <= 0 {
		return fmt.Errorf("signin: gen %d, want above 0", g.Gen)
	}
	if !validGID(g.GID) {
		return fmt.Errorf("signin: gid %q, want 32 lowercase hex", g.GID)
	}
	if !validConsoleOrigin(g.Console) {
		return fmt.Errorf("signin: console %q, want an https origin with only a host", g.Console)
	}
	if rec.App == "" || rec.Account == "" || !strings.HasPrefix(rec.Host, rec.App+"."+rec.Account+".") {
		return fmt.Errorf("signin: host %q is not under %s.%s.", rec.Host, rec.App, rec.Account)
	}
	if rec.Addr != "" || len(rec.Addrs) > 0 {
		return errors.New("signin: a sign-in record has no upstream address")
	}
	if _, fleet := registry.FleetPlacement(rec.Region); fleet || rec.FleetBox != "" {
		return errors.New("signin: a sign-in record is not fleet-placed")
	}
	if rec.Role == "replica" || len(rec.Replicas) > 0 || rec.ReplicaAssignment != nil || rec.HA {
		return errors.New("signin: a sign-in record is not replicated or HA")
	}
	return nil
}

// CheckSignInShape is validSignInShape for a writer's own early refusal: the
// console's set asks it about the record it would mark. WriteRecord's rule is
// what binds.
func CheckSignInShape(rec Record) error { return validSignInShape(rec) }

func validGID(s string) bool {
	if len(s) != 32 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// validConsoleOrigin holds for exactly "https://<host>": no port, path,
// query, fragment or userinfo.
func validConsoleOrigin(s string) bool {
	host, ok := strings.CutPrefix(s, "https://")
	if !ok || host == "" {
		return false
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host != host || u.Port() != "" || u.Opaque != "" {
		return false
	}
	for _, c := range host {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

// signinKeys are the fields the sign-in rule and the evidence read. Like
// runtimeFixed's protectedKeys, a body carrying one under another spelling
// is refused: encoding/json matches keys case-insensitively and the last
// one wins, so a second spelling could pass the rule and be read otherwise.
var signinKeys = []string{"signin", "gate", "gate_since", "gate_index_gen"}

func signinSpellings(fields map[string]json.RawMessage) error {
	for name := range fields {
		for _, k := range signinKeys {
			if name != k && strings.EqualFold(name, k) {
				return fmt.Errorf("%w: field %q", ErrSigninProtected, name)
			}
		}
	}
	return nil
}

// RecordCarriesSignin reports whether a stored record body names signin
// under any spelling: encoding/json matches keys case-insensitively, so any
// key a reader could take for signin counts. A body that is not a JSON
// object is an error, null included: encoding/json decodes that into a nil
// map without one.
func RecordCarriesSignin(body []byte) (bool, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return false, err
	}
	if fields == nil {
		return false, errors.New("provision: the record is null, not a JSON object") // copy: NEW
	}
	for name := range fields {
		if strings.EqualFold(name, "signin") {
			return true, nil
		}
	}
	return false, nil
}

// AppCarriesSignin reads acct/app's instance records and reports whether one
// carries signin: the evidence of a sign-in gate that every process reading
// the bucket shares, for one that has no signin_gates row to ask (a second
// console, a headless CLI). A list or a record that cannot be read or decoded
// is an error, and a caller about to destroy anything refuses on it. One
// LIST, and one GET per record.
func AppCarriesSignin(ctx context.Context, s release.Store, acct, app string) (bool, error) {
	keys, err := s.List(ctx, RecordsPrefix(acct, app))
	if err != nil {
		return false, fmt.Errorf("provision: list the records of %s/%s: %w", acct, app, err)
	}
	for _, key := range keys {
		if !IsRecordKey(key) {
			continue
		}
		body, _, err := s.Get(ctx, key)
		if errors.Is(err, os.ErrNotExist) {
			continue // removed since the list
		}
		if err != nil {
			return false, fmt.Errorf("provision: read %s: %w", key, err)
		}
		carries, err := RecordCarriesSignin(body)
		if err != nil {
			return false, fmt.Errorf("provision: decode %s: %w", key, err)
		}
		if carries {
			return true, nil
		}
	}
	return false, nil
}

// signinFields is the part of a record body the rule reads.
type signinFields struct {
	Host    string      `json:"host"`
	Gate    string      `json:"gate"`
	SignIn  *SignInGate `json:"signin"`
	Retired bool        `json:"retired"`
}

// signinFixed is WriteRecord's sign-in rule (§4.1), run on the body it is
// handed and on the bytes Put stores; before is the If-Match read ({} for a
// create). A body carrying signin must have the sign-in shape. A create, a
// write over a tombstone, or a tombstone, involving signin is refused, with
// the converge context or without. Otherwise a write that adds, removes or
// changes signin, or changes Gate while before carries it, needs
// WithSigninConverge; a host change of a record carrying it is refused.
func signinFixed(ctx context.Context, before, body []byte) error {
	prior, _, err := RecordSequence(before)
	if err != nil {
		return err
	}
	next, _, err := RecordSequence(body)
	if err != nil {
		return err
	}
	if err := signinSpellings(prior); err != nil {
		return err
	}
	if err := signinSpellings(next); err != nil {
		return err
	}
	_, hadKey := prior["signin"]
	_, hasKey := next["signin"]
	if !hadKey && !hasKey {
		return nil // neither side speaks of signin: nothing for this rule
	}
	var was, now signinFields
	if len(prior) != 0 && json.Unmarshal(before, &was) != nil {
		return fmt.Errorf("%w: the stored record does not decode", ErrSigninProtected)
	}
	if json.Unmarshal(body, &now) != nil {
		return fmt.Errorf("%w: the record does not decode", ErrSigninProtected)
	}
	if now.SignIn != nil {
		var rec Record
		if err := json.Unmarshal(body, &rec); err != nil {
			return fmt.Errorf("%w: the record does not decode", ErrSigninProtected)
		}
		if err := validSignInShape(rec); err != nil {
			return fmt.Errorf("%w: %v", ErrSigninProtected, err)
		}
	}
	created := len(prior) == 0 || was.Retired
	switch {
	case was.SignIn == nil && now.SignIn == nil:
		return nil
	case created && now.SignIn != nil:
		return fmt.Errorf("%w: a record is never created carrying a sign-in gate", ErrSigninProtected)
	case was.SignIn != nil && now.Retired:
		return fmt.Errorf("%w: a record carrying a sign-in gate is never retired", ErrSigninProtected)
	case was.SignIn != nil && now.Host != was.Host:
		return fmt.Errorf("%w: the host of a record carrying a sign-in gate does not change", ErrSigninProtected)
	}
	changed := (was.SignIn == nil) != (now.SignIn == nil) ||
		(was.SignIn != nil && *was.SignIn != *now.SignIn) ||
		(was.SignIn != nil && was.Gate != now.Gate)
	if !changed {
		return nil
	}
	if converge, _ := ctx.Value(signinConvergeKey{}).(bool); converge {
		return nil
	}
	return ErrSigninProtected
}

// evidenceFields is the part of a record body the evidence rule reads.
type evidenceFields struct {
	Gate         string `json:"gate"`
	GateSince    int64  `json:"gate_since"`
	GateIndexGen uint64 `json:"gate_index_gen"`
}

// gateEvidence returns body with gate_since and gate_index_gen as
// WriteRecord keeps them (§4.2): 0 when the write changes Gate (a create
// included) or leaves no Gate; before's values when it does not, whatever
// the writer put; 0 for a touch's reset and (since, gen) for its stamp. A
// reset or stamp the rule does not accept is ErrGateEvidence. The bytes are
// returned unchanged when they already say so, so a legacy write keeps its
// exact bytes. Idempotent: a nested WriteRecord handed the prepared bytes
// gets them back.
func gateEvidence(ctx context.Context, before, body []byte) ([]byte, error) {
	prior, _, err := RecordSequence(before)
	if err != nil {
		return nil, err
	}
	next, _, err := RecordSequence(body)
	if err != nil {
		return nil, err
	}
	reset, _ := ctx.Value(gateResetKey{}).(bool)
	stamp, stamped := ctx.Value(gateSinceKey{}).(gateStamp)
	var was, now evidenceFields
	if len(prior) != 0 && json.Unmarshal(before, &was) != nil {
		return nil, ErrRecordSequence
	}
	if json.Unmarshal(body, &now) != nil {
		return nil, ErrRecordSequence
	}
	created := len(prior) == 0
	var since int64
	var gen uint64
	switch {
	case reset || stamped:
		if reset && stamped || created || was.Gate != now.Gate || now.Gate == "" {
			return nil, ErrGateEvidence
		}
		if stamped {
			if was.GateSince != 0 || was.GateIndexGen != 0 || stamp.since <= 0 || stamp.gen == 0 {
				return nil, ErrGateEvidence
			}
			since, gen = stamp.since, stamp.gen
		}
	case created || was.Gate != now.Gate || now.Gate == "":
		// A new incarnation, a changed gate, or nothing gated (a tombstone
		// included): unproven.
	default:
		since, gen = was.GateSince, was.GateIndexGen
	}
	want := map[string]string{"gate_since": "", "gate_index_gen": ""}
	if since != 0 {
		want["gate_since"] = strconv.FormatInt(since, 10)
	}
	if gen != 0 {
		want["gate_index_gen"] = strconv.FormatUint(gen, 10)
	}
	same := true
	for k, v := range want {
		raw, ok := next[k]
		if v == "" && ok || v != "" && (!ok || string(raw) != v) {
			same = false
		}
	}
	if same {
		return body, nil
	}
	for k, v := range want {
		if v == "" {
			delete(next, k)
		} else {
			next[k] = json.RawMessage(v)
		}
	}
	return json.Marshal(next)
}

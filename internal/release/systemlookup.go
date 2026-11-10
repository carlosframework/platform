package release

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ReleaseForArtifact is the reverse lookup the region group verb's floor
// needs (group roll verb spec §9, region HA §25.9): the version of the one
// release whose platform artifact is sha, read from the signed router
// pointer of every channel in channels, Current and History. Every channel
// is read, in order, even after a match: a channel that cannot be read or
// verified refuses the lookup.
//
// Each pointer is read as the roll tool reads it (held-floor-sha-map's
// verify_router_pointer), which is stricter than GetSystemPointer: the
// tool refuses a few records Go's decoder accepts or might read
// differently (a duplicate or case-variant key, an unknown field, a null,
// a lone surrogate escape, a time outside RFC 3339 as the tool writes it).
// So the raw wrapper and payload bytes pass that strict read first, and
// GetSystemPointer's verification second; a record is accepted only when
// both accept it.
//
// Errors: *PointerError naming the channel and why its pointer was
// refused; ErrUnknownArtifact when no release names sha; an
// *AmbiguousArtifactError (errors.Is ErrAmbiguousArtifact) when releases
// with different versions do. The version is returned as signed: whether
// it is a comparable vX.Y.Z is the caller's question.
func ReleaseForArtifact(ctx context.Context, store Store, pub ed25519.PublicKey, channels []string, platform, sha string) (string, error) {
	versions := map[string]bool{}
	for _, channel := range channels {
		key := SystemPointerKey(SystemComponentRouter, channel)
		body, _, err := store.Get(ctx, key)
		if err != nil {
			return "", &PointerError{Channel: channel, Key: key, Fault: PointerUnreadable, Err: err}
		}
		releases, err := readRouterPointer(ctx, pub, body, channel, key)
		if err != nil {
			return "", err
		}
		for _, r := range releases {
			if a, ok := r.Artifacts[platform]; ok && a.SHA256 == sha {
				versions[r.Version] = true
			}
		}
	}
	switch len(versions) {
	case 0:
		return "", ErrUnknownArtifact
	case 1:
		for v := range versions {
			return v, nil
		}
	}
	list := make([]string, 0, len(versions))
	for v := range versions {
		list = append(list, v)
	}
	sort.Strings(list)
	return "", &AmbiguousArtifactError{Versions: list}
}

var (
	// ErrUnknownArtifact: no release in the channels read names the
	// artifact for the platform.
	ErrUnknownArtifact = errors.New("system pointer: no release names this artifact")
	// ErrAmbiguousArtifact: the artifact is named by releases with
	// different versions.
	ErrAmbiguousArtifact = errors.New("system pointer: the artifact names more than one release")
)

// AmbiguousArtifactError lists the versions naming one artifact, sorted.
type AmbiguousArtifactError struct{ Versions []string }

func (e *AmbiguousArtifactError) Error() string {
	return ErrAmbiguousArtifact.Error() + ": " + strings.Join(e.Versions, ", ")
}

func (e *AmbiguousArtifactError) Is(target error) bool { return target == ErrAmbiguousArtifact }

// PointerFault is why a router pointer was refused, in the roll tool's
// terms (its release_* refusals).
type PointerFault string

const (
	PointerUnreadable PointerFault = "unreadable" // the GET failed
	PointerScoped     PointerFault = "scoped"     // the wrapper carries a grant
	PointerSignature  PointerFault = "signature"  // the root key's signature does not verify
	PointerInvalid    PointerFault = "invalid"    // not a valid router pointer for the channel
	PointerCancelled  PointerFault = "cancelled"  // the channel names no current release
)

// PointerError is one channel's pointer refused. Err is the cause: the
// store's error, os.ErrNotExist for a cancelled channel, or an error
// wrapping ErrBadSystemPointer.
type PointerError struct {
	Channel, Key string
	Fault        PointerFault
	Err          error
}

func (e *PointerError) Error() string {
	return fmt.Sprintf("system pointer %s: %s: %v", e.Key, e.Fault, e.Err)
}

func (e *PointerError) Unwrap() error { return e.Err }

// readRouterPointer is the roll tool's verify_router_pointer followed by
// GetSystemPointer's verification over the same bytes. It returns Current
// followed by History.
func readRouterPointer(ctx context.Context, pub ed25519.PublicKey, raw []byte, channel, key string) ([]SystemRelease, error) {
	fault := func(f PointerFault, why string) error {
		err := error(os.ErrNotExist)
		if f != PointerCancelled {
			err = fmt.Errorf("%w: %s", ErrBadSystemPointer, why)
		}
		return &PointerError{Channel: channel, Key: key, Fault: f, Err: err}
	}
	wrapper, err := strictJSON(raw)
	if err != nil {
		return nil, fault(PointerInvalid, "wrapper: "+err.Error())
	}
	if w, ok := wrapper.(map[string]any); ok {
		if _, grant := w["grant"]; grant {
			return nil, fault(PointerScoped, "signed by a scoped key")
		}
	}
	if err := strictObject(wrapper, wrapperFields); err != nil {
		return nil, fault(PointerInvalid, "wrapper: "+err.Error())
	}
	w := wrapper.(map[string]any)
	if len(w) != len(wrapperFields) {
		return nil, fault(PointerInvalid, "wrapper: payload and sig are required")
	}
	sigText, payloadText := w["sig"].(string), w["payload"].(string)
	// Python's b64decode(validate=True) refuses a line break Go's decoder
	// would skip; the signed bytes are the payload string's ASCII.
	sig, err := base64.StdEncoding.DecodeString(sigText)
	if err != nil || strings.ContainsAny(sigText, "\r\n") || !isASCII(payloadText) {
		return nil, fault(PointerSignature, "bad signature encoding")
	}
	if len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, []byte(payloadText), sig) {
		return nil, fault(PointerSignature, "signature does not verify")
	}
	payloadBytes, err := base64.StdEncoding.DecodeString(payloadText)
	if err != nil || strings.ContainsAny(payloadText, "\r\n") {
		return nil, fault(PointerInvalid, "bad payload encoding")
	}
	payload, err := strictJSON(payloadBytes)
	if err != nil {
		return nil, fault(PointerInvalid, "payload: "+err.Error())
	}
	if err := strictObject(payload, pointerFields); err != nil {
		return nil, fault(PointerInvalid, "payload: "+err.Error())
	}
	p := payload.(map[string]any)
	current, _ := p["current"].(map[string]any)
	if id, _ := p["cancellation_id"].(string); id != "" {
		if v, _ := current["version"].(string); v == "" {
			return nil, fault(PointerCancelled, "cancelled")
		}
	}
	// validateSystemPointer reads a zero promoted_at as unset; the tool
	// also reads any instant it cannot hold (before year 1 or after 9999
	// in UTC, at microsecond precision) as unset.
	if at, ok := p["promoted_at"].(string); !ok || !toolInstant(at) {
		return nil, fault(PointerInvalid, "promoted_at unset")
	}
	sp, _, err := GetSystemPointer(ctx, oneObject(raw), pub, SystemComponentRouter, channel)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fault(PointerCancelled, "cancelled")
	}
	if err != nil {
		return nil, fault(PointerInvalid, err.Error())
	}
	return append([]SystemRelease{sp.Current}, sp.History...), nil
}

// oneObject is a Store holding one pointer's bytes, for GetSystemPointer
// over bytes already read.
type oneObject []byte

func (o oneObject) Get(context.Context, string) ([]byte, string, error) { return o, "", nil }
func (oneObject) Put(context.Context, string, []byte, string) (string, error) {
	return "", errors.New("read only")
}
func (oneObject) List(context.Context, string) ([]string, error) { return nil, errors.New("read only") }
func (oneObject) ListDirs(context.Context, string) ([]string, error) {
	return nil, errors.New("read only")
}
func (oneObject) Delete(context.Context, string) error { return errors.New("read only") }

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// The roll tool's field tables (script-floor.py WRAPPER_FIELDS ...
// POINTER_FIELDS): the exact, case-sensitive JSON names of the Go structs,
// each with its declared kind.
type fieldKind int

const (
	kindString fieldKind = iota
	kindBool
	kindInt
	kindTime
	kindRelease
	kindReleases
	kindAudit
	kindArtifacts
)

var (
	wrapperFields   = map[string]fieldKind{"payload": kindString, "sig": kindString}
	artifactFields  = map[string]fieldKind{"key": kindString, "sha256": kindString}
	promotionFields = map[string]fieldKind{"version": kindString, "from": kindString, "to": kindString,
		"actor": kindString, "hotfix": kindBool, "fast_track": kindBool, "retry": kindBool, "at": kindTime}
	releaseFields = map[string]fieldKind{"console_artifacts": kindArtifacts, "release_tag": kindString,
		"seeds_protocol": kindInt, "moves_protocol": kindInt, "version": kindString, "artifacts": kindArtifacts,
		"source": kindString, "released_at": kindTime}
	pointerFields = map[string]fieldKind{"activation_id": kindString, "cancellation_id": kindString,
		"schema": kindInt, "component": kindString, "channel": kindString, "current": kindRelease,
		"history": kindReleases, "spread": kindString, "promoted_at": kindTime, "audit": kindAudit,
		"allow_below_rootfs_floor": kindBool, "allow_below_regional_floor": kindBool,
		"allow_below_fleet_forward_floor": kindBool}
)

// toolRFC3339 is the tool's RFC3339 pattern: what Go's encoder writes,
// checked before any time is parsed.
var toolRFC3339 = regexp.MustCompile(`^[0-9]{4}-(?:0[1-9]|1[0-2])-(?:0[1-9]|[12][0-9]|3[01])T(?:[01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9]` +
	`(?:\.[0-9]{1,9})?(?:Z|[+-](?:[01][0-9]|2[0-3]):[0-5][0-9])$`)

// toolTime is the tool's go_time without its zero reading: the pattern,
// a year Python's datetime holds, and a real date.
func toolTime(s string) (time.Time, error) {
	if !toolRFC3339.MatchString(s) || strings.HasPrefix(s, "0000") {
		return time.Time{}, errors.New("not an RFC 3339 time")
	}
	return time.Parse(time.RFC3339Nano, s)
}

// toolInstant is the tool's go_time(...) is not None: a valid time whose
// UTC instant, truncated to microseconds, is after Go's zero time and
// within year 9999.
func toolInstant(s string) bool {
	t, err := toolTime(s)
	if err != nil {
		return false
	}
	u := t.UTC()
	return u.Year() <= 9999 && u.Truncate(time.Microsecond).After(time.Time{})
}

// strictObject is the tool's strict_object: a JSON object of exactly the
// named fields (a subset), each of its declared kind. null refuses.
func strictObject(v any, fields map[string]fieldKind) error {
	m, ok := v.(map[string]any)
	if !ok {
		return errors.New("not an object")
	}
	for name := range m {
		if _, known := fields[name]; !known {
			return fmt.Errorf("unknown field %q", name)
		}
	}
	for name, item := range m {
		if err := strictValue(item, fields[name]); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

func strictValue(v any, kind fieldKind) error {
	switch kind {
	case kindString:
		if _, ok := v.(string); !ok {
			return errors.New("not a string")
		}
	case kindBool:
		if _, ok := v.(bool); !ok {
			return errors.New("not a boolean")
		}
	case kindInt:
		n, ok := v.(json.Number)
		if !ok || strings.ContainsAny(string(n), ".eE") {
			return errors.New("not an integer")
		}
		if _, err := strconv.ParseInt(string(n), 10, 64); err != nil {
			return errors.New("not a 64-bit integer")
		}
	case kindTime:
		s, ok := v.(string)
		if !ok {
			return errors.New("not a time")
		}
		if _, err := toolTime(s); err != nil {
			return err
		}
	case kindRelease:
		return strictObject(v, releaseFields)
	case kindReleases, kindAudit:
		list, ok := v.([]any)
		limit, fields := historyMax, releaseFields
		if kind == kindAudit {
			limit, fields = auditMax, promotionFields
		}
		if !ok || len(list) > limit {
			return errors.New("not a list within its bound")
		}
		for _, item := range list {
			if err := strictObject(item, fields); err != nil {
				return err
			}
		}
	case kindArtifacts:
		m, ok := v.(map[string]any)
		if !ok {
			return errors.New("not an object")
		}
		for _, item := range m {
			if err := strictObject(item, artifactFields); err != nil {
				return err
			}
		}
	default:
		return errors.New("unknown kind")
	}
	return nil
}

// strictJSON is the tool's strict_json: one JSON value from strict UTF-8
// bytes with no BOM, no lone surrogate escape (Go would replace it), and
// no two keys of one object equal when case is folded (Go's decoder folds
// case and keeps the last). Numbers stay json.Number.
func strictJSON(raw []byte) (any, error) {
	if bytes.HasPrefix(raw, []byte("\xef\xbb\xbf")) || !utf8.Valid(raw) {
		return nil, errors.New("not UTF-8 JSON")
	}
	if loneSurrogate(raw) {
		return nil, errors.New("a lone surrogate escape")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	v, err := strictTree(dec, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing data")
	}
	return v, nil
}

// maxPointerDepth bounds the nesting strictTree walks: a wrapper is one
// object deep and a router payload at most five (a history entry's
// artifact: payload, history, release, artifacts, artifact). json.Decoder.
// Token applies no nesting limit of its own and this walk recurses, so an
// object or array deeper than this refuses before any signature is read.
const maxPointerDepth = 64

func strictTree(dec *json.Decoder, depth int) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		if depth >= maxPointerDepth {
			return nil, fmt.Errorf("nested deeper than %d", maxPointerDepth)
		}
		switch t {
		case '{':
			obj, folded := map[string]any{}, map[string]bool{}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, ok := kt.(string)
				if !ok {
					return nil, errors.New("object key is not a string")
				}
				f := strings.ToLower(strings.ToUpper(key))
				if folded[f] {
					return nil, fmt.Errorf("duplicate key %q", key)
				}
				folded[f] = true
				v, err := strictTree(dec, depth+1)
				if err != nil {
					return nil, err
				}
				obj[key] = v
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return obj, nil
		case '[':
			arr := []any{}
			for dec.More() {
				v, err := strictTree(dec, depth+1)
				if err != nil {
					return nil, err
				}
				arr = append(arr, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return arr, nil
		}
		return nil, fmt.Errorf("unexpected %v", t)
	}
	return tok, nil
}

// loneSurrogate reports a \u escape of a UTF-16 surrogate that is not one
// half of a high-low pair. Backslashes occur only inside strings in valid
// JSON; anything malformed is left to the decoder.
func loneSurrogate(raw []byte) bool {
	hex4 := func(at int) (rune, bool) {
		if at+4 > len(raw) {
			return 0, false
		}
		n, err := strconv.ParseUint(string(raw[at:at+4]), 16, 32)
		return rune(n), err == nil
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' || i+1 >= len(raw) {
			continue
		}
		if raw[i+1] != 'u' {
			i++ // a two-character escape, \\ included
			continue
		}
		r, ok := hex4(i + 2)
		if !ok {
			continue
		}
		i += 5 // the last hex digit
		switch {
		case r >= 0xd800 && r < 0xdc00:
			if i+2 < len(raw) && raw[i+1] == '\\' && raw[i+2] == 'u' {
				if low, ok := hex4(i + 3); ok && low >= 0xdc00 && low < 0xe000 {
					i += 6
					continue
				}
			}
			return true
		case r >= 0xdc00 && r < 0xe000:
			return true
		}
	}
	return false
}

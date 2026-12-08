package inferencebox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"os/user"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/inference/wire"
)

// maxKeyFileBytes bounds the vendor key file.
const maxKeyFileBytes = 64 << 10

// keyFileVersion is the only format the gateway reads (D6).
const keyFileVersion = 1

// vendorName is an adapter name: the vendor an alias names.
var vendorName = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

// Approved copy (docs/superpowers/notes/inference-box-copy.md). The path
// fills the first %s; the vendor name the second, where there is one. No
// fill is ever a key byte.
const (
	msgKeyMissing      = "%s does not exist; place the vendor key file there (mode 0640, owner root:carlos-inference), then start carlos-inference.service"
	msgKeyTooLarge     = "%s is over 64 KiB; check that the vendor key file contains only the required settings"
	msgKeyMode         = "%s has mode %s; it must be a regular file with mode 0640"
	msgKeyOwner        = "%s is owned by %s; set its owner to root:carlos-inference"
	msgKeySyntax       = "%s is not valid JSON (error at byte %d); fix the JSON at that position"
	msgKeyUnknownField = "%s has an unknown field %s; remove it or use a supported field"
	msgKeyVersion      = "%s: v must be 1; set v to 1"
	msgKeyNoVendors    = "%s names no vendor; add a vendor under vendors"
	msgKeyBadName      = "%s: vendor name %s must be 1 to 32 lower-case letters, digits or hyphens; rename it"
	msgKeyEmptyKey     = "%s: vendor %s has an empty key; add its key"
	msgKeyNoCaps       = "%s: vendor %s has no caps; add the caps object for its provider"
	msgKeyBadCaps      = "%s: vendor %s: caps: %s"
	msgKeyBadBaseURL   = "%s: vendor %s: base_url must start with https://, or use http:// only for a loopback address"
	msgKeyAlert        = "ALERT: vendor key file %s not reloaded: %s; the keys loaded before stay in use"
	msgKeyRestart      = "vendor key file %s: vendor %s was added or removed, or its base_url or caps changed; restart carlos-inference.service to apply the change"
)

// VendorEntry is one vendor in the key file (D6, R11).
type VendorEntry struct {
	BaseURL string     `json:"base_url"`
	Key     string     `json:"key"`
	Caps    *wire.Caps `json:"caps"` // R11; a pointer so an absent "caps" is detectable
}

// String prints the entry without its key.
func (e VendorEntry) String() string {
	return fmt.Sprintf("{base_url:%s key:%s caps:%+v}", e.BaseURL, redacted, e.Caps)
}

// GoString is String, so %#v redacts too.
func (e VendorEntry) GoString() string { return e.String() }

// Format is String for every verb, so no verb prints the key.
func (e VendorEntry) Format(f fmt.State, _ rune) { io.WriteString(f, e.String()) }

// keyFileDoc is the file: {"v":1,"vendors":{"<adapter>":{...}}}.
type keyFileDoc struct {
	V       int                    `json:"v"`
	Vendors map[string]VendorEntry `json:"vendors"`
}

const redacted = "[redacted]"

// secret is one vendor key; its Format prints nothing of it.
type secret string

func (secret) Format(f fmt.State, _ rune) { io.WriteString(f, redacted) }

// liveKeys is the part of a KeyFile that Watch changes. A KeyFile reaches
// it only through a func, the one kind fmt never looks inside: formatting
// a KeyFile by reflection (inside another struct, where fmt cannot call
// its methods) prints an address under every verb, never a key. A pointer
// would not do: under %s or %q fmt prints what a bad-verb pointer points
// to. Copying a KeyFile copies no lock either.
type liveKeys struct {
	mu   sync.Mutex
	keys map[string]secret
	fi   os.FileInfo // the file the keys came from
}

func (lk *liveKeys) self() *liveKeys { return lk }

// shape is what a vendor needs a restart to change.
type shape struct {
	baseURL string
	caps    wire.Caps
}

func (s shape) equal(o shape) bool {
	a, b := s.caps, o.caps
	return s.baseURL == o.baseURL &&
		a.DeveloperRole == b.DeveloperRole &&
		a.PromptCacheKey == b.PromptCacheKey &&
		a.PromptCacheRetention == b.PromptCacheRetention &&
		a.StoreFalse == b.StoreFalse &&
		a.MaxTokensField == b.MaxTokensField &&
		slices.Equal(a.ReasoningEcho, b.ReasoningEcho)
}

// KeyFile is the loaded vendor key file. Names, base URLs and caps are
// fixed at load; keys reload live through Watch, as the mailer's key file
// does (internal/mailer/keys.go).
type KeyFile struct {
	path   string
	names  []string
	shapes map[string]shape // as loaded at start; never reloaded
	live   func() *liveKeys
}

// String names the file and its vendors, never a key. It, GoString and
// Format have value receivers, so a KeyFile and a *KeyFile both redact.
func (k KeyFile) String() string { return fmt.Sprintf("KeyFile(%s, vendors %v)", k.path, k.names) }

// GoString is String, so %#v redacts too.
func (k KeyFile) GoString() string { return k.String() }

// Format is String for every verb.
func (k KeyFile) Format(f fmt.State, _ rune) { io.WriteString(f, k.String()) }

// loaded is one successful read of the file.
type loaded struct {
	keys   map[string]secret
	shapes map[string]shape
	fi     os.FileInfo
}

// LoadKeyFile reads and checks path: a regular file of mode exactly 0640,
// owned by root and group carlos-inference, at most 64 KiB of JSON with no
// unknown field at any depth, v 1, and at least one vendor, each with a
// valid name, a key, caps plan 1's wire accepts and a base_url that is
// https, or http to a loopback address. No error carries a key byte.
func LoadKeyFile(path string) (*KeyFile, error) {
	l, err := readKeyFile(path)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(l.shapes))
	for n := range l.shapes {
		names = append(names, n)
	}
	sort.Strings(names)
	lk := &liveKeys{keys: l.keys, fi: l.fi}
	return &KeyFile{path: path, names: names, shapes: l.shapes, live: lk.self}, nil
}

// Names is the vendors loaded at start, sorted.
func (k *KeyFile) Names() []string { return slices.Clone(k.names) }

// BaseURL is name's base URL as loaded at start.
func (k *KeyFile) BaseURL(name string) string { return k.shapes[name].baseURL }

// Caps is name's caps as loaded at start; a reload never changes them.
func (k *KeyFile) Caps(name string) wire.Caps {
	c := k.shapes[name].caps
	c.ReasoningEcho = slices.Clone(c.ReasoningEcho)
	return c
}

// Key is a getter for name's current key, for plan 1's adapter
// (vendor.HTTPConfig.Key). It returns "" for a name not loaded at start.
func (k *KeyFile) Key(name string) func() string {
	return func() string {
		lk := k.live()
		lk.mu.Lock()
		defer lk.mu.Unlock()
		return string(lk.keys[name])
	}
}

// Watch re-reads the file at each tick when its modification time, size
// or inode changed (the mailer's Changed), until ctx ends or tick closes.
// A good file rotates the keys of vendors whose base_url is unchanged. A
// bad file, or none, keeps the loaded keys and logs one ALERT line per
// change, naming the check that failed. A vendor added or removed, or a
// changed base_url or caps, is logged once per change as needing a restart
// and is ignored; a vendor whose base_url changed keeps its old key too,
// so a new key never goes to the old URL.
func (k *KeyFile) Watch(ctx context.Context, tick <-chan time.Time, logf func(string, ...any)) {
	lk := k.live()
	lk.mu.Lock()
	seen := lk.fi
	lk.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-tick:
			if !ok {
				return
			}
		}
		seen = k.recheck(seen, logf)
	}
}

// recheck acts on the file if it is not seen, the state last acted on (nil
// for no file), and returns the new state.
func (k *KeyFile) recheck(seen os.FileInfo, logf func(string, ...any)) os.FileInfo {
	cur, err := os.Lstat(k.path)
	if err != nil {
		if seen != nil {
			logf(msgKeyAlert, k.path, statRefusal(k.path, err).Error())
		}
		return nil
	}
	if seen != nil && sameFileState(cur, seen) {
		return seen
	}
	l, err := readKeyFile(k.path)
	if err != nil {
		logf(msgKeyAlert, k.path, err.Error())
		return cur
	}
	k.apply(l, logf)
	return l.fi
}

// apply takes a good reload: new keys for unchanged vendors, a restart
// line for each changed one.
func (k *KeyFile) apply(l loaded, logf func(string, ...any)) {
	names := slices.Clone(k.names)
	for n := range l.shapes {
		if _, ok := k.shapes[n]; !ok {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	lk := k.live()
	lk.mu.Lock()
	defer lk.mu.Unlock()
	for _, n := range names {
		was, inOld := k.shapes[n]
		now, inNew := l.shapes[n]
		if !inOld || !inNew || !was.equal(now) {
			logf(msgKeyRestart, k.path, n)
		}
		if inOld && inNew && was.baseURL == now.baseURL {
			lk.keys[n] = l.keys[n]
		}
	}
	lk.fi = l.fi
}

// sameFileState is the mailer's Changed test, negated.
func sameFileState(a, b os.FileInfo) bool {
	return a.ModTime().Equal(b.ModTime()) && a.Size() == b.Size() && os.SameFile(a, b)
}

// statRefusal is the refusal for a file that cannot be found or opened.
func statRefusal(path string, err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf(msgKeyMissing, path)
	}
	return err
}

// ownerOf and inferenceGID are test seams: tests can neither chown to root
// nor create group carlos-inference.
var (
	ownerOf      = fileOwner
	inferenceGID = lookupInferenceGID
)

func lookupInferenceGID() (int, bool) {
	g, err := user.LookupGroup(UserName)
	if err != nil {
		return 0, false
	}
	gid, err := strconv.Atoi(g.Gid)
	return gid, err == nil
}

// readKeyFile is LoadKeyFile's checks, in order: the file itself, its
// owner, its size, then its content.
func readKeyFile(path string) (loaded, error) {
	lfi, err := os.Lstat(path)
	if err != nil {
		return loaded{}, statRefusal(path, err)
	}
	if lfi.Mode() != 0o640 {
		return loaded{}, fmt.Errorf(msgKeyMode, path, lfi.Mode())
	}
	f, err := os.Open(path)
	if err != nil {
		return loaded{}, statRefusal(path, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return loaded{}, err
	}
	// The file opened must be the one checked, and still 0640.
	if fi.Mode() != 0o640 || !os.SameFile(lfi, fi) {
		return loaded{}, fmt.Errorf(msgKeyMode, path, fi.Mode())
	}
	if err := checkOwner(path, fi); err != nil {
		return loaded{}, err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxKeyFileBytes+1))
	if err != nil {
		return loaded{}, err
	}
	if len(data) > maxKeyFileBytes {
		return loaded{}, fmt.Errorf(msgKeyTooLarge, path)
	}
	l, err := parseKeyFile(path, data)
	if err != nil {
		return loaded{}, err
	}
	l.fi = fi
	return l, nil
}

// checkOwner refuses a file not owned by root and group carlos-inference.
func checkOwner(path string, fi os.FileInfo) error {
	uid, gid, ok := ownerOf(fi)
	want, wantOK := inferenceGID()
	if ok && wantOK && uid == 0 && gid == want {
		return nil
	}
	owner := "unknown"
	if ok {
		owner = fmt.Sprintf("%d:%d", uid, gid)
	}
	return fmt.Errorf(msgKeyOwner, path, owner)
}

// parseKeyFile decodes and checks the content. Vendors are checked in name
// order, so the refusal for a file is always the same one.
func parseKeyFile(path string, data []byte) (loaded, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var doc keyFileDoc
	if err := dec.Decode(&doc); err != nil {
		return loaded{}, decodeRefusal(path, err, dec, len(data))
	}
	end := dec.InputOffset()
	if _, err := dec.Token(); err != io.EOF {
		rest := data[end:]
		return loaded{}, fmt.Errorf(msgKeySyntax, path, end+int64(len(rest)-len(bytes.TrimLeft(rest, " \t\r\n"))))
	}
	if doc.V != keyFileVersion {
		return loaded{}, fmt.Errorf(msgKeyVersion, path)
	}
	if len(doc.Vendors) == 0 {
		return loaded{}, fmt.Errorf(msgKeyNoVendors, path)
	}
	names := make([]string, 0, len(doc.Vendors))
	for n := range doc.Vendors {
		names = append(names, n)
	}
	sort.Strings(names)
	l := loaded{keys: make(map[string]secret, len(names)), shapes: make(map[string]shape, len(names))}
	for _, n := range names {
		e := doc.Vendors[n]
		if err := checkVendor(path, n, e, data); err != nil {
			return loaded{}, err
		}
		l.keys[n] = secret(e.Key)
		c := *e.Caps
		c.ReasoningEcho = slices.Clone(c.ReasoningEcho)
		l.shapes[n] = shape{baseURL: e.BaseURL, caps: c}
	}
	return l, nil
}

// decodeRefusal turns a decoder error into approved copy. It never wraps
// the decoder's text, which can quote a byte of the file (a key byte),
// except an unknown field's name, cut to 64 bytes.
func decodeRefusal(path string, err error, dec *json.Decoder, size int) error {
	if quoted, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		// At most 64 bytes of the name, as wire.EchoName cuts a client's,
		// so a key pasted in as a field name never shows whole.
		if field, err := strconv.Unquote(quoted); err == nil {
			return fmt.Errorf(msgKeyUnknownField, path, strconv.Quote(wire.EchoName(field)))
		}
	}
	var syn *json.SyntaxError
	var typ *json.UnmarshalTypeError
	var at int64
	switch {
	case errors.As(err, &syn):
		at = syn.Offset
	case errors.As(err, &typ):
		at = typ.Offset
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		at = int64(size)
	default:
		at = dec.InputOffset()
	}
	return fmt.Errorf(msgKeySyntax, path, at)
}

// checkVendor checks one entry: name, key, caps, base_url. data is the
// file, to place a refusal of the key.
func checkVendor(path, name string, e VendorEntry, data []byte) error {
	switch {
	case !vendorName.MatchString(name):
		return fmt.Errorf(msgKeyBadName, path, strconv.Quote(name))
	case strings.TrimSpace(e.Key) == "":
		return fmt.Errorf(msgKeyEmptyKey, path, name)
	case !sendableKey(e.Key):
		// Plan 1's adapter would refuse every request with this key, an
		// outage; refuse it now, pointing at the value, never echoing it.
		return fmt.Errorf(msgKeySyntax, path, keyValueOffset(data, name))
	case e.Caps == nil:
		return fmt.Errorf(msgKeyNoCaps, path, name)
	}
	if err := e.Caps.Validate(); err != nil {
		return fmt.Errorf(msgKeyBadCaps, path, name, err.Error())
	}
	if !baseURLOK(e.BaseURL) {
		return fmt.Errorf(msgKeyBadBaseURL, path, name)
	}
	return nil
}

// baseURLOK is plan 1's rule (vendor.chatEndpoint): an absolute URL with
// no credentials, query or fragment, https, or http to loopback only.
func baseURLOK(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Opaque != "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		host := u.Hostname()
		ip := net.ParseIP(host)
		return host == "localhost" || (ip != nil && ip.IsLoopback())
	}
	return false
}

// maxKeyBytes is plan 1's vendor.maxKey: the longest key the adapter sends.
const maxKeyBytes = 4096

// sendableKey is plan 1's rule for a key it will send: 1 to maxKeyBytes
// bytes, each visible ASCII (no space, no control byte, nothing invisible).
func sendableKey(k string) bool {
	if k == "" || len(k) > maxKeyBytes {
		return false
	}
	for i := 0; i < len(k); i++ {
		if k[i] < 0x21 || k[i] > 0x7e {
			return false
		}
	}
	return true
}

// keyValueOffset is the byte at which vendor's "key" value starts in data,
// the last such member as the decoder keeps the last; 0 if the walk fails.
// data has already decoded into keyFileDoc, so the shape is known.
func keyValueOffset(data []byte, vendor string) int64 {
	dec := json.NewDecoder(bytes.NewReader(data))
	var at int64
	walkObject(dec, func(top string) bool {
		if !strings.EqualFold(top, "vendors") {
			return false
		}
		walkObject(dec, func(name string) bool {
			if name != vendor {
				return false
			}
			walkObject(dec, func(member string) bool {
				if strings.EqualFold(member, "key") {
					at = dec.InputOffset()
					for at < int64(len(data)) && strings.IndexByte(" \t\r\n:", data[at]) >= 0 {
						at++
					}
				}
				return false
			})
			return true
		})
		return true
	})
	return at
}

// walkObject reads one JSON object from dec, calling f with each member's
// name; f returns true if it read the value itself, else walkObject skips
// it. It reports whether the object read cleanly.
func walkObject(dec *json.Decoder, f func(name string) bool) bool {
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return false
	}
	for dec.More() {
		t, err := dec.Token()
		name, ok := t.(string)
		if err != nil || !ok {
			return false
		}
		if !f(name) {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return false
			}
		}
	}
	_, err := dec.Token()
	return err == nil
}

package managedboot

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
)

// The readiness probe's wire (managed fleets 2b-2 Task 5). The console asks
// the fleet hub to probe one box; the hub sends the request down that box's
// own channel, "<fleet>/<label>", and nowhere else; the box answers only a
// request naming its own fleet, label and op, and proves its fleet bucket
// and secrets key on the way. The console passes router_probe only on an
// exact echo the hub attests came back over that channel.

const (
	// MaxProbeRequest bounds a probe request's body at the hub and the box.
	MaxProbeRequest = 1 << 10
	// MaxProbeReply bounds a box's answer at the hub and the console.
	MaxProbeReply = 4 << 10
	// ProbePrefix is where a box's storage challenge objects live in its
	// fleet bucket (the fleet-data policy's _carlos/probes/*).
	ProbePrefix = "_carlos/probes/"
)

// Storage challenge failure codes: what a box reports when it could not
// write, read back and delete its challenge object. Never free text.
const (
	ProbeNoCredentials = "no_credentials"
	ProbeNoBucket      = "no_bucket"
	ProbePutFailed     = "put_failed"
	ProbeGetFailed     = "get_failed"
	ProbeMismatch      = "mismatch"
	ProbeDeleteFailed  = "delete_failed"
)

var (
	nonceRE     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	probeCodeRE = regexp.MustCompile(`^[a-z_]{1,32}$`)
	keyFPRE     = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	errProbe    = errors.New("managedboot: invalid probe message")
)

// ProbeRequest names the one box a probe is for, the console's nonce, and
// whether the box should prove its fleet bucket.
type ProbeRequest struct {
	Fleet   string `json:"fleet"`
	Label   string `json:"label"`
	Op      string `json:"op"`
	Nonce   string `json:"nonce"`
	Storage bool   `json:"storage"`
}

// ProbeStorage is a box's storage challenge result. KeyID is the access key
// ID in the box's credentials file, never the secret.
type ProbeStorage struct {
	OK    bool   `json:"ok"`
	KeyID string `json:"key_id"`
	Code  string `json:"code"`
}

// ProbeReply echoes the request's identity and nonce, with the storage
// result and the fingerprint of the secrets key the box has installed (""
// when it has none).
type ProbeReply struct {
	Fleet        string       `json:"fleet"`
	Label        string       `json:"label"`
	Op           string       `json:"op"`
	Nonce        string       `json:"nonce"`
	Storage      ProbeStorage `json:"storage"`
	SecretsKeyFP string       `json:"secrets_key_fp"`
}

// Channel is the hub channel the request is for.
func (r ProbeRequest) Channel() string { return r.Fleet + "/" + r.Label }

// Validate checks every field against the launch allowlists.
func (r ProbeRequest) Validate() error {
	if !nameRE.MatchString(r.Fleet) || !nameRE.MatchString(r.Label) || !opRE.MatchString(r.Op) || !nonceRE.MatchString(r.Nonce) {
		return errProbe
	}
	return nil
}

// Validate checks the reply's identity, nonce and fields. A passing storage
// result carries a key ID and no code; a failing one carries a code.
func (r ProbeReply) Validate() error {
	if !nameRE.MatchString(r.Fleet) || !nameRE.MatchString(r.Label) || !opRE.MatchString(r.Op) || !nonceRE.MatchString(r.Nonce) {
		return errProbe
	}
	if r.SecretsKeyFP != "" && !keyFPRE.MatchString(r.SecretsKeyFP) {
		return errProbe
	}
	st := r.Storage
	if st.KeyID != "" && !accessKeyRE.MatchString(st.KeyID) {
		return errProbe
	}
	if st.Code != "" && !probeCodeRE.MatchString(st.Code) {
		return errProbe
	}
	if st.OK && (st.KeyID == "" || st.Code != "") {
		return errProbe
	}
	return nil
}

// Echoes reports whether r answers exactly req: the same fleet, label, op
// and nonce.
func (r ProbeReply) Echoes(req ProbeRequest) bool {
	return r.Fleet == req.Fleet && r.Label == req.Label && r.Op == req.Op && r.Nonce == req.Nonce
}

// NewProbeNonce is 32 random bytes, hex.
func NewProbeNonce() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// ProbeObjectKey is the storage challenge object for label and nonce.
func ProbeObjectKey(label, nonce string) string { return ProbePrefix + label + "/" + nonce }

// EncodeProbeRequest is the one encoding of a valid request.
func EncodeProbeRequest(r ProbeRequest) ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(r)
}

// ParseProbeRequest decodes at most MaxProbeRequest bytes strictly: unknown
// or missing fields, trailing values and invalid fields are refused.
func ParseProbeRequest(b []byte) (ProbeRequest, error) {
	var r ProbeRequest
	if len(b) > MaxProbeRequest || strictProbe(b, &r, probeRequestFields, "", nil) != nil {
		return ProbeRequest{}, errProbe
	}
	if err := r.Validate(); err != nil {
		return ProbeRequest{}, err
	}
	return r, nil
}

// EncodeProbeReply is the one encoding of a valid reply.
func EncodeProbeReply(r ProbeReply) ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	b, err := json.Marshal(r)
	if err != nil || len(b) > MaxProbeReply {
		return nil, errProbe
	}
	return b, nil
}

// ParseProbeReply decodes at most MaxProbeReply bytes strictly.
func ParseProbeReply(b []byte) (ProbeReply, error) {
	var r ProbeReply
	if len(b) > MaxProbeReply || strictProbe(b, &r, probeReplyFields, "storage", probeStorageFields) != nil {
		return ProbeReply{}, errProbe
	}
	if err := r.Validate(); err != nil {
		return ProbeReply{}, err
	}
	return r, nil
}

// Every top-level field of the request and the reply, and every member of
// the reply's storage object: each must appear exactly once and none may
// be null.
var (
	probeRequestFields = []string{"fleet", "label", "op", "nonce", "storage"}
	probeReplyFields   = []string{"fleet", "label", "op", "nonce", "storage", "secrets_key_fp"}
	probeStorageFields = []string{"ok", "key_id", "code"}
)

// strictProbe decodes one JSON object into v. encoding/json alone keeps
// the last of two duplicate keys, matches keys without regard to case and
// leaves a field untouched for null, so the object's members are checked
// first: exactly the required names, each once, none null; nested, when
// set, names a member that must itself be such an object with exactly
// nestedFields. Then v is decoded with unknown fields refused.
func strictProbe(b []byte, v any, required []string, nested string, nestedFields []string) error {
	fields, err := probeMembers(b, required)
	if err != nil {
		return err
	}
	if nested != "" {
		if _, err := probeMembers(fields[nested], nestedFields); err != nil {
			return err
		}
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil {
		return errProbe
	}
	return nil
}

// probeMembers reads b as exactly one JSON object whose member names are
// exactly required, each once, with no null value, and nothing after it.
func probeMembers(b []byte, required []string) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errProbe
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		t, err := dec.Token()
		name, ok := t.(string)
		if err != nil || !ok {
			return nil, errProbe
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, errProbe
		}
		if _, dup := fields[name]; dup || !slices.Contains(required, name) || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return nil, errProbe
		}
		fields[name] = raw
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') || len(fields) != len(required) {
		return nil, errProbe
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errProbe
	}
	return fields, nil
}

// CredentialsKeyID is the access key ID in CredentialsPath's bytes, which
// must be exactly RenderCredentials' form.
func CredentialsKeyID(b []byte) (string, error) {
	c, err := ParseCredentials(b)
	return c.ID, err
}

// ParseCredentials is CredentialsPath's key pair, from exactly
// RenderCredentials' form.
func ParseCredentials(b []byte) (EnrolCredentials, error) {
	const head = "[default]\naws_access_key_id = "
	rest, ok := strings.CutPrefix(string(b), head)
	if !ok {
		return EnrolCredentials{}, errProbe
	}
	id, secret, ok := strings.Cut(rest, "\naws_secret_access_key = ")
	if !ok || !accessKeyRE.MatchString(id) {
		return EnrolCredentials{}, errProbe
	}
	secret, ok = strings.CutSuffix(secret, "\n")
	if !ok || !secretKeyRE.MatchString(secret) {
		return EnrolCredentials{}, errProbe
	}
	return EnrolCredentials{ID: id, Secret: []byte(secret)}, nil
}

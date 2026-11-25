package managedboot

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"

	"github.com/carlosframework/platform/internal/appconfig"
)

// FleetKeyObject is the fleet secrets key's object in the fleet's own
// bucket: written once, create-only, by the fleet's first box, and read by
// every later one. The fleet user's policy grants GetObject and a
// create-only PutObject on it, never a delete (2b-1's policy path).
const FleetKeyObject = "system/fleet-secrets-key.json"

// FleetKeyPath is the console door a managed box registers the public half
// at, under the frozen console origin.
const FleetKeyPath = "/api/fleet/managed/secrets-key"

// FleetKeySchema is the one FleetKey schema.
const FleetKeySchema = 1

// MaxFleetKeyObject bounds what a box reads back from the bucket: the
// object is fleet-writable, so root reads at most this plus one byte.
const MaxFleetKeyObject = 4 << 10

// FleetKey is FleetKeyObject's body. It holds the private half in plaintext
// under the bucket's SSE-S3 (Paul, addendum P2), so it is never logged,
// echoed or sent anywhere but host.env.
type FleetKey struct {
	Schema      int    `json:"schema"`
	Fleet       string `json:"fleet"`
	Public      string `json:"public"`
	Private     string `json:"private"`
	Fingerprint string `json:"fingerprint"`
	MintedBy    string `json:"minted_by"`
	Op          string `json:"op"`
}

var errFleetKey = errors.New("managedboot: the fleet secrets key object is not valid")

// MintFleetKey is a fresh P-256 pair for id's fleet, minted by id's box.
func MintFleetKey(id Identity) (FleetKey, error) {
	if err := id.Validate(); err != nil {
		return FleetKey{}, err
	}
	priv, pub, err := appconfig.GenerateKey()
	if err != nil {
		return FleetKey{}, errors.New("managedboot: could not mint a fleet secrets key")
	}
	fp, err := appconfig.PublicFingerprint(pub)
	if err != nil {
		return FleetKey{}, errors.New("managedboot: could not mint a fleet secrets key")
	}
	return FleetKey{Schema: FleetKeySchema, Fleet: id.Fleet, Public: pub, Private: priv, Fingerprint: fp, MintedBy: id.Label, Op: id.Op}, nil
}

// Validate holds the object to fleet: the schema, the fleet name, a private
// half whose public half is Public in canonical base64, the fingerprint
// computed from it, and well-formed minter fields. The error never carries
// a value from the object.
func (k FleetKey) Validate(fleet string) error {
	if k.Schema != FleetKeySchema || !nameRE.MatchString(fleet) || k.Fleet != fleet || !nameRE.MatchString(k.MintedBy) || !opRE.MatchString(k.Op) {
		return errFleetKey
	}
	if !secretsKeyRE.MatchString(k.Private) {
		return errFleetKey
	}
	priv, err := appconfig.ParsePrivateKey(k.Private, "fleet key")
	if err != nil || base64.StdEncoding.EncodeToString(priv.Bytes()) != k.Private {
		return errFleetKey
	}
	pub := priv.PublicKey()
	if base64.StdEncoding.EncodeToString(pub.Bytes()) != k.Public || appconfig.KeyFingerprint(pub) != k.Fingerprint {
		return errFleetKey
	}
	return nil
}

// EncodeFleetKey is the object's one encoding; k must validate for its own
// fleet.
func EncodeFleetKey(k FleetKey) ([]byte, error) {
	if err := k.Validate(k.Fleet); err != nil {
		return nil, err
	}
	b, err := json.Marshal(k)
	if err != nil {
		return nil, errFleetKey
	}
	return append(b, '\n'), nil
}

// ParseFleetKey reads an object strictly (no unknown fields, one value, at
// most 4 KiB) and validates it for fleet.
func ParseFleetKey(b []byte, fleet string) (FleetKey, error) {
	if len(b) > MaxFleetKeyObject {
		return FleetKey{}, errFleetKey
	}
	var k FleetKey
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&k) != nil {
		return FleetKey{}, errFleetKey
	}
	var extra any
	if dec.Decode(&extra) != io.EOF {
		return FleetKey{}, errFleetKey
	}
	if err := k.Validate(fleet); err != nil {
		return FleetKey{}, err
	}
	return k, nil
}

// Key status codes. Root writes one to KeyStatusPath after the key step of
// the first boot; the agent copies it into its heartbeat (managed_key) and
// the console turns a failure into the storage check's reason. They are
// codes, never values.
const (
	KeyStatusOK                      = "ok"
	KeyStatusObjectInvalid           = "object_invalid"
	KeyStatusObjectUnreadable        = "object_unreadable"
	KeyStatusRegistrationRefused     = "registration_refused"
	KeyStatusRegistrationUnavailable = "registration_unavailable"
	// KeyStatusUnreadable is the agent's own code for a status file that is
	// there but not root's well-formed record. Root never writes it.
	KeyStatusUnreadable = "status_unreadable"
)

// KeyStatus is KeyStatusPath's body.
type KeyStatus struct {
	Code string `json:"code"`
}

// ValidKeyStatusCode reports whether code is one root writes.
func ValidKeyStatusCode(code string) bool {
	switch code {
	case KeyStatusOK, KeyStatusObjectInvalid, KeyStatusObjectUnreadable, KeyStatusRegistrationRefused, KeyStatusRegistrationUnavailable:
		return true
	}
	return false
}

// EncodeKeyStatus is KeyStatusPath's one encoding.
func EncodeKeyStatus(code string) ([]byte, error) {
	if !ValidKeyStatusCode(code) {
		return nil, errors.New("managedboot: unknown key status code")
	}
	b, err := json.Marshal(KeyStatus{Code: code})
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// ParseKeyStatus reads KeyStatusPath's bytes: only EncodeKeyStatus's form of
// a known code is accepted.
func ParseKeyStatus(b []byte) (string, error) {
	var st KeyStatus
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&st) != nil {
		return "", errors.New("managedboot: invalid key status")
	}
	canonical, err := EncodeKeyStatus(st.Code)
	if err != nil || !bytes.Equal(canonical, b) {
		return "", errors.New("managedboot: invalid key status")
	}
	return st.Code, nil
}

// FleetKeyRequest is the box's registration of its fleet's public key.
// The console's managed key door reads the same JSON.
type FleetKeyRequest struct {
	Fleet  string `json:"fleet"`
	Label  string `json:"label"`
	Op     string `json:"op"`
	Pubkey string `json:"pubkey"`
}

// FleetKeyReply is the door's 200 answer.
type FleetKeyReply struct {
	Fleet       string `json:"fleet"`
	Fingerprint string `json:"fingerprint"`
	Changed     bool   `json:"changed"`
}

// WithSecretsKey is env with CARLOS_SECRETS_KEY set to k's private half
// (k already validated), or removed when k is nil. env is not modified.
func WithSecretsKey(env map[string]string, k *FleetKey) (map[string]string, error) {
	out := make(map[string]string, len(env)+1)
	for name, v := range env {
		out[name] = v
	}
	delete(out, "CARLOS_SECRETS_KEY")
	if k == nil {
		return out, nil
	}
	if !secretsKeyRE.MatchString(k.Private) {
		return nil, errors.New("managedboot: invalid fleet secrets key")
	}
	out["CARLOS_SECRETS_KEY"] = k.Private
	return out, nil
}

// LoadKeyStatus reads root+KeyStatusPath the way LoadIdentity reads the
// identity: no symlink anywhere, every component owned by owner (0 on a
// box) and not writable by group or other. present is false with no error
// only when the file (or /etc/carlos) is absent: not a managed box, or one
// whose first boot has not reached the key step.
func LoadKeyStatus(root string, owner int) (code string, present bool, err error) {
	return loadKeyStatus(root, owner)
}

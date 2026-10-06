package boxid

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

// ErrUnverified wraps every reason a record is not evidence of identity.
var ErrUnverified = errors.New("boxid: record does not verify")

type Identity struct{ AccountID, Region, InstanceID string }

type Verifier struct {
	Account string
	Certs   map[string]*x509.Certificate
}

func refuse(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrUnverified, fmt.Sprintf(format, a...))
}

// Verify checks, in order: the signature under the certificate for the
// document's own region, the deployment account, and the binding of the
// record's box id to the signed instance id. A box whose id is its instance
// id needs nothing more. Any other id is a legacy label and needs a bind
// that names these exact record bytes and agrees on the instance.
func (v Verifier) Verify(rec Record, raw []byte, bind *Bind) (Identity, error) {
	if rec.Box == "" {
		return Identity{}, refuse("no box id")
	}
	doc, err := base64.StdEncoding.DecodeString(rec.IdentityDocument)
	if err != nil {
		return Identity{}, refuse("document is not base64")
	}
	sig, err := base64.StdEncoding.DecodeString(rec.IdentitySignature)
	if err != nil {
		return Identity{}, refuse("signature is not base64")
	}
	var d struct {
		AccountID  string `json:"accountId"`
		Region     string `json:"region"`
		InstanceID string `json:"instanceId"`
	}
	if err := json.Unmarshal(doc, &d); err != nil {
		return Identity{}, refuse("document is not JSON")
	}
	cert := v.Certs[d.Region]
	if cert == nil {
		return Identity{}, refuse("no signing certificate for region %q", d.Region)
	}
	if err := cert.CheckSignature(x509.SHA256WithRSA, doc, sig); err != nil {
		return Identity{}, refuse("signature: %v", err)
	}
	if d.InstanceID == "" {
		return Identity{}, refuse("document names no instance")
	}
	if v.Account == "" || d.AccountID != v.Account {
		return Identity{}, refuse("account %q is not the deployment's", d.AccountID)
	}
	id := Identity{AccountID: d.AccountID, Region: d.Region, InstanceID: d.InstanceID}
	if rec.Box == d.InstanceID {
		return id, nil
	}
	if bind == nil {
		return Identity{}, refuse("%q is a legacy label with no operator bind", rec.Box)
	}
	sum := sha256.Sum256(raw)
	switch {
	case bind.RecordSHA256 != hex.EncodeToString(sum[:]):
		return Identity{}, refuse("bind is for a different record")
	case bind.InstanceID != d.InstanceID:
		return Identity{}, refuse("bind names instance %q, the record %q", bind.InstanceID, d.InstanceID)
	case bind.TofuInstanceID != d.InstanceID:
		return Identity{}, refuse("tofu records instance %q, the record %q", bind.TofuInstanceID, d.InstanceID)
	case bind.Operator == "":
		return Identity{}, refuse("bind names no operator")
	}
	return id, nil
}

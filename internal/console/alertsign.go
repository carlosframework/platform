package console

// Signing webhook alerts (spec §5.1). The scheme is mailpush's, with its own
// key (Store.AlertSigningKey) and its own label:
//
//	Carlos-Signature: t=<unix seconds>,ed25519=<base64 signature>
//	signed bytes:     "carlos-alert\n" + t + "\n" + body
//
// The label is what keeps the two kinds apart: a mail event can never be
// passed off as an alert, or an alert as a mail event, even were the keys
// ever the same.

import (
	"crypto/ed25519"
	"encoding/base64"
	"time"
)

const alertSignatureLabel = "carlos-alert"

// signAlert is the Carlos-Signature header value for body at t.
func signAlert(priv ed25519.PrivateKey, t time.Time, body []byte) string {
	return signLabelled(alertSignatureLabel, priv, t, body)
}

// alertPublicKey is the verifying half, as shown on the connector page and
// served to receivers: the 32 raw bytes, standard base64.
func alertPublicKey(priv ed25519.PrivateKey) string {
	return base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey))
}

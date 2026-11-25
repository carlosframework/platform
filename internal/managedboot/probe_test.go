package managedboot

import (
	"strings"
	"testing"
)

func probeTestRequest(t *testing.T) ProbeRequest {
	t.Helper()
	n, err := NewProbeNonce()
	if err != nil {
		t.Fatal(err)
	}
	return ProbeRequest{Fleet: "shop", Label: "box-a", Op: strings.Repeat("ab", 16), Nonce: n, Storage: true}
}

// TestManagedProbeWire pins the probe's strict wire: the one encoding, the
// size caps, unknown, missing and trailing fields refused, and the reply's
// field rules (a key ID, never a secret; codes from the allowlist only).
func TestManagedProbeWire(t *testing.T) {
	req := probeTestRequest(t)
	if len(req.Nonce) != 64 {
		t.Fatalf("nonce %q is not 32 bytes of hex", req.Nonce)
	}
	if other := probeTestRequest(t); other.Nonce == req.Nonce {
		t.Fatal("two nonces are equal")
	}
	raw, err := EncodeProbeRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseProbeRequest(raw)
	if err != nil || got != req || got.Channel() != "shop/box-a" {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	for name, body := range map[string]string{
		"unknown field": strings.Replace(string(raw), `"storage":true`, `"storage":true,"x":1`, 1),
		"missing field": strings.Replace(string(raw), `,"storage":true`, ``, 1),
		"trailing":      string(raw) + "{}",
		"bad label":     strings.Replace(string(raw), `box-a`, `Box/A`, 1),
		"bad op":        strings.Replace(string(raw), req.Op, "zz", 1),
		"short nonce":   strings.Replace(string(raw), req.Nonce, req.Nonce[:62], 1),
		"oversize":      strings.Replace(string(raw), `"storage":true`, `"storage":true `+strings.Repeat(" ", MaxProbeRequest), 1),
		"not json":      "nope",
	} {
		if _, err := ParseProbeRequest([]byte(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := EncodeProbeRequest(ProbeRequest{Fleet: "shop", Label: "a/b", Op: req.Op, Nonce: req.Nonce}); err == nil {
		t.Error("encoded an invalid label")
	}

	reply := ProbeReply{Fleet: req.Fleet, Label: req.Label, Op: req.Op, Nonce: req.Nonce,
		Storage: ProbeStorage{OK: true, KeyID: "AKIAEXAMPLEEXAMPLE01"}, SecretsKeyFP: "sha256:" + strings.Repeat("0f", 32)}
	rb, err := EncodeProbeReply(reply)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseProbeReply(rb)
	if err != nil || back != reply || !back.Echoes(req) {
		t.Fatalf("reply round trip: %+v %v", back, err)
	}
	for name, edit := range map[string]func(*ProbeReply){
		"ok with a code":    func(r *ProbeReply) { r.Storage.Code = ProbePutFailed },
		"ok without key":    func(r *ProbeReply) { r.Storage.KeyID = "" },
		"free text code":    func(r *ProbeReply) { r.Storage.OK, r.Storage.Code = false, "the bucket said: no" },
		"a secret as id":    func(r *ProbeReply) { r.Storage.KeyID = "abc/def+ghi=jklmnopqrs" },
		"bad fingerprint":   func(r *ProbeReply) { r.SecretsKeyFP = "md5:abc" },
		"another fleet":     func(r *ProbeReply) { r.Fleet = "Other!" },
		"nonce not hex":     func(r *ProbeReply) { r.Nonce = strings.Repeat("g", 64) },
		"oversize key id":   func(r *ProbeReply) { r.Storage.KeyID = strings.Repeat("A", 129) },
		"oversize code":     func(r *ProbeReply) { r.Storage.OK, r.Storage.Code = false, strings.Repeat("a", 33) },
		"label not echoed?": func(r *ProbeReply) { r.Label = "" },
	} {
		r := reply
		edit(&r)
		if _, err := EncodeProbeReply(r); err == nil {
			t.Errorf("%s: encoded", name)
		}
	}
	failed := reply
	failed.Storage = ProbeStorage{KeyID: "AKIAEXAMPLEEXAMPLE01", Code: ProbeGetFailed}
	if _, err := EncodeProbeReply(failed); err != nil {
		t.Errorf("a failed challenge with a code: %v", err)
	}
	for _, other := range []func(*ProbeReply){
		func(r *ProbeReply) { r.Label = "box-b" },
		func(r *ProbeReply) { r.Fleet = "other" },
		func(r *ProbeReply) { r.Op = strings.Repeat("cd", 16) },
		func(r *ProbeReply) { r.Nonce = strings.Repeat("0", 64) },
	} {
		r := reply
		other(&r)
		if r.Echoes(req) {
			t.Errorf("%+v echoes %+v", r, req)
		}
	}
	for name, body := range map[string]string{
		"unknown nested": strings.Replace(string(rb), `"code":""`, `"code":"","secret":"x"`, 1),
		"missing fp":     strings.Replace(string(rb), `,"secrets_key_fp":"sha256:`+strings.Repeat("0f", 32)+`"`, ``, 1),
		"oversize":       string(rb) + strings.Repeat(" ", MaxProbeReply),
	} {
		if _, err := ParseProbeReply([]byte(body)); err == nil {
			t.Errorf("reply %s: accepted", name)
		}
	}
	if k := ProbeObjectKey("box-a", req.Nonce); k != "_carlos/probes/box-a/"+req.Nonce {
		t.Fatal(k)
	}
}

// TestManagedProbeCredentialsKeyID: the key ID comes only from the exact
// RenderCredentials form, and the secret is never returned.
func TestManagedProbeCredentialsKeyID(t *testing.T) {
	c := EnrolCredentials{ID: "AKIAEXAMPLEEXAMPLE01", Secret: []byte("abcdEFGH1234/+=ijklmnopqrstuvwx")}
	raw, err := RenderCredentials(c)
	if err != nil {
		t.Fatal(err)
	}
	id, err := CredentialsKeyID(raw)
	if err != nil || id != c.ID {
		t.Fatalf("%q %v", id, err)
	}
	for name, body := range map[string]string{
		"empty":        "",
		"no secret":    "[default]\naws_access_key_id = AKIAEXAMPLEEXAMPLE01\n",
		"profile":      strings.Replace(string(raw), "[default]", "[other]", 1),
		"extra line":   string(raw) + "region = x\n",
		"no newline":   strings.TrimSuffix(string(raw), "\n"),
		"bad id":       strings.Replace(string(raw), c.ID, "AKIA EXAMPLE", 1),
		"bad secret":   strings.Replace(string(raw), string(c.Secret), "short", 1),
		"second entry": string(raw) + string(raw),
	} {
		if _, err := CredentialsKeyID([]byte(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestManagedProbeWireStrict (fix round 1, Astra P2-2): a duplicate key, a
// null for any field, a key in another case, a missing or extra member of
// the reply's storage object and a wrong type are refused by both
// decoders; the canonical encodings still parse.
func TestManagedProbeWireStrict(t *testing.T) {
	req := probeTestRequest(t)
	n, op := req.Nonce, req.Op
	request := func(storage string) string {
		return `{"fleet":"shop","label":"box-a","op":"` + op + `","nonce":"` + n + `",` + storage + `}`
	}
	if _, err := ParseProbeRequest([]byte(request(`"storage":true`))); err != nil {
		t.Fatalf("canonical request: %v", err)
	}
	for name, body := range map[string]string{
		"duplicate storage":  request(`"storage":false,"storage":true`),
		"duplicate fleet":    `{"fleet":"shop","fleet":"shop","label":"box-a","op":"` + op + `","nonce":"` + n + `","storage":true}`,
		"null storage":       request(`"storage":null`),
		"null fleet":         `{"fleet":null,"label":"box-a","op":"` + op + `","nonce":"` + n + `","storage":true}`,
		"storage as string":  request(`"storage":"true"`),
		"key in other case":  `{"Fleet":"shop","label":"box-a","op":"` + op + `","nonce":"` + n + `","storage":true}`,
		"array":              `[` + request(`"storage":true`) + `]`,
		"two objects":        request(`"storage":true`) + request(`"storage":true`),
		"storage as object":  request(`"storage":{}`),
		"empty object":       `{}`,
		"trailing garbage":   request(`"storage":true`) + `x`,
		"nested in storage?": request(`"storage":true,"storage2":true`),
	} {
		if _, err := ParseProbeRequest([]byte(body)); err == nil {
			t.Errorf("request %s: accepted", name)
		}
	}

	head := `{"fleet":"shop","label":"box-a","op":"` + op + `","nonce":"` + n + `",`
	reply := func(storage, fp string) string {
		return head + `"storage":` + storage + `,"secrets_key_fp":` + fp + `}`
	}
	okStorage := `{"ok":true,"key_id":"AKIAEXAMPLEEXAMPLE01","code":""}`
	if _, err := ParseProbeReply([]byte(reply(okStorage, `""`))); err != nil {
		t.Fatalf("canonical reply: %v", err)
	}
	for name, body := range map[string]string{
		"empty storage":         reply(`{}`, `""`),
		"storage without code":  reply(`{"ok":true,"key_id":"AKIAEXAMPLEEXAMPLE01"}`, `""`),
		"storage without ok":    reply(`{"key_id":"AKIAEXAMPLEEXAMPLE01","code":"put_failed"}`, `""`),
		"storage without key":   reply(`{"ok":false,"code":"put_failed"}`, `""`),
		"null storage":          reply(`null`, `""`),
		"null ok":               reply(`{"ok":null,"key_id":"","code":"put_failed"}`, `""`),
		"null code":             reply(`{"ok":true,"key_id":"AKIAEXAMPLEEXAMPLE01","code":null}`, `""`),
		"duplicate ok":          reply(`{"ok":false,"ok":true,"key_id":"AKIAEXAMPLEEXAMPLE01","code":""}`, `""`),
		"duplicate storage":     head + `"storage":` + okStorage + `,"storage":` + okStorage + `,"secrets_key_fp":""}`,
		"null fingerprint":      reply(okStorage, `null`),
		"extra storage member":  reply(`{"ok":true,"key_id":"AKIAEXAMPLEEXAMPLE01","code":"","secret":"x"}`, `""`),
		"storage member case":   reply(`{"OK":true,"key_id":"AKIAEXAMPLEEXAMPLE01","code":""}`, `""`),
		"storage as bool":       reply(`true`, `""`),
		"duplicate nonce":       `{"fleet":"shop","label":"box-a","op":"` + op + `","nonce":"` + n + `","nonce":"` + n + `","storage":` + okStorage + `,"secrets_key_fp":""}`,
		"fingerprint as number": reply(okStorage, `1`),
	} {
		if _, err := ParseProbeReply([]byte(body)); err == nil {
			t.Errorf("reply %s: accepted", name)
		}
	}
}

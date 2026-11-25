package managedboot

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func fleetKeyID(t *testing.T) Identity {
	t.Helper()
	id := Identity{Fleet: "shop", Label: "box-1", Op: strings.Repeat("ab", 16), ReleasePubkey: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))}
	if err := id.Validate(); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestManagedFleetKeyObjectValidate(t *testing.T) {
	id := fleetKeyID(t)
	k, err := MintFleetKey(id)
	if err != nil {
		t.Fatal(err)
	}
	if k.Schema != FleetKeySchema || k.Fleet != "shop" || k.MintedBy != "box-1" || k.Op != id.Op || !strings.HasPrefix(k.Fingerprint, "sha256:") {
		t.Fatalf("minted %+v", k)
	}
	body, err := EncodeFleetKey(k)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ParseFleetKey(body, "shop"); err != nil || got != k {
		t.Fatalf("round trip: %+v, %v", got, err)
	}
	other, err := MintFleetKey(id)
	if err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*FleetKey){
		"schema":              func(k *FleetKey) { k.Schema = 2 },
		"fleet":               func(k *FleetKey) { k.Fleet = "other" },
		"public":              func(k *FleetKey) { k.Public = other.Public },
		"private":             func(k *FleetKey) { k.Private = other.Private },
		"fingerprint":         func(k *FleetKey) { k.Fingerprint = other.Fingerprint },
		"minted by":           func(k *FleetKey) { k.MintedBy = "Box 1" },
		"op":                  func(k *FleetKey) { k.Op = "op" },
		"no private":          func(k *FleetKey) { k.Private = "" },
		"private not base64":  func(k *FleetKey) { k.Private = "not base64!" },
		"private not a point": func(k *FleetKey) { k.Private = "aGVsbG8=" },
	} {
		bad := k
		edit(&bad)
		if bad.Validate("shop") == nil {
			t.Errorf("%s: accepted", name)
		}
		raw, _ := json.Marshal(bad)
		if _, err := ParseFleetKey(raw, "shop"); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
	for name, raw := range map[string]string{
		"unknown field": strings.Replace(string(body), `{"schema"`, `{"x":1,"schema"`, 1),
		"two values":    string(body) + string(body),
		"oversize":      string(body[:len(body)-2]) + strings.Repeat(" ", 4<<10) + "}",
		"not json":      "{",
	} {
		if _, err := ParseFleetKey([]byte(raw), "shop"); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
	if _, err := ParseFleetKey(body, "other"); err == nil {
		t.Error("another fleet's object parsed")
	}
	// No error carries a value from the object.
	bad := k
	bad.Fingerprint = "x"
	if err := bad.Validate("shop"); err == nil || strings.Contains(err.Error(), k.Private) || strings.Contains(err.Error(), k.Public) {
		t.Errorf("error %v", err)
	}
}

func TestManagedFleetKeyStatusCodes(t *testing.T) {
	for _, code := range []string{KeyStatusOK, KeyStatusObjectInvalid, KeyStatusObjectUnreadable, KeyStatusRegistrationRefused, KeyStatusRegistrationUnavailable} {
		b, err := EncodeKeyStatus(code)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := ParseKeyStatus(b); err != nil || got != code {
			t.Fatalf("%s: %q, %v", code, got, err)
		}
	}
	if _, err := EncodeKeyStatus(KeyStatusUnreadable); err == nil {
		t.Error("root may not write the agent's own code")
	}
	for _, raw := range []string{`{"code":"ok"}`, `{"code":"nope"}` + "\n", `{"code":"ok","x":1}` + "\n", `{"Code":"ok"}` + "\n", ""} {
		if _, err := ParseKeyStatus([]byte(raw)); err == nil {
			t.Errorf("%q parsed", raw)
		}
	}
}

func TestManagedFleetKeyWithSecretsKey(t *testing.T) {
	k, err := MintFleetKey(fleetKeyID(t))
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"CARLOS_FLEET": "shop", "CARLOS_SECRETS_KEY": "old"}
	with, err := WithSecretsKey(env, &k)
	if err != nil || with["CARLOS_SECRETS_KEY"] != k.Private || with["CARLOS_FLEET"] != "shop" || env["CARLOS_SECRETS_KEY"] != "old" {
		t.Fatalf("with: %v, %v", with, err)
	}
	without, err := WithSecretsKey(with, nil)
	if _, ok := without["CARLOS_SECRETS_KEY"]; err != nil || ok || without["CARLOS_FLEET"] != "shop" {
		t.Fatalf("without: %v, %v", without, err)
	}
}

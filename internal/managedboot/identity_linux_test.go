//go:build linux

package managedboot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagedBootLoadIdentity(t *testing.T) {
	in := goldenInput()
	id := IdentityOf(in)
	body, err := EncodeIdentity(id)
	if err != nil {
		t.Fatal(err)
	}
	setup := func(t *testing.T) string {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "etc/carlos"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, IdentityPath), body, 0o644); err != nil {
			t.Fatal(err)
		}
		return root
	}
	uid := os.Getuid()
	t.Run("valid", func(t *testing.T) {
		got, managed, err := loadIdentity(setup(t), uid)
		if err != nil || !managed || got != id {
			t.Fatalf("%+v %v %v", got, managed, err)
		}
	})
	t.Run("absent is not managed", func(t *testing.T) {
		root := t.TempDir()
		if _, managed, err := loadIdentity(root, uid); managed || err != nil {
			t.Fatalf("no /etc/carlos: managed=%v %v", managed, err)
		}
		if err := os.MkdirAll(filepath.Join(root, "etc/carlos"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, managed, err := loadIdentity(root, uid); managed || err != nil {
			t.Fatalf("no identity file: managed=%v %v", managed, err)
		}
	})
	refusals := map[string]func(t *testing.T, root string){
		"wrong owner": func(t *testing.T, root string) {},
		"group-writable dir": func(t *testing.T, root string) {
			_ = os.Chmod(filepath.Join(root, "etc/carlos"), 0o775)
		},
		"world-writable file": func(t *testing.T, root string) {
			_ = os.Chmod(filepath.Join(root, IdentityPath), 0o646)
		},
		"symlinked file": func(t *testing.T, root string) {
			p := filepath.Join(root, IdentityPath)
			_ = os.Rename(p, p+".real")
			_ = os.Symlink("managed-box.json.real", p)
		},
		"symlinked dir": func(t *testing.T, root string) {
			d := filepath.Join(root, "etc/carlos")
			_ = os.Rename(d, d+".real")
			_ = os.Symlink("carlos.real", d)
		},
		"hard link": func(t *testing.T, root string) {
			_ = os.Link(filepath.Join(root, IdentityPath), filepath.Join(root, "etc/carlos/other"))
		},
		"tampered": func(t *testing.T, root string) {
			_ = os.WriteFile(filepath.Join(root, IdentityPath), []byte(strings.Replace(string(body), "box-1", "box-2", 1)+" "), 0o644)
		},
		"unknown field": func(t *testing.T, root string) {
			_ = os.WriteFile(filepath.Join(root, IdentityPath), []byte(strings.Replace(string(body), "{", `{"admitted":true,`, 1)), 0o644)
		},
	}
	for name, mutate := range refusals {
		t.Run(name, func(t *testing.T) {
			root := setup(t)
			mutate(t, root)
			owner := uid
			if name == "wrong owner" {
				owner = uid + 1
			}
			if _, managed, err := loadIdentity(root, owner); err == nil || !managed {
				t.Fatalf("accepted: managed=%v %v", managed, err)
			}
		})
	}
}

func TestManagedBootInputScrub(t *testing.T) {
	in := goldenInput()
	raw, err := encodeLaunchInput(in)
	if err != nil {
		t.Fatal(err)
	}
	got, scrubbed, err := DecodeBootInput(append(raw, '\n'))
	if err != nil || scrubbed || got != in {
		t.Fatalf("rendered input: %v %v", scrubbed, err)
	}
	clean, err := EncodeScrubbedBootInput(in)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(clean), in.Token) {
		t.Fatal("the scrubbed input holds the token")
	}
	got, scrubbed, err = DecodeBootInput(clean)
	want := in
	want.Token = ""
	if err != nil || !scrubbed || got != want {
		t.Fatalf("scrubbed input: %+v %v %v", got, scrubbed, err)
	}
	if _, err := DecodeLaunchInput(clean); err == nil {
		t.Error("DecodeLaunchInput took a scrubbed input")
	}
	for _, bad := range []string{
		strings.Replace(string(clean), `"fleet":"shop"`, `"fleet":"Shop"`, 1),
		strings.Replace(string(clean), `"token":""`, `"Token":""`, 1),
		strings.Replace(string(clean), `"token":""`, `"token":"","extra":1`, 1),
		string(clean) + "{}",
		strings.Replace(string(clean), ",", ", ", 1),
	} {
		if _, _, err := DecodeBootInput([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestManagedBootHostEnvRefusals(t *testing.T) {
	in := goldenInput()
	id := IdentityOf(in)
	r := EnrolReply{Fleet: "shop", Label: "box-1", TunnelURL: "https://" + in.Frozen.TunnelHost, TunnelToken: strings.Repeat("7a", 32),
		Credentials: EnrolCredentials{ID: "AKIAEXAMPLEKEY000001", Secret: []byte("SECRETsentinelSECRETsentinel0123456789ab")}, Joining: true,
		Bucket: "carlos-fleet-shop", BucketRegion: "eu-west-1", Operation: in.Op}
	if _, err := ManagedHostEnv(id, r, in.Frozen, ""); err != nil {
		t.Fatal(err)
	}
	other := id
	other.ReleasePubkey = strings.Repeat("A", 43) + "="
	if _, err := ManagedHostEnv(other, r, in.Frozen, ""); err == nil {
		t.Error("an identity with another release key was accepted")
	}
	if _, err := ManagedHostEnv(id, r, in.Frozen, "a b"); err == nil {
		t.Error("an unsafe secrets key was accepted")
	}
	creds, err := RenderCredentials(r.Credentials)
	if err != nil || string(creds) != "[default]\naws_access_key_id = AKIAEXAMPLEKEY000001\naws_secret_access_key = SECRETsentinelSECRETsentinel0123456789ab\n" {
		t.Errorf("credentials %q %v", creds, err)
	}
	if _, err := RenderCredentials(EnrolCredentials{ID: "AKIAEXAMPLEKEY000001", Secret: []byte("x #comment")}); err == nil {
		t.Error("an unsafe secret was rendered")
	}
}

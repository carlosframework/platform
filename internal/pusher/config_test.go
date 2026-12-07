package pusher

import (
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every refusal of design §5 and plan Task 2 refuses the whole file.
func TestGrantFileRefusals(t *testing.T) {
	key := "key " + testKeyID + " " + testTeam + " production " + testBundle + "\n"
	grant := "grant " + testAcct + "/" + testApp + " " + testBundle + "\n"
	many := func(n int, line func(i int) string) string {
		var b strings.Builder
		for i := 0; i < n; i++ {
			b.WriteString(line(i))
		}
		return b.String()
	}
	cases := []struct {
		name, conf string
		mode       os.FileMode
		keyMode    os.FileMode
		noP8       bool
		p8         []byte
	}{
		{name: "mode 0644", conf: key + grant, mode: 0o644},
		{name: "mode 0600", conf: key + grant, mode: 0o600},
		{name: "key mode 0644", conf: key + grant, keyMode: 0o644},
		{name: "unknown line", conf: key + grant + "allow everything\n"},
		{name: "no key line", conf: grant},
		{name: "empty", conf: ""},
		{name: "short key line", conf: "key " + testKeyID + " " + testTeam + " production\n"},
		{name: "lower-case key ID", conf: "key ns36t57ns4 " + testTeam + " production " + testBundle + "\n"},
		{name: "nine-character key ID", conf: "key NS36T57NS " + testTeam + " production " + testBundle + "\n"},
		{name: "team ID not ten", conf: "key " + testKeyID + " 9U4A84C4W production " + testBundle + "\n"},
		{name: "environment", conf: "key " + testKeyID + " " + testTeam + " sandbox " + testBundle + "\n"},
		{name: "topic not a bundle", conf: "key " + testKeyID + " " + testTeam + " production equipo\n"},
		{name: "topic with a space-free bad char", conf: "key " + testKeyID + " " + testTeam + " production works.oficina/equipo\n"},
		{name: "topic is a liveactivity topic", conf: "key " + testKeyID + " " + testTeam + " production works.oficina.equipo.push-type.liveactivity\n"},
		{name: "no .p8", conf: key + grant, noP8: true},
		{name: "not PEM", conf: key + grant, p8: []byte("not a key at all")},
		{name: "PEM of another type", conf: key + grant, p8: pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: []byte{1, 2, 3}})},
		{name: "not PKCS 8", conf: key + grant, p8: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte{1, 2, 3}})},
		{name: "two keys cover one topic", conf: key + "key " + testKeyID2 + " " + testTeam + " production " + testBundle + "\n" + grant},
		{name: "a key named twice", conf: key + key + grant},
		{name: "grant for a topic no key carries", conf: key + "grant " + testAcct + "/" + testApp + " works.oficina.calls\n"},
		{name: "grant account not an account ID", conf: key + "grant K7YQ2X/" + testApp + " " + testBundle + "\n"},
		{name: "grant app not an app name", conf: key + "grant " + testAcct + "/Equipo " + testBundle + "\n"},
		{name: "grant with no app", conf: key + "grant " + testAcct + " " + testBundle + "\n"},
		{name: "grant with extra field", conf: key + "grant " + testAcct + "/" + testApp + " " + testBundle + " extra\n"},
		{name: "too many grants", conf: key + many(maxGrants+1, func(int) string { return grant })},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir, _ := armDir(t, c.conf)
			if c.mode != 0 {
				if err := os.Chmod(filepath.Join(dir, ConfName), c.mode); err != nil {
					t.Fatal(err)
				}
			}
			p8 := filepath.Join(dir, "AuthKey_"+testKeyID+".p8")
			if c.keyMode != 0 {
				if err := os.Chmod(p8, c.keyMode); err != nil {
					t.Fatal(err)
				}
			}
			if c.noP8 {
				os.Remove(p8)
			}
			if c.p8 != nil {
				writeFile(t, dir, "AuthKey_"+testKeyID+".p8", c.p8)
			}
			if strings.Contains(c.conf, testKeyID2) {
				other, _ := genP8(t)
				writeFile(t, dir, "AuthKey_"+testKeyID2+".p8", other)
			}
			if conf, err := LoadConf(dir); err == nil {
				t.Fatalf("loaded %d keys and %d grants, want the file refused", len(conf.Keys), len(conf.Grants))
			}
		})
	}
}

// The owner check is applied to both files.
func TestGrantFileRefusesWrongOwner(t *testing.T) {
	dir, _ := armDir(t, equipoConf)
	for _, name := range []string{ConfName, "AuthKey_" + testKeyID + ".p8"} {
		ownerCheck = func(fi os.FileInfo) error {
			if fi.Name() == name {
				return os.ErrPermission
			}
			return nil
		}
		if _, err := LoadConf(dir); err == nil {
			t.Fatalf("%s with the wrong owner loaded", name)
		}
	}
}

// The runbook's exact file loads, with a generated key.
func TestGrantFileAcceptsEquipo(t *testing.T) {
	dir, _ := armDir(t, "# key <key-id> <team-id> <environment> <topic> [<topic> ...]\n"+
		"key "+testKeyID+" "+testTeam+" production "+testBundle+"\n"+
		"\n# grant <account-sqid>/<app> <topic>\n"+
		"grant "+testAcct+"/equipo "+testBundle+"\n")
	conf, err := LoadConf(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(conf.Keys) != 1 || len(conf.Grants) != 1 {
		t.Fatalf("keys %d grants %d", len(conf.Keys), len(conf.Grants))
	}
	if !conf.Granted(testAcct, "equipo", testBundle) || conf.Granted(testAcct, "calls", testBundle) || conf.Granted("other", "equipo", testBundle) {
		t.Fatal("Granted answers wrong")
	}
}

// KeyFor picks by environment and topic: a production-only key gives no
// key for development, or for another bundle.
func TestKeyForPicksByEnvAndTopic(t *testing.T) {
	dir, _ := armDir(t, "key "+testKeyID+" "+testTeam+" production "+testBundle+" works.oficina.calls\n"+
		"key "+testKeyID2+" "+testTeam+" development "+testBundle+"\n")
	other, _ := genP8(t)
	writeFile(t, dir, "AuthKey_"+testKeyID2+".p8", other)
	conf, err := LoadConf(dir)
	if err != nil {
		t.Fatal(err)
	}
	if k, ok := conf.KeyFor("production", testBundle); !ok || k.ID != testKeyID {
		t.Fatalf("production equipo: %v %v", k, ok)
	}
	if k, ok := conf.KeyFor("production", "works.oficina.calls"); !ok || k.ID != testKeyID {
		t.Fatalf("production calls: %v %v", k, ok)
	}
	if k, ok := conf.KeyFor("development", testBundle); !ok || k.ID != testKeyID2 {
		t.Fatalf("development equipo: %v %v", k, ok)
	}
	if _, ok := conf.KeyFor("development", "works.oficina.calls"); ok {
		t.Fatal("development calls has a key")
	}
	os.Remove(filepath.Join(dir, "AuthKey_"+testKeyID2+".p8"))
	writeFile(t, dir, ConfName, []byte(equipoConf))
	conf, err = LoadConf(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := conf.KeyFor("development", testBundle); ok {
		t.Fatal("a production-only file has a development key")
	}
}

// A corrupt .p8's error names the file and never quotes it.
func TestConfErrorsCarryNoKeyBytes(t *testing.T) {
	good, _ := genP8(t)
	block, _ := pem.Decode(good)
	block.Bytes[len(block.Bytes)/2] ^= 0xff
	block.Bytes = block.Bytes[:len(block.Bytes)-5]
	bad := pem.EncodeToMemory(block)
	dir, _ := armDir(t, equipoConf)
	writeFile(t, dir, "AuthKey_"+testKeyID+".p8", bad)
	_, err := LoadConf(dir)
	if err == nil {
		t.Fatal("a corrupt key loaded")
	}
	body := strings.Join(strings.Split(strings.TrimSpace(string(bad)), "\n")[1:], "")
	for _, chunk := range []string{"PRIVATE KEY", body[:16], body[len(body)-24 : len(body)-8]} {
		if strings.Contains(err.Error(), chunk) {
			t.Fatalf("error %q quotes the key file", err)
		}
	}
	// A grant-file line is never quoted either.
	writeFile(t, dir, "AuthKey_"+testKeyID+".p8", good)
	writeFile(t, dir, ConfName, []byte(equipoConf+"secret-looking-line here\n"))
	if _, err := LoadConf(dir); err == nil || strings.Contains(err.Error(), "secret-looking") {
		t.Fatalf("err = %v", err)
	}
}

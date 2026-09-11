package maintenance

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
)

func launchFixture(t *testing.T) ([]byte, LaunchContext) {
	t.Helper()
	raw, err := os.ReadFile("testdata/launch-v2.json")
	if err != nil {
		t.Fatal(err)
	}
	c, err := DecodeLaunch(raw)
	if err != nil {
		t.Fatal(err)
	}
	return raw, c
}
func TestLaunchExactIntegersAndIndependentCheckpointVector(t *testing.T) {
	_, c := launchFixture(t)
	if c.DatabaseDevice != ^uint64(0) || c.DatabaseInode != 9007199254740993 || c.GuardGeneration != 9223372036854775807 {
		t.Fatal("integer precision lost")
	}
	raw, err := EncodeLaunch(c)
	if err != nil {
		t.Fatal(err)
	}
	again, err := ReadLaunch(bytes.NewReader(raw))
	if err != nil || again.DatabaseDevice != c.DatabaseDevice || again.DatabaseInode != c.DatabaseInode {
		t.Fatal("round trip lost identity", err)
	}
	binding, err := os.ReadFile("testdata/launch-v2-binding.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(binding, []byte(`18446744073709551615`)) || !bytes.Contains(binding, []byte(`\u003chome\u003e\u0026`)) {
		t.Fatal("independent vector lacks precision/escaping cases")
	}
	c.Version = 1
	c.ExecutionKind = ""
	c.OperationID = ""
	c.ExpectedStateSHA256 = ""
	c.ClosedCheckpoint = nil
	raw, err = EncodeLaunch(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeLaunch(raw); err != nil {
		t.Fatal(err)
	}
	c.ExecutionKind = "compatibility-check"
	if _, err := EncodeLaunch(c); err == nil {
		t.Fatal("v1 accepted checker fields")
	}
}
func TestLaunchRefusesEachMissingOrAmbiguousField(t *testing.T) {
	raw, _ := launchFixture(t)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for key := range fields {
		t.Run(key, func(t *testing.T) {
			var f map[string]json.RawMessage
			json.Unmarshal(raw, &f)
			delete(f, key)
			bad, _ := json.Marshal(f)
			if _, err := DecodeLaunch(bad); err == nil {
				t.Fatal("missing field accepted")
			}
			f[strings.ToUpper(key)] = fields[key]
			bad, _ = json.Marshal(f)
			if _, err := DecodeLaunch(bad); err == nil {
				t.Fatal("case alias accepted")
			}
			f[key] = json.RawMessage("null")
			delete(f, strings.ToUpper(key))
			bad, _ = json.Marshal(f)
			if _, err := DecodeLaunch(bad); err == nil {
				t.Fatal("null accepted")
			}
		})
	}
	for _, bad := range [][]byte{append(append([]byte{}, raw...), []byte(` {}`)...), append([]byte(`{"version":2,`), bytes.TrimSpace(raw)[1:]...), bytes.Replace(raw, []byte(`"database_inode": 9007199254740993`), []byte(`"database_inode": 18446744073709551616`), 1), bytes.Replace(raw, []byte(`"guard_generation": 9223372036854775807`), []byte(`"guard_generation": 1e3`), 1), bytes.Replace(raw, []byte(`"database_inode": 9007199254740993`), []byte(`"database_inode": 1.0`), 1), bytes.Replace(raw, []byte(`"version": 2`), []byte(`"version": 2.0`), 1), bytes.Replace(raw, []byte(`"main_length": 268435456`), []byte(`"main_length": 268435457`), 1)} {
		if _, err := DecodeLaunch(bad); err == nil {
			t.Fatalf("malformed context accepted: %s", bad)
		}
	}
}
func TestLaunchCheckpointCannotBeTransplanted(t *testing.T) {
	_, c := launchFixture(t)
	raw, _ := EncodeLaunch(c)
	var fields map[string]json.RawMessage
	json.Unmarshal(raw, &fields)
	for key, value := range fields {
		if key == "closed_checkpoint" || key == "version" || key == "execution_kind" {
			continue
		}
		t.Run(key, func(t *testing.T) {
			var f map[string]json.RawMessage
			json.Unmarshal(raw, &f)
			var str string
			if json.Unmarshal(value, &str) == nil {
				f[key], _ = json.Marshal(str + "x")
			} else {
				f[key] = json.RawMessage("1")
			}
			bad, _ := json.Marshal(f)
			if _, err := DecodeLaunch(bad); err == nil {
				t.Fatal("changed binding accepted")
			}
		})
	}
	for _, mutate := range []func(*ClosedCheckpoint){func(p *ClosedCheckpoint) { p.PreparationID = strings.Repeat("A", 43) }, func(p *ClosedCheckpoint) { p.MainLength-- }, func(p *ClosedCheckpoint) { p.MainSHA256 = strings.Repeat("a", 64) }, func(p *ClosedCheckpoint) { p.CompletedAt = "2026-09-11T19:59:58Z" }} {
		_, v := launchFixture(t)
		mutate(v.ClosedCheckpoint)
		b, _ := json.Marshal(v)
		if _, err := DecodeLaunch(b); err == nil {
			t.Fatal("changed preparation accepted")
		}
	}
}
func TestLaunchSizeUTF8AndSurrogates(t *testing.T) {
	_, c := launchFixture(t)
	c.Version = 1
	c.ExecutionKind = ""
	c.OperationID = ""
	c.ExpectedStateSHA256 = ""
	c.ClosedCheckpoint = nil
	raw, err := EncodeLaunch(c)
	if err != nil {
		t.Fatal(err)
	}
	exact := append(bytes.Repeat([]byte(" "), MaxLaunchBytes-len(raw)), raw...)
	if _, err := DecodeLaunch(exact); err != nil {
		t.Fatal("exact bound refused", err)
	}
	r := bytes.NewReader(append(exact, []byte("xx")...))
	if _, err := ReadLaunch(r); err == nil || r.Len() != 1 {
		t.Fatal("overflow bound", err, r.Len())
	}
	for _, path := range []string{`"/bad\ud800"`, `"/bad\udc00"`, `"/bad\ud800\u0001"`, `"/bad` + string([]byte{0xff}) + `"`} {
		var f map[string]json.RawMessage
		json.Unmarshal(raw, &f)
		f["database_path"] = json.RawMessage(path)
		bad, e := json.Marshal(f)
		if e != nil {
			continue
		}
		if _, err := DecodeLaunch(bad); err == nil {
			t.Fatal("invalid string accepted")
		}
	}
	c.DatabasePath = "/valid/😀/�/quoted\".db"
	raw, err = EncodeLaunch(c)
	if err != nil {
		t.Fatal(err)
	}
	raw = bytes.ReplaceAll(raw, []byte("😀"), []byte(`\ud83d\ude00`))
	if _, err := DecodeLaunch(raw); err != nil {
		t.Fatal("valid surrogate pair refused", err)
	}
	if _, err := ReadLaunch(io.MultiReader(bytes.NewReader(raw), errReader{})); err == nil {
		t.Fatal("read error accepted")
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

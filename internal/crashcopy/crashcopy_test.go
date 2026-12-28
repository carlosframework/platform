package crashcopy

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestSaveAndLoad(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "crash")
	if s, err := Load(dir, "a.example.com"); err != nil || !reflect.DeepEqual(s, State{V: Version, Host: "a.example.com"}) {
		t.Fatalf("nothing noted: %+v, %v", s, err)
	}
	want := State{V: Version, Host: "a.example.com",
		Last:   &LastRun{Lifetime: "l", Gen: "g", DB: File{Inode: 1, Size: 2, MtimeNs: 3}, Over: true},
		Copies: []Copy{{Copy: "/c", Files: "/f", At: time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC), Crashed: "g", Started: "h", TXID: 9}}}
	if err := Save(dir, want); err != nil {
		t.Fatal(err)
	}
	if got, err := Load(dir, want.Host); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v, %v", got, err)
	}
	for _, host := range []string{"", "../x", "a/b", ".hidden"} {
		if Save(dir, State{Host: host}) == nil {
			t.Errorf("saved a state for %q", host)
		}
	}
	for _, body := range []string{"{", `{"v":9,"host":"b.example.com"}`, `{"v":1,"host":"a.example.com"}`} {
		if err := os.WriteFile(Path(dir, "b.example.com"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if s, err := Load(dir, "b.example.com"); err == nil {
			t.Errorf("%s: read as %+v", body, s)
		}
	}
}

func TestKeptCountsTheCopiesThatAreThere(t *testing.T) {
	dir, data := filepath.Join(t.TempDir(), "crash"), t.TempDir()
	if got, err := Kept(dir); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("no directory: %v, %v", got, err)
	}
	at := func(name string) string { return filepath.Join(data, name) }
	if err := errors.Join(os.WriteFile(at("1"), nil, 0o600), os.WriteFile(at("2"), nil, 0o600),
		Save(dir, State{Host: "a.example.com", Copies: []Copy{{Copy: at("1")}, {Copy: at("2")}, {Copy: at("gone")}}}),
		Save(dir, State{Host: "b.example.com", Copies: []Copy{{Copy: at("gone")}}}),
		Save(dir, State{Host: "c.example.com", Last: &LastRun{Gen: "g"}})); err != nil {
		t.Fatal(err)
	}
	if got, err := Kept(dir); err != nil || !reflect.DeepEqual(got, map[string]int{"a.example.com": 2}) {
		t.Fatalf("%v, %v", got, err)
	}

	// What cannot be read or looked at counts, and hides nothing.
	if err := errors.Join(os.WriteFile(Path(dir, "b.example.com"), []byte("{"), 0o644),
		Save(dir, State{Host: "c.example.com", Copies: []Copy{{Copy: filepath.Join(at("1"), "x")}}})); err != nil {
		t.Fatal(err)
	}
	if got, err := Kept(dir); err == nil || !reflect.DeepEqual(got, map[string]int{"a.example.com": 2, "b.example.com": 1, "c.example.com": 1}) {
		t.Fatalf("%v, %v", got, err)
	}
}

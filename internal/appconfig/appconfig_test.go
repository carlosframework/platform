package appconfig

import "testing"

func TestKeyIsAccountScoped(t *testing.T) {
	got := Key("bab", "keymail")
	want := "apps/bab/keymail/config.json"
	if got != want {
		t.Fatalf("Key(bab, keymail) = %q, want %q", got, want)
	}
}

func TestValidVarName(t *testing.T) {
	valid := []string{"LOG_LEVEL", "_FOO", "A", "SES_SECRET_2", "lower_case"}
	invalid := []string{"", "1FOO", "has-hyphen", "has space", "has=equals"}
	for _, k := range valid {
		if !ValidVarName(k) {
			t.Errorf("ValidVarName(%q) = false, want true", k)
		}
	}
	for _, k := range invalid {
		if ValidVarName(k) {
			t.Errorf("ValidVarName(%q) = true, want false", k)
		}
	}
}

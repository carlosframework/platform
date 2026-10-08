package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestClaimAdministrativeDBIsGated(t *testing.T) {
	for _, flag := range []string{"", "1"} {
		t.Run("flag="+flag, func(t *testing.T) {
			t.Setenv("CARLOS_HOST_CLAIM", flag)
			t.Setenv("CONSOLE_DB", filepath.Join(t.TempDir(), "console.db"))
			st := openConsoleDB()
			defer st.Close()
			err := st.Grant("operator@example.com", "demo")
			if flag == "" && err != nil {
				t.Fatal(err)
			}
			if flag != "" && (err == nil || !strings.Contains(err.Error(), "claim: app write not permitted")) {
				t.Fatalf("unguarded legacy grant: %v", err)
			}
		})
	}
}

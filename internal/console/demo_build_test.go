package console

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/demobuild"
)

func TestDemoBuildStatusDiagnostics(t *testing.T) {
	raw, _ := json.Marshal(demobuild.Result{Diagnostics: []demobuild.Diagnostic{{File: "main.go", Line: 1, Message: "undefined: item"}}, DiagnosticsTruncated: true})
	d, cut := demoResultDiagnosticStatus(raw)
	if !cut || len(d) != 1 || d[0].Message != "undefined: item" {
		t.Fatal(d, cut)
	}
	raw, _ = json.Marshal(demobuild.Result{Diagnostics: []demobuild.Diagnostic{{File: "main.go", Line: 1, Message: strings.Repeat("a ", 20000)}}})
	_, cut = demoResultDiagnosticStatus(raw)
	if !cut {
		t.Fatal("status truncation missing")
	}
}

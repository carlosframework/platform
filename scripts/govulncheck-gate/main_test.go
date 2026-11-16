package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The scan below is shaped like real govulncheck v1.8.0 -format json
// output: a config, an SBOM, OSV records, then findings whose first frame
// is the vulnerable symbol (module level: no package; package level: no
// function) and whose last frame is the caller in our code.
const configMsg = `{"config":{"protocol_version":"v1.0.0","scanner_name":"govulncheck","scanner_version":"v1.8.0","go_version":"go1.26.10","scan_level":"symbol","scan_mode":"source"}}` + "\n"

const scanHead = configMsg + `{"SBOM":{"go_version":"go1.26.10","modules":[{"path":"example.com/shop"},{"path":"stdlib","version":"v1.26.10"}],"roots":["example.com/shop/web"]}}
{"progress":{"message":"Checking the code against the vulnerabilities..."}}
`

func osvMsg(id string) string {
	return fmt.Sprintf(`{"osv":{"id":%q,"summary":"summary of %s"}}`+"\n", id, id)
}

func calledMsg(id string) string {
	return fmt.Sprintf(`{"finding":{"osv":%q,"fixed_version":"v1.26.11","trace":[
{"module":"stdlib","version":"v1.26.10","package":"net/http","function":"Read","receiver":"*body","position":{"filename":"src/net/http/transfer.go","line":838}},
{"module":"example.com/shop","package":"example.com/shop/web","function":"Serve","position":{"filename":"web/serve.go","line":12}}]}}`+"\n", id)
}

func requiredMsg(id string) string {
	return fmt.Sprintf(`{"finding":{"osv":%q,"fixed_version":"v0.58.1","trace":[{"module":"golang.org/x/crypto","version":"v0.58.0"}]}}`+"\n", id)
}

func importedMsg(id string) string {
	return fmt.Sprintf(`{"finding":{"osv":%q,"fixed_version":"v0.58.1","trace":[{"module":"golang.org/x/crypto","version":"v0.58.0","package":"golang.org/x/crypto/openpgp"}]}}`+"\n", id)
}

var today = time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)

// gate writes the exceptions and scans to files and runs the gate on them.
func gate(t *testing.T, exceptions string, scans ...string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	exc := filepath.Join(dir, "exceptions.tsv")
	if err := os.WriteFile(exc, []byte(exceptions), 0o644); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for i, s := range scans {
		p := filepath.Join(dir, fmt.Sprintf("scan%d.json", i))
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	var out strings.Builder
	err := run(&out, exc, paths, today)
	return out.String(), err
}

const exc6859 = "# id\texpires\treason\nGO-2026-6859\t2027-01-31\tpinned to go1.26.10 by #897; #904 found it unreachable\n"

func TestUnknownCalledFindingFails(t *testing.T) {
	out, err := gate(t, exc6859, scanHead+osvMsg("GO-2026-6859")+calledMsg("GO-2026-6859")+osvMsg("GO-2026-7000")+calledMsg("GO-2026-7000"))
	if err == nil {
		t.Fatalf("an unlisted called finding passed:\n%s", out)
	}
	if !strings.Contains(out, "FAIL: GO-2026-7000 is called and not in") {
		t.Errorf("no failure line for GO-2026-7000:\n%s", out)
	}
	if !strings.Contains(out, "web/serve.go:12: example.com/shop/web.Serve reaches net/http.(*body).Read") {
		t.Errorf("the call site is not shown:\n%s", out)
	}
	if strings.Contains(out, "FAIL: GO-2026-6859") {
		t.Errorf("the listed finding failed too:\n%s", out)
	}
}

func TestListedCalledFindingPasses(t *testing.T) {
	out, err := gate(t, exc6859, scanHead+osvMsg("GO-2026-6859")+requiredMsg("GO-2026-6859")+calledMsg("GO-2026-6859"))
	if err != nil {
		t.Fatalf("a listed finding failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "excepted until 2027-01-31") {
		t.Errorf("the exception is not reported:\n%s", out)
	}
}

func TestExceptionValidThroughItsExpiryDay(t *testing.T) {
	exc := "GO-2026-6859\t2026-11-16\treason\n"
	if out, err := gate(t, exc, scanHead+calledMsg("GO-2026-6859")); err != nil {
		t.Fatalf("an exception failed on its own expiry day: %v\n%s", err, out)
	}
}

func TestExpiredExceptionFails(t *testing.T) {
	exc := "GO-2026-6859\t2026-11-15\tpinned for now\n"
	out, err := gate(t, exc, scanHead+calledMsg("GO-2026-6859"))
	if err == nil {
		t.Fatalf("an expired exception passed:\n%s", out)
	}
	if !strings.Contains(out, "the exception for GO-2026-6859 expired on 2026-11-15") {
		t.Errorf("no expiry failure:\n%s", out)
	}
}

func TestStaleExceptionFails(t *testing.T) {
	for name, scan := range map[string]string{
		"absent":   scanHead,
		"required": scanHead + requiredMsg("GO-2026-6859"),
		"imported": scanHead + importedMsg("GO-2026-6859"),
	} {
		t.Run(name, func(t *testing.T) {
			out, err := gate(t, exc6859, scan)
			if err == nil {
				t.Fatalf("a stale exception passed:\n%s", out)
			}
			if !strings.Contains(out, "GO-2026-6859 is excepted but no scan calls it any more: remove the exception") {
				t.Errorf("no stale failure:\n%s", out)
			}
		})
	}
}

// An exception is judged against every scan together: it is not stale
// because one module's scan does not call it, if another's does.
func TestExceptionCalledInAnyScanIsNotStale(t *testing.T) {
	out, err := gate(t, exc6859, scanHead+requiredMsg("GO-2026-6859"), scanHead+calledMsg("GO-2026-6859"))
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestUncalledFindingsArePrintedNotFatal(t *testing.T) {
	out, err := gate(t, "", scanHead+osvMsg("GO-2026-5932")+requiredMsg("GO-2026-5932")+osvMsg("GO-2026-5933")+importedMsg("GO-2026-5933"))
	if err != nil {
		t.Fatalf("uncalled findings failed: %v\n%s", err, out)
	}
	for _, want := range []string{
		"GO-2026-5932  required  golang.org/x/crypto@v0.58.0, fixed in v0.58.1",
		"GO-2026-5933  imported  golang.org/x/crypto@v0.58.0",
		"summary of GO-2026-5932",
		"not fatal",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// Only a whole source-mode, symbol-level scan in the protocol v1.8.0
// writes may count: anything else could be "clean" having looked at
// nothing.
func TestNotASourceScanFails(t *testing.T) {
	sbom := strings.TrimPrefix(scanHead, configMsg)
	for name, c := range map[string]struct{ scan, want string }{
		"empty":                    {"", "no config message"},
		"garbage":                  {"not json", "decoding govulncheck output"},
		"package level":            {strings.Replace(scanHead, `"scan_level":"symbol"`, `"scan_level":"package"`, 1), `scan level is "package"`},
		"config only":              {`{"config":{"scan_level":"symbol"}}`, `protocol version is ""`},
		"config only, every field": {configMsg, "no SBOM message"},
		// What govulncheck v1.8.0 -mode query -format json writes: a
		// symbol-level config, no SBOM, OSV records, no calls analysed.
		"query mode":                {strings.Replace(configMsg, `"source"`, `"query"`, 1) + osvMsg("GO-2026-7000"), `scan mode is "query"`},
		"binary mode":               {strings.Replace(scanHead, `"source"`, `"binary"`, 1) + calledMsg("GO-2026-7000"), `scan mode is "binary"`},
		"no protocol version":       {strings.Replace(scanHead, `"protocol_version":"v1.0.0",`, "", 1), `protocol version is ""`},
		"unsupported protocol":      {strings.Replace(scanHead, `"v1.0.0"`, `"v2.0.0"`, 1), `protocol version is "v2.0.0"`},
		"config not first":          {sbom + configMsg, "the first message is not a config"},
		"two configs":               {scanHead + configMsg, "more than one config message"},
		"two SBOMs":                 {scanHead + sbom, "more than one SBOM message"},
		"truncated before the SBOM": {configMsg + `{"progress":{"message":"Scanning your code..."}}` + "\n", "no SBOM message"},
		"SBOM without roots":        {strings.Replace(scanHead, `,"roots":["example.com/shop/web"]`, "", 1), "names no package roots"},
		"SBOM without modules":      {strings.Replace(scanHead, `"modules":[{"path":"example.com/shop"},{"path":"stdlib","version":"v1.26.10"}]`, `"modules":[]`, 1), "names no scanned module"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := gate(t, "", c.scan)
			if err == nil || err == errFindings {
				t.Fatalf("accepted (err %v):\n%s", err, out)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %q does not say %q", err, c.want)
			}
		})
	}
}

// A good scan that satisfies the exception must not cover for a second
// scan that never ran.
func TestValidScanDoesNotMaskAConfigOnlyOne(t *testing.T) {
	out, err := gate(t, exc6859, scanHead+calledMsg("GO-2026-6859"), configMsg)
	if err == nil || err == errFindings {
		t.Fatalf("accepted (err %v):\n%s", err, out)
	}
}

func TestBadExceptionsFileFails(t *testing.T) {
	for name, exc := range map[string]string{
		"two fields": "GO-2026-6859\t2027-01-31\n",
		"bad id":     "CVE-2026-1\t2027-01-31\treason\n",
		"bad date":   "GO-2026-6859\t31/01/2027\treason\n",
		"no reason":  "GO-2026-6859\t2027-01-31\t \n",
		"duplicate":  exc6859 + "GO-2026-6859\t2027-02-28\tagain\n",
	} {
		t.Run(name, func(t *testing.T) {
			if out, err := gate(t, exc, scanHead+calledMsg("GO-2026-6859")); err == nil || err == errFindings {
				t.Fatalf("accepted (err %v):\n%s", err, out)
			}
		})
	}
}

// The checked-in exceptions file must always parse.
func TestRepoExceptionsFileParses(t *testing.T) {
	f, err := os.Open("../../.amadan/govulncheck-exceptions.tsv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := parseExceptions(f); err != nil {
		t.Fatal(err)
	}
}

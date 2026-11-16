// Command govulncheck-gate reads govulncheck's -format json output and
// decides whether CI's 50-govulncheck step passes. govulncheck itself has
// no way to accept a finding, so the exceptions live in a file here
// (.amadan/govulncheck-exceptions.tsv) and this program applies them.
//
// The rules, in order of how often they matter:
//
//   - A finding the code actually calls (govulncheck's symbol level) fails
//     the step unless its OSV id is in the exceptions file.
//   - Findings the code only imports, or only requires through go.mod, are
//     printed and do not fail: govulncheck found no call path to them.
//   - An exception past its expiry date fails, so a "for now" cannot
//     quietly become forever.
//   - An exception that matches no called finding fails too: it is stale
//     and should be removed, so the file cannot rot.
//
// Usage:
//
//	govulncheck-gate -exceptions FILE SCAN.json [SCAN.json ...]
//
// Each SCAN.json is one `govulncheck -format json` run (one per module).
// The findings of all of them are judged together, so an exception is
// stale only when no scan reaches it.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
)

// level is how close govulncheck says the code gets to a vulnerability.
type level int

const (
	levelModule  level = iota + 1 // a required module has it; no import
	levelPackage                  // a vulnerable package is imported; no call
	levelSymbol                   // a vulnerable function is called
)

func (l level) String() string {
	switch l {
	case levelSymbol:
		return "called"
	case levelPackage:
		return "imported"
	default:
		return "required"
	}
}

// exception is one line of the exceptions file.
type exception struct {
	id      string
	expires time.Time // the last day it is valid, inclusive
	reason  string
	line    int
}

var osvID = regexp.MustCompile(`^GO-[0-9]{4}-[0-9]{4,}$`)

// parseExceptions reads the exceptions file: one tab-separated
// "ID<TAB>EXPIRES<TAB>REASON" line per exception, EXPIRES as YYYY-MM-DD.
// Blank lines and lines starting with # are skipped.
func parseExceptions(r io.Reader) ([]exception, error) {
	var out []exception
	seen := map[string]int{}
	sc := bufio.NewScanner(r)
	n := 0
	for sc.Scan() {
		n++
		text := strings.TrimRight(sc.Text(), "\r")
		if strings.TrimSpace(text) == "" || strings.HasPrefix(text, "#") {
			continue
		}
		fields := strings.Split(text, "\t")
		if len(fields) != 3 {
			return nil, fmt.Errorf("line %d: want ID<TAB>EXPIRES<TAB>REASON, got %d field(s)", n, len(fields))
		}
		id, date, reason := strings.TrimSpace(fields[0]), strings.TrimSpace(fields[1]), strings.TrimSpace(fields[2])
		if !osvID.MatchString(id) {
			return nil, fmt.Errorf("line %d: %q is not a Go vulnerability id (GO-YYYY-NNNN)", n, id)
		}
		expires, err := time.Parse(time.DateOnly, date)
		if err != nil {
			return nil, fmt.Errorf("line %d: expiry %q is not YYYY-MM-DD", n, date)
		}
		if reason == "" {
			return nil, fmt.Errorf("line %d: %s has no reason", n, id)
		}
		if prev, ok := seen[id]; ok {
			return nil, fmt.Errorf("line %d: %s is already listed on line %d", n, id, prev)
		}
		seen[id] = n
		out = append(out, exception{id: id, expires: expires, reason: reason, line: n})
	}
	return out, sc.Err()
}

// The parts of govulncheck's JSON protocol (v1.0.0) this program reads.
type message struct {
	Config *struct {
		ProtocolVersion string `json:"protocol_version"`
		ScannerVersion  string `json:"scanner_version"`
		GoVersion       string `json:"go_version"`
		ScanLevel       string `json:"scan_level"`
		ScanMode        string `json:"scan_mode"`
	} `json:"config"`
	SBOM *struct {
		Modules []struct {
			Path string `json:"path"`
		} `json:"modules"`
		Roots []string `json:"roots"`
	} `json:"SBOM"`
	OSV *struct {
		ID      string `json:"id"`
		Summary string `json:"summary"`
	} `json:"osv"`
	Finding *struct {
		OSV          string  `json:"osv"`
		FixedVersion string  `json:"fixed_version"`
		Trace        []frame `json:"trace"`
	} `json:"finding"`
}

type frame struct {
	Module   string `json:"module"`
	Version  string `json:"version"`
	Package  string `json:"package"`
	Function string `json:"function"`
	Receiver string `json:"receiver"`
	Position *struct {
		Filename string `json:"filename"`
		Line     int    `json:"line"`
	} `json:"position"`
}

// symbol renders a frame as pkg.Func or pkg.(*T).Func.
func (f frame) symbol() string {
	if f.Receiver != "" {
		return fmt.Sprintf("%s.(%s).%s", f.Package, f.Receiver, f.Function)
	}
	return f.Package + "." + f.Function
}

// vuln is everything the scans said about one OSV id.
type vuln struct {
	id      string
	summary string
	level   level
	module  string // the vulnerable module, with its version
	fixed   string
	sites   map[string]bool // for called findings: where our code calls in
}

// protocolVersion is the JSON protocol govulncheck v1.8.0 writes. A
// govulncheck that writes another one is a pin bump that must come with a
// look at this program.
const protocolVersion = "v1.0.0"

// readScan adds one govulncheck JSON stream's findings to vulns and
// returns the scanned module's path.
//
// It accepts only what `govulncheck -format json ./...` writes for a
// source scan: one config message first, naming protocolVersion, source
// mode and symbol level, and one SBOM naming the scanned modules and
// package roots. Anything else could pass while having looked at nothing:
// a package- or module-level scan, or query mode (which says "symbol" but
// analyses no calls), reports no calls at all; a stream cut off before
// its SBOM never scanned anything.
//
// The protocol has no end marker, so a stream cut off after the SBOM
// cannot be told from a complete one. govulncheck's exit status catches
// that, which is why the Makefile only runs this after both scans exit 0.
func readScan(r io.Reader, vulns map[string]*vuln) (string, error) {
	dec := json.NewDecoder(r)
	var mod string
	configs, sboms, n := 0, 0, 0
	summaries := map[string]string{}
	for {
		var m message
		err := dec.Decode(&m)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("decoding govulncheck output: %w", err)
		}
		n++
		if n == 1 && m.Config == nil {
			return "", errors.New("the first message is not a config: this is not govulncheck -format json output")
		}
		switch {
		case m.Config != nil:
			configs++
			if configs > 1 {
				return "", errors.New("more than one config message: one scan per file")
			}
			c := m.Config
			if c.ProtocolVersion != protocolVersion {
				return "", fmt.Errorf("protocol version is %q, want %q (the one govulncheck v1.8.0 writes)", c.ProtocolVersion, protocolVersion)
			}
			if c.ScanMode != "source" {
				return "", fmt.Errorf("scan mode is %q, want \"source\" (do not pass -mode to govulncheck)", c.ScanMode)
			}
			if c.ScanLevel != "symbol" {
				return "", fmt.Errorf("scan level is %q, want \"symbol\" (do not pass -scan to govulncheck)", c.ScanLevel)
			}
		case m.SBOM != nil:
			sboms++
			if sboms > 1 {
				return "", errors.New("more than one SBOM message: one scan per file")
			}
			if len(m.SBOM.Modules) == 0 || m.SBOM.Modules[0].Path == "" {
				return "", errors.New("the SBOM names no scanned module")
			}
			if len(m.SBOM.Roots) == 0 {
				return "", errors.New("the SBOM names no package roots: nothing was scanned")
			}
			mod = m.SBOM.Modules[0].Path
		case m.OSV != nil:
			summaries[m.OSV.ID] = m.OSV.Summary
		case m.Finding != nil:
			f := m.Finding
			if len(f.Trace) == 0 {
				return "", fmt.Errorf("finding %s has no trace", f.OSV)
			}
			v := vulns[f.OSV]
			if v == nil {
				top := f.Trace[0]
				v = &vuln{id: f.OSV, module: top.Module, fixed: f.FixedVersion, sites: map[string]bool{}}
				if top.Version != "" {
					v.module += "@" + top.Version
				}
				vulns[f.OSV] = v
			}
			lv := levelModule
			switch top := f.Trace[0]; {
			case top.Function != "":
				lv = levelSymbol
			case top.Package != "":
				lv = levelPackage
			}
			if lv > v.level {
				v.level = lv
			}
			if lv == levelSymbol {
				v.sites[callSite(f.Trace)] = true
			}
		}
	}
	if configs == 0 {
		return "", errors.New("no config message: this is not govulncheck -format json output")
	}
	if sboms == 0 {
		return "", errors.New("no SBOM message: the scan ended before it named what it scanned, or this is not a source scan")
	}
	for id, s := range summaries {
		if v := vulns[id]; v != nil && v.summary == "" {
			v.summary = s
		}
	}
	return mod, nil
}

// callSite describes where a called finding enters from our code: the
// last frame of the trace is ours, the first is the vulnerable symbol.
func callSite(trace []frame) string {
	entry, vuln := trace[len(trace)-1], trace[0]
	where := entry.symbol()
	if entry.Position != nil {
		where = fmt.Sprintf("%s:%d: %s", entry.Position.Filename, entry.Position.Line, where)
	}
	return where + " reaches " + vuln.symbol()
}

// maxSites is how many call sites to print for a finding that fails.
const maxSites = 10

// judge prints a report of vulns against the exceptions to w and returns
// the problems that fail the step (none means green). today is a date in
// UTC; an exception is valid through its expiry date.
func judge(w io.Writer, vulns map[string]*vuln, excs []exception, today time.Time, excFile string) []string {
	byID := map[string]exception{}
	for _, e := range excs {
		byID[e.id] = e
	}
	ids := make([]string, 0, len(vulns))
	for id := range vulns {
		ids = append(ids, id)
	}
	// Called first, then imported, then required; by id within a level.
	sort.Slice(ids, func(i, j int) bool {
		a, b := vulns[ids[i]], vulns[ids[j]]
		if a.level != b.level {
			return a.level > b.level
		}
		return a.id < b.id
	})

	var problems []string
	for _, id := range ids {
		v := vulns[id]
		fmt.Fprintf(w, "%s  %s  %s, fixed in %s\n", v.id, v.level, v.module, orNone(v.fixed))
		if v.summary != "" {
			fmt.Fprintf(w, "    %s\n", v.summary)
		}
		if v.level != levelSymbol {
			fmt.Fprintf(w, "    not fatal: no call path to the vulnerable code\n")
			continue
		}
		e, ok := byID[id]
		if ok {
			fmt.Fprintf(w, "    excepted until %s (%s:%d): %s\n", e.expires.Format(time.DateOnly), excFile, e.line, e.reason)
			continue
		}
		sites := make([]string, 0, len(v.sites))
		for s := range v.sites {
			sites = append(sites, s)
		}
		sort.Strings(sites)
		for i, s := range sites {
			if i == maxSites {
				fmt.Fprintf(w, "    ... and %d more call path(s)\n", len(sites)-maxSites)
				break
			}
			fmt.Fprintf(w, "    %s\n", s)
		}
		problems = append(problems, fmt.Sprintf("%s is called and not in %s: upgrade %s, or add an exception with an expiry and a reason", id, excFile, v.module))
	}

	for _, e := range excs {
		if v := vulns[e.id]; v == nil || v.level != levelSymbol {
			problems = append(problems, fmt.Sprintf("%s:%d: %s is excepted but no scan calls it any more: remove the exception", excFile, e.line, e.id))
		}
		if today.After(e.expires) {
			problems = append(problems, fmt.Sprintf("%s:%d: the exception for %s expired on %s: re-check it, then fix the finding or renew the exception with a new date and reason", excFile, e.line, e.id, e.expires.Format(time.DateOnly)))
		}
	}
	return problems
}

func orNone(s string) string {
	if s == "" {
		return "no release yet"
	}
	return s
}

func main() {
	excFile := flag.String("exceptions", ".amadan/govulncheck-exceptions.tsv", "the exceptions file")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: govulncheck-gate [-exceptions FILE] SCAN.json [SCAN.json ...]")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(os.Stdout, *excFile, flag.Args(), time.Now().UTC()); err != nil {
		fmt.Fprintln(os.Stderr, "govulncheck:", err)
		os.Exit(1)
	}
}

// errFindings is returned when the report itself has listed the problems.
var errFindings = errors.New("failed; see above")

func run(w io.Writer, excFile string, scans []string, now time.Time) error {
	f, err := os.Open(excFile)
	if err != nil {
		return err
	}
	excs, err := parseExceptions(f)
	f.Close()
	if err != nil {
		return fmt.Errorf("%s: %w", excFile, err)
	}

	vulns := map[string]*vuln{}
	var mods []string
	for _, path := range scans {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		mod, err := readScan(f, vulns)
		f.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		mods = append(mods, mod)
	}
	fmt.Fprintf(w, "govulncheck: scanned %s\n", strings.Join(mods, ", "))

	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	problems := judge(w, vulns, excs, today, excFile)
	if len(problems) > 0 {
		fmt.Fprintln(w)
		for _, p := range problems {
			fmt.Fprintln(w, "FAIL:", p)
		}
		return errFindings
	}
	fmt.Fprintf(w, "govulncheck: clean (%d finding(s), none called outside %s)\n", len(vulns), excFile)
	return nil
}

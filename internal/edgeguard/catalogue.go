// Package edgeguard is the edge's catalogue of requests that no real visitor
// makes, and the matcher that recognises them.
//
// The catalogue is a text file embedded in the binary. Every rule matches on
// the structure of the request path (whole segments, an extension on the last
// segment, a whole path or a leading path) or on the start of a query value.
// None of them looks for a word inside a path, because a misfire on a real
// visitor costs more than a missed probe: "/help/vat-in-the-european-union"
// must stay a help page.
package edgeguard

import (
	_ "embed"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/reqrec"
)

// Mode says what the edge does with a request that matched a rule.
type Mode uint8

const (
	// ModeWatch records the match and lets the request through.
	ModeWatch Mode = iota
	// ModeBlock refuses the request.
	ModeBlock
	// ModeBurst counts the match toward a per-client burst limit instead of
	// acting on a single request (an admin page is a normal thing to visit
	// once).
	ModeBurst
)

func (m Mode) String() string {
	switch m {
	case ModeWatch:
		return "watch"
	case ModeBlock:
		return "block"
	case ModeBurst:
		return "burst"
	}
	return "unknown"
}

// Rule is one row of the catalogue. ID is "<tier>.<group>.<name>", for
// example "hard.secrets.env".
type Rule struct {
	ID    string
	Group string
	Tier  reqrec.Tier
	Mode  Mode

	kind    kind
	pattern string
}

// Hit is a rule that matched, with the text that matched it. Fragment is
// only the part the rule matched, in the request's own spelling rather than
// the case-folded text the rules compare: the whole cleaned path for an exact
// rule, the pattern's leading segments for a prefix rule (never what lies
// under them), the run of segments for a segseq rule, the matched segment for
// a segment, segglob or ext rule, ".." for dotdot, and, when FromQuery is
// set, the decoded value of the query parameter called QueryName.
type Hit struct {
	Rule      *Rule
	Fragment  string
	FromQuery bool
	QueryName string
}

type kind uint8

const (
	kindExact kind = iota + 1
	kindPrefix
	kindSegment
	kindSegglob
	kindExt
	kindSegseq
	kindQparam
	kindDotdot
)

var kindNames = map[string]kind{
	"exact":   kindExact,
	"prefix":  kindPrefix,
	"segment": kindSegment,
	"segglob": kindSegglob,
	"ext":     kindExt,
	"segseq":  kindSegseq,
	"qparam":  kindQparam,
	"dotdot":  kindDotdot,
}

var modeNames = map[string]Mode{"watch": ModeWatch, "block": ModeBlock, "burst": ModeBurst}

//go:embed catalogue.txt
var catalogueData []byte

// Version is the catalogue's version. It is bumped whenever a rule is added,
// removed or changed, so a log line can say which catalogue produced it. It
// must equal the "# version N" line in catalogue.txt, and init panics if the
// two disagree, so a rule edit that forgets one of them fails the tests.
const Version = 2

var (
	rules []Rule
	idx   index
)

// BurstRule is the verdict the edge gives a catalogue request from a client
// in a probe-burst cool-down. It is not a catalogue rule: no path matches
// it, because the cool-down is about the client, and the edge decides it
// beside Check rather than through it. It is here so a record or a
// reference code that names it is explained like any other rule (RuleByID,
// RuleByHash). It blocks: a client in a cool-down is refused the catalogue
// paths the app is not known to serve, wherever the cool-down started. It
// watched from release until the calibration review (#491); an app's
// record-only switch still turns it off for that app.
var BurstRule = &Rule{ID: reqrec.BurstRuleID, Group: "probe-burst", Tier: reqrec.TierBurst, Mode: ModeBlock}

var burstRuleHash = reqrec.RuleHash(BurstRule.ID)

func init() {
	rs, v, err := parseCatalogue(catalogueData)
	if err != nil {
		panic(err)
	}
	if v != Version {
		panic(fmt.Sprintf("edgeguard catalogue: catalogue.txt says version %d but Version is %d", v, Version))
	}
	ix, err := buildIndex(rs)
	if err != nil {
		panic(err)
	}
	// A code carries only the rule's hash, so the burst rule's must be its own.
	if i, ok := ix.byHash[burstRuleHash]; ok {
		panic(fmt.Sprintf("edgeguard catalogue: rule %s has the burst rule's hash", rs[i].ID))
	}
	rules, idx = rs, ix
}

// Rules returns the catalogue in file order. The caller may keep and modify
// the slice.
func Rules() []Rule { return slices.Clone(rules) }

// RuleByHash finds the rule whose ID hashes to h under reqrec.RuleHash, which
// is how a reference code names a rule.
func RuleByHash(h uint32) (*Rule, bool) {
	i, ok := idx.byHash[h]
	if !ok {
		if h == burstRuleHash {
			return BurstRule, true
		}
		return nil, false
	}
	return &rules[i], true
}

// RuleByID finds the rule called id, as a request record's "rule" field
// names it. IDs are unique because their hashes are (buildIndex refuses a
// catalogue where two share one), so the hash index answers this too.
func RuleByID(id string) (*Rule, bool) {
	r, ok := RuleByHash(reqrec.RuleHash(id))
	if !ok || r.ID != id {
		return nil, false
	}
	return r, true
}

// parseCatalogue reads the catalogue format: one rule per line with the
// columns "tier group name kind pattern mode", "#" comments, blank lines, and
// a "# version N" comment. It returns the rules in file order and the version.
// Every error names the line that caused it.
func parseCatalogue(data []byte) ([]Rule, int, error) {
	var (
		out        []Rule
		version    int
		haveVer    bool
		seen       = map[string]bool{}
		sawProbe   bool
		lineNumber int
	)
	for _, line := range strings.Split(string(data), "\n") {
		lineNumber++
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		rest, isVersion := strings.CutPrefix(line, "# version ")
		if !haveVer {
			// The version is the first thing in the file, so a catalogue
			// with rules ahead of it, or none, is refused.
			if !isVersion {
				return nil, 0, fmt.Errorf("edgeguard catalogue line %d: the first line must be \"# version N\"", lineNumber)
			}
			n, err := strconv.Atoi(strings.TrimSpace(rest))
			if err != nil || n < 1 {
				return nil, 0, fmt.Errorf("edgeguard catalogue line %d: bad version %q", lineNumber, rest)
			}
			version, haveVer = n, true
			continue
		}
		if isVersion {
			return nil, 0, fmt.Errorf("edgeguard catalogue line %d: a second version line", lineNumber)
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 6 {
			return nil, 0, fmt.Errorf("edgeguard catalogue line %d: want 6 columns (tier group name kind pattern mode), got %d", lineNumber, len(f))
		}
		tierName, group, name, kindName, pattern, modeName := f[0], f[1], f[2], f[3], f[4], f[5]
		var tier reqrec.Tier
		switch tierName {
		case "hard":
			tier = reqrec.TierHard
			if sawProbe {
				return nil, 0, fmt.Errorf("edgeguard catalogue line %d: hard rule after a probe rule (Check relies on hard rules coming first)", lineNumber)
			}
		case "probe":
			tier = reqrec.TierProbe
			sawProbe = true
		default:
			return nil, 0, fmt.Errorf("edgeguard catalogue line %d: unknown tier %q", lineNumber, tierName)
		}
		if !isName(group) || !isName(name) {
			return nil, 0, fmt.Errorf("edgeguard catalogue line %d: group %q and name %q must match [a-z0-9-]+", lineNumber, group, name)
		}
		k, ok := kindNames[kindName]
		if !ok {
			return nil, 0, fmt.Errorf("edgeguard catalogue line %d: unknown kind %q", lineNumber, kindName)
		}
		mode, ok := modeNames[modeName]
		if !ok {
			return nil, 0, fmt.Errorf("edgeguard catalogue line %d: unknown mode %q", lineNumber, modeName)
		}
		if err := checkPattern(k, pattern); err != nil {
			return nil, 0, fmt.Errorf("edgeguard catalogue line %d: %v", lineNumber, err)
		}
		id := tierName + "." + group + "." + name
		if seen[id] {
			return nil, 0, fmt.Errorf("edgeguard catalogue line %d: duplicate rule id %q", lineNumber, id)
		}
		seen[id] = true
		out = append(out, Rule{ID: id, Group: group, Tier: tier, Mode: mode, kind: k, pattern: pattern})
	}
	if !haveVer {
		return nil, 0, fmt.Errorf("edgeguard catalogue line 1: missing \"# version N\" line")
	}
	return out, version, nil
}

func isName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// checkPattern holds a pattern to what its kind can match. The matcher works
// on lower-cased, cleaned paths, so a pattern that could never be equal to
// one is a mistake in the file, not a rule that quietly never fires.
func checkPattern(k kind, p string) error {
	for i := 0; i < len(p); i++ {
		if p[i] >= 'A' && p[i] <= 'Z' {
			return fmt.Errorf("pattern %q must be lower case", p)
		}
	}
	switch k {
	case kindExact, kindPrefix:
		if len(p) < 2 || p[0] != '/' || p[len(p)-1] == '/' {
			return fmt.Errorf("pattern %q must start with / and not end with /", p)
		}
	case kindSegment, kindExt:
		if strings.Contains(p, "/") || p == ".." || p == "." {
			return fmt.Errorf("pattern %q must be a single path segment", p)
		}
	case kindSegglob:
		if strings.Count(p, "*") != 1 || strings.Contains(p, "/") {
			return fmt.Errorf("segglob pattern %q must be one segment holding exactly one *", p)
		}
	case kindSegseq:
		if strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") || !strings.Contains(p, "/") {
			return fmt.Errorf("segseq pattern %q must be two or more segments without a leading or trailing /", p)
		}
	case kindQparam:
		if name, _, ok := strings.Cut(p, "="); !ok || name == "" {
			return fmt.Errorf("qparam pattern %q must be name=valueprefix", p)
		}
	case kindDotdot:
		if p != "-" {
			return fmt.Errorf("dotdot pattern must be -, got %q", p)
		}
	}
	return nil
}

// index is the catalogue arranged for lookup. Every entry holds the rule's
// position in file order, and lists are in ascending position, so the matcher
// can take the earliest hit across all kinds and get what a scan down the
// file would give.
type index struct {
	exact   map[string][]int
	segment map[string][]int
	// prefix is keyed by the pattern's first segment, so a request path
	// needs one map lookup rather than one comparison per prefix rule.
	prefix  map[string][]prefixEntry
	globs   []globEntry
	exts    []extEntry
	segseqs []seqEntry
	qparams []qparamEntry
	dotdots []int

	// minSeg and maxSeg bound the length of any segment rule's pattern, so
	// most segments skip the map lookup.
	minSeg, maxSeg int

	hardEnd int
	byHash  map[uint32]int
}

type prefixEntry struct {
	pattern string
	pos     int
}

type globEntry struct {
	prefix, suffix string
	pos            int
}

type extEntry struct {
	suffix string
	pos    int
}

type seqEntry struct {
	segs string
	pos  int
}

type qparamEntry struct {
	name, nameEq, valuePrefix string
	pos                       int
}

func buildIndex(rs []Rule) (index, error) {
	ix := index{
		exact:   map[string][]int{},
		segment: map[string][]int{},
		prefix:  map[string][]prefixEntry{},
		byHash:  map[uint32]int{},
		minSeg:  1 << 30,
	}
	for i := range rs {
		r := &rs[i]
		if r.Tier == reqrec.TierHard {
			ix.hardEnd = i + 1
		}
		h := reqrec.RuleHash(r.ID)
		if other, dup := ix.byHash[h]; dup {
			return index{}, fmt.Errorf("edgeguard catalogue: %q and %q share rule hash %08x", r.ID, rs[other].ID, h)
		}
		ix.byHash[h] = i
		switch r.kind {
		case kindExact:
			ix.exact[r.pattern] = append(ix.exact[r.pattern], i)
		case kindPrefix:
			first, _, _ := strings.Cut(r.pattern[1:], "/")
			ix.prefix[first] = append(ix.prefix[first], prefixEntry{r.pattern, i})
		case kindSegment:
			ix.segment[r.pattern] = append(ix.segment[r.pattern], i)
			ix.minSeg = min(ix.minSeg, len(r.pattern))
			ix.maxSeg = max(ix.maxSeg, len(r.pattern))
		case kindSegglob:
			pre, suf, _ := strings.Cut(r.pattern, "*")
			ix.globs = append(ix.globs, globEntry{pre, suf, i})
		case kindExt:
			ix.exts = append(ix.exts, extEntry{r.pattern, i})
		case kindSegseq:
			ix.segseqs = append(ix.segseqs, seqEntry{r.pattern, i})
		case kindQparam:
			name, val, _ := strings.Cut(r.pattern, "=")
			ix.qparams = append(ix.qparams, qparamEntry{name, name + "=", val, i})
		case kindDotdot:
			ix.dotdots = append(ix.dotdots, i)
		}
	}
	return ix, nil
}

package provision

// census-propose (#369): the root-read census (TestPlan14RootReadCensus)
// fails on any change to a unit it tracks or to an envelope. This file
// classifies each discrepancy, writes the overlay that closes it (rows,
// @legacy fingerprints, envelope re-pins, the seal, the chain manifest
// line), and the card an independent reviewer reads to approve or reject
// it. Since Paul's ruling on #280 (2026-10-26) that is every class: a
// changed unit keeps its disposition, a new unit is frozen accepted-legacy,
// a unit that stopped reading is retired while it reads nothing, and the
// reviewer, not the census owner, decides each.
//
//	make census-card                               print the card; writes nothing
//	make census-propose NAME=<branch> CLAIMS=<file> write the overlay and the card
//
// CLAIMS has one line per changed unit, "<file>:<unit>\t<what changed>".
// Rows carry rev3=census-ruling-<NAME> from the start: approval happens
// before the merge, so there is no PROPOSED row to flip afterwards.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// Change classes. The last four get a new disposition (censusNewDisposition).
const (
	censusBody     = "body"     // digest moved, the same reads (offsets aside)
	censusSites    = "sites"    // more or fewer reads of kinds the unit already makes
	censusEnvelope = "envelope" // a package's source fingerprint moved
	censusRemoved  = "removed"  // a unit's declaration, or an envelope's directory, gone from the tree
	censusLeft     = "left"     // a unit or directory still in the tree that root no longer reaches (C2)
	censusReads    = "reads"    // a kind of read the unit did not make before
	censusNew      = "new"      // an unclassified unit: written frozen accepted-legacy
	censusQuiet    = "quiet"    // still declared and reads nothing now, or a directory still there with no scanned source
	censusOther    = "other"    // a census discrepancy no change above explains
)

// censusNewDisposition: the classes for which census-propose writes a
// disposition rather than keeping one: a new kind of read (a registry
// reader that starts opening files is not the unit that was classified), a
// new unit, a unit still declared that stopped reading, and anything else
// the census reports. Since Paul's ruling on #280 (2026-10-26) the
// independent reviewer decides these too; nothing goes to the census owner.
func censusNewDisposition(class string) bool {
	return class == censusReads || class == censusNew || class == censusQuiet || class == censusOther
}

type censusChange struct {
	Key, Class string
	Before     classifiedRootRead // the inventory's row; zero for a new unit
	After      rootReadEntry      // the scan's; zero for a removed unit
	// An envelope's fingerprints.
	OldHash, NewHash string
}

// kindCounts is a unit's read sites without their offsets.
func kindCounts(kinds string) map[string]int {
	m := map[string]int{}
	if kinds == "" {
		return m
	}
	for _, k := range strings.Split(kinds, ",") {
		name, _, _ := strings.Cut(k, "@")
		m[name]++
	}
	return m
}

// kindDiff says how a unit's read sites changed: "+registry:Socket",
// "-file:Open ×2", or "unchanged (N)".
func kindDiff(before, after string) string {
	b, a := kindCounts(before), kindCounts(after)
	names := map[string]bool{}
	for k := range b {
		names[k] = true
	}
	for k := range a {
		names[k] = true
	}
	var sorted []string
	for k := range names {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	var parts []string
	for _, k := range sorted {
		d := a[k] - b[k]
		sign := "+"
		if d < 0 {
			sign, d = "-", -d
		}
		switch {
		case d == 1:
			parts = append(parts, sign+k)
		case d > 1:
			parts = append(parts, fmt.Sprintf("%s%s ×%d", sign, k, d))
		}
	}
	if len(parts) == 0 {
		n := 0
		for _, c := range a {
			n += c
		}
		return fmt.Sprintf("unchanged (%d)", n)
	}
	return strings.Join(parts, ", ")
}

func sameKinds(before, after string) bool {
	return kindDiff(before, after) == kindDiff(after, after)
}

// newKinds reports whether after reads a kind before did not.
func newKinds(before, after string) bool {
	b := kindCounts(before)
	for k := range kindCounts(after) {
		if b[k] == 0 {
			return true
		}
	}
	return false
}

// classifyRootReads names every discrepancy the census would report under
// seal, one change per unit or envelope. A discrepancy no unit or envelope
// change accounts for (a removed declaration back in the tree, the seal
// itself, the scanner's field list) is an "other" decision carrying the
// census's own message, so the card never shows less than the census does
// (Astra review, census-approvals P2).
func classifyRootReads(got rootReadScan, inv rootReadInventory, seal string) []censusChange {
	var cs []censusChange
	seen := map[string]bool{}
	for _, g := range got.Entries {
		key := g.File + ":" + g.Unit
		seen[key] = true
		w, ok := inv.Entries[key]
		switch {
		case !ok:
			cs = append(cs, censusChange{Key: key, Class: censusNew, After: g})
		case w.Kinds == g.Kinds && w.Digest == g.Digest && declarationHolds(got, inv, key):
		case sameKinds(w.Kinds, g.Kinds):
			cs = append(cs, censusChange{Key: key, Class: censusBody, Before: w, After: g})
		case newKinds(w.Kinds, g.Kinds):
			cs = append(cs, censusChange{Key: key, Class: censusReads, Before: w, After: g})
		default:
			cs = append(cs, censusChange{Key: key, Class: censusSites, Before: w, After: g})
		}
	}
	for key, w := range inv.Entries {
		if seen[key] {
			continue
		}
		decl, declared := got.Declarations[key]
		switch {
		case w.Class != "legacy" && w.Kinds == "" && declared && decl == w.Digest:
			// Declared, reads nothing, unchanged: not a discrepancy.
		case w.Class != "legacy" && w.Kinds == "" && declared:
			cs = append(cs, censusChange{Key: key, Class: censusBody, Before: w, After: rootReadEntry{File: w.File, Unit: w.Unit, Digest: decl}})
		case declared:
			cs = append(cs, censusChange{Key: key, Class: censusQuiet, Before: w, After: rootReadEntry{File: w.File, Unit: w.Unit, Digest: decl}})
		case got.Outside[key]:
			// Still declared, but no longer in the root binary's source (C2).
			cs = append(cs, censusChange{Key: key, Class: censusLeft, Before: w})
		case got.Files[w.File] || got.absent(w.File):
			// The scan proves the declaration gone, and every site with it:
			// its file was read without it, or the file is gone by Lstat.
			cs = append(cs, censusChange{Key: key, Class: censusRemoved, Before: w})
		default:
			// Not declared, but its file's path is a symlink or behind one,
			// or otherwise unproven: not a deletion the scan can vouch for.
			cs = append(cs, censusChange{Key: key, Class: censusQuiet, Before: w, After: rootReadEntry{File: w.File, Unit: w.Unit}})
		}
	}
	for dir, hash := range got.Coverage {
		if inv.Coverage[dir] != hash {
			cs = append(cs, censusChange{Key: dir, Class: censusEnvelope, OldHash: inv.Coverage[dir], NewHash: hash})
		}
	}
	for dir, hash := range inv.Coverage {
		if _, ok := got.Coverage[dir]; !ok {
			class := censusRemoved
			switch {
			case got.absent(dir):
			case got.Outside != nil:
				// A scoped scan: the directory is there, root reaches none of it.
				class = censusLeft
			default:
				class = censusQuiet
			}
			cs = append(cs, censusChange{Key: dir, Class: class, OldHash: hash})
		}
	}
	keys := map[string]bool{}
	for _, c := range cs {
		keys[c.Key] = true
	}
	for _, msg := range censusDiscrepancies(got, inv, seal) {
		explained := false
		for key := range keys {
			if censusNames(msg, key) {
				explained = true
				break
			}
		}
		if !explained {
			cs = append(cs, censusChange{Key: msg, Class: censusOther})
		}
	}
	sort.Slice(cs, func(i, j int) bool {
		if cs[i].Class != cs[j].Class {
			return cs[i].Class < cs[j].Class
		}
		return cs[i].Key < cs[j].Key
	})
	return cs
}

// censusNames reports whether a census message names key whole: keys may
// contain spaces ("file.go:type T"), and an envelope's directory is a
// prefix of its units' keys, so the key must be bounded by a space before
// it and a space, a semicolon or the end after it (Astra round 2).
func censusNames(msg, key string) bool {
	for i := 0; ; {
		j := strings.Index(msg[i:], " "+key)
		if j < 0 {
			return false
		}
		end := i + j + 1 + len(key)
		if end == len(msg) || msg[end] == ' ' || msg[end] == ';' {
			return true
		}
		i += j + 1
	}
}

// declarationHolds is checkRootReadDeclarations's test for one unit.
func declarationHolds(got rootReadScan, inv rootReadInventory, key string) bool {
	frozen, ok := inv.Frozen[key]
	if !ok {
		return true
	}
	cur := inv.Entries[key]
	if cur.Class == "legacy" {
		return got.Declarations[key] == frozen.Digest && rootReadLegacyFingerprint(cur) == rootReadLegacyFingerprint(frozen)
	}
	return got.Declarations[key] == cur.Digest
}

type rootReadProposal struct {
	Overlay, Seal, Card string
}

var censusName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// proposeRootReads writes the overlay that closes every change in the scan,
// re-freezing each changed unit at the disposition it already has with its
// claim appended, under census-ruling-<name>. A removed unit loses its row
// (@remove) and, if frozen, has its declaration retired (@removed, with the
// absent mark rootReadAbsentRemoval checks); a removed directory has its
// envelope retired (@coverage <dir> -). Every other class gets a row too
// (Paul's ruling on #280, 2026-10-26, censusNewDisposition): the reviewer
// decides them all. It refuses a change with no claim and a claim for no
// change (a removed or left unit's claim is optional), and checks its own
// work: loaded onto a copy of inv, the overlay must leave the census clean.
func proposeRootReads(got rootReadScan, inv rootReadInventory, seal, name string, claims map[string]string) (rootReadProposal, error) {
	if !censusName.MatchString(name) {
		return rootReadProposal{}, fmt.Errorf("census name %q: want lower-case letters, digits and dashes", name)
	}
	cs := classifyRootReads(got, inv, seal)
	if len(cs) == 0 {
		return rootReadProposal{}, fmt.Errorf("nothing to propose: the census is clean")
	}
	// units need a claim; optional holds the changes whose claim may be
	// left out (a unit deleted, gone out of scope or behind a symlink).
	units, optional := map[string]bool{}, map[string]bool{}
	for _, c := range cs {
		switch {
		case c.OldHash != "" || c.Class == censusEnvelope || c.Class == censusOther:
		case c.Class == censusRemoved || c.Class == censusLeft || (c.Class == censusQuiet && c.After.Digest == ""):
			optional[c.Key] = true
		default:
			units[c.Key] = true
		}
	}
	for key := range units {
		if strings.TrimSpace(claims[key]) == "" {
			return rootReadProposal{}, fmt.Errorf("no claim for %s: say what changed in the CLAIMS file", key)
		}
	}
	for key, claim := range claims {
		if !units[key] && !optional[key] {
			return rootReadProposal{}, fmt.Errorf("claim for %s: not a change the census sees", key)
		}
		if strings.ContainsAny(claim, "\t\n\r") {
			return rootReadProposal{}, fmt.Errorf("claim for %s: a tab or newline would break the row", key)
		}
	}
	movedFrom, movedTo, err := censusMoves(cs, claims, inv.Frozen)
	if err != nil {
		return rootReadProposal{}, err
	}

	ruling := "census-ruling-" + name
	var frozen, plain, gone, cover []string
	counts := map[string]int{}
	for _, c := range cs {
		counts[c.Class]++
		if c.Class == censusEnvelope {
			cover = append(cover, "@coverage\t"+c.Key+"\t"+c.NewHash)
			continue
		}
		if c.Class == censusRemoved && c.OldHash != "" {
			cover = append(cover, "@coverage\t"+c.Key+"\t-")
			continue
		}
		if (c.Class == censusLeft || c.Class == censusQuiet) && c.OldHash != "" {
			cover = append(cover, "@coverage\t"+c.Key+"\t"+censusLeftMark)
			continue
		}
		if c.Class == censusOther {
			// The one other the tool can close: the registry schema.
			if c.Key == "changed registry schema" {
				cover = append(cover, "@fields\t"+strings.Join(got.Fields, ","))
			}
			continue
		}
		claim := strings.TrimSpace(claims[c.Key])
		if src, moved := movedFrom[c.Key]; moved {
			// A unit moved whole: it keeps the removed unit's disposition
			// and basis, re-frozen with the claim as a body change is.
			e := classifiedRootRead{rootReadEntry: c.After, Class: src.Before.Class, Task: src.Before.Task, Basis: src.Before.Basis + ";rev3=" + ruling + ";basis=" + claim}
			row := strings.Join([]string{e.File, e.Unit, e.Class, e.Task, e.Basis, e.Kinds, e.Digest}, "\t")
			if e.Class == "legacy" {
				frozen = append(frozen, "@legacy\t"+rootReadLegacyFingerprint(e)+"\t"+row)
			}
			plain = append(plain, row)
			continue
		}
		if c.Class == censusNew {
			e := classifiedRootRead{rootReadEntry: c.After, Class: "legacy", Task: "accepted-legacy", Basis: "accepted-legacy;rev3=" + ruling + ";basis=" + claim}
			row := strings.Join([]string{e.File, e.Unit, e.Class, e.Task, e.Basis, e.Kinds, e.Digest}, "\t")
			frozen = append(frozen, "@legacy\t"+rootReadLegacyFingerprint(e)+"\t"+row)
			plain = append(plain, row)
			continue
		}
		if c.Class == censusQuiet && c.After.Digest != "" {
			b := c.Before
			if b.Class != "legacy" {
				// Still declared, reads nothing: the row stays, with no sites.
				row := strings.Join([]string{b.File, b.Unit, b.Class, b.Task, b.Basis + ";rev3=" + ruling + ";basis=" + claim, "", c.After.Digest}, "\t")
				plain = append(plain, row)
				continue
			}
			// A frozen unit that reads nothing now is retired while it
			// reads nothing (census ruling zddr3's H3 retirement).
			gone = append(gone, "@remove\t"+b.File+"\t"+b.Unit)
			if _, isFrozen := inv.Frozen[c.Key]; isFrozen && inv.Removed[c.Key] == "" {
				gone = append(gone, "@removed\t"+b.File+"\t"+b.Unit+"\tH3\t"+ruling+";basis="+claim)
			}
			continue
		}
		if c.Class == censusRemoved || c.Class == censusLeft || c.Class == censusQuiet {
			b := c.Before
			gone = append(gone, "@remove\t"+b.File+"\t"+b.Unit)
			if _, isFrozen := inv.Frozen[c.Key]; isFrozen && inv.Removed[c.Key] == "" {
				owner := "H3"
				if rootReadKeptTask(b.Task) {
					owner = b.Task
				}
				claim := strings.TrimSpace(claims[c.Key])
				mark := censusAbsentMark
				if c.Class == censusLeft || c.Class == censusQuiet {
					mark = censusLeftMark
					if claim == "" {
						claim = "left scope: still declared, no longer in the root binary"
					}
				}
				if to := movedTo[c.Key]; claim == "" && to != "" {
					claim = "moved to " + to + ", not deleted: its disposition and basis go with it (see that unit)"
				}
				if claim == "" {
					claim = "deleted: declaration and sites absent from the tree"
				}
				gone = append(gone, "@removed\t"+b.File+"\t"+b.Unit+"\t"+owner+"\t"+ruling+";"+mark+";basis="+claim)
			}
			continue
		}
		e := classifiedRootRead{rootReadEntry: c.After, Class: c.Before.Class, Task: c.Before.Task, Basis: c.Before.Basis + ";rev3=" + ruling + ";basis=" + claim}
		row := strings.Join([]string{e.File, e.Unit, e.Class, e.Task, e.Basis, e.Kinds, e.Digest}, "\t")
		if e.Class == "legacy" {
			frozen = append(frozen, "@legacy\t"+rootReadLegacyFingerprint(e)+"\t"+row)
		}
		plain = append(plain, row)
	}
	header := []string{
		fmt.Sprintf("# Census overlay %s, "+censusProposeMark+". %s, approved on #280 before the merge; the approval card is docs/superpowers/notes/census-proposal-%s.md.", name, ruling, name),
		fmt.Sprintf("# %d body, %d sites, %d envelope: each changed unit re-frozen at its existing disposition with its claim appended.", counts[censusBody], counts[censusSites], counts[censusEnvelope]),
	}
	if counts[censusRemoved] > 0 {
		header = append(header, fmt.Sprintf("# %d removed: each unit's declaration, or each envelope's directory, is absent from the scanned tree, so its row goes, a frozen declaration is retired as absent, and an envelope is retired.", counts[censusRemoved]))
	}
	if n := counts[censusReads] + counts[censusNew] + counts[censusQuiet] + counts[censusOther]; n > 0 {
		header = append(header, fmt.Sprintf("# %d new dispositions: %d reads re-frozen at their disposition with the claim, %d new units frozen accepted-legacy, %d quiet units retired while they read nothing, %d other.", n, counts[censusReads], counts[censusNew], counts[censusQuiet], counts[censusOther]))
	}
	if counts[censusLeft] > 0 {
		header = append(header, fmt.Sprintf("# %d left scope: still in the tree, no longer in the root binary, so its row goes, a frozen declaration is retired while it stays out, and an envelope leaves.", counts[censusLeft]))
	}
	if len(movedFrom) > 0 {
		header = append(header, fmt.Sprintf("# %d moved: each of those new units names the removed unit it moved from, and carries that unit's disposition and basis with the claim appended; the removed unit is retired as absent.", len(movedFrom)))
	}
	lines := append(append(append(append(header, frozen...), plain...), gone...), cover...)
	overlay := strings.Join(lines, "\n") + "\n"

	after := cloneRootReadInventory(inv)
	f, err := os.CreateTemp("", "census-overlay-*.tsv")
	if err != nil {
		return rootReadProposal{}, err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(overlay); err != nil {
		f.Close()
		return rootReadProposal{}, err
	}
	if err := f.Close(); err != nil {
		return rootReadProposal{}, err
	}
	if err := loadRootReadInventory(f.Name(), &after, true); err != nil {
		return rootReadProposal{}, fmt.Errorf("the overlay does not load: %w", err)
	}
	newSeal := rootReadLegacySeal(after)
	if errs := censusDiscrepancies(got, after, newSeal); len(errs) != 0 {
		return rootReadProposal{}, fmt.Errorf("the overlay leaves discrepancies: %s", strings.Join(errs, "; "))
	}
	return rootReadProposal{Overlay: overlay, Seal: newSeal, Card: rootReadCard(name, cs, claims, seal, newSeal)}, nil
}

// censusMovedFrom starts the claim of a new unit that is another unit moved
// whole: "moved from <file>:<unit>; <what changed>". The census keys a unit
// by file and name, so a rename or a move to another file is a removal and
// a new unit to it; this claim records them as one transfer, the new unit
// carrying the removed one's disposition and basis (AGENTS.md, "Getting a
// change approved").
const censusMovedFrom = "moved from "

// censusMoveSource is the unit a claim says its unit moved from, "" when
// it names none.
func censusMoveSource(claim string) string {
	rest, ok := strings.CutPrefix(strings.TrimSpace(claim), censusMovedFrom)
	if !ok {
		return ""
	}
	key, _, _ := strings.Cut(rest, ";")
	return strings.TrimSpace(key)
}

// censusMoves pairs each new unit whose claim names a unit it moved from
// with that unit's change: from maps the new unit's key to the removed
// unit's change, to the removed unit's key to the new unit's. It refuses a
// move from anything but a unit this card removes, one unit moved to two,
// and a move from anything but a frozen legacy unit: an authority unit's
// disposition comes with obligations keyed to its name (J4's production
// caller check follows the old key only), so moving one is not this
// form's to record. frozen is the inventory's frozen declarations; nil
// (the dry-run card, which only displays) skips that one check, never the
// class check.
func censusMoves(cs []censusChange, claims map[string]string, frozen map[string]classifiedRootRead) (from map[string]censusChange, to map[string]string, err error) {
	removed := map[string]censusChange{}
	for _, c := range cs {
		if c.Class == censusRemoved && c.OldHash == "" {
			removed[c.Key] = c
		}
	}
	from, to = map[string]censusChange{}, map[string]string{}
	for _, c := range cs {
		if c.Class != censusNew {
			continue
		}
		src := censusMoveSource(claims[c.Key])
		if src == "" {
			continue
		}
		r, ok := removed[src]
		if !ok {
			return nil, nil, fmt.Errorf("claim for %s: moved from %s, which is not a removed unit on this card", c.Key, src)
		}
		_, isFrozen := frozen[src]
		if r.Before.Class != "legacy" || (frozen != nil && !isFrozen) {
			return nil, nil, fmt.Errorf("claim for %s: moved from %s (%s, task %s): only a frozen legacy unit can be recorded as moved; any other is a removal and a new unit, decided apart", c.Key, src, r.Before.Class, r.Before.Task)
		}
		if prev, dup := to[src]; dup {
			return nil, nil, fmt.Errorf("%s moved to two units, %s and %s: a move carries one unit's disposition to one unit", src, prev, c.Key)
		}
		from[c.Key], to[src] = r, c.Key
	}
	return from, to, nil
}

func censusDiscrepancies(got rootReadScan, inv rootReadInventory, seal string) []string {
	errs := append(compareRootReads(got, inv), checkRootReadLegacy(inv, seal)...)
	return append(errs, checkRootReadDeclarations(got, inv)...)
}

// rootReadCard is what the reviewer reads to approve the change (AGENTS.md,
// The census): someone other than the author, because the classes count
// kinds of read, not where a read points. newSeal is empty for a dry run
// (make census-card).
func rootReadCard(name string, cs []censusChange, claims map[string]string, seal, newSeal string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Census approval: %s\n\n", name)
	// A dry run may show a card whose claims a proposal would refuse; its
	// moves are then left out.
	movedFrom, movedTo, err := censusMoves(cs, claims, nil)
	if err != nil {
		movedFrom, movedTo = nil, nil
	}
	var decisions []censusChange
	var envelopes, retired, leftDirs []string
	var units, removed, left []censusChange
	for _, c := range cs {
		switch {
		case censusNewDisposition(c.Class):
			decisions = append(decisions, c)
		case c.Class == censusEnvelope:
			envelopes = append(envelopes, "`"+c.Key+"`")
		case c.Class == censusRemoved && c.OldHash != "":
			retired = append(retired, "`"+c.Key+"`")
		case c.Class == censusRemoved:
			removed = append(removed, c)
		case c.Class == censusLeft && c.OldHash != "":
			leftDirs = append(leftDirs, "`"+c.Key+"`")
		case c.Class == censusLeft:
			left = append(left, c)
		default:
			units = append(units, c)
		}
	}
	switch {
	case len(cs) == 0:
		fmt.Fprintf(&b, "Nothing to approve: the census is clean (seal `%s`).\n", seal)
		return b.String()
	default:
		fmt.Fprintf(&b, "Ruling `census-ruling-%s`. The independent reviewer approves or rejects every change below, %d with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).\n\n", name, len(decisions))
	}
	if len(units) > 0 {
		b.WriteString("| unit | change | read sites | what changed |\n|---|---|---|---|\n")
		for _, c := range units {
			claim := strings.TrimSpace(claims[c.Key])
			if claim == "" {
				claim = "(no claim yet)"
			}
			fmt.Fprintf(&b, "| `%s` `%s` | %s | %s | %s |\n", c.After.File, c.After.Unit, c.Class, kindDiff(c.Before.Kinds, c.After.Kinds), claim)
		}
		b.WriteString("\n")
	}
	if len(envelopes) > 0 {
		fmt.Fprintf(&b, "Envelopes re-pinned: %s.\n\n", strings.Join(envelopes, ", "))
	}
	if len(removed) > 0 {
		b.WriteString("Removed units: the scan finds neither the declaration nor any of its sites.\n\n| unit | recorded disposition | basis | what changed |\n|---|---|---|---|\n")
		for _, c := range removed {
			claim := strings.TrimSpace(claims[c.Key])
			if to := movedTo[c.Key]; to != "" && !strings.HasPrefix(claim, "moved to ") {
				moved := "moved to `" + to + "`, carrying this disposition and basis"
				if claim != "" {
					moved += "; " + claim
				}
				claim = moved
			}
			if claim == "" {
				claim = "deleted"
			}
			fmt.Fprintf(&b, "| `%s` `%s` | %s, task %s | %s | %s |\n", c.Before.File, c.Before.Unit, c.Before.Class, c.Before.Task, c.Before.Basis, claim)
		}
		b.WriteString("\n")
	}
	if len(retired) > 0 {
		fmt.Fprintf(&b, "Envelopes retired: %s. Each directory is gone from the tree.\n\n", strings.Join(retired, ", "))
	}
	if len(left) > 0 {
		b.WriteString("Left the census's scope: still declared, no longer in the root binary's source.\n\n| unit | recorded disposition | basis | what changed |\n|---|---|---|---|\n")
		for _, c := range left {
			claim := strings.TrimSpace(claims[c.Key])
			if claim == "" {
				claim = "no longer in the root binary"
			}
			fmt.Fprintf(&b, "| `%s` `%s` | %s, task %s | %s | %s |\n", c.Before.File, c.Before.Unit, c.Before.Class, c.Before.Task, c.Before.Basis, claim)
		}
		b.WriteString("\n")
	}
	if len(leftDirs) > 0 {
		fmt.Fprintf(&b, "Envelopes that left the census's scope: %s. Root reaches nothing in each directory now.\n\n", strings.Join(leftDirs, ", "))
	}
	if len(units) > 0 || len(envelopes) > 0 || len(removed) > 0 || len(retired) > 0 || len(left) > 0 || len(leftDirs) > 0 {
		b.WriteString(censusReviewQuestion)
	}
	if len(removed) > 0 || len(retired) > 0 {
		b.WriteString(censusRemovalQuestion)
	}
	if len(left) > 0 || len(leftDirs) > 0 {
		b.WriteString(censusLeftQuestion)
	}
	if len(units) > 0 {
		b.WriteString("Recorded dispositions, which each change must still satisfy:\n\n")
		for _, c := range units {
			fmt.Fprintf(&b, "- `%s` `%s`: %s, task %s. Basis: %s\n", c.Before.File, c.Before.Unit, c.Before.Class, c.Before.Task, c.Before.Basis)
		}
		b.WriteString("\n")
	}
	if len(decisions) > 0 {
		b.WriteString("New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:\n\n")
		for _, c := range decisions {
			detail := ""
			switch c.Class {
			case censusNew:
				if src, moved := movedFrom[c.Key]; moved {
					s := src.Before
					detail = fmt.Sprintf(": moved from `%s`, carrying its disposition: %s, task %s, basis %s; read sites against it: %s", src.Key, s.Class, s.Task, s.Basis, kindDiff(s.Kinds, c.After.Kinds))
					break
				}
				detail = ": reads " + kindDiff("", c.After.Kinds) + "; written legacy, accepted-legacy, frozen"
			case censusReads:
				detail = ": " + kindDiff(c.Before.Kinds, c.After.Kinds) + "; keeps " + c.Before.Class + ", task " + c.Before.Task
			case censusQuiet:
				detail = ": reads nothing now; retired while it reads nothing (or its row keeps no sites)"
			case censusOther:
				detail = ": closed only if it is the registry schema (re-pinned)"
			}
			fmt.Fprintf(&b, "- %s `%s`%s\n", c.Class, c.Key, detail)
		}
		b.WriteString("\n")
	}
	if newSeal != "" {
		fmt.Fprintf(&b, "Seal: `%s` → `%s`.\n\nOverlay: `internal/provision/testdata/%s`, appended to `%s`.\n", seal, newSeal, rootReadOverlayFile(name), rootReadChainManifest)
	} else {
		fmt.Fprintf(&b, "Seal now: `%s`. Dry run: nothing written.\n", seal)
	}
	return b.String()
}

// censusReviewQuestion is what the independent reviewer answers for the
// approvals on a card (AGENTS.md, The census).
const censusReviewQuestion = "Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.\n\n"

// censusRemovalQuestion is what the reviewer answers for removed units and
// retired envelopes on a card: a deletion cannot add a read, but code can
// move, and a check root relied on can go with the code that held it.
const censusRemovalQuestion = "A removed unit's recorded disposition and basis are in its table above. For a removed unit or a retired envelope, confirm from the diff that the code is deleted and not moved: a read that moved shows on this card as a change to the unit that took it, and a unit moved whole shows as a new unit, a decision. Reject if a check, refusal or validation that root relies on goes with the deleted code and its callers' changes on this card do not account for that.\n\n"

// censusLeftQuestion is what the reviewer answers for a unit or directory
// that left the census's scope (C2): the root binary no longer holds it,
// which can only take code away from root.
const censusLeftQuestion = "A unit or directory that left the census's scope is still in the tree, but the root binary no longer links or builds it: its package left `go list -deps .` for linux on amd64 and arm64, or a build tag took its file out. Confirm from the diff that the import or build tag that held it changed in code on this card. Reject if root may still run it, or if a check root relied on went with it.\n\n"

// censusLeftMark follows the ruling in the basis of an @removed row
// census-propose writes for a unit that left scope, and is the hash of an
// envelope that left: "@coverage <dir> left".
const censusLeftMark = "left"

// rootReadLeftRemoval reports whether a removal is one census-propose wrote
// for a unit that left scope: basis census-ruling-<name>;left[;...]. It
// holds while the unit stays out of scope; a later row that classifies the
// unit again re-admits it.
func rootReadLeftRemoval(removal string) bool {
	_, basis, _ := strings.Cut(removal, ";")
	ruling, rest, ok := strings.Cut(basis, ";")
	if !ok || !strings.HasPrefix(ruling, "census-ruling-") || !censusName.MatchString(strings.TrimPrefix(ruling, "census-ruling-")) {
		return false
	}
	return rest == censusLeftMark || strings.HasPrefix(rest, censusLeftMark+";")
}

// censusAbsentMark follows the ruling in the basis of an @removed row
// census-propose writes: the declaration must stay out of the tree
// (rootReadAbsentRemoval).
const censusAbsentMark = "absent"

// rootReadAbsentRemoval reports whether a removal (owner;basis, as
// inv.Removed holds it) is one census-propose wrote for a deleted unit:
// basis census-ruling-<name>;absent[;...]. Such a removal holds only while
// the scan finds no declaration, unlike the H3 retirement of a unit still
// declared that reads nothing (census ruling zddr3).
func rootReadAbsentRemoval(removal string) bool {
	_, basis, _ := strings.Cut(removal, ";")
	ruling, rest, ok := strings.Cut(basis, ";")
	if !ok || !strings.HasPrefix(ruling, "census-ruling-") || !censusName.MatchString(strings.TrimPrefix(ruling, "census-ruling-")) {
		return false
	}
	return rest == censusAbsentMark || strings.HasPrefix(rest, censusAbsentMark+";")
}

// censusProposeMark is in the first line of every overlay census-propose
// writes: a re-run replaces only a file that carries it.
const censusProposeMark = "written by census-propose (#369)"

func rootReadOverlayFile(name string) string { return "plan14-root-reads-" + name + ".tsv" }

func cloneRootReadInventory(inv rootReadInventory) rootReadInventory {
	out := rootReadInventory{Fields: inv.Fields}
	out.Entries = cloneMap(inv.Entries)
	out.Frozen = cloneMap(inv.Frozen)
	out.Removed = cloneMap(inv.Removed)
	out.Coverage = cloneMap(inv.Coverage)
	out.Retired = cloneMap(inv.Retired)
	out.Legacy = cloneMap(inv.Legacy)
	return out
}

func cloneMap[V any](m map[string]V) map[string]V {
	if m == nil {
		return nil
	}
	out := make(map[string]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// readCensusClaims reads a CLAIMS file: "<file>:<unit>\t<what changed>"
// per line, blank lines and # comments ignored.
func readCensusClaims(path string) (map[string]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	claims := map[string]string{}
	for i, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, claim, ok := strings.Cut(line, "\t")
		if !ok || !strings.Contains(key, ":") || strings.TrimSpace(claim) == "" {
			return nil, fmt.Errorf("%s:%d: want <file>:<unit><TAB><what changed>", path, i+1)
		}
		if _, dup := claims[key]; dup {
			return nil, fmt.Errorf("%s:%d: a second claim for %s", path, i+1, key)
		}
		claims[key] = claim
	}
	return claims, nil
}

const (
	censusCardStart = "--- census card ---"
	censusCardEnd   = "--- end census card ---"
)

// TestPlan14RootReadCensusPropose is census-propose and census-card (see
// the Makefile). It does nothing unless one of them asked.
func TestPlan14RootReadCensusPropose(t *testing.T) {
	name, dry := os.Getenv("CARLOS_CENSUS_PROPOSE"), os.Getenv("CARLOS_CENSUS_CARD") != ""
	if name == "" && !dry {
		t.Skip("run by make census-card and make census-propose")
	}
	root := censusRoot(t)
	// A re-run (the code changed again) proposes against the chain before
	// its own overlay, which must still be the manifest's last; nothing is
	// changed on disk until the new proposal is built and checked.
	before := ""
	if !dry {
		if !censusName.MatchString(name) {
			t.Fatalf("census name %q: want lower-case letters, digits and dashes", name)
		}
		before = rootReadOverlayFile(name)
	}
	got, err := rootReadScopedShared(root)
	if err != nil {
		t.Fatal(err)
	}
	inv, seal := rootReadChainBefore(t, root, before)
	claims := map[string]string{}
	if path := os.Getenv("CARLOS_CENSUS_CLAIMS"); path != "" {
		if claims, err = readCensusClaims(path); err != nil {
			t.Fatal(err)
		}
	}
	if dry {
		if name == "" {
			name = "<name>"
		}
		fmt.Printf("%s\n%s%s\n", censusCardStart, rootReadCard(name, classifyRootReads(got, inv, seal), claims, seal, ""), censusCardEnd)
		return
	}
	p, err := proposeRootReads(got, inv, seal, name, claims)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeRootReadProposal(root, name, p); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("%s\n%s%s\n", censusCardStart, p.Card, censusCardEnd)
}

// writeRootReadProposal writes a checked proposal: the overlay, its line
// at the end of the chain manifest (replacing its own line on a re-run)
// and the approval card. It refuses, writing nothing, to replace an
// overlay census-propose did not write, or one that is not the manifest's
// last.
func writeRootReadProposal(root, name string, p rootReadProposal) error {
	file := rootReadOverlayFile(name)
	overlay := filepath.Join(root, "internal/provision/testdata", file)
	if raw, err := os.ReadFile(overlay); err == nil {
		first, _, _ := strings.Cut(string(raw), "\n")
		if !strings.Contains(first, censusProposeMark) {
			return fmt.Errorf("%s exists and census-propose did not write it: propose under a new name", file)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	manifest := filepath.Join(root, rootReadChainManifest)
	raw, err := os.ReadFile(manifest)
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	links, err := readRootReadChainManifest(manifest)
	if err != nil {
		return err
	}
	for i, l := range links {
		if l.File != file {
			continue
		}
		if i != len(links)-1 || lines[len(lines)-1] != l.File+"\t"+l.Seal {
			return fmt.Errorf("%s is not the last overlay in %s: propose under a new name", file, rootReadChainManifest)
		}
		lines = lines[:len(lines)-1]
	}
	lines = append(lines, file+"\t"+p.Seal)
	note := filepath.Join(root, "docs/superpowers/notes", "census-proposal-"+name+".md")
	// Every file is written beside its target first and renamed only once
	// all three are on disk, the manifest last, so a failed write leaves
	// the previous proposal whole (Astra round 2). A rename failing between
	// the others is not rolled back (Astra round 3, declined): the files
	// are a working tree's, the census fails on any mismatch, and a re-run
	// recovers, since the manifest still ends in this name's line.
	writes := []struct{ path, text string }{
		{overlay, p.Overlay},
		{note, p.Card},
		{manifest, strings.Join(lines, "\n") + "\n"},
	}
	var temps []string
	defer func() {
		for _, tmp := range temps {
			os.Remove(tmp)
		}
	}()
	for _, w := range writes {
		f, err := os.CreateTemp(filepath.Dir(w.path), "."+filepath.Base(w.path)+".*")
		if err != nil {
			return err
		}
		temps = append(temps, f.Name())
		if _, err := f.WriteString(w.text); err != nil {
			f.Close()
			return err
		}
		if err := f.Chmod(0o644); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	for i, w := range writes {
		if err := os.Rename(temps[i], w.path); err != nil {
			return err
		}
	}
	return nil
}

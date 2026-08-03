// Adopt-pass advisories: warnings about registry rows whose claims
// disagree with what systemd is actually running. Advisory only — the
// pass never mutates a route to "fix" it; the operator decides (see
// platform issue #14 for the kass incident that motivated this).
package host

import (
	"bytes"
	"log"
	"os/exec"
	"os/user"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/caps"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// warnBackingMismatch reports hosts whose route claims exec backing
// ("") while a carlos-app@<host> unit is actively running — the state
// where release adoption still works but config sync silently skips the
// route. unitsActive answers for ALL candidates in one probe (one
// systemctl invocation, not one per route). Returns the warned hosts;
// the caller logs them.
func warnBackingMismatch(routes []registry.Route, unitsActive func(hosts []string) map[string]bool) []string {
	var candidates []string
	for _, rt := range routes {
		if rt.Kind != "instance" || rt.Platform || rt.Backing == registry.BackingUnit {
			continue
		}
		candidates = append(candidates, rt.Host)
	}
	if len(candidates) == 0 {
		return nil
	}
	active := unitsActive(candidates)
	var warned []string
	for _, h := range candidates {
		if active[h] {
			warned = append(warned, h)
		}
	}
	return warned
}

// unitsAreActive: the real batched systemd probe. `systemctl is-active`
// prints one state line per named unit, positionally, and exits non-zero
// when ANY unit is not active — the exit code is meaningless for a batch,
// so only stdout is read.
func unitsAreActive(hosts []string) map[string]bool {
	args := []string{"is-active"}
	for _, h := range hosts {
		args = append(args, "carlos-app@"+h+".service")
	}
	out, _ := exec.Command("systemctl", args...).Output()
	return parseIsActiveBatch(out, hosts)
}

// parseIsActiveBatch maps `systemctl is-active` stdout onto hosts
// positionally (named distinctly from probes.go's single-unit parseIsActive,
// whose tri-state *bool shape this is not). A mismatched line count cannot
// be attributed positionally — a short batch would misattribute "active" to
// the wrong host, and the resulting warning tells an operator to delete the
// wrong host's decrypted secrets file. No warnings beats wrong warnings, so
// a length mismatch returns an empty map.
func parseIsActiveBatch(out []byte, hosts []string) map[string]bool {
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(lines) != len(hosts) {
		return map[string]bool{}
	}
	active := make(map[string]bool, len(hosts))
	for i, h := range hosts {
		switch strings.TrimSpace(lines[i]) {
		case "active", "reloading":
			active[h] = true
		}
	}
	return active
}

// adviseBackingMismatches runs the advisory against live systemd and
// logs each finding — called from RunAdopt, root-side, where systemctl
// is reachable and the hourly log is read.
func adviseBackingMismatches(routes []registry.Route) {
	for _, h := range warnBackingMismatch(routes, unitsAreActive) {
		log.Printf("adopt: route %s claims exec backing but carlos-app@%s is ACTIVE — stamp backing='unit' (see platform issue #14), then remove the stray /data/%s.config.env the exec loop materialized — the unit reads /etc/carlos/apps instead", h, h, h)
	}
}

// imdsAddr is the link-local metadata address every cloud instance role is
// reached through, and the thing the box's nftables gate is keyed on. A rule
// that does not name it is not part of that gate (a box can have plenty of
// other skuid rules), so it is the scope of the parse below as well as a
// string in the printed command.
const imdsAddr = "169.254.169.254"

// adviseHostRoleGateMissing: the app holds the host_role grant, so it runs as
// the static user carlos-<app> — but that uid is not in this box's IMDS
// nftables gate, and the observed failure mode of that gap is SILENCE, not an
// error (keymail's rehearsal finding F1: the restore came up empty and
// served). So it is named every pass for as long as the gap exists.
//
// The platform NEVER writes the firewall rule. The firewall is operator
// territory; this prints the exact command and stops there (spec §4b, §5a).
//
// Two seams, two distinct claims, deliberately not folded together:
//
//   - uidOf answers whether the static user EXISTS on this box at all. It is
//     also the quiet gate on the whole advisory: converge creates that user
//     when it first materializes host_role, so a user that does not resolve
//     means nothing is running under it yet and there is nothing for the gate
//     to be missing. Advising then would be an hourly line about a uid that
//     does not exist.
//   - gateUIDs answers (uids, ok). ok == false is "I could not read a gate",
//     which is NOT the same claim as "the uid is absent from the gate" and
//     gets its own line, because acting on the wrong one of those two sends
//     an operator to edit a firewall that is fine.
//
// A route whose grants column does not parse is skipped in silence here:
// buildPlans already says so once, naming the row and the fix, and repeating
// it in a second voice would double every line of an already-broken row.
func adviseHostRoleGateMissing(routes []registry.Route, uidOf func(user string) (int, bool), gateUIDs func() (map[int]bool, bool)) {
	var cands []registry.Route
	for _, rt := range routes {
		// Only a route that can actually materialize host_role: the same
		// predicate the converge passes use. A grant on a route that cannot
		// materialize is `carlos route -grant`'s problem (grantRail refuses
		// it), not the firewall's.
		if !release.CapabilityRoute(rt) {
			continue
		}
		g, err := caps.ParseGrants(rt.Caps)
		if err != nil || !g.HostRole {
			continue
		}
		cands = append(cands, rt)
	}
	if len(cands) == 0 {
		return // no candidates, no `nft` invocation at all
	}
	uids, ok := gateUIDs() // ONE read of the ruleset for the whole pass
	for _, rt := range cands {
		u := caps.AppUser(rt.App)
		uid, exists := uidOf(u)
		if !exists {
			continue
		}
		if !ok {
			log.Printf("adopt: %s holds the host_role grant on %s but this box's IMDS gate could not be read (nft absent, unreadable, or carrying no rule naming %s) — confirm by hand that the uid is allowed (see the app-capabilities design §4b)", u, rt.Host, imdsAddr)
			continue
		}
		if !uids[uid] {
			log.Printf("adopt: %s (uid %d) holds the host_role grant on %s but is not in this box's IMDS gate — its AWS clients will be starved SILENTLY; add it: nft add rule inet filter output ip daddr %s skuid %d accept  (and add the uid to harden-host.sh so a re-run does not strip it)", u, uid, rt.Host, imdsAddr, uid)
		}
	}
}

// lookupUID resolves a system user to its numeric uid — the same account the
// converge pass creates for a host_role app, looked up the same way
// caps.Ops.ensureUser proves its own useradd resolved.
func lookupUID(name string) (int, bool) {
	u, err := user.Lookup(name)
	if err != nil {
		return 0, false
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return 0, false
	}
	return uid, true
}

// nftGateUIDs is the real read of the box's IMDS gate: the OS glue half of
// the parseNftSkuids split, exactly as unitsAreActive is to parseIsActiveBatch.
//
// `-n` is load-bearing, not tidiness: it makes nft print uids numerically, so
// the parse never has to resolve a printed account NAME back to a number and
// can never mistake one for the other.
//
// ok is false when nft cannot run (absent binary, not root, no ruleset) AND
// when the ruleset carries no rule naming the metadata address at all — a box
// with no IMDS gate is one this advisory cannot make the "uid is missing"
// claim about, and saying "could not read a gate" of it is the honest answer
// rather than telling an operator to add a rule to a firewall that gates
// nothing.
func nftGateUIDs() (map[int]bool, bool) {
	out, err := exec.Command("nft", "-n", "list", "ruleset").Output()
	if err != nil || !bytes.Contains(out, []byte(imdsAddr)) {
		return nil, false
	}
	return parseNftSkuids(out), true
}

// parseNftSkuids reads the uids allowed to reach the metadata address out of
// `nft -n list ruleset` output.
//
// Scoped to lines naming imdsAddr on purpose: a box has other skuid rules
// (SSH, a backup agent), and counting those would report a gate that allows
// uids it does not allow — the fail-OPEN direction, where this advisory goes
// quiet about a starvation it should be shouting about.
//
// Both spellings nft prints are read: `skuid 998` and the set form
// `skuid { 998, 999 }`. Negated and range matches (`skuid != 0`,
// `skuid 100-200`) are deliberately not interpreted — neither is an
// allowlist of one uid, and guessing at one would be the fail-open direction
// again; an unparsed rule simply leaves the uid looking absent, which at
// worst produces one advisory line an operator can dismiss.
func parseNftSkuids(out []byte) map[int]bool {
	uids := map[int]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		if !strings.Contains(line, imdsAddr) {
			continue
		}
		fields := strings.Fields(line)
		for i := 0; i < len(fields); i++ {
			if fields[i] != "skuid" || i+1 >= len(fields) {
				continue
			}
			if fields[i+1] == "{" {
				j := i + 2
				for ; j < len(fields) && fields[j] != "}"; j++ {
					addUID(uids, fields[j])
				}
				i = j
				continue
			}
			addUID(uids, fields[i+1])
			i++
		}
	}
	return uids
}

// addUID records one uid token, tolerating the punctuation nft's set syntax
// carries ("998," inside braces) and ignoring anything that is not a plain
// non-negative number.
func addUID(uids map[int]bool, tok string) {
	tok = strings.Trim(tok, `",;{}`)
	n, err := strconv.Atoi(tok)
	if err != nil || n < 0 {
		return
	}
	uids[n] = true
}

// Bake windows — ported from Eleven bake.go, intact.
//
// The supply-chain bake window: beta and stable subscribers don't install a
// release the moment it appears — the box waits until the release has sat at
// the channel head for a while first, so a compromised release that gets
// caught and pulled back never reaches them. The clock is THIS BOX's own
// observation ("when did I first see this version at this channel head"),
// never a manifest timestamp: an attacker holding the signing key controls
// every timestamp in the feed and would simply backdate one, but cannot
// backdate what the box already saw.
//
// canary/* has no window — it IS the operator's own deploy path (`ship &&
// promote`). beta's 24h absorbs the caught-within-a-day mass of real
// supply-chain incidents; stable's 72h additionally spans a weekend, so a
// Friday-night malicious publish is seen by a human on Monday with margin to
// pull it back.
//
// There is deliberately NO publisher-side bypass ("critical fix, skip the
// hold") — that flag is the first thing an attacker sets. The bypass is
// local and explicit (the ignore parameter of Hold), which needs root on the
// box.
package release

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DefaultHolds is the default bake window per channel; per-deployment
// overrides come from host config as a replacement map passed by the caller.
var DefaultHolds = map[string]time.Duration{
	"canary/*": 0,
	"beta":     24 * time.Hour,
	"stable":   72 * time.Hour,
}

// HoldFor resolves a channel's bake window: an exact entry wins, then a
// "<head>/*" wildcard for two-segment channels (canary/<branch>), and an
// unknown channel gets the longest standard window — fail closed, never
// zero, for a channel nobody configured.
func HoldFor(holds map[string]time.Duration, channel string) time.Duration {
	if d, ok := holds[channel]; ok {
		return d
	}
	if i := strings.Index(channel, "/"); i >= 0 {
		if d, ok := holds[channel[:i]+"/*"]; ok {
			return d
		}
	}
	return 72 * time.Hour
}

// FirstSeenPath is where a box persists its bake clock, under its opt dir.
func FirstSeenPath(optDir string) string {
	return filepath.Join(optDir, "channel-first-seen.json")
}

// firstSeenKeep bounds each channel's history. Past heads are kept (not just
// the current one) so a pull-back to a previously-seen version is immediately
// eligible — evacuating a bad release must never itself sit in a bake window.
const firstSeenKeep = 12

// FirstSeen is the bake clock: for each account/app/channel, when this box
// first observed each version at its head.
type FirstSeen struct {
	// Jitter desynchronises a fleet of boxes: each waits hold*(1+Jitter), so
	// boxes don't all install in the same hour and the earliest become
	// canaries for the rest. Minted once per box, in [0, 0.25).
	Jitter float64 `json:"jitter"`
	// Channels is keyed "<account>/<app>/<channel>" -> version -> first-seen
	// time. Pre-accounts clocks have bare "<app>/<channel>" keys; see
	// channelClockKey.
	Channels map[string]map[string]time.Time `json:"channels"`

	path string // where Save persists; set by LoadFirstSeen
}

// channelClockKey identifies one channel head's clock. The ACCOUNT is part of
// it because app names are unique per account, not globally: without it, one
// account's 72h stable observation would satisfy another account's
// identically-named app on the same box, silently skipping the supply-chain
// window that is the entire point of this file.
//
// The ops account keeps the pre-accounts key shape ("<app>/<channel>"), so
// every existing box's observations carry across an upgrade. Restarting them
// would freeze the whole fleet for 72h on the day this ships, which is a
// worse failure than the one it would be protecting against. That shape is
// injective on its own: an app name can never contain "/", so the first
// segment is always the app and the rest is always the channel.
//
// Everyone else is joined with clockSep, NOT "/" — channels may contain a
// "/" (canary/<branch>), so "/" between segments would make ops app "kass" on
// channel "canary/x" collide with account "kass", app "canary", channel "x",
// and one account's observation would satisfy another's window. clockSep
// cannot appear in a sqid, an app name or a channel segment, so the split is
// unambiguous — and because it can never appear in an ops key either, the two
// shapes cannot collide with each other.
func channelClockKey(acct, app, channel string) string {
	if acct == "" || acct == OpsAccount {
		return app + "/" + channel
	}
	return acct + clockSep + app + clockSep + channel
}

// clockSep separates the bake clock's key segments. "|" is outside every
// character class the platform allows in a sqid (lowercase letters), an app
// name (appRe) or a channel segment (channelSegRe).
const clockSep = "|"

// LoadFirstSeen reads the bake clock from path. A missing or corrupt file is
// an empty clock — every head then bakes from "now", which fails closed (a
// wiped clock delays updates; it never lets one through early).
func LoadFirstSeen(path string) *FirstSeen {
	st := &FirstSeen{path: path}
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, st)
	}
	if st.Channels == nil {
		st.Channels = map[string]map[string]time.Time{}
	}
	if st.Jitter < 0 || st.Jitter >= 0.25 {
		st.Jitter = 0
	}
	return st
}

// LoadFirstSeenMigrating reads the bake clock from path, reaching back to
// legacyPath for its CONTENT when path does not exist yet — the one-time
// migration off /opt/carlos (issue #13: the sandboxed edge cannot write the
// version store, and must not be able to; the clock belongs in the data
// dir). Save always writes path. The legacy file is never written or
// deleted: an older binary still running against it keeps a working clock,
// and this binary simply stops advancing it.
func LoadFirstSeenMigrating(path, legacyPath string) *FirstSeen {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		st := LoadFirstSeen(legacyPath)
		st.path = path
		return st
	}
	return LoadFirstSeen(path)
}

// Observe records a channel head this box hasn't seen at that head before.
// Returns whether anything changed (the caller persists via Save). Never
// call it on a pointer that failed verification — the clock only ever ticks
// for signed feeds. An already-known version's timestamp is NEVER touched:
// that preserved first sighting is exactly what makes a pointer moved BACK
// to a previously-seen version (rollback, evacuation) immediately eligible.
func (st *FirstSeen) Observe(acct, app, channel, version string, now time.Time) bool {
	changed := false
	if st.Jitter == 0 && len(st.Channels) == 0 {
		// A fresh box mints its jitter once, alongside its first observation.
		st.Jitter = rand.Float64() * 0.25
		changed = true
	}
	key := channelClockKey(acct, app, channel)
	seen := st.Channels[key]
	if seen == nil {
		seen = map[string]time.Time{}
		st.Channels[key] = seen
	}
	if _, ok := seen[version]; !ok {
		seen[version] = now.UTC().Truncate(time.Second)
		changed = true
	}
	// Prune oldest entries beyond the cap — the just-recorded head is the
	// newest, so it always survives.
	for len(seen) > firstSeenKeep {
		oldest, at := "", time.Time{}
		for v, t := range seen {
			if oldest == "" || t.Before(at) {
				oldest, at = v, t
			}
		}
		delete(seen, oldest)
	}
	return changed
}

// Save persists the clock back to the path it was loaded from.
func (st *FirstSeen) Save() error {
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(st.path, append(raw, '\n'), 0o644)
}

// EligibleAt is the moment a version first seen at a channel head may be
// installed: firstSeen + hold*(1+jitter). ok=false when the version has no
// record at this channel's head — brand new, so not eligible (callers that
// Observe first make that unreachable; a status read that doesn't tick the
// clock can legitimately see it).
func (st *FirstSeen) EligibleAt(acct, app, channel, version string, holds map[string]time.Duration) (time.Time, bool) {
	seen, ok := st.Channels[channelClockKey(acct, app, channel)][version]
	if !ok {
		return time.Time{}, false
	}
	d := HoldFor(holds, channel)
	if d == 0 {
		return seen, true
	}
	return seen.Add(time.Duration(float64(d) * (1 + st.Jitter))), true
}

// Hold returns a non-empty human reason while a channel head must not yet be
// installed on this box, "" once it may be. ignore is the local, root-only
// override — deliberately never a publisher-side flag.
func Hold(st *FirstSeen, acct, app, channel, version string, holds map[string]time.Duration, ignore bool, now time.Time) string {
	if ignore {
		return ""
	}
	at, ok := st.EligibleAt(acct, app, channel, version, holds)
	if !ok {
		// Fail closed: no record means no clock has run, so nothing installs.
		return "in its supply-chain bake window (clock starts this pass)"
	}
	if now.Before(at) {
		return fmt.Sprintf("in its supply-chain bake window until %s", at.UTC().Format("2006-01-02 15:04 MST"))
	}
	return ""
}

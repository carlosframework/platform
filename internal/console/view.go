// The derived read-model: what a signed-in owner sees. Assembled fresh per
// page from the platform's two sources of truth — the host registry (routes)
// and the deployment bucket (signed channel pointers) — and never written
// back: slice 1 of the console is read-only against platform state.
package console

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// AppView is everything the console shows about one app.
type AppView struct {
	App      string
	Routes   []RouteView
	Domains  []DomainView
	Channels []ChannelView
	Canaries []CanaryView
	// Ladder is the four rungs with what sits on each (ladder.go) — the same
	// channels and routes as the fields above, arranged as the pipeline they
	// actually are rather than as two alphabetical lists.
	Ladder []LadderRung
	// RouteAccount is the account the app's ROUTES say it belongs to, when
	// that disagrees with the account whose page this is; "" when they agree
	// or there are no routes. It is the half-migrated state — see
	// AccountMismatch.
	RouteAccount string
}

// AccountMismatch reports the half-migrated state that would otherwise be
// silent: `carlos accounts migrate` re-stamped this app's routes onto another
// account, and `console migrate-app` was never run, so the console promotes
// into one account's bucket keys while every host reads another's. A promote
// then flashes "Promoted" and deploys nothing, forever, with no error
// anywhere. The page has to say so.
func (v AppView) AccountMismatch() bool { return v.RouteAccount != "" }

// DomainView is one row of the app page's Domains table — the product
// surface for what routes always were. Unknowns stay empty strings here and
// render as the em-dash convention; Guidance is non-empty ONLY for a custom
// domain that isn't pointing at this deployment yet.
type DomainView struct {
	Domain, Type, DNS, TLS string
	Guidance               string
}

// domainView folds one registry route into its Domains row. edgeIPs is the
// console's PLATFORM_EDGE_IPS (nil = unknown; guidance then names "this
// deployment's edge IP" rather than inventing an address).
func domainView(rt registry.Route, edgeIPs []string) DomainView {
	typ := "custom"
	if rt.Platform {
		typ = "platform"
	}
	// Canary labeling is preserved: a canary follower's row says so, right
	// in its type cell, whichever type it is.
	if strings.HasPrefix(rt.Channel, "canary/") {
		typ += " · " + rt.Channel
	}
	// TLS: the route's status is the issuance signal (issuing/ready/failed);
	// a known cert expiry adds the renew-by date.
	tls := rt.Status
	if tls == "" {
		tls = "ready" // registry contract: empty status means ready
	}
	if rt.CertExpiresAt > 0 {
		tls += " · renews " + time.Unix(rt.CertExpiresAt, 0).UTC().Format("2006-01-02")
	}
	dv := DomainView{Domain: rt.Host, Type: typ, DNS: rt.DNSStatus, TLS: tls}
	// Guidance only for custom + non-pointing: platform domains are ours to
	// fix, and a pointing custom domain needs no pointing instructions.
	if !rt.Platform && rt.DNSStatus != "pointing" {
		target := "this deployment's edge IP"
		if len(edgeIPs) > 0 {
			target = strings.Join(edgeIPs, ", ")
		}
		dv.Guidance = "Point an A record for " + rt.Host + " at " + target + ". Checks run every few minutes."
	}
	return dv
}

// CanaryView is one canary on the app page: a canary/<name> channel plus
// the hosts (routes) currently following it. A canary with no hosts is a
// pointer waiting for a route — real, serving nothing yet.
type CanaryView struct {
	Name       string // the short name: "rc" for channel canary/rc
	Channel    string // the full channel name
	Version    string
	PromotedAt time.Time
	Hosts      []string
	// Err mirrors ChannelView.Err: an unreadable pointer is one bad row.
	Err string
}

// RouteView is one row of the routes table.
type RouteView struct {
	Host, Kind, Status, Version, Channel string
	Hibernate                            bool
	// Account is what the ROUTE says its account is (release.RouteAccount:
	// the stamped account, or the ops account when unstamped). Routes are
	// grouped by app NAME here, and app names are unique per account rather
	// than globally (Store.AppAccounts) — so a view's Routes can legitimately
	// contain another account's routes, and anything drawing a tenant
	// boundary off this list must compare this field against the account
	// being viewed. See handleApp's owner-metrics allowlist.
	Account string
	// Environment is the named config bundle this route is wired to — ""
	// means the app's default bundle alone (registry.Route's own
	// convention; see internal/appconfig.LoadMerged). Rendered as "default"
	// rather than left blank, in ladder.html.
	Environment string
	// Caps is the operator-granted capability tokens for this route on this
	// box (registry.Route.Caps: "" = nothing granted), rendered human-legible
	// ("host-role, port:25" rather than the storage column's "host-role,port:25").
	// Read-only: grants are written by `carlos route -grant/-revoke` on the
	// box, never from the console (spec §7 "nothing here touches the
	// console's gates" — this adds no route, no handler, no write path).
	//
	// Blank on any route whose Account is not the account being viewed: see
	// Assemble's byApp comment. Routes are grouped by app NAME, so this slice
	// can hold another tenant's rows, and a grant is the one field here that
	// names privileged ports and box authority.
	Caps string
}

// humanizeCaps renders a registry.Route.Caps column for a person: the
// storage shape is comma-separated with no spaces (caps.Grants.String()'s
// canonical form, chosen so a re-grant of the same set writes the same
// bytes); a reader gets "host-role, port:25" instead.
func humanizeCaps(caps string) string {
	if caps == "" {
		return ""
	}
	return strings.Join(strings.Split(caps, ","), ", ")
}

// ChannelView is one row of the channels table.
type ChannelView struct {
	Name, Version string
	PromotedAt    time.Time
	// BakedUntil is zero when the channel is live. Otherwise it is
	// PromotedAt + the channel's DEFAULT hold (release.DefaultHolds) — an
	// APPROXIMATION the UI labels "bakes until ~": the authoritative bake
	// clock is each box's own first-seen record (release/bake.go), which the
	// console cannot see, and per-deployment hold overrides are not read here.
	BakedUntil time.Time
	// HasHistory is whether the pointer records previous versions — i.e.
	// whether a rollback has somewhere to go.
	HasHistory bool
	// Actor is who promoted the version this channel now holds, and Hotfix
	// whether they bypassed the ladder to do it — both read from the
	// pointer's own signed audit trail. Actor is "" for every pointer written
	// before the trail existed, which is most of the live fleet: that is
	// missing information, not an error, and the page says so.
	Actor  string
	Hotfix bool
	// Err degrades a missing or invalid channel pointer to one row's error
	// text instead of a failed page.
	Err string
}

// VersionView is one shipped release on the app page.
type VersionView struct {
	Version, Kind, BuiltAt string
	// Err degrades an unreadable manifest to one row's error text.
	Err string
}

// registry.Registry has no Close, so opening per page would leak a handle
// each request; one cached handle per path instead. Freshness is not
// sacrificed: Registry.List reads over a fresh connection every call.
var (
	regMu    sync.Mutex
	regCache = map[string]*registry.Registry{}
)

func openRegistry(path string) (*registry.Registry, error) {
	regMu.Lock()
	defer regMu.Unlock()
	if r, ok := regCache[path]; ok {
		return r, nil
	}
	r, err := registry.Open(path)
	if err != nil {
		return nil, err
	}
	regCache[path] = r
	return r, nil
}

// Assemble builds the view for the given (owned) apps: routes from the
// registry at regPath, channels from the release store s verified against
// pub, Domains rows with guidance targeting edgeIPs (nil = unknown). Every
// app in apps gets an AppView, even an empty one; per-channel failures
// degrade to ChannelView.Err.
func Assemble(regPath string, s release.Store, pub ed25519.PublicKey, acct string, apps []string, edgeIPs []string) ([]AppView, error) {
	ctx := context.Background()
	reg, err := openRegistry(regPath)
	if err != nil {
		return nil, err
	}
	routes, err := reg.List()
	if err != nil {
		return nil, err
	}
	// byApp is keyed on app NAME with no account filter, so two accounts that
	// happen to name an app the same way share these buckets — pre-existing
	// (Host/Version/Channel/Status already cross that boundary, which is why
	// the RouteAccount mismatch machinery below exists) and gated: the app
	// page runs session → membership → HasAppIn → byte-identical 404 before
	// reaching here, so this is not a non-member leak. Recorded because the
	// blast radius grew rather than the gate weakening (2026-08-02 review,
	// MINOR 8): the Environment chip now shows one tenant's bundle NAMES to
	// the other, and prodWiredCanaryHosts' stable-environment set reads
	// across the same boundary, so one tenant's stable route can make
	// another's canary badge prod-wired. Capabilities joined that list
	// (2026-08-03 review, I4): Caps is the ladder's "granted: host-role,
	// port:25" line, which says which privileged ports and which box
	// authority an operator has handed one tenant's route — the most
	// sensitive thing this bleed has carried so far. The fix is at this
	// source — filter by release.RouteAccount(rt) == acct — not further
	// downstream.
	//
	// That whole-view filter stays a separate change, because it also decides
	// what the half-migrated AccountMismatch banner reads from. Until then,
	// Caps ALONE is scoped here, at the one place a RouteView is built: a
	// route belonging to another account arrives with Caps blank, so the
	// ladder renders no granted line for it (ladder.go copies this field
	// verbatim, and `{{if .Caps}}` in ladder.html renders nothing for ""),
	// while every other cross-account field keeps behaving exactly as it did.
	// Scoping it HERE rather than in handleApp is not a style choice: Ladder
	// is assembled inside this function, so a post-Assemble blank in the
	// handler would leave every LadderRoute's copy untouched — which is the
	// only place Caps renders at all.
	byApp := map[string][]RouteView{}
	domainsByApp := map[string][]DomainView{}
	// What the ROUTES say each app's account is. A disagreement with the
	// account being viewed is the half-migrated state (see AccountMismatch);
	// platform-minted routes are excluded because they are aliases that
	// reconciliation re-stamps on its own schedule, so a lagging one is noise
	// rather than a stuck deploy.
	routeAccount := map[string]string{}
	for _, rt := range routes {
		ch := rt.Channel
		if ch == "" {
			ch = "stable" // registry contract: empty channel means stable
		}
		if rt.App != "" && !rt.Platform {
			if a := release.RouteAccount(rt); routeAccount[rt.App] == "" {
				routeAccount[rt.App] = a
			}
		}
		rtAcct := release.RouteAccount(rt)
		// The scoped guard described above: grants render only on rows the
		// viewing account owns. Fails closed — a route whose stamped account
		// disagrees with the account being viewed (the half-migrated state)
		// shows no grants rather than someone else's.
		capsFor := ""
		if rtAcct == acct {
			capsFor = humanizeCaps(rt.Caps)
		}
		byApp[rt.App] = append(byApp[rt.App], RouteView{
			Host: rt.Host, Kind: rt.Kind, Status: rt.Status,
			Version: rt.Version, Channel: ch, Hibernate: rt.Hibernate,
			Account:     rtAcct,
			Environment: rt.Environment,
			Caps:        capsFor,
		})
		domainsByApp[rt.App] = append(domainsByApp[rt.App], domainView(rt, edgeIPs))
	}
	now := time.Now()
	sorted := append([]string(nil), apps...)
	sort.Strings(sorted)
	var out []AppView
	seen := map[string]bool{}
	for _, app := range sorted {
		if app == "" || seen[app] {
			continue
		}
		seen[app] = true
		channels := assembleChannels(ctx, s, pub, acct, app, now)
		mismatch := ""
		if ra := routeAccount[app]; ra != "" && ra != acct {
			mismatch = ra
		}
		out = append(out, AppView{
			App:          app,
			Routes:       byApp[app], // List orders by host already
			Domains:      domainsByApp[app],
			Channels:     channels,
			Canaries:     assembleCanaries(channels, byApp[app]),
			Ladder:       assembleLadder(channels, byApp[app], now),
			RouteAccount: mismatch,
		})
	}
	return out, nil
}

// assembleCanaries derives the canary list: every canary/* channel, with the
// hosts whose routes follow it.
func assembleCanaries(channels []ChannelView, routes []RouteView) []CanaryView {
	var out []CanaryView
	for _, ch := range channels {
		if !strings.HasPrefix(ch.Name, "canary/") {
			continue
		}
		cv := CanaryView{
			Name:       strings.TrimPrefix(ch.Name, "canary/"),
			Channel:    ch.Name,
			Version:    ch.Version,
			PromotedAt: ch.PromotedAt,
			Err:        ch.Err,
		}
		for _, rt := range routes {
			if rt.Channel == ch.Name {
				cv.Hosts = append(cv.Hosts, rt.Host)
			}
		}
		out = append(out, cv)
	}
	return out
}

// assembleChannels lists the app's account-qualified channel pointers and
// resolves each one. An app whose objects are still at the legacy unqualified
// keys lists as empty here, exactly as the fleet sees it — the console showing
// channels the boxes cannot follow is the disagreement the retired
// read-fallback used to create.
func assembleChannels(ctx context.Context, s release.Store, pub ed25519.PublicKey, acct, app string, now time.Time) []ChannelView {
	prefix := release.ChannelsPrefix(acct, app)
	keys, err := s.List(ctx, prefix)
	if err != nil {
		return []ChannelView{{Name: "(all)", Err: "listing channels: " + err.Error()}}
	}
	var names []string
	for _, k := range keys {
		name := strings.TrimPrefix(k, prefix)
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		names = append(names, strings.TrimSuffix(name, ".json"))
	}
	sort.Strings(names)
	var out []ChannelView
	for _, name := range names {
		p, err := release.Channel(ctx, s, pub, acct, app, name)
		if err != nil {
			out = append(out, ChannelView{Name: name, Err: err.Error()})
			continue
		}
		cv := ChannelView{
			Name: name, Version: p.Version, PromotedAt: p.PromotedAt,
			HasHistory: len(p.History) > 0,
		}
		// The trail is newest first, but a rollback carries it forward
		// without appending: the entry that explains the CURRENT version is
		// the newest one naming it, not simply the newest one. No match — an
		// old pointer, or a version that arrived by rollback — leaves Actor
		// empty, which the page renders as "not recorded".
		for _, a := range p.Audit {
			if a.Version == p.Version {
				cv.Actor, cv.Hotfix = a.Actor, a.Hotfix
				break
			}
		}
		if hold := release.HoldFor(release.DefaultHolds, name); hold > 0 {
			if until := p.PromotedAt.Add(hold); now.Before(until) {
				cv.BakedUntil = until
			}
		}
		out = append(out, cv)
	}
	return out
}

// FleetView reads status/fleet.json off the console's release.Store handle
// and decodes it into status.Fleet — the exact shape internal/status's
// public page renders, so the operator view and the public page never
// disagree about what a field means. A snapshot that hasn't been published
// yet (no status-lease holder has run, or a brand-new deployment) is not an
// error: it returns a nil Fleet so the page can render its "no snapshots
// yet" empty state instead of a 500.
func FleetView(ctx context.Context, s release.Store) (*status.Fleet, error) {
	body, _, err := s.Get(ctx, "status/fleet.json")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var f status.Fleet
	if err := json.Unmarshal(body, &f); err != nil {
		return nil, err
	}
	return &f, nil
}

// versionsCap bounds the app page's release list.
const versionsCap = 20

// Versions lists an app's shipped releases — the distinct version dirs under
// apps/<app>/releases/ with each manifest's kind and build stamp — newest
// first by built_at (best effort: RFC3339 parses win, then version string),
// capped at versionsCap. Unreadable manifests degrade to a row error.
func Versions(s release.Store, acct, app string) ([]VersionView, error) {
	ctx := context.Background()
	prefix := release.ReleasesPrefix(acct, app)
	keys, err := s.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []VersionView
	for _, k := range keys {
		v, _, ok := strings.Cut(strings.TrimPrefix(k, prefix), "/")
		if !ok || v == "" || seen[v] {
			continue
		}
		seen[v] = true
		m, err := release.GetManifest(ctx, s, acct, app, v)
		if err != nil {
			out = append(out, VersionView{Version: v, Err: err.Error()})
			continue
		}
		out = append(out, VersionView{Version: v, Kind: m.Kind, BuiltAt: m.BuiltAt})
	}
	parse := func(s string) time.Time {
		t, _ := time.Parse(time.RFC3339, s)
		return t
	}
	sort.SliceStable(out, func(i, j int) bool {
		ti, tj := parse(out[i].BuiltAt), parse(out[j].BuiltAt)
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return out[i].Version > out[j].Version
	})
	if len(out) > versionsCap {
		out = out[:versionsCap]
	}
	return out, nil
}

// The derived read-model: what a signed-in owner sees. Assembled fresh per
// page from the platform's two sources of truth — the host registry (routes)
// and the deployment bucket (signed channel pointers) — and never written
// back: slice 1 of the console is read-only against platform state.
package console

import (
	"context"
	"crypto/ed25519"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// AppView is everything the console shows about one app.
type AppView struct {
	App      string
	Routes   []RouteView
	Channels []ChannelView
}

// RouteView is one row of the routes table.
type RouteView struct {
	Host, Kind, Status, Version, Channel string
	Hibernate                            bool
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
	// Err degrades a missing or invalid channel pointer to one row's error
	// text instead of a failed page.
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
// pub. Every app in apps gets an AppView, even an empty one; per-channel
// failures degrade to ChannelView.Err.
func Assemble(regPath string, s release.Store, pub ed25519.PublicKey, apps []string) ([]AppView, error) {
	ctx := context.Background()
	reg, err := openRegistry(regPath)
	if err != nil {
		return nil, err
	}
	routes, err := reg.List()
	if err != nil {
		return nil, err
	}
	byApp := map[string][]RouteView{}
	for _, rt := range routes {
		ch := rt.Channel
		if ch == "" {
			ch = "stable" // registry contract: empty channel means stable
		}
		byApp[rt.App] = append(byApp[rt.App], RouteView{
			Host: rt.Host, Kind: rt.Kind, Status: rt.Status,
			Version: rt.Version, Channel: ch, Hibernate: rt.Hibernate,
		})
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
		out = append(out, AppView{
			App:      app,
			Routes:   byApp[app], // List orders by host already
			Channels: assembleChannels(ctx, s, pub, app, now),
		})
	}
	return out, nil
}

// assembleChannels lists apps/<app>/channels/ and resolves each pointer.
func assembleChannels(ctx context.Context, s release.Store, pub ed25519.PublicKey, app string, now time.Time) []ChannelView {
	prefix := "apps/" + app + "/channels/"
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
		p, err := release.Channel(ctx, s, pub, app, name)
		if err != nil {
			out = append(out, ChannelView{Name: name, Err: err.Error()})
			continue
		}
		cv := ChannelView{Name: name, Version: p.Version, PromotedAt: p.PromotedAt}
		if hold := release.HoldFor(release.DefaultHolds, name); hold > 0 {
			if until := p.PromotedAt.Add(hold); now.Before(until) {
				cv.BakedUntil = until
			}
		}
		out = append(out, cv)
	}
	return out
}

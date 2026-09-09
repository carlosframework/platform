package console

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"

	"github.com/carlosframework/platform/internal/provision"
)

type instanceDetail struct {
	Row           InstanceRow
	TargetVersion string
	TargetErr     string
	Aliases       []string
}

type instanceGroup struct {
	Channel       string
	TargetVersion string
	TargetErr     string
	Total         int
	Rows          []InstanceRow
}

func ownedInstanceRoutes(routes []RouteView, account string) []RouteView {
	var out []RouteView
	for _, rt := range routes {
		if rt.Account == account && !rt.Platform {
			out = append(out, rt)
		}
	}
	return out
}

func instanceChannels(rows []InstanceRow) []string {
	seen := map[string]bool{}
	for _, row := range rows {
		seen[row.Channel] = true
	}
	out := make([]string, 0, len(seen))
	for channel := range seen {
		out = append(out, channel)
	}
	sort.Strings(out)
	return out
}

func groupInstanceRows(rows []InstanceRow, channels []ChannelView, all []InstanceRow) []instanceGroup {
	targets := map[string]ChannelView{}
	for _, ch := range channels {
		targets[ch.Name] = ch
	}
	counts := map[string]int{}
	for _, row := range all {
		counts[row.Channel]++
	}
	grouped := map[string][]InstanceRow{}
	for _, row := range rows {
		grouped[row.Channel] = append(grouped[row.Channel], row)
	}
	names := instanceChannels(rows)
	out := make([]instanceGroup, 0, len(names))
	for _, name := range names {
		ch := targets[name]
		out = append(out, instanceGroup{Channel: name, TargetVersion: ch.Version, TargetErr: ch.Err, Total: counts[name], Rows: grouped[name]})
	}
	return out
}

func instanceQuerySuffix(q instanceQuery) string {
	v := url.Values{}
	if q.Q != "" {
		v.Set("q", q.Q)
	}
	if q.Health != "" {
		v.Set("health", healthSlug(q.Health))
	}
	if q.Channel != "" {
		v.Set("channel", q.Channel)
	}
	if q.Group {
		v.Set("group", "channel")
	}
	if q.Cursor != "" {
		v.Set("cursor", q.Cursor)
	}
	if len(v) == 0 {
		return ""
	}
	return "?" + v.Encode()
}

func encodePageCursor(row InstanceRow, grouped bool) string {
	if !grouped {
		return encodeInstanceCursor(row.Host)
	}
	b, _ := json.Marshal(instanceCursor{Host: row.Host, Channel: row.Channel, Grouped: true})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodePageCursor(raw string, grouped bool) (instanceCursor, bool) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	var cur instanceCursor
	if err != nil || json.Unmarshal(b, &cur) != nil || cur.Host == "" || cur.Grouped != grouped {
		return cur, false
	}
	return cur, true
}

func (s *Server) handleAppInstance(w http.ResponseWriter, r *http.Request) {
	p, acct, ok := s.appPage(w, r, "instances")
	if !ok {
		return
	}
	host := r.PathValue("host")
	if !provision.ValidHostShape(host) {
		http.NotFound(w, r)
		return
	}
	var selected *RouteView
	for _, rt := range p.Detail.Routes {
		if rt.Host == host && rt.Account == acct.Sqid && !rt.Platform {
			copy := rt
			selected = &copy
			break
		}
	}
	if selected == nil {
		http.NotFound(w, r)
		return
	}
	view := *p.Detail
	view.Routes = []RouteView{*selected}
	metrics := s.appResourceMetrics(r.Context(), &view, acct)
	rows := assembleInstanceRows(&view, acct, metrics)
	if len(rows) == 0 {
		http.NotFound(w, r)
		return
	}
	detail := &instanceDetail{Row: rows[0]}
	for _, ch := range p.Detail.Channels {
		if ch.Name == selected.Channel {
			detail.TargetVersion, detail.TargetErr = ch.Version, ch.Err
			break
		}
	}
	if reg, err := openRegistry(s.cfg.Registry); err == nil {
		if aliases, err := reg.ListAliases(); err == nil {
			for _, alias := range aliases {
				if alias.Host == host && alias.Account == acct.Sqid && alias.App == p.AppName {
					detail.Aliases = append(detail.Aliases, alias.Alias)
				}
			}
			sort.Strings(detail.Aliases)
		}
	}
	p.InstanceDetail = detail
	p.InstanceQuery = parseInstanceQuery(r.URL.Query())
	p.InstanceListURL = p.Nav + "/apps/" + p.AppName + "/instances" + instanceQuerySuffix(p.InstanceQuery)
	s.render(w, http.StatusOK, "app_instance", p)
}

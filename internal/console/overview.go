// The app Overview dashboard's numbers, and the Instances tab's one table.
// Both are joins over reads the app pages already do — AppView (routes +
// channels), InstanceMetrics (the shared metrics sweep) and VersionView —
// assembled here in Go so the templates render facts, never compute them.
package console

import (
	"strings"
	"time"
)

// OverviewStats is the Overview dashboard: the handful of numbers an owner
// checks before anything else. Every field is derived from platform state the
// page was already reading — this struct adds no bucket or registry I/O.
type OverviewStats struct {
	// What stable serves. HasStable false means the app has never been
	// promoted to stable — the dashboard's honest "not live yet" state.
	// LiveErr carries an unreadable stable pointer's error text: unknown,
	// which is not the same as not live.
	HasStable      bool
	LiveVersion    string
	LivePromotedAt time.Time
	LiveActor      string
	LiveErr        string

	// The app's instances (routes owned by the viewed account), and how many
	// of them the last metrics sweep actually saw. Asleep counts hibernating
	// non-reporters — expected quiet, not missing.
	InstanceTotal     int
	InstanceReporting int
	InstanceAsleep    int

	// Current resource use summed across every reporting instance. Nil when
	// nothing reports — the tiles render the em-dash, never zeros.
	CPUSum *float64
	MemSum *int64

	// Domains, and how many need someone's attention: a custom domain not
	// pointing here yet, or a cert that is not ready.
	DomainTotal     int
	DomainAttention int

	// Shipped releases. The versions list is capped (versionsCap), so
	// ReleasesCapped says "20+" rather than lying with "20".
	ReleaseCount   int
	ReleasesCapped bool
	LatestVersion  string
}

// assembleOverview derives the dashboard from what handleApp already loaded.
// metrics may be nil (a failed sweep costs the CPU/memory tiles, never the
// page); versions may be nil the same way.
func assembleOverview(view *AppView, metrics []InstanceMetrics, versions []VersionView) OverviewStats {
	st := OverviewStats{}
	for _, ch := range view.Channels {
		if ch.Name != "stable" {
			continue
		}
		if ch.Err != "" {
			st.LiveErr = ch.Err
			break
		}
		st.HasStable = true
		st.LiveVersion = ch.Version
		st.LivePromotedAt = ch.PromotedAt
		st.LiveActor = ch.Actor
		break
	}
	for _, m := range metrics {
		st.InstanceTotal++
		if m.Reporting() {
			st.InstanceReporting++
			if m.CPUFrac != nil {
				if st.CPUSum == nil {
					st.CPUSum = new(float64)
				}
				*st.CPUSum += *m.CPUFrac
			}
			if m.MemBytes != nil {
				if st.MemSum == nil {
					st.MemSum = new(int64)
				}
				*st.MemSum += *m.MemBytes
			}
		} else if m.Hibernate {
			st.InstanceAsleep++
		}
	}
	st.DomainTotal = len(view.Domains)
	for _, d := range view.Domains {
		if domainNeedsAttention(d) {
			st.DomainAttention++
		}
	}
	st.ReleaseCount = len(versions)
	st.ReleasesCapped = len(versions) == versionsCap
	if len(versions) > 0 {
		st.LatestVersion = versions[0].Version
	}
	return st
}

// domainNeedsAttention is the dashboard's one-bit read of a Domains row:
// guidance text means DNS isn't pointing here, and a TLS status other than
// ready/issuing means issuance failed. Issuing is patience, not attention.
func domainNeedsAttention(d DomainView) bool {
	if d.Guidance != "" {
		return true
	}
	switch {
	case d.TLS == "", strings.HasPrefix(d.TLS, "ready"), strings.HasPrefix(d.TLS, "issuing"):
		return false
	}
	return true
}

// InstanceRow is one line of the Instances tab's table: a route joined with
// its readings from the shared sweep. The join key is the host — the one name
// owners have for an instance.
type InstanceRow struct {
	Host      string
	Channel   string
	Version   string // what the route reports it is running, "" unknown
	Kind      string
	Status    string // registry status; "" means ready
	Hibernate bool
	Metrics   InstanceMetrics // zero-valued (Reporting false) when unswept
}

// assembleInstanceRows joins the app's routes with the sweep's readings, in
// host order (the routes' own order). Only routes stamped with the viewed
// account join — the same tenant boundary appResourceMetrics draws, kept
// byte-for-byte: rows here and metrics there must cover the same hosts.
func assembleInstanceRows(view *AppView, acct *Account, metrics []InstanceMetrics) []InstanceRow {
	byHost := make(map[string]InstanceMetrics, len(metrics))
	for _, m := range metrics {
		byHost[m.Host] = m
	}
	rows := make([]InstanceRow, 0, len(view.Routes))
	for _, rt := range view.Routes {
		if rt.Account != acct.Sqid {
			continue
		}
		status := rt.Status
		if status == "" {
			status = "ready" // registry contract: empty status means ready
		}
		rows = append(rows, InstanceRow{
			Host:      rt.Host,
			Channel:   rt.Channel,
			Version:   rt.Version,
			Kind:      rt.Kind,
			Status:    status,
			Hibernate: rt.Hibernate,
			Metrics:   byHost[rt.Host],
		})
	}
	return rows
}

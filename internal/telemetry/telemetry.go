// Package telemetry is the settings object behind the Errors and Analytics
// tabs (spec 2026-09-07-errors-and-analytics-design.md §3.3): one JSON
// shape at two levels — accounts/<sqid>/telemetry.json and
// apps/<sqid>/<app>/telemetry.json — resolved app → account → built-in
// default. Defaults are rulings (Paul, 2026-09-07): analytics off, the
// browser door on, the log level error.
package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/carlosframework/platform/internal/release"
)

const (
	LogLevelError = "error"
	LogLevelWarn  = "warn"
	CountEdge     = "edge"
	CountOff      = "off"
	DoorOn        = "on"
	DoorOff       = "off"
	// ProtectRecordOnly is the protection mode in which the edge records
	// what it would have refused on the app and refuses nothing.
	ProtectRecordOnly = "record"
	// ProbesBlock is the probes setting in which the edge refuses requests
	// that match a watching probe rule.
	ProbesBlock = "block"
	// ProbesBlockExcept is ProbesBlock with exceptions (ProbesExcept). It is a
	// value of its own so that a box from before exceptions, which would
	// refuse the pages they name, doesn't know it and refuses no probe at all.
	ProbesBlockExcept = "block-except"
	// ProbesOffExcept is off with exceptions kept. It does nothing, and is
	// there so that a console from before exceptions, which drops the list
	// when it rewrites the file, leaves word that there was one
	// (ExceptionsLost).
	ProbesOffExcept = "off-except"
)

// Analytics is the analytics half. Empty strings mean "not set here".
type Analytics struct {
	Count string `json:"count,omitempty"`
	Door  string `json:"door,omitempty"`
}

// Errors is the errors half.
type Errors struct {
	LogLevel string `json:"log_level,omitempty"`
}

// Protection is the app's two edge protection switches. Mode
// ProtectRecordOnly turns refusals off for the app (probe-burst spec §5a);
// empty is the default, protection refusing as its mode says. Probes
// ProbesBlock is the owner's word that the app serves none of the pages the
// probe rules name (discussion 2177), so the edge refuses them; empty is the
// default, recorded and let through. They are stored apart so that record
// only, turned on and off again while something is fixed, leaves Probes as
// it was. Mode wins while it is on.
//
// ProbesExcept lists the addresses Probes leaves alone, comma separated, as
// edgeguard.ParseExceptions writes them. It is kept while Probes is off, so
// that turning Probes off and on again doesn't block a real page. SetProbes
// and SetProbesExcept keep the two in step.
type Protection struct {
	Mode         string `json:"mode,omitempty"`
	Probes       string `json:"probes,omitempty"`
	ProbesExcept string `json:"probes_except,omitempty"`
}

// blocksProbes reports whether p refuses probes. With exceptions promised but
// none listed (a console from before them rewrote the file and dropped the
// list) it does not: the pages the owner excepted are no longer known.
func (p Protection) blocksProbes() bool {
	return p.Probes == ProbesBlock || p.Probes == ProbesBlockExcept && p.ProbesExcept != ""
}

// exceptionsLost reports whether p had exceptions that are no longer listed.
func (p Protection) exceptionsLost() bool {
	return p.ProbesExcept == "" && (p.Probes == ProbesBlockExcept || p.Probes == ProbesOffExcept)
}

// SetProbes turns refusing probes on or off and keeps the exceptions, and the
// word that there were some if they were lost.
func (p *Protection) SetProbes(on bool) {
	except := p.ProbesExcept != "" || p.exceptionsLost()
	switch {
	case on && except:
		p.Probes = ProbesBlockExcept
	case on:
		p.Probes = ProbesBlock
	case except:
		p.Probes = ProbesOffExcept
	default:
		p.Probes = ""
	}
}

// SetProbesExcept replaces the exceptions and leaves probes refused or not,
// as they were.
func (p *Protection) SetProbesExcept(list string) {
	on := p.blocksProbes()
	p.Probes, p.ProbesExcept = "", list
	p.SetProbes(on)
}

// Settings is the wire shape at either level. Additive: unknown keys are
// ignored, absent halves inherit. Protection is read at the app level only.
type Settings struct {
	Analytics  *Analytics  `json:"analytics,omitempty"`
	Errors     *Errors     `json:"errors,omitempty"`
	Protection *Protection `json:"protection,omitempty"`
}

// AccountKey is the account-level object, beside account.json (which stays
// identity-only).
func AccountKey(sqid string) string { return "accounts/" + sqid + "/telemetry.json" }

// AppKey is the per-app override.
func AppKey(sqid, app string) string { return release.AppPrefix(sqid, app) + "telemetry.json" }

// ValidLogLevel reports whether s is a level the setting accepts.
func ValidLogLevel(s string) bool { return s == LogLevelError || s == LogLevelWarn }

// Read returns the object at key and its etag; an absent object is the
// zero Settings with an empty etag and no error.
func Read(ctx context.Context, s release.Store, key string) (Settings, string, error) {
	body, etag, err := s.Get(ctx, key)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Settings{}, "", nil
		}
		return Settings{}, "", err
	}
	var st Settings
	if err := json.Unmarshal(body, &st); err != nil {
		return Settings{}, "", fmt.Errorf("telemetry: %s: %w", key, err)
	}
	return st, etag, nil
}

// Update applies fn to the object at key under compare-and-swap, three
// attempts, so two owners editing different halves at once both land.
func Update(ctx context.Context, s release.Store, key string, fn func(*Settings)) error {
	return UpdateIf(ctx, s, key, func(st *Settings) error {
		fn(st)
		return nil
	})
}

// UpdateIf is Update for a caller that may refuse what it finds: an error
// from fn is returned as it is, and nothing is written.
func UpdateIf(ctx context.Context, s release.Store, key string, fn func(*Settings) error) error {
	var last error
	for attempt := 0; attempt < 3; attempt++ {
		st, etag, err := Read(ctx, s, key)
		if err != nil {
			return err
		}
		if err := fn(&st); err != nil {
			return err
		}
		body, err := json.Marshal(st)
		if err != nil {
			return err
		}
		if _, err := s.Put(ctx, key, body, etag); err != nil {
			if errors.Is(err, release.ErrCASConflict) {
				last = err
				continue
			}
			return err
		}
		return nil
	}
	return last
}

// Resolved is what a reader acts on, with each value's provenance so a
// settings page can say "inherited from the account". RecordOnly and
// BlockProbes have none: they are the app's own switches, and an account
// cannot set them for every app.
type Resolved struct {
	LogLevel, LogLevelFrom string
	Count, CountFrom       string
	Door, DoorFrom         string
	RecordOnly             bool
	BlockProbes            bool
}

// Resolve reads both levels and folds them over the defaults. A store
// error fails the resolve; an absent object at either level is fine. An
// empty app resolves the account level alone (the account settings page and
// the create form ask that way): there is no app object to read, and
// AppKey(sqid, "") is a key some stores refuse outright.
func Resolve(ctx context.Context, s release.Store, sqid, app string) (Resolved, error) {
	if s == nil {
		return Fold(Settings{}, Settings{}), nil
	}
	acct, _, err := Read(ctx, s, AccountKey(sqid))
	if err != nil {
		return Fold(Settings{}, Settings{}), err
	}
	if app == "" {
		return Fold(acct, Settings{}), nil
	}
	appSt, _, err := Read(ctx, s, AppKey(sqid, app))
	if err != nil {
		return Fold(Settings{}, Settings{}), err
	}
	return Fold(acct, appSt), nil
}

// Fold is Resolve over settings already read: the account level, then the
// app level, over the built-in defaults. A reader that caches the two
// objects (the box's switch pass) folds them here.
func Fold(acct, appSt Settings) Resolved {
	r := Resolved{LogLevel: LogLevelError, LogLevelFrom: "default", Count: CountOff, CountFrom: "default", Door: DoorOn, DoorFrom: "default"}
	for _, lvl := range []struct {
		from string
		st   Settings
	}{{"account", acct}, {"app", appSt}} {
		if lvl.st.Errors != nil && ValidLogLevel(lvl.st.Errors.LogLevel) {
			r.LogLevel, r.LogLevelFrom = lvl.st.Errors.LogLevel, lvl.from
		}
		if lvl.st.Analytics != nil {
			if c := lvl.st.Analytics.Count; c == CountEdge || c == CountOff {
				r.Count, r.CountFrom = c, lvl.from
			}
			if d := lvl.st.Analytics.Door; d == DoorOn || d == DoorOff {
				r.Door, r.DoorFrom = d, lvl.from
			}
		}
	}
	// The protection switches are per app (the plan's call): an account-level
	// protection block is never read, so no one setting can stop protection
	// refusing on every app of an account, or start it refusing more.
	r.RecordOnly = RecordOnly(appSt)
	r.BlockProbes = BlockProbes(appSt)
	return r
}

// RecordOnly reports whether the app-level settings st turn the app's
// protection to record only. Any mode other than ProtectRecordOnly is not:
// a value no box knows never stops protection.
func RecordOnly(st Settings) bool {
	return st.Protection != nil && st.Protection.Mode == ProtectRecordOnly
}

// BlockProbes reports whether the app-level settings st have the edge refuse
// the app's probes, but for its exceptions (ProbesExcept). A value no box
// knows never refuses anybody.
func BlockProbes(st Settings) bool {
	return st.Protection != nil && st.Protection.blocksProbes()
}

// ExceptionsLost reports whether the app had exceptions that a console from
// before them has since dropped. Turning block probes on would refuse the
// pages they named, so it waits for somebody to name them again or say there
// are none.
func ExceptionsLost(st Settings) bool {
	return st.Protection != nil && st.Protection.exceptionsLost()
}

// ProbesExcept is the addresses the app-level settings st except from
// BlockProbes, on or off, comma separated.
func ProbesExcept(st Settings) string {
	if st.Protection == nil {
		return ""
	}
	return st.Protection.ProbesExcept
}

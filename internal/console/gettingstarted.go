package console

import (
	"context"
	"fmt"
	"log"
	"reflect"
	"strings"
	"time"
)

// personConnected: the person has a live CLI token of their own. Person
// tokens always carry an expiry, so a zero expiry never ticks.
func personConnected(tokens []CLIToken, now time.Time) bool {
	for _, t := range tokens {
		if t.Kind == "" && t.RevokedAt.IsZero() && t.ExpiresAt.After(now) {
			return true
		}
	}
	return false
}

// appIsLive is the one definition of "this app is live" for the checklist:
// healthy, and either serving a version from instances or a static site
// that a box serves, whose own channel points at a version.
func appIsLive(row appRow, v AppView, acct string) bool {
	if row.Verdict != "ok" {
		return false
	}
	if row.Deployment.UniformVersion() != "" || row.Deployment.Mixed() {
		return true
	}
	for _, rt := range v.Routes {
		if rt.Account != acct || rt.Platform || rt.Kind != "static" {
			continue
		}
		// Observed, not intended: "ready" is the one status a box serves
		// (a local row's registry status, or remoteRoute's word for a host
		// an accepted report names). "pending" is a record no box serves
		// yet; creating, starting and issuing are being set up (healthWord
		// calls them Setting up); failed and the hold statuses
		// (registry.HoldStatuses) are not served; "" on a remote row is a
		// host no report vouches for.
		if rt.Status != "ready" {
			continue
		}
		// An empty channel never resolves (view.go defaults it to stable
		// before it gets here); it does not tick. Any other name the
		// pipeline accepts is a channel, the legacy ladder or not.
		if rt.Channel == "" {
			continue
		}
		for _, ch := range v.Channels {
			if ch.Name == rt.Channel && ch.Err == "" && ch.Version != "" {
				return true
			}
		}
	}
	return false
}

type gsStepState string

const (
	gsStateDone    gsStepState = "done"
	gsStateSkipped gsStepState = "skipped"
	gsStateOpen    gsStepState = "open"
	gsStateMuted   gsStepState = "muted"
)

type gsStep struct {
	ResumeApp, ResumeLabel string
	Key                    string // connect | deploy | secrets | domain
	State                  gsStepState
	Title                  string
	Body                   string
	// Prompt is the text to paste to an agent; CLI is the command to run.
	Prompt string
	CLI    string
}

type gettingStartedView struct {
	Steps     []gsStep
	CanCreate bool
	IsOwner   bool
	DomainApp string
	// SecretsURL is the Environments settings of the app the domain step
	// names, set only when that app is live; "" shows no link.
	SecretsURL string
	Copy       gettingStartedCopy
}

// buildGettingStarted returns the card, or nil when the person hid it or it
// already completed. complete is true when every step is done or skipped.
func buildGettingStarted(marks map[gsMark]bool, connected, anyLive bool, role string, domainApp string, consoleName string) (view *gettingStartedView, complete bool) {
	if marks[gsHidden] || marks[gsCompleted] {
		return nil, false
	}
	c := gettingStartedCopyFor(approvedGettingStartedCopy, consoleName)
	mark := func(done, skip gsMark) gsStepState {
		switch {
		case marks[done]:
			return gsStateDone
		case marks[skip]:
			return gsStateSkipped
		}
		return gsStateOpen
	}
	fact := func(ok bool) gsStepState {
		if ok {
			return gsStateDone
		}
		return gsStateOpen
	}
	steps := []gsStep{
		{Key: "connect", State: fact(connected), Title: c.ConnectTitle, Body: c.ConnectBody, Prompt: c.ConnectPrompt, CLI: c.ConnectCLI},
		{Key: "deploy", State: fact(anyLive), Title: c.DeployTitle, Body: c.DeployBody, Prompt: c.DeployPrompt},
		{Key: "secrets", State: mark(gsSecretsDone, gsSecretsSkip), Title: c.SecretsTitle, Body: c.SecretsBody, Prompt: c.SecretsPrompt},
		{Key: "domain", State: mark(gsDomainDone, gsDomainSkip), Title: c.DomainTitle, Body: c.DomainBody, CLI: c.DomainCLI},
	}
	foundOpen := false
	for i := range steps {
		if steps[i].State != gsStateOpen {
			continue
		}
		if foundOpen {
			steps[i].State = gsStateMuted
		}
		foundOpen = true
	}
	if !foundOpen {
		return nil, true
	}
	return &gettingStartedView{
		Steps:     steps,
		CanCreate: role == RoleOwner || role == RoleMember,
		IsOwner:   role == RoleOwner,
		DomainApp: domainApp,
		Copy:      c,
	}, false
}

// fillGettingStarted puts the Getting started card on the account home.
// live is the apps appIsLive calls live, over every app in the account,
// not the filtered lists. Only console-database reads: no bucket call. A
// failed read never fails the page: unread tokens leave step 1 open,
// unread marks show no card and no Show link.
func (s *Server) fillGettingStarted(ctx context.Context, p *page, acct *Account, addr, role string, live map[string]bool) {
	now := time.Now()
	connected := false
	if tokens, err := s.store.CLITokensContext(ctx, addr); err != nil {
		log.Printf("console: getting started tokens %s: %v", acct.Sqid, err)
	} else {
		connected = personConnected(tokens, now)
	}
	marks, err := s.store.GettingStartedMarks(ctx, acct.ID, addr)
	if err != nil {
		log.Printf("console: getting started marks %s: %v", acct.Sqid, err)
		return
	}
	// The Show link outside the card reads the same filled-in copy.
	p.GettingStartedCopy = gettingStartedCopyFor(approvedGettingStartedCopy, s.consoleName())
	anyLive := len(live) > 0
	app, appLive := gsPickApp(p.Apps, live)
	view, complete := buildGettingStarted(marks, connected, anyLive, role, app, s.consoleName())
	if complete {
		if s.gsBeforeCompleteHook != nil {
			s.gsBeforeCompleteHook()
		}
		// Conditional on the manual steps' marks still being there: a Show
		// pressed since the read above wins (CompleteGettingStarted). Either
		// way this response offers Show; the next one reads the live state.
		if _, err := s.store.CompleteGettingStarted(ctx, acct.ID, addr, now); err != nil {
			log.Printf("console: getting started completed %s: %v", acct.Sqid, err)
		}
		p.ShowGettingStarted = true
		return
	}
	if view != nil && appLive {
		view.SecretsURL = appSettingsURL(acct.Sqid, app, "environments")
	}
	// A person with an unfinished local app can resume on its own
	// Overview. A token says nothing about the terminal in front of them.
	if view != nil && !anyLive && view.CanCreate {
		for _, row := range filterApps(p.Apps, p.AppFilter) {
			if row.Verdict != "notdeployed" || row.ServedFrom != "" || !row.ExpiresAt.IsZero() {
				continue
			}
			for i := range view.Steps {
				step := &view.Steps[i]
				if step.State == gsStateOpen && (step.Key == "connect" || step.Key == "deploy") {
					step.ResumeApp = row.App
					step.ResumeLabel = fmt.Sprintf(journeyCopy["resume"], row.App)
				}
			}
			break
		}
	}
	p.GettingStarted = view
	p.ShowGettingStarted = view == nil
}

// gsPickApp is the app the domain link names: the first live app in the
// page's order (starred, deployed, temporary, never deployed), else the
// first app, else "".
// isLive says the app picked is live; the secrets link needs that.
func gsPickApp(apps []appRow, live map[string]bool) (app string, isLive bool) {
	starred, deployed, temporary, undeployed := partitionApps(apps)
	first := ""
	for _, rows := range [][]appRow{starred, deployed, temporary, undeployed} {
		for _, r := range rows {
			if live[r.App] {
				return r.App, true
			}
			if first == "" {
				first = r.App
			}
		}
	}
	return first, false
}

// gettingStartedCopyFor is c with {console} replaced by consoleName in
// every string field, so no field can render the placeholder.
func gettingStartedCopyFor(c gettingStartedCopy, consoleName string) gettingStartedCopy {
	fillConsoleName(&c, consoleName)
	return c
}

// fillConsoleName replaces {console} with name in every string field of the
// struct ptr points at, so no field of a copy struct can render the
// placeholder.
func fillConsoleName(ptr any, name string) {
	rv := reflect.ValueOf(ptr).Elem()
	for i := 0; i < rv.NumField(); i++ {
		if f := rv.Field(i); f.Kind() == reflect.String {
			f.SetString(strings.ReplaceAll(f.String(), "{console}", name))
		}
	}
}

package host

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/boxroles"
	"github.com/carlosframework/platform/internal/instancectl"
)

const (
	groupHairpinRetryFirst = 10 * time.Second
	groupHairpinRetryCap   = 5 * time.Minute
	groupHairpinAlertAfter = 15 * time.Minute
)

// Operator text stays together for the controller's copy pass.
const (
	groupHairpinWaitText         = "hairpin"
	groupHairpinRetryFailureText = "group hairpin activation failed: code=%s; retry in %s"
	groupHairpinAlertSubjectText = "Group hairpin enable needs attention"
	groupHairpinAlertBodyText    = "Box %s could not enable hairpin. Failure code: %s. Admission remains closed after 15 minutes. Local retries continue."
	groupHairpinClearSubjectText = "Group hairpin enable recovered"
	groupHairpinClearBodyText    = "Box %s enabled hairpin and opened admission. Previous failure code: %s."
	groupHairpinPageFailureText  = "group hairpin alert delivery failed: %v"
)

// Retry and alert fields are protected by fixedAdmission.mu. The clock is
// installed before ticks start; production uses time.Now.
type hairpinRetryState struct {
	clock            func() time.Time
	hairpinNext      time.Time
	hairpinDelay     time.Duration
	hairpinFailedAt  time.Time
	hairpinCode      string
	hairpinAlerted   bool
	hairpinAlertDone chan struct{}
}

func (a *fixedAdmission) admissionNow() time.Time {
	if a.clock != nil {
		return a.clock()
	}
	return time.Now()
}

func (a *fixedAdmission) enableGroupHairpin() {
	a.hairpinMu.Lock()
	defer a.hairpinMu.Unlock()
	a.mu.Lock()
	if a.closed || a.refusal != "" || !a.state.Admitted() || a.hairpinReady.Load() {
		a.mu.Unlock()
		return
	}
	a.health.SetHosting(false)
	now := a.admissionNow()
	if !a.hairpinFailedAt.IsZero() && !a.hairpinAlerted && now.Sub(a.hairpinFailedAt) >= groupHairpinAlertAfter {
		a.hairpinAlerted = true
		a.pageHairpinLocked(false)
	}
	if now.Before(a.hairpinNext) || !a.known || a.role != boxroles.Serve || !a.initialHealthy() {
		a.logWaitingLocked(now)
		a.mu.Unlock()
		return
	}
	change := a.hairpin
	a.mu.Unlock()
	err := change(true)
	a.mu.Lock()
	defer a.mu.Unlock()
	// Close publishes its refusal before waiting for hairpinMu, then calls
	// change(false). A completed enable must never reopen that gate.
	if a.closed {
		return
	}
	if err != nil {
		now = a.admissionNow()
		if a.hairpinFailedAt.IsZero() {
			a.hairpinFailedAt = now
		}
		a.hairpinCode = groupHairpinFailureCode(err)
		if a.hairpinDelay == 0 {
			a.hairpinDelay = groupHairpinRetryFirst
		} else {
			a.hairpinDelay = min(a.hairpinDelay*2, groupHairpinRetryCap)
		}
		a.hairpinNext = now.Add(a.hairpinDelay)
		log.Printf(groupHairpinRetryFailureText, a.hairpinCode, a.hairpinDelay)
		return
	}
	a.hairpinReady.Store(true)
	a.health.SetHosting(true)
	a.openOnce.Do(func() { close(a.opened); log.Print("tenant admission is open. accepting tenant work") })
	if a.hairpinAlerted {
		a.pageHairpinLocked(true)
	}
	a.hairpinNext = time.Time{}
	a.hairpinDelay = 0
	a.hairpinFailedAt = time.Time{}
	a.hairpinCode = ""
	a.hairpinAlerted = false
}

func groupHairpinFailureCode(err error) string {
	var refusal *instancectl.GroupHairpinError
	if errors.As(err, &refusal) {
		switch refusal.Code {
		case "group_hairpin_closed", "group_hairpin_peer", "group_hairpin_request", "group_hairpin_unavailable":
			return refusal.Code
		}
	}
	return "group_hairpin_unavailable"
}

// Like metrics alerts, send only a firing or clearing transition. PageOperator
// has no resolve API, so recovery is a second page. Preserve their order even
// when a sink is slow, without blocking admission or adding a polling loop.
func (a *fixedAdmission) pageHairpinLocked(clear bool) {
	subject, body := groupHairpinAlertSubjectText, groupHairpinAlertBodyText
	if clear {
		subject, body = groupHairpinClearSubjectText, groupHairpinClearBodyText
	}
	body = fmt.Sprintf(body, a.readerSelf, a.hairpinCode)
	previous, done := a.hairpinAlertDone, make(chan struct{})
	a.hairpinAlertDone = done
	go func() {
		defer close(done)
		if previous != nil {
			<-previous
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := PageOperator(ctx, alerting.LevelWarning, subject, body); err != nil {
			log.Printf(groupHairpinPageFailureText, err)
		}
	}()
}

package host

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/pushsubmit"
	"github.com/carlosframework/platform/internal/release"
)

// TestPushPauseCache: absent is not paused; a written pause is read; a
// resume lands on the next Refresh; a read error keeps the last value; an
// app never read with an unreachable store is not paused and logged once.
func TestPushPauseCache(t *testing.T) {
	st := &switchStore{objs: map[string]string{}, etags: map[string]string{}}
	clock := time.Unix(1_700_000_000, 0)
	var mu sync.Mutex
	var logs []string
	c := newPushPauseCache(t.Context(), st)
	c.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	c.logf = func(f string, a ...any) { mu.Lock(); defer mu.Unlock(); logs = append(logs, fmt.Sprintf(f, a...)) }
	key := pushsubmit.PauseKey("abcxyz", "equipo")

	if c.Paused("abcxyz", "equipo") {
		t.Fatal("an absent record is paused")
	}
	if c.Paused("abcxyz", "equipo"); st.n() != 1 {
		t.Fatalf("a hit read the store again (%d reads)", st.n())
	}
	st.mu.Lock()
	st.objs[key], st.etags[key] = `{"paused":true,"by":"paul@example.com","at":"2026-11-28T12:00:00Z"}`, `"p1"`
	st.mu.Unlock()
	if c.Paused("abcxyz", "equipo") {
		t.Fatal("a pause is seen before the serial moves")
	}
	c.Refresh(t.Context())
	if !c.Paused("abcxyz", "equipo") {
		t.Fatal("a pause is not seen after Refresh")
	}
	// The store fails: the last value read stands, and is logged once.
	st.mu.Lock()
	st.fail = errors.New("store down")
	st.mu.Unlock()
	c.Refresh(t.Context())
	c.Refresh(t.Context())
	if !c.Paused("abcxyz", "equipo") {
		t.Fatal("a failed read lifted the pause")
	}
	mu.Lock()
	n := 0
	for _, l := range logs {
		if strings.Contains(l, "unreadable") {
			n++
		}
	}
	mu.Unlock()
	if n != 1 {
		t.Fatalf("%d unreadable lines, want 1: %q", n, logs)
	}
	// It recovers, and a resume lands on the next Refresh.
	st.mu.Lock()
	st.fail = nil
	st.objs[key], st.etags[key] = `{"paused":false,"by":"paul@example.com","at":"2026-11-28T12:05:00Z"}`, `"p2"`
	st.mu.Unlock()
	c.Refresh(t.Context())
	if c.Paused("abcxyz", "equipo") {
		t.Fatal("a resume is not seen after Refresh")
	}

	// An app never read, with the store failing: not paused, logged once.
	st.mu.Lock()
	st.fail = errors.New("store down")
	st.mu.Unlock()
	for range 3 {
		if c.Paused("abcxyz", "calls") {
			t.Fatal("a never-read app is paused")
		}
	}
	mu.Lock()
	n = 0
	for _, l := range logs {
		if strings.Contains(l, "abcxyz/calls could not be read") {
			n++
		}
	}
	mu.Unlock()
	if n != 1 {
		t.Fatalf("%d never-read lines, want 1: %q", n, logs)
	}
}

// With no deploy store at all, every app is not paused.
func TestPushPauseCacheWithNoStore(t *testing.T) {
	c := newPushPauseCacheOpening(t.Context(), func(context.Context) (release.Store, error) { return nil, errors.New("no bucket") })
	c.logf = func(string, ...any) {}
	if c.Paused("abcxyz", "equipo") {
		t.Fatal("paused with no store")
	}
	var nilCache *pushPauseCache
	if nilCache.Paused("abcxyz", "equipo") {
		t.Fatal("a nil cache is paused")
	}
}

// The extraction changes nothing for mail (plan Task 4): wireSubmission
// sets the mail forwarder, the switch reader and the armed cache as
// runAgent did, and push's beside them.
func TestWireSubmissionKeepsMail(t *testing.T) {
	prevMail, prevPush := armedMailSwitch.Load(), armedPushPause.Load()
	t.Cleanup(func() { armedMailSwitch.Store(prevMail); armedPushPause.Store(prevPush) })
	st := &switchStore{objs: map[string]string{}, etags: map[string]string{}}
	st.set("abcxyz", "docs", true, `"e1"`)
	eb := &activator.ExecBackend{}
	wireSubmission(t.Context(), eb, func(context.Context) (release.Store, error) { return st, nil })
	if eb.Mail == nil || eb.MailSwitch == nil || armedMailSwitch.Load() == nil {
		t.Fatal("mail is not wired")
	}
	if eb.MailSwitch("abcxyz", "docs") != activator.MailSwitchOn {
		t.Fatal("the mail switch does not read the store")
	}
	if eb.Push == nil || eb.PushPaused == nil || armedPushPause.Load() == nil {
		t.Fatal("push is not wired")
	}
	if eb.PushPaused("abcxyz", "docs") {
		t.Fatal("an app with no pause record is paused")
	}
}

package console

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/status"
)

// The box floor of the lifetimes cutover (self-serve moves plan 1, Task 4).
// A box running this release publishes lifetimes-1 in its edges file's
// capabilities (internal/host edgesFileCapabilities): it purges nothing and
// leaves every instance lifetime to the console. The cutover door refuses
// while any edges file of the deployment lacks it, or while any such box's
// status report (status/boxes/<label>.json) is missing or older than ten
// minutes: freshness comes from the status report, never from the edges
// file, which a healthy box does not rewrite while nothing changes. A box
// with no edges file is not a box of the fleet. After the cutover the watch
// pages once an hour per box whose file lacks the capability.

const (
	// capLifetimes1 is the edges-file capability of the box floor.
	capLifetimes1 = "lifetimes-1"
	// lifetimesBoxFresh is how recent a box's status report must be.
	lifetimesBoxFresh = 10 * time.Minute
	// lifetimesFloorEvery is how often the watch reads the fleet after the
	// cutover; lifetimesFloorPageEvery how often it pages per box.
	lifetimesFloorEvery     = 5 * time.Minute
	lifetimesFloorPageEvery = time.Hour

	msgLifetimesFleetUnread = "the fleet's edges files could not all be read. try again"
)

// lifetimesPage is how the floor watch pages. A TEST SEAM.
var lifetimesPage = alerting.Page

func msgLifetimesBoxBelowFloor(box string) string {
	return fmt.Sprintf("box %s does not publish lifetimes-1; every box must run this release before the cutover", box)
}

func msgLifetimesBoxSilent(box string) string {
	return fmt.Sprintf("box %s has not reported in 10 minutes", box)
}

// msgLifetimesBoxAmbiguous is seedfloor.go's refusal for a label two
// status reports claim, worded for one box.
func msgLifetimesBoxAmbiguous(box string) string {
	return fmt.Sprintf("could not confirm box %s. try again in a minute", box)
}

func pageLifetimesRegressed(box string) string {
	return fmt.Sprintf("box %s regressed below the lifetimes floor", box)
}

// lifetimesFloorState is the watch's memory, kept on the Server.
type lifetimesFloorState struct {
	floorMu      sync.Mutex
	floorReadAt  time.Time
	floorPagedAt map[string]time.Time
}

// lifetimesBoxFloor checks every edges file of the deployment and its box's
// status report against the wall clock. nil is accepted; otherwise the
// refusal to answer. The status report is joined by its label to the file's
// box, the join every fleet reader makes (status reports carry no other box
// identity), with seedfloor.go's guards: a label two reports claim is
// ambiguous and refused, and a report is fresh only while it is at most
// lifetimesBoxFresh old and not dated more than a minute ahead (the skew
// offlineFresh allows), so a future-dated report does not pass.
func (s *Server) lifetimesBoxFloor(ctx context.Context) *doorRefusal {
	now := time.Now()
	snap, err := readEdgesSnapshot(ctx, s.cfg.Releases)
	if err != nil || !snap.Complete {
		log.Printf("console: lifetimes: the box floor: the edges files are not complete evidence (error %v)", err)
		return &doorRefusal{Status: http.StatusConflict, Msg: msgLifetimesFleetUnread}
	}
	files := snap.Files
	sort.Slice(files, func(i, j int) bool { return files[i].Box < files[j].Box })
	for _, f := range files {
		if !slices.Contains(f.Capabilities, capLifetimes1) {
			return &doorRefusal{Status: http.StatusConflict, Msg: msgLifetimesBoxBelowFloor(f.Box)}
		}
	}
	boxes, complete, err := status.LoadBoxesComplete(ctx, s.cfg.Releases)
	if err != nil || !complete {
		log.Printf("console: lifetimes: the box floor: the status reports are not complete evidence (complete %v, error %v)", complete, err)
	}
	reported := map[string]time.Time{}
	dup := map[string]bool{}
	for _, b := range boxes {
		if _, seen := reported[b.Label]; seen {
			dup[b.Label] = true
		}
		reported[b.Label] = b.GeneratedAt
	}
	for _, f := range files {
		at, ok := reported[f.Box]
		switch {
		case ok && dup[f.Box]:
			log.Printf("console: lifetimes: the box floor: box %q has more than one status report with its label", f.Box)
			return &doorRefusal{Status: http.StatusConflict, Msg: msgLifetimesBoxAmbiguous(f.Box)}
		case !ok || !lifetimesBoxReportFresh(at, now):
			return &doorRefusal{Status: http.StatusConflict, Msg: msgLifetimesBoxSilent(f.Box)}
		}
	}
	return nil
}

// lifetimesBoxReportFresh reports whether a status report generated at is
// at most lifetimesBoxFresh old at now and not dated more than a minute
// ahead of it.
func lifetimesBoxReportFresh(at, now time.Time) bool {
	age := now.Sub(at)
	return !at.IsZero() && age <= lifetimesBoxFresh && age >= -time.Minute
}

// lifetimesFloorWatch is the floor's check after the cutover, from the
// cutover watch: at most every lifetimesFloorEvery it reads the edges files,
// and pages once per lifetimesFloorPageEvery per box whose file lacks the
// capability.
func (s *Server) lifetimesFloorWatch(ctx context.Context, now time.Time) {
	s.floorMu.Lock()
	if !s.floorReadAt.IsZero() && now.Sub(s.floorReadAt) < lifetimesFloorEvery {
		s.floorMu.Unlock()
		return
	}
	s.floorReadAt = now
	s.floorMu.Unlock()
	// Bounded, so a hung edges read cannot stall the cutover watch.
	rctx, cancel := context.WithTimeout(ctx, instanceStoreTimeout)
	snap, err := readEdgesSnapshot(rctx, s.cfg.Releases)
	cancel()
	if err != nil {
		log.Printf("console: lifetimes: the box floor watch: %v", err)
		jobFailed(ctx, fmt.Errorf("lifetimes: the box floor watch: %w", err))
		return
	}
	for _, f := range snap.Files {
		if slices.Contains(f.Capabilities, capLifetimes1) {
			continue
		}
		s.floorMu.Lock()
		if s.floorPagedAt == nil {
			s.floorPagedAt = map[string]time.Time{}
		}
		last, paged := s.floorPagedAt[f.Box]
		due := !paged || now.Sub(last) >= lifetimesFloorPageEvery
		if due {
			s.floorPagedAt[f.Box] = now
		}
		s.floorMu.Unlock()
		if !due {
			continue
		}
		subject := pageLifetimesRegressed(f.Box)
		log.Printf("console: lifetimes: %s", subject)
		if err := lifetimesPage(ctx, alerting.LevelIncident, subject, "its edges file at control/edges/"+f.Box+".json does not list "+capLifetimes1); err != nil {
			log.Printf("console: lifetimes: page: %v", err)
			jobFailed(ctx, fmt.Errorf("lifetimes: page: %w", err))
		}
	}
}

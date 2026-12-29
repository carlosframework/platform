package activator

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/lease"
)

// noteLeftOut says so when the take that host now starts from could not use
// everything its predecessor held (lease.StartPlan.LeftOut): a snapshot or a
// merged file that reaches past the uploads, by a release whose snapshots
// can mix two moments, or in the root layout, where nothing says who wrote
// it (#2176). It is logged, and paged at warning level in the background: a
// start never waits for the pager. The take has switched, so a start says it
// once; head.json's history keeps the predecessor and what was left out of it
// (HeadHistory.LeftOut) for the restore window, whether or not the page
// arrives.
func (b *ExecBackend) noteLeftOut(host string, take *lease.Take) {
	if take.LeftOut == 0 {
		return
	}
	log.Printf("ha_generation_left_out host=%s from=%s start=%d held=%d", host, take.Predecessor, take.StartTXID, take.LeftOut)
	page := b.Page
	if page == nil {
		return
	}
	subject := fmt.Sprintf(leftOutSubject, host)
	body := fmt.Sprintf(leftOutBody, host, take.LeftOut, take.StartTXID, take.Predecessor)
	b.paging.Add(1)
	go func() {
		defer b.paging.Done()
		ctx, cancel := context.WithTimeout(context.Background(), leftOutPageLimit)
		defer cancel()
		if err := page(ctx, alerting.LevelWarning, subject, body); err != nil {
			log.Printf("ha_generation_left_out host=%s page failed: %v", host, err)
		}
	}()
}

const leftOutPageLimit = 30 * time.Second

const leftOutSubject = "%s started without some of its stored data."
const leftOutBody = "The store holds changes to %s up to transaction %d, but it started from transaction %d. The rest is in a stored copy that may not be reliable, so the start didn't use it. The old folder, %s, is kept for 7 days. To see what to do, follow \"Changes a start left out\" in the region HA runbook. (ha_generation_left_out)"

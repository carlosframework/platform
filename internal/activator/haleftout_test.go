package activator

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/replicagen"
)

const past = 900

// untrustedSnapshot leaves the sleeping host's database only in the store,
// with a snapshot up to txid by a release from before the writer number.
func (s *haSvc) untrustedSnapshot(t *testing.T, txid uint64) lease.Head {
	t.Helper()
	s.loseLocalDB(t)
	h, _ := s.head(t)
	h.CreatedBy.Writer = 0
	body, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	s.fx.PutObject(s.headKey(), body)
	s.fx.PutObject(s.loc()+"/"+h.Generation+"/0009/"+ltx.FormatFilename(1, ltx.TXID(txid)), []byte("a snapshot nobody opens"))
	return h
}

// A start that can't use the newest file its predecessor holds, here a
// snapshot by a release from before HeadCreator.Writer, serves from the
// uploads and pages once, naming both transactions and the folder that still
// has the rest. The start after it leaves nothing out.
func TestHAWakePagesWhatItLeavesOut(t *testing.T) {
	generationsBox(t, "on")
	s, e := haServiceEntry(t, "shop.example.com")
	pages := recordPages(s.b)
	s.insertRows(t, 0, 5)
	s.stopForTest(e)
	h := s.untrustedSnapshot(t, past)

	var err error
	if e, err = s.wakeForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, s.b.pathsFor(s.rt).dbPath); n != 5 {
		t.Fatalf("restored %d rows, want the uploads' 5", n)
	}
	now, _ := s.head(t)
	if now.CreatedBy.Writer != lease.WriterOneMoment || now.History[0].Generation != replicagen.Name(1) {
		t.Fatalf("head after the take %+v", now)
	}
	if now.History[0].LeftOut != past {
		t.Fatalf("history %+v does not say what the start left out, %d", now.History[0], past)
	}
	s.b.paging.Wait()
	p := pages()
	if len(p) != 1 || p[0].level != "warning" {
		t.Fatalf("pages %+v, want one warning", p)
	}
	for _, want := range []string{s.rt.Host, h.Generation, fmt.Sprintf("transaction %d", past), fmt.Sprintf("transaction %d", now.StartTXID)} {
		if !strings.Contains(p[0].body, want) {
			t.Errorf("the page lacks %q: %s", want, p[0].body)
		}
	}
	s.stopForTest(e)
	s.loseLocalDB(t)
	if e, err = s.wakeForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.stopForTest(e)
	s.b.paging.Wait()
	if p := pages(); len(p) != 1 {
		t.Fatalf("pages after the next start %+v, want none more", p)
	}
}

// A pager that doesn't answer never holds up the start.
func TestHAWakeDoesNotWaitForThePager(t *testing.T) {
	generationsBox(t, "on")
	s, e := haServiceEntry(t, "shop.example.com")
	s.insertRows(t, 0, 5)
	s.stopForTest(e)
	s.untrustedSnapshot(t, past)
	asked, answer := make(chan struct{}), make(chan struct{})
	s.b.Page = func(context.Context, string, string, string) error {
		close(asked)
		<-answer
		return nil
	}
	woke := make(chan error, 1)
	goTracked(func() {
		var err error
		e, err = s.wakeForTest(context.Background())
		woke <- err
	})
	<-asked
	select {
	case err := <-woke:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Error("the start waits for the pager")
		close(answer)
		<-woke
		return
	}
	close(answer)
	s.b.paging.Wait()
	s.stopForTest(e)
}

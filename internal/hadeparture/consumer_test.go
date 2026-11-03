package hadeparture

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

type testQueue struct {
	receive func(context.Context, time.Duration) ([]Message, error)
	deletes atomic.Int32
}

func (q *testQueue) Receive(ctx context.Context, d time.Duration) ([]Message, error) {
	return q.receive(ctx, d)
}
func (q *testQueue) Delete(context.Context, string) error { q.deletes.Add(1); return nil }
func waitClosed(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("channel open")
	}
}
func assertOpen(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
		t.Fatal("channel closed")
	default:
	}
}
func testConsumer() *Consumer {
	return NewConsumer(func(context.Context) error { return nil }, func(context.Context, Message) error { return nil }, nil)
}
func TestTerminationConsumerStartupBound(t *testing.T) {
	c := testConsumer()
	var initLeft, receiveLeft time.Duration
	c.initialize = func(ctx context.Context) error {
		d, ok := ctx.Deadline()
		if !ok {
			t.Error("no init deadline")
		}
		initLeft = time.Until(d)
		return nil
	}
	q := &testQueue{receive: func(ctx context.Context, poll time.Duration) ([]Message, error) {
		d, ok := ctx.Deadline()
		if !ok {
			t.Error("no receive deadline")
		}
		receiveLeft = time.Until(d)
		if poll != 20*time.Second {
			t.Error(poll)
		}
		return nil, nil
	}}
	life, err := c.Start(context.Background(), func(ctx context.Context) (Queue, error) {
		d, _ := ctx.Deadline()
		if time.Until(d) > 5*time.Second {
			t.Error("client deadline")
		}
		return q, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	waitClosed(t, life.Started())
	if initLeft <= 0 || initLeft > 5*time.Second || receiveLeft <= 0 || receiveLeft > 25*time.Second {
		t.Fatalf("deadlines %s %s", initLeft, receiveLeft)
	}
	// The consumer has no inventory interface. Missing/incomplete families and an unchanged index cannot gate this empty receive.
	if err := life.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, life.Done())
	if q.deletes.Load() != 0 {
		t.Fatal("early delete")
	}
}
func TestTerminationConsumerLifecycle(t *testing.T) {
	t.Run("durable receipt before started", func(t *testing.T) {
		entered, release := make(chan struct{}), make(chan struct{})
		c := testConsumer()
		c.record = func(ctx context.Context, m Message) error {
			if m.Receipt != "private" {
				t.Error("current receipt lost before controller")
			}
			close(entered)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		var receives atomic.Int32
		q := &testQueue{receive: func(ctx context.Context, _ time.Duration) ([]Message, error) {
			if receives.Add(1) > 1 {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return []Message{{ID: "one", Body: []byte("event"), Receipt: "private"}}, nil
		}}
		life, err := c.Start(context.Background(), func(context.Context) (Queue, error) { return q, nil })
		if err != nil {
			t.Fatal(err)
		}
		waitClosed(t, entered)
		assertOpen(t, life.Started())
		close(release)
		waitClosed(t, life.Started())
		_ = life.Stop(context.Background())
		if q.deletes.Load() != 0 {
			t.Fatal("early delete")
		}
	})
	t.Run("receive error then recovery", func(t *testing.T) {
		c := testConsumer()
		var calls atomic.Int32
		c.wait = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
		q := &testQueue{receive: func(ctx context.Context, _ time.Duration) ([]Message, error) {
			if calls.Add(1) == 1 {
				return nil, errors.New("offline")
			}
			return nil, nil
		}}
		life, err := c.Start(context.Background(), func(context.Context) (Queue, error) { return q, nil })
		if err != nil {
			t.Fatal(err)
		}
		waitClosed(t, life.Started())
		if !life.Running() {
			t.Fatal("not running")
		}
		if _, err = c.Start(context.Background(), func(context.Context) (Queue, error) { return q, nil }); err == nil {
			t.Fatal("second start")
		}
		_ = life.Stop(context.Background())
	})
	t.Run("parent cancels receive", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		c := testConsumer()
		entered := make(chan struct{})
		q := &testQueue{receive: func(ctx context.Context, _ time.Duration) ([]Message, error) {
			close(entered)
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		life, err := c.Start(ctx, func(context.Context) (Queue, error) { return q, nil })
		if err != nil {
			t.Fatal(err)
		}
		waitClosed(t, entered)
		cancel()
		if life.Running() {
			t.Fatal("running after cancel")
		}
		waitClosed(t, life.Done())
		assertOpen(t, life.Started())
		_ = life.Stop(context.Background())
	})
	t.Run("bounded stop joins import", func(t *testing.T) {
		c := testConsumer()
		entered, release := make(chan struct{}), make(chan struct{})
		c.work = func(context.Context) error { close(entered); <-release; return nil }
		q := &testQueue{receive: func(ctx context.Context, _ time.Duration) ([]Message, error) { <-ctx.Done(); return nil, ctx.Err() }}
		life, err := c.Start(context.Background(), func(context.Context) (Queue, error) { return q, nil })
		if err != nil {
			t.Fatal(err)
		}
		waitClosed(t, entered)
		ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
		defer cancel()
		if err := life.Stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		if life.Running() {
			t.Fatal("running")
		}
		assertOpen(t, life.Done())
		close(release)
		waitClosed(t, life.Done())
		_ = life.Stop(context.Background())
	})
	t.Run("unexpected worker exit", func(t *testing.T) {
		c := testConsumer()
		c.work = func(context.Context) error { return errors.New("worker_exit") }
		q := &testQueue{receive: func(ctx context.Context, _ time.Duration) ([]Message, error) { <-ctx.Done(); return nil, ctx.Err() }}
		life, err := c.Start(context.Background(), func(context.Context) (Queue, error) { return q, nil })
		if err != nil {
			t.Fatal(err)
		}
		waitClosed(t, life.Done())
		if life.Running() {
			t.Fatal("running")
		}
	})
}
func TestTerminationConsumerPacing(t *testing.T) {
	c := testConsumer()
	waits := make(chan time.Duration, 1)
	c.wait = func(ctx context.Context, d time.Duration) error {
		select {
		case waits <- d:
		default:
		}
		<-ctx.Done()
		return ctx.Err()
	}
	q := &testQueue{receive: func(context.Context, time.Duration) ([]Message, error) { return nil, nil }}
	life, err := c.Start(context.Background(), func(context.Context) (Queue, error) { return q, nil })
	if err != nil {
		t.Fatal(err)
	}
	waitClosed(t, life.Started())
	select {
	case d := <-waits:
		if d < 19*time.Second || d > 20*time.Second {
			t.Fatal(d)
		}
	case <-time.After(time.Second):
		t.Fatal("not paced")
	}
	_ = life.Stop(context.Background())
	for i, want := range []time.Duration{1, 2, 4, 8, 16, 30, 30} {
		got := retryDelay(i)
		if got < want*time.Second*8/10 || got > want*time.Second {
			t.Fatalf("retry %d: %s", i, got)
		}
	}
}

func TestTerminationConsumerStoppedNoticeJoinsWork(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	notice := make(chan struct{})
	c := NewConsumer(func(context.Context) error { return nil }, func(context.Context, Message) error { return nil }, func(ctx context.Context) error { close(entered); <-ctx.Done(); <-release; return nil })
	c.OnStopped = func() { close(notice) }
	q := &testQueue{receive: func(context.Context, time.Duration) ([]Message, error) { return nil, nil }}
	l, err := c.Start(t.Context(), func(context.Context) (Queue, error) { return q, nil })
	if err != nil {
		t.Fatal(err)
	}
	waitClosed(t, entered)
	waitClosed(t, l.Started())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_ = l.Stop(ctx)
	assertOpen(t, notice)
	assertOpen(t, l.Done())
	close(release)
	waitClosed(t, notice)
	waitClosed(t, l.Done())
}

func TestTerminationConsumerInitializationRetries(t *testing.T) {
	for _, stage := range []string{"journal", "queue"} {
		t.Run(stage, func(t *testing.T) {
			c := testConsumer()
			var calls atomic.Int32
			entered := make(chan struct{})
			c.work = func(ctx context.Context) error { close(entered); <-ctx.Done(); return ctx.Err() }
			failure := func() error {
				if calls.Add(1) < 8 {
					return errors.New("outage")
				}
				return nil
			}
			var waits []time.Duration
			c.wait = func(ctx context.Context, d time.Duration) error { waits = append(waits, d); return ctx.Err() }
			if stage == "journal" {
				c.initialize = func(context.Context) error { return failure() }
			}
			q := &testQueue{receive: func(context.Context, time.Duration) ([]Message, error) { return nil, nil }}
			life, err := c.Start(t.Context(), func(context.Context) (Queue, error) {
				if stage == "queue" {
					if err := failure(); err != nil {
						return nil, err
					}
				}
				return q, nil
			})
			if err != nil {
				t.Fatalf("retryable failure ended lifecycle: %v", err)
			}
			waitClosed(t, entered)
			waitClosed(t, life.Started())
			_ = life.Stop(context.Background())
			if calls.Load() != 8 {
				t.Fatal(calls.Load())
			}
			for i, seconds := range []time.Duration{1, 2, 4, 8, 16, 30, 30} {
				if waits[i] < seconds*time.Second*8/10 || waits[i] > seconds*time.Second {
					t.Fatal(waits)
				}
			}
		})
	}
}

func TestTerminationConsumerRecordErrorSignal(t *testing.T) {
	c := testConsumer()
	var queueErrors, recordErrors atomic.Int32
	c.OnRetry = func() { queueErrors.Add(1) }
	c.OnRecordRetry = func() { recordErrors.Add(1) }
	c.record = func(context.Context, Message) error { return errors.New("journal") }
	notified := make(chan struct{})
	c.wait = func(ctx context.Context, _ time.Duration) error { close(notified); <-ctx.Done(); return ctx.Err() }
	q := &testQueue{receive: func(context.Context, time.Duration) ([]Message, error) { return []Message{{ID: "one"}}, nil }}
	l, e := c.Start(t.Context(), func(context.Context) (Queue, error) { return q, nil })
	if e != nil {
		t.Fatal(e)
	}
	waitClosed(t, notified)
	assertOpen(t, l.Started())
	_ = l.Stop(context.Background())
	if queueErrors.Load() != 0 || recordErrors.Load() != 1 {
		t.Fatal(queueErrors.Load(), recordErrors.Load())
	}
}

func TestDepartureNoStoppedBeforeStarted(t *testing.T) {
	c := testConsumer()
	var stopped atomic.Int32
	c.OnStopped = func() { stopped.Add(1) }
	entered := make(chan struct{})
	c.initialize = func(ctx context.Context) error { close(entered); <-ctx.Done(); return ctx.Err() }
	l, err := c.Start(t.Context(), func(context.Context) (Queue, error) { return nil, errors.New("offline") })
	if err != nil {
		t.Fatal(err)
	}
	waitClosed(t, entered)
	if err = l.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if stopped.Load() != 0 {
		t.Fatal("stopped notice without Started")
	}
}

func TestDepartureRequestBudgetIdle(t *testing.T) {
	c := testConsumer()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	receives, records := 0, 0
	var elapsed time.Duration
	c.record = func(context.Context, Message) error { records++; return nil }
	c.wait = func(_ context.Context, d time.Duration) error {
		if d <= 19*time.Second || d > 20*time.Second {
			t.Errorf("idle interval %s", d)
		}
		elapsed += d
		if receives == 180 {
			cancel()
			return ctx.Err()
		}
		return nil
	}
	q := &testQueue{receive: func(_ context.Context, poll time.Duration) ([]Message, error) {
		if poll != 20*time.Second {
			t.Errorf("poll %s", poll)
		}
		receives++
		return nil, nil
	}}
	// Run the production receive loop with virtual waits for one quiet hour.
	c.receive(ctx, q)
	if receives != 180 || records != 0 || q.deletes.Load() != 0 || elapsed < 59*time.Minute || elapsed > time.Hour {
		t.Fatal(receives, records, q.deletes.Load(), elapsed)
	}
}

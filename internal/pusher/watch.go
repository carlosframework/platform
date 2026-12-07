package pusher

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"
)

// WatchEvery is how often ConfWatch looks at the key and grant files.
const WatchEvery = 5 * time.Second

// alertEvery is the least time between two ALERT lines of one kind.
const alertEvery = time.Minute

// errNotLoaded is the state before the first load.
var errNotLoaded = errors.New("pusher: the grant file has not been read")

// Armed is one loaded configuration and the provider-token state of each
// of its keys' signing identities.
type Armed struct {
	Conf   *Conf
	tokens map[identity]*Tokens
}

// Tokens is k's token state. k must be one of a.Conf's keys.
func (a *Armed) Tokens(k *Key) *Tokens { return a.tokens[k.identity()] }

// ConfWatch is the loaded grant file, reloaded when it or a key changes
// (polled every WatchEvery, and at once on Reload, which SIGHUP calls),
// with no restart (design §5). A load that fails refuses every send and
// fails health until a load succeeds, as the mailer's key does; it keeps
// the token state of the last good load, so a mistyped edit that is then
// fixed mints nothing for an unchanged key.
//
// Token state is keyed by signing identity (key ID, team ID and the
// .p8's bytes), so a grant-only edit or a SIGHUP mints nothing; a key
// whose identity changed gets new state. Transports are not held here:
// OnLoad hands each good configuration's keys to the APNs client, whose
// connKeyOf alone decides which transports stay (plan Task 2, option (c)).
type ConfWatch struct {
	dir    string
	logf   func(string, ...any)
	now    func() time.Time
	onLoad func([]*Key)

	mu        sync.Mutex
	cur       *Armed
	err       error
	seen      []seenFile
	lastAlert time.Time
}

// OpenConfWatch loads dir now. onLoad, when set, is called with the keys
// of every configuration that loads. A first load that fails is not an
// error here: the watch reports it on every send and health call, and
// tries again on every poll.
func OpenConfWatch(dir string, logf func(string, ...any), onLoad func([]*Key)) *ConfWatch {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	w := &ConfWatch{dir: dir, logf: logf, now: time.Now, onLoad: onLoad, err: errNotLoaded}
	w.Reload()
	return w
}

// Current is the configuration sends use, or the error that refuses them.
func (w *ConfWatch) Current() (*Armed, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return nil, w.err
	}
	return w.cur, nil
}

// Healthy is nil while the last load succeeded.
func (w *ConfWatch) Healthy() error {
	_, err := w.Current()
	return err
}

// Check reloads when a file the last load read has changed, or while the
// last load failed (a missing .p8 may since have been written, which no
// file the failed load read would show).
func (w *ConfWatch) Check() {
	w.mu.Lock()
	stale := w.err != nil || changed(w.seen)
	w.mu.Unlock()
	if stale {
		w.Reload()
	}
}

// Reload reads the files again, whatever changed.
func (w *ConfWatch) Reload() {
	conf, seen, err := loadConf(w.dir)
	w.mu.Lock()
	if err != nil {
		w.err, w.seen = err, nil
		now := w.now()
		alert := w.lastAlert.IsZero() || now.Sub(w.lastAlert) >= alertEvery
		if alert {
			w.lastAlert = now
		}
		w.mu.Unlock()
		if alert {
			w.logf("ALERT pusher: the grant file or a key did not load, so every push is refused until it does: %v", err)
		}
		return
	}
	next := &Armed{Conf: conf, tokens: map[identity]*Tokens{}}
	for _, k := range conf.Keys {
		id := k.identity()
		if w.cur != nil {
			if t, ok := w.cur.tokens[id]; ok {
				next.tokens[id] = t
				continue
			}
		}
		next.tokens[id] = NewTokens(k)
	}
	recovered := w.err != nil && !errors.Is(w.err, errNotLoaded)
	w.cur, w.err, w.seen = next, nil, seen
	onLoad := w.onLoad
	w.mu.Unlock()
	if onLoad != nil {
		onLoad(conf.Keys)
	}
	if recovered {
		w.logf("pusher: the grant file loaded again: %d keys, %d grants", len(conf.Keys), len(conf.Grants))
	} else {
		w.logf("pusher: the grant file loaded: %d keys, %d grants", len(conf.Keys), len(conf.Grants))
	}
}

// Run polls every interval and reloads on each value from hup, until ctx
// ends.
func (w *ConfWatch) Run(ctx context.Context, every time.Duration, hup <-chan os.Signal) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.Check()
		case <-hup:
			w.Reload()
		}
	}
}

// changed reports whether any file is no longer the one read: another
// modification time, size or inode, or gone. Nothing read is changed.
func changed(seen []seenFile) bool {
	if len(seen) == 0 {
		return true
	}
	for _, f := range seen {
		now, err := os.Stat(f.path)
		if err != nil || !now.ModTime().Equal(f.fi.ModTime()) || now.Size() != f.fi.Size() || !os.SameFile(now, f.fi) {
			return true
		}
	}
	return false
}

package mailer

import (
	"errors"
	"net"
	"time"
)

// errNoPeerRule is the refusal a listener with no peer rule gives every
// connection: a mailer that was not told who may dial it admits nobody.
var errNoPeerRule = errors.New("no peer rule configured")

// vettedListener runs the peer rule inside Accept, so a refused peer is
// closed before net/http reads a byte from it (platform mail submission
// design, decision 3). It is instancectl's vettedListener, copied rather
// than shared so that package's body stays as it is.
type vettedListener struct {
	net.Listener
	ok   func(net.Conn) error
	logf func(string, ...any)
	now  func() time.Time

	// lastLog and suppressed hold the refusal log to one line a second: a
	// refused peer reconnecting in a loop would otherwise flood the journal
	// at its own rate. Accept runs on net/http's one accept goroutine, so
	// these need no lock.
	lastLog    time.Time
	suppressed int
}

func (v *vettedListener) Accept() (net.Conn, error) {
	for {
		c, err := v.Listener.Accept()
		if err != nil {
			return nil, err
		}
		check := v.ok
		if check == nil {
			check = func(net.Conn) error { return errNoPeerRule }
		}
		if err := check(c); err != nil {
			v.logRefusal(err)
			c.Close()
			continue
		}
		return c, nil
	}
}

func (v *vettedListener) logRefusal(err error) {
	now := v.now()
	if !v.lastLog.IsZero() && now.Sub(v.lastLog) < time.Second {
		v.suppressed++
		return
	}
	if v.suppressed > 0 {
		v.logf("mailer: refused connection: %v (%d more refusals suppressed)", err, v.suppressed)
	} else {
		v.logf("mailer: refused connection: %v", err)
	}
	v.lastLog = now
	v.suppressed = 0
}

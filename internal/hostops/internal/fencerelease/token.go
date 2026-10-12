package fencerelease

import "sync/atomic"

type token struct {
	host, incarnation, op, rollback, target string
	gen                                     uint64
	live                                    *atomic.Bool
}

type Token = token

// New is inside hostops' import boundary. The recovery grant calls it only
// after checking the record, sequence, freeze and exact claim observation.
func New(host, incarnation string, gen uint64, op, rollback, target string) Token {
	live := new(atomic.Bool)
	live.Store(true)
	return token{host: host, incarnation: incarnation, gen: gen, op: op, rollback: rollback, target: target, live: live}
}
func (t token) Consume(host, incarnation string, gen uint64, op, rollback, target string) bool {
	return t.live != nil && t.host == host && t.incarnation == incarnation && t.gen == gen && t.op == op && t.rollback == rollback && t.target == target && t.live.CompareAndSwap(true, false)
}
func (t token) Revoke() {
	if t.live != nil {
		t.live.Store(false)
	}
}

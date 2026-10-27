// Package hafresh holds region HA's lock vocabulary: who owns a lease
// (the owner string a box writes into lock.json) and, in later tasks, the
// release marker and the decisions read from a lock.
package hafresh

import (
	"strconv"
	"strings"
)

// Self is this box's identity as a lease owner: its reference (the label
// it publishes metrics under), its cloud instance id ("" until known),
// and the cloud account and region it runs in. OwnerFor writes only the
// reference and the instance id.
type Self struct{ Ref, IID, Account, Region string }

// Complete reports whether all four fields are known.
func (s Self) Complete() bool {
	return s.Ref != "" && s.IID != "" && s.Account != "" && s.Region != ""
}

// Owner is a parsed owner string.
type Owner struct {
	Ref, IID string
	PID      int
	HA       bool
}

const ownerPrefix = "box/v1;"

// OwnerFor is the owner string a box writes into a lock:
// box/v1;ref=<ref>;iid=<instance id>;pid=<pid>, with ;ha=1 on an HA
// lock. iid= is left out while the instance id is unknown.
func OwnerFor(s Self, pid int, ha bool) string {
	var b strings.Builder
	b.WriteString(ownerPrefix + "ref=" + s.Ref)
	if s.IID != "" {
		b.WriteString(";iid=" + s.IID)
	}
	b.WriteString(";pid=" + strconv.Itoa(pid))
	if ha {
		b.WriteString(";ha=1")
	}
	return b.String()
}

// ParseOwner reads an owner string OwnerFor wrote, strictly: ref, iid
// (optional), pid and ha (optional, only "1"), in that order, each with a
// non-empty value, pid a positive decimal with no sign or leading zero,
// nothing else. Any other string (a legacy host:pid owner, a tombstone's
// moved:<id>, a release marker's owner) is not a box owner: ok is false.
func ParseOwner(s string) (Owner, bool) {
	rest, ok := strings.CutPrefix(s, ownerPrefix)
	if !ok {
		return Owner{}, false
	}
	fields := strings.Split(rest, ";")
	var o Owner
	next := func(name string) (string, bool) {
		if len(fields) == 0 {
			return "", false
		}
		k, v, found := strings.Cut(fields[0], "=")
		if !found || k != name || v == "" || strings.Contains(v, "=") {
			return "", false
		}
		fields = fields[1:]
		return v, true
	}
	if o.Ref, ok = next("ref"); !ok {
		return Owner{}, false
	}
	if len(fields) > 0 && strings.HasPrefix(fields[0], "iid=") {
		if o.IID, ok = next("iid"); !ok {
			return Owner{}, false
		}
	}
	pid, ok := next("pid")
	if !ok {
		return Owner{}, false
	}
	n, err := strconv.Atoi(pid)
	if err != nil || n <= 0 || strconv.Itoa(n) != pid {
		return Owner{}, false
	}
	o.PID = n
	if len(fields) > 0 {
		if v, ok := next("ha"); !ok || v != "1" {
			return Owner{}, false
		}
		o.HA = true
	}
	if len(fields) != 0 {
		return Owner{}, false
	}
	return o, true
}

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
// the cloud account and region it runs in, and the kernel boot id ("" when
// it can't be read). OwnerFor writes the reference, the instance id and,
// on a legacy lock only, the boot.
type Self struct{ Ref, IID, Account, Region, Boot string }

// Complete reports whether the four cloud identity fields are known. The
// boot is not one of them.
func (s Self) Complete() bool {
	return s.Ref != "" && s.IID != "" && s.Account != "" && s.Region != ""
}

// Owner is a parsed owner string.
type Owner struct {
	Ref, IID string
	PID      int
	Boot     string
	HA       bool
}

const ownerPrefix = "box/v1;"

// OwnerFor is the owner string a box writes into a lock:
// box/v1;ref=<ref>;iid=<instance id>;pid=<pid>, then ;boot=<boot id> on a
// legacy lock or ;ha=1 on an HA lock. iid= is left out while the instance
// id is unknown, boot= while the boot id is (#451). An HA owner never
// carries a boot: a binary that predates the field cannot parse it and
// would read the HA lock as a legacy one.
func OwnerFor(s Self, pid int, ha bool) string {
	var b strings.Builder
	b.WriteString(ownerPrefix + "ref=" + s.Ref)
	if s.IID != "" {
		b.WriteString(";iid=" + s.IID)
	}
	b.WriteString(";pid=" + strconv.Itoa(pid))
	if !ha && s.Boot != "" {
		b.WriteString(";boot=" + s.Boot)
	}
	if ha {
		b.WriteString(";ha=1")
	}
	return b.String()
}

// ParseOwner reads an owner string OwnerFor wrote, strictly: ref, iid
// (optional), pid, then either boot (optional) or ha (optional, only "1"),
// never both, in that order, each with a non-empty value, pid a positive decimal with no sign or leading zero,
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
	if len(fields) > 0 && strings.HasPrefix(fields[0], "boot=") {
		if o.Boot, ok = next("boot"); !ok {
			return Owner{}, false
		}
	}
	if len(fields) > 0 && o.Boot == "" {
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

// PreviousBoot reports whether o is a legacy lock this same box wrote under
// an earlier kernel boot (#451): the same non-empty instance id and the
// same reference, and two known boot ids that differ. Such a lock is dead
// even while it is unexpired, since no process of an earlier boot survives
// into a new kernel, so the box may take it at once instead of waiting out
// the lease. The same boot (an agent restart, whose instance units may
// still run), another instance (a box cloned from this one's disk shares
// its machine id, not its instance id), an owner or a self with no boot
// id, and every HA owner answer false.
func PreviousBoot(o Owner, self Self) bool {
	return !o.HA && self.IID != "" && o.IID == self.IID && o.Ref == self.Ref &&
		o.Boot != "" && self.Boot != "" && o.Boot != self.Boot
}

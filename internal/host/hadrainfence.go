package host

// The retained start fence (region HA spec §25.15 R3.1, H5 amended).
// group-maintenance drain installs it, bound to the drain transaction,
// and only drain --cancel and fence-clear of the same transaction remove
// it. While it is present the agent's tenant start gate refuses every
// start. The agent reads it at start and at every start decision, so a
// restarted agent is fenced too.
//
// Where it lives. The group-maintenance verbs own
// /run/carlos-group-maintenance, but that directory is root's alone
// (0700; tmpfiles, openMaintenanceDirectory, consumeGroupAction and
// checkGroupMaintenanceDirectory all insist on it), and the agent runs as
// carlos, so it could never read a fence there. The fence therefore has
// its own directory, /var/lib/carlos-group-fence, which the same verbs
// create and own: root's, 0755, holding fence.json, root's, 0644. The
// agent can read it and cannot write, rename or remove it (only root
// writes /var/lib and the directory; the agent's unit is
// ProtectSystem=strict, which leaves /var/lib readable). It is on
// persistent storage, not /run, so a member that reboots in the middle
// of a transaction comes back fenced (Task 7's reboot gap): only
// drain --cancel and fence-clear of the transaction lift it.
//
// Reading fails closed: an absent directory or file is no fence; a fence
// that is present but cannot be read, is not root's, is writable by
// others or does not parse is a fence of an unknown transaction, which
// refuses starts as any fence does and which only fence-clear by hand
// (after the operator removes it) ends.

import (
	"bytes"
	"encoding/json"
	"errors"
)

const (
	groupFenceDir  = "/var/lib/carlos-group-fence"
	groupFenceFile = "fence.json"
	// groupFenceMax bounds the fence body read.
	groupFenceMax = 1024
)

var (
	errFenceOther   = errors.New("another transaction's start fence is installed")
	errFenceInvalid = errors.New("the start fence is not valid")
)

// startFence is the fence file's body.
type startFence struct {
	V           int    `json:"v"`
	Transaction string `json:"transaction"`
	At          int64  `json:"at"`
}

// fenceState is one read of the fence: Present, and Transaction when it
// parsed. Present with Err set is a fence that cannot be read or is not
// valid: it fences all the same.
type fenceState struct {
	Present     bool
	Transaction string
	Err         error
}

func decodeStartFence(b []byte) (startFence, error) {
	var f startFence
	if len(b) > groupFenceMax {
		return f, errFenceInvalid
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(&f) != nil || d.More() || f.V != 1 || !groupTransactionID.MatchString(f.Transaction) {
		return startFence{}, errFenceInvalid
	}
	return f, nil
}

// groupStartFence is the fence the agent reads: the production path,
// owned by root. Tests point it at a fixture with their own owner.
var groupStartFence = fenceLocation{root: "/", dir: groupFenceDir, owner: 0}

// fenceLocation names a fence directory, the root its ancestors are
// opened from, and the owner it and its file must have.
type fenceLocation struct {
	root, dir string
	owner     int
}

// fenced is the agent's start-gate read: whether any fence is present.
func (l fenceLocation) fenced() bool { return l.read().Present }

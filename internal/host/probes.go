// The box-side half of the fleet status page's Probes contract
// (internal/status.Probes): every function here reads local kernel/OS state
// and MUST fail toward nil, never a guessed zero — status.CollectBox already
// treats a nil probe as "unknown, publish null" everywhere, so a probe that
// invents a number on failure would silently turn an honest unknown into a
// false reading on the public page. Deliberately small, single-purpose
// functions (rather than one combined "gather everything" call) so
// host_test.go's statusTick tests never have to touch /proc or a live
// syscall — they inject a status.Probes fixture directly and never call
// anything in this file.
package host

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// readMachineID reads /etc/machine-id, trimmed. Unreadable (missing file,
// permission denied — plausible inside some containers) -> "", NOT a
// hash-of-hostname fallback. A hostname-derived id would look exactly like a
// real one to status.Label, silently manufacturing a stable-looking label
// for a box that never actually reported a machine id; "" is honest instead
// — it still hashes to a deterministic Label(""), it just always means "this
// probe never worked," which is the true state of affairs.
func readMachineID() string {
	b, err := os.ReadFile("/etc/machine-id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// readMemFrac reads /proc/meminfo's MemAvailable/MemTotal (both in kB) and
// returns the used fraction (1 - available/total). MemAvailable (not
// MemFree) is the kernel's own "how much could a new process actually get
// without swapping" estimate — it already accounts for reclaimable
// page/slab cache, which MemFree does not, so MemFree would read as
// permanently "critical" on any box with a healthy page cache. Either field
// missing or unparsable -> nil.
func readMemFrac() *float64 {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return nil
	}
	defer f.Close()

	var totalKB, availKB int64
	haveTotal, haveAvail := false, false
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		v, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			totalKB, haveTotal = v, true
		case "MemAvailable:":
			availKB, haveAvail = v, true
		}
	}
	if err := scanner.Err(); err != nil || !haveTotal || !haveAvail || totalKB <= 0 {
		return nil
	}
	frac := float64(totalKB-availKB) / float64(totalKB)
	return &frac
}

// readDiskFrac reports how full the data volume is (1 - available/total),
// via syscall.Statfs on dataDir() — /data by default, CARLOS_DATA_DIR when
// set, matching every other on-box path in this package. There is no
// existing "floor" config to mirror: ops/litestream (grepped before writing
// this) carries no reserved-space setting, so this is the plain fraction,
// not a fraction-of-headroom-above-a-floor. Statfs failure (unmounted,
// missing dir) -> nil; a zero-block filesystem (shouldn't happen, but would
// divide by zero) also -> nil rather than a crash.
func readDiskFrac() *float64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dataDir(), &st); err != nil {
		return nil
	}
	if st.Blocks == 0 {
		return nil
	}
	total := float64(st.Blocks) * float64(st.Bsize)
	avail := float64(st.Bavail) * float64(st.Bsize)
	frac := 1 - avail/total
	return &frac
}

// listeningProbe answers status.Probes.Listening by reading /proc/net/unix
// — the kernel's own table of bound unix-domain sockets — rather than
// dialing sock. Dialing would itself be a connection attempt on a
// hibernating tenant's socket, which is exactly the event that wakes it: the
// probe would falsify the very thing it's trying to observe. Presence of
// sock's path in the table is the awake signal (an exec-backed hibernating
// route's socket only exists in the kernel while the spawned child holds it
// open; asleep, the child is gone and the entry is gone with it); absence is
// asleep. Only a failure to read the table at all -> nil ("unknown"), which
// is what makes CollectBox null the whole Awake/Asleep pair for this box
// rather than reporting a guess.
func listeningProbe(sock string) *bool {
	f, err := os.Open("/proc/net/unix")
	if err != nil {
		return nil
	}
	defer f.Close()

	found := false
	scanner := bufio.NewScanner(f)
	scanner.Scan() // header line ("Num RefCount Protocol Flags Type St Inode Path") — not a data row
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 0 {
			continue
		}
		// Path, when present, is always the last column; sockets with no
		// Path (anonymous socketpairs) simply never match sock.
		if fields[len(fields)-1] == sock {
			found = true
			break
		}
	}
	if err := scanner.Err(); err != nil {
		return nil
	}
	return &found
}

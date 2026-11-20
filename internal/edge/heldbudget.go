package edge

// The held-stream caps (spec 2026-10-28-edge-held-streams-design.md §3.6,
// rev 4) and the box budget PerBox comes from.

const (
	// heldPerHost is the most streams one host holds on one edge. Rastrillo's
	// live hub serves at most 1,000 streams per process (live.Config
	// MaxStreams), and an app left at systemd's default soft limit of 1,024
	// open files cannot take many more, so holding more would only queue
	// legs the app refuses.
	heldPerHost = 1000

	// heldStreamCost is the most one held stream is taken to cost the edge in
	// memory. Measured 2026-11-20 over TLS and HTTP/2, one connection per
	// browser: about 95 KiB while the host sleeps and 232 KiB with its leg
	// open (seven goroutines and their buffers); rounded up.
	heldStreamCost = 256 << 10

	// heldMemoryShare: held streams, every one with its leg open, may take
	// 1/heldMemoryShare of the box's memory.
	heldMemoryShare = 8

	// heldStreamFiles is the open files one held stream takes: the browser's
	// connection, and the leg's while the host is awake.
	heldStreamFiles = 2

	// heldFileReserve is the open files left for everything else the edge
	// does before held streams may take any.
	heldFileReserve = 8192

	// heldPerChannel caps the streams held for requests a tunnel or link
	// channel delivered (fleet boxes, linked deployments), all channels
	// together. Each keeps one HTTP/2 stream of its channel open for its life,
	// and a channel serves 250 at once (tunnelclient.DefaultLimits) for every
	// request the hub sends: with the hub's 128 upgrades (tunnelUpgradeCap)
	// this leaves 58 for plain requests. A plain request finding none waits
	// for one, so without this cap one busy page could stall every app on
	// the box.
	heldPerChannel = 64
)

// heldPerBox is the box's cap on held streams: as many as fit in
// 1/heldMemoryShare of memBytes at heldStreamCost each, never fewer than
// heldPerHost so that every box can hold one full host, and never more than
// the open-file limit nofile leaves room for after heldFileReserve. A zero
// memBytes or nofile means unknown, and that bound is left out.
//
// For scale, by the memory the kernel reports (a little under the instance
// size): a 1 or 2 GiB box gets 1,000 (the floor), 4 GiB about 2,000, 8 GiB
// about 4,000 and 16 GiB about 8,000.
func heldPerBox(memBytes, nofile uint64) int {
	n := uint64(heldPerHost)
	if m := memBytes / heldMemoryShare / heldStreamCost; m > n {
		n = m
	}
	if nofile > 0 {
		f := uint64(0)
		if nofile > heldFileReserve {
			f = (nofile - heldFileReserve) / heldStreamFiles
		}
		n = min(n, f)
	}
	return int(min(n, 1<<30))
}

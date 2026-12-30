package activator

// InstancesRunning is how many instances this agent may still have a process
// of: every entry but one whose stop has only its final checkpoint left,
// every failed wake not proven stopped, and every release command. A worker
// whose row is gone runs on as an entry of its own, and as a child of the
// agent that no systemd unit shows, so this is the one count it is in (#457).
func (a *Service) InstancesRunning() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := len(a.releaseOps)
	for _, e := range a.entries {
		if e.state == actStopping && (e.checkpointUnproven || e.checkpointBusy) {
			continue
		}
		n++
	}
	for _, u := range a.unprovenWakes {
		if !checkpointWake(u) {
			n++
		}
	}
	return n
}

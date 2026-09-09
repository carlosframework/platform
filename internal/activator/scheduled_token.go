package activator

// PrepareScheduledToken serializes token preparation with the local maintenance
// fence. A preparation already in progress finishes before the fence is installed;
// a fenced host never enters prepare. The callback must not reenter Service.
// This does not authorize a wake or establish durable maintenance authority.
func (a *Service) PrepareScheduledToken(host string, prepare func() (string, error)) (string, error) {
	if a == nil || prepare == nil {
		return "", ErrFenced
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fences[host] != 0 {
		return "", ErrFenced
	}
	return prepare()
}

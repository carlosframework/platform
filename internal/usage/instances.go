package usage

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// InstancesPrefix is the family of per-instance day objects, outside
// usage/edge/ so the economics sweep's box discovery never sees it.
const InstancesPrefix = "usage/instances/"

// InstanceFromKey is the attribution start. "@" is allowed in no box label,
// so it never collides with a box directory.
const InstanceFromKey = "usage/instances/@from.json"

// InstanceBucket is one meter key: the Unix hour (seconds/3600) the
// exchange completed in, and the route row's owner and instance host.
type InstanceBucket struct {
	Hour                   int64
	Account, App, Instance string
}

// InstanceCount is one instance's counts. The hop fields are the existing
// subset annotation: inside the totals, never added to them.
type InstanceCount struct {
	Requests    int64 `json:"requests"`
	BytesOut    int64 `json:"bytes_out"`
	HopRequests int64 `json:"hop_requests,omitempty"`
	HopBytesOut int64 `json:"hop_bytes_out,omitempty"`
}

// Add sums o into c.
func (c *InstanceCount) Add(o InstanceCount) {
	c.Requests += o.Requests
	c.BytesOut += o.BytesOut
	c.HopRequests += o.HopRequests
	c.HopBytesOut += o.HopBytesOut
}

// InstanceDay is one app's counts on one box and date.
type InstanceDay struct {
	V         int                      `json:"v"` // 1
	Box       string                   `json:"box"`
	Date      string                   `json:"date"`
	Account   string                   `json:"account"`
	App       string                   `json:"app"`
	Applied   map[string]string        `json:"applied"`   // writer id -> last batch id
	Instances map[string]InstanceCount `json:"instances"` // host -> counts; "" = unattributable
}

// ErrInstanceKey is returned for a key built from an unsafe segment or date.
var ErrInstanceKey = errors.New("usage: not a safe instance usage key")

// ErrInstanceDayMismatch is returned when a day's body disagrees with its key.
var ErrInstanceDayMismatch = errors.New("usage: instance day does not match its key")

const instanceDateLayout = "2006-01-02"

// instanceSegment reports whether s is one plain key segment: not empty, not
// "." or "..", no slash (the console's keySegment rule).
func instanceSegment(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.Contains(s, "/")
}

// InstanceDayKey is usage/instances/<box>/<date>/<account>/<app>.json.
func InstanceDayKey(box, date, account, app string) (string, error) {
	for _, s := range []string{box, date, account, app} {
		if !instanceSegment(s) {
			return "", ErrInstanceKey
		}
	}
	if _, err := time.Parse(instanceDateLayout, date); err != nil {
		return "", ErrInstanceKey
	}
	return InstancesPrefix + box + "/" + date + "/" + account + "/" + app + ".json", nil
}

// ParseInstanceDayKey is the inverse of InstanceDayKey.
func ParseInstanceDayKey(key string) (box, date, account, app string, ok bool) {
	rest, found := strings.CutPrefix(key, InstancesPrefix)
	if !found {
		return "", "", "", "", false
	}
	rest, found = strings.CutSuffix(rest, ".json")
	if !found {
		return "", "", "", "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 4 {
		return "", "", "", "", false
	}
	box, date, account, app = parts[0], parts[1], parts[2], parts[3]
	if got, err := InstanceDayKey(box, date, account, app); err != nil || got != key {
		return "", "", "", "", false
	}
	return box, date, account, app, true
}

// DecodeInstanceDay parses raw and checks it names the same box, date,
// account and app as key.
func DecodeInstanceDay(key string, raw []byte) (InstanceDay, error) {
	var d InstanceDay
	if err := json.Unmarshal(raw, &d); err != nil {
		return InstanceDay{}, fmt.Errorf("usage: parse %s: %w", key, err)
	}
	box, date, account, app, ok := ParseInstanceDayKey(key)
	if !ok {
		return InstanceDay{}, fmt.Errorf("%w: %s", ErrInstanceKey, key)
	}
	if d.V != 1 || d.Box != box || d.Date != date || d.Account != account || d.App != app {
		return InstanceDay{}, fmt.Errorf("%w: %s", ErrInstanceDayMismatch, key)
	}
	return d, nil
}

// Merge sums counts into the day and records batch as writer's last batch.
// It never removes another writer's marker.
func (d *InstanceDay) Merge(writer, batch string, counts map[string]InstanceCount) {
	if d.Applied == nil {
		d.Applied = map[string]string{}
	}
	if d.Instances == nil {
		d.Instances = map[string]InstanceCount{}
	}
	for host, c := range counts {
		cur := d.Instances[host]
		cur.Add(c)
		d.Instances[host] = cur
	}
	d.Applied[writer] = batch
}

// HourDate is the UTC date of a Unix hour.
func HourDate(hour int64) string {
	return time.Unix(hour*3600, 0).UTC().Format(instanceDateLayout)
}

// InstanceFrom is the attribution start object.
type InstanceFrom struct {
	From       string    `json:"from"`       // first day of a UTC month, "2006-01-02"
	Activation time.Time `json:"activation"` // HostsState.At when written
}

package geo

import (
	"log"
	"math"
	"net"
	"sync"
	"time"

	"github.com/oschwald/maxminddb-golang"
)

// Locator turns a client address into a point. A nil Locator, or a nil
// *MMDB, locates nothing: the IP step is optional (spec §6.2).
type Locator interface {
	Locate(ip net.IP) (Point, bool)
}

// MMDB is an operator-supplied MaxMind-format database
// (CONSOLE_GEOIP_DB). lookup is the reader's Lookup, a field so a test can
// prove which addresses ever reach it.
type MMDB struct {
	r      *maxminddb.Reader
	lookup func(ip net.IP, result any) error
}

// OpenMMDB opens and verifies the file. An error means "IP step off"; the
// console logs it once and starts anyway.
func OpenMMDB(path string) (*MMDB, error) {
	r, err := maxminddb.Open(path)
	if err != nil {
		return nil, err
	}
	if err := r.Verify(); err != nil {
		r.Close()
		return nil, err
	}
	return &MMDB{r: r, lookup: r.Lookup}, nil
}

// Close releases the mapping.
func (m *MMDB) Close() error {
	if m == nil || m.r == nil {
		return nil
	}
	return m.r.Close()
}

type mmdbRecord struct {
	Location struct {
		Latitude  *float64 `maxminddb:"latitude"`
		Longitude *float64 `maxminddb:"longitude"`
	} `maxminddb:"location"`
	Country struct {
		ISOCode string `maxminddb:"iso_code"`
	} `maxminddb:"country"`
	RegisteredCountry struct {
		ISOCode string `maxminddb:"iso_code"`
	} `maxminddb:"registered_country"`
}

var (
	lookupErrMu   sync.Mutex
	lookupErrLast time.Time
)

// Locate returns the record's location (City databases), else its
// country's point, else its registered country's. A lookup error is a
// miss, logged as a FIXED category at most once a minute: the reader's
// own error text can contain the address (spec §6.5).
func (m *MMDB) Locate(ip net.IP) (Point, bool) {
	if m == nil || m.lookup == nil || !Locatable(ip) {
		return Point{}, false
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	var rec mmdbRecord
	if err := m.lookup(ip, &rec); err != nil {
		lookupErrMu.Lock()
		if time.Since(lookupErrLast) > time.Minute {
			lookupErrLast = time.Now()
			log.Print("geo: a GeoIP lookup failed and was treated as a miss")
		}
		lookupErrMu.Unlock()
		return Point{}, false
	}
	if rec.Location.Latitude != nil && rec.Location.Longitude != nil {
		p := Point{*rec.Location.Latitude, *rec.Location.Longitude}
		if !onTheGlobe(p) {
			// A structurally valid database can still carry a malformed
			// location (final review). It is a miss, not a point that
			// ranks regions from nowhere, and not a fall-through to the
			// record's country: a record wrong in one field is not
			// trusted on the next.
			return Point{}, false
		}
		return p, true
	}
	if p, ok := CountryPoint(rec.Country.ISOCode); ok {
		return p, true
	}
	return CountryPoint(rec.RegisteredCountry.ISOCode)
}

// onTheGlobe is false for nonfinite coordinates, a latitude outside
// [-90, 90] or a longitude outside [-180, 180]. Both bounds are inclusive:
// the poles and the antimeridian are places.
func onTheGlobe(p Point) bool {
	finite := func(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }
	return finite(p.Lat) && finite(p.Lon) && p.Lat >= -90 && p.Lat <= 90 && p.Lon >= -180 && p.Lon <= 180
}

var cgnat = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

// Locatable is false for addresses that say nothing about where a person
// is: loopback, private, link-local, CGNAT and unspecified.
func Locatable(ip net.IP) bool {
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || cgnat.Contains(ip) {
		return false
	}
	return true
}

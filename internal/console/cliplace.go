package console

// The approval page's location line (agent login by link, spec §3): where a
// login dialled from, as the platform GeoIP answer gives it. The answer has
// no city, so this is a country and perhaps a subdivision; with no answer it
// is empty and the page shows the address alone. The country is shown by
// name, the subdivision by its code in brackets (cliPlaceText).

import (
	"net"

	"github.com/carlosframework/platform/internal/geoip"
)

// cliPlace is the location beside a login's address, with the credit the
// answering database's licence asks for when it asks for one.
type cliPlace struct{ Text, Attribution, AttributionURL string }

// cliPlaceFor looks remoteAddr up once. The place, its source and its
// attribution all come from that one snapshot, so a database swap between
// the lookup and the render can never credit the wrong database (geoip spec
// §5.4). remoteAddr is a stored CLIAuthRequest.RemoteAddr, "ip" or
// "ip:port"; anything else, a nil or empty reader, and a miss all answer the
// zero cliPlace. The address is never logged.
func (s *Server) cliPlaceFor(remoteAddr string) cliPlace {
	if s.cfg.GeoIPReader == nil {
		return cliPlace{}
	}
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return cliPlace{}
	}
	a := geoip.FromSnapshot(s.cfg.GeoIPReader.Lookup(ip))
	if a.State != geoip.StateHit || a.Country == "" {
		return cliPlace{}
	}
	p := cliPlace{Text: cliPlaceText(a.Country, a.Subdivision)}
	if at, ok := geoip.AttributionFor(a.Source); ok {
		p.Attribution, p.AttributionURL = at.Text, at.URL
	}
	return p
}

// cliPlaceText names the country (countryName, falling back to the code it
// cannot name) with the subdivision code in brackets when there is one:
// "United Kingdom (GB-ENG)", or "United Kingdom".
func cliPlaceText(country, subdivision string) string {
	if subdivision != "" {
		return countryName(country) + " (" + subdivision + ")"
	}
	return countryName(country)
}

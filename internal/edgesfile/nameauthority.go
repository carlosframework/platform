package edgesfile

import "strings"

type NameClass uint8

const (
	NameRoute NameClass = iota
	NameAlias
	NameCertificate
)

type NameState uint8

const (
	NameAbsent NameState = iota
	NameHeld
	NameDialable
)

// NameClaim keeps namespace authority separate from service eligibility.
// Callers supply claims in stable file order, with local claims first.
type NameClaim struct {
	Source                   string
	Name                     string
	Class                    NameClass
	Account, App, TargetHost string
	Stamp                    int64
	Incarnation, ServingSeq  uint64
	Eligible                 bool
	// Fleet marks a claim from a "fleet" entry (hub HA spec §3.3): its
	// eligibility is the fleet rule (AdmissionFields.ClaimEligible), and
	// an alternative to it is chosen by the fleet candidate rule.
	Fleet          bool
	AdmissionAware bool
	Local          bool
	Dial, Box      string
}

type NameResolution struct {
	State          NameState
	RouteExists    bool
	AdmissionAware bool
	Authority      NameClaim
	Serving        NameClaim
}

func (c NameClaim) order() DialOrder {
	return DialOrder{Alias: c.Class == NameAlias, Stamp: c.Stamp, Incarnation: c.Incarnation, ServingSeq: c.ServingSeq, TargetHost: c.TargetHost}
}

// NameClassOf interprets the existing wire row without changing its shape.
func NameClassOf(role string, alias bool) NameClass {
	if role != RoleHome {
		return NameCertificate
	}
	if alias {
		return NameAlias
	}
	return NameRoute
}

// ResolveNameAuthority first chooses ownership, then a serving claim of that
// owner and target. A closed wildcard yields to an eligible catch-all, but
// retains its children when no serving catch-all claims them.
func ResolveNameAuthority(name string, local []NameClaim, peers []NameClaim) NameResolution {
	var exact, fallback []NameClaim
	wildcard := ""
	if i := strings.IndexByte(name, '.'); i > 0 {
		wildcard = "*" + name[i:]
	}
	for _, claims := range [][]NameClaim{local, peers} {
		for _, c := range claims {
			if c.Class == NameCertificate {
				continue
			}
			if c.Name == name {
				exact = append(exact, c)
			} else if c.Name == wildcard {
				fallback = append(fallback, c)
			}
		}
	}
	claims := exact
	if len(claims) == 0 {
		claims = fallback
		var eligible []NameClaim
		for _, c := range fallback {
			if c.Eligible {
				eligible = append(eligible, c)
			}
		}
		if len(eligible) > 0 {
			claims = eligible
		}
		// A concrete name already served by a local catch-all keeps that
		// answer. Peer wildcards only supply a fallback when local has none.
		for _, c := range fallback {
			if c.Local && c.Eligible {
				claims = []NameClaim{c}
				break
			}
		}
	}
	if len(claims) == 0 {
		return NameResolution{}
	}
	aware := false
	for _, c := range claims {
		aware = aware || c.AdmissionAware
	}
	out := NameResolution{State: NameHeld, AdmissionAware: aware}
	for _, c := range claims {
		if c.Class == NameRoute {
			out.RouteExists = true
		}
	}
	// Legacy boxes always serve their own exact aliases, including during
	// move overlap. Admission-aware ownership is the only new override.
	if !aware {
		for _, c := range exact {
			if c.Local && c.Eligible && c.Class == NameAlias {
				out.State, out.Authority, out.Serving = NameDialable, c, c
				return out
			}
		}
	}
	owner := claims[0]
	for _, c := range claims[1:] {
		if DialBeats(c.order(), owner.order()) {
			owner = c
		}
	}
	out.Authority = owner
	same := func(c NameClaim) bool {
		return c.Name == owner.Name && c.Class == owner.Class && c.Account != "" && c.App != "" &&
			c.Account == owner.Account && c.App == owner.App && c.TargetHost == owner.TargetHost
	}
	// The winning claim itself may serve without owner metadata (legacy
	// routes and mixed path owners). Metadata cannot authorize a substitute.
	for _, c := range claims {
		if !c.Eligible || (!c.Local && c.Dial == "") || (c != owner && !same(c)) {
			continue
		}
		if out.State != NameDialable || DialBeats(c.order(), out.Serving.order()) {
			out.State = NameDialable
			out.Serving = c
		}
	}
	return out
}

package plans

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// TierMemoryMB is the memory, in MB, behind each catalog memory tier, for
// the public export. The host owns the number (internal/cgroup, and a test
// there keeps them equal). The small tier is added by the plan that builds
// it; until then a plan on it exports memory_mb 0 and the page leaves the
// memory row out.
var TierMemoryMB = map[string]int{MemoryDefault: 512}

// currencyDisplay is what a page needs to show an amount in each sold
// currency.
var currencyDisplay = map[string]struct {
	Symbol        string
	MinorPerMajor int
}{
	"usd": {"$", 100},
	"eur": {"€", 100},
	"gbp": {"£", 100},
}

// FormatMinor writes an amount in minor units the way a price is shown:
// the currency's symbol, then the amount without decimals when it is whole
// and with two when it is not ("$28", "£4.50", "$0.07"). A currency the
// export does not sell has no symbol, so it is written as its upper-case
// code and a space ("CHF 15"), and is assumed to have two minor digits.
// A negative amount puts the sign first ("-$4.50").
func FormatMinor(currency string, minor int64) string {
	d, ok := currencyDisplay[currency]
	if !ok {
		d.Symbol, d.MinorPerMajor = strings.ToUpper(currency)+" ", 100
	}
	sign := ""
	abs := uint64(minor)
	if minor < 0 {
		sign, abs = "-", -abs
	}
	per := uint64(d.MinorPerMajor)
	whole, frac := abs/per, abs%per
	out := sign + d.Symbol + strconv.FormatUint(whole, 10)
	if frac != 0 {
		out += "." + fmt.Sprintf("%02d", frac)
	}
	return out
}

// The public export, schema 3: the catalog and the book joined into what a
// pricing page renders from. Ordered structs, not maps, at every level whose
// order is part of the contract, so the bytes are stable.
type publicExport struct {
	Schema                int               `json:"schema"`
	PriceBook             string            `json:"price_book"`
	PriceBookID           string            `json:"price_book_id"`
	Status                string            `json:"status"`
	CatalogVersion        string            `json:"catalog_version"`
	CatalogID             string            `json:"catalog_id"`
	DefaultCurrency       string            `json:"default_currency"`
	Currencies            []publicCurrency  `json:"currencies"`
	CountryCurrency       map[string]string `json:"country_currency"`
	FreeAccountsPerPerson int               `json:"free_accounts_per_person"`
	Plans                 []publicPlan      `json:"plans"`
	Packs                 []publicPack      `json:"packs"`
}

type publicCurrency struct {
	Code          string `json:"code"`
	Symbol        string `json:"symbol"`
	MinorPerMajor int    `json:"minor_per_major"`
}

type publicPlan struct {
	Key         string           `json:"key"`
	Paid        bool             `json:"paid"`
	Default     bool             `json:"default"`
	AnnualMinor map[string]int64 `json:"annual_minor"`
	MemoryMB    int              `json:"memory_mb"`
	Limits      Limits           `json:"limits"`
	Packs       []string         `json:"packs"`
	// Team is set on a team plan: annual_minor is then per member, and
	// limits are the pooled fields at the plan's minimum members.
	Team *publicTeam `json:"team,omitempty"`
	// MaxMembers caps the members on a non-team plan; absent for no cap.
	MaxMembers int `json:"max_members,omitempty"`
}

// publicTeam is a team plan's pricing shape: the base plan whose pooled
// limits multiply, the multiple per member as a decimal string, the member
// minimum, and which limits are pooled (PooledLimits; disk is not).
type publicTeam struct {
	Base       string   `json:"base"`
	PerMember  string   `json:"per_member"`
	MinMembers int      `json:"min_members"`
	Pooled     []string `json:"pooled"`
}

type publicPack struct {
	Key         string           `json:"key"`
	Adds        Limits           `json:"adds"`
	MaxQuantity int              `json:"max_quantity"`
	AnnualMinor map[string]int64 `json:"annual_minor"`
}

// PublicExport joins a catalog and the book that prices it into the public
// export (schema 3): byte-stable, two-space indented, ending in a newline.
// It carries no billing provider's identifiers: the book has none.
func PublicExport(c *Catalog, b *PriceBook) ([]byte, error) {
	if b.CatalogVersion != c.Version {
		return nil, fmt.Errorf("price book %s prices catalog %q, not %q", b.Version, b.CatalogVersion, c.Version)
	}
	e := publicExport{
		Schema:                3,
		PriceBook:             b.Version,
		PriceBookID:           b.ID(),
		Status:                b.Status,
		CatalogVersion:        c.Version,
		CatalogID:             c.ID(),
		DefaultCurrency:       b.DefaultCurrency,
		CountryCurrency:       map[string]string{},
		FreeAccountsPerPerson: c.FreeAccountsPerPerson,
		Plans:                 []publicPlan{},
		Packs:                 []publicPack{},
	}
	for _, code := range b.Currencies {
		d := currencyDisplay[code]
		e.Currencies = append(e.Currencies, publicCurrency{Code: code, Symbol: d.Symbol, MinorPerMajor: d.MinorPerMajor})
	}
	for cur, countries := range b.CountryCurrency {
		for _, country := range countries {
			e.CountryCurrency[country] = cur
		}
	}
	for name, p := range c.Plans {
		annual := map[string]int64{}
		for cur, v := range b.Plans[name] {
			annual[cur] = v
		}
		packs := slices.Clone(p.Packs)
		if packs == nil {
			packs = []string{}
		}
		slices.Sort(packs)
		pp := publicPlan{
			Key: name, Paid: p.Paid, Default: name == c.DefaultPlan, AnnualMinor: annual,
			MemoryMB: TierMemoryMB[p.Limits.MemoryTier], Limits: p.Limits, Packs: packs,
			MaxMembers: p.MaxMembers,
		}
		if t := p.Team; t != nil {
			lim, err := c.Effective(name, nil, nil, t.MinMembers)
			if err != nil {
				return nil, fmt.Errorf("plan %q at its minimum of %d members: %w", name, t.MinMembers, err)
			}
			pp.Limits = lim
			pp.Team = &publicTeam{Base: t.Base, PerMember: t.PerMember(), MinMembers: t.MinMembers, Pooled: slices.Clone(PooledLimits)}
		}
		e.Plans = append(e.Plans, pp)
	}
	// The cheapest bill a plan can have: a team plan is billed at no fewer
	// than its minimum members.
	cheapest := func(p publicPlan) int64 {
		n := int64(1)
		if p.Team != nil {
			n = int64(max(1, p.Team.MinMembers))
		}
		return p.AnnualMinor[b.DefaultCurrency] * n
	}
	sort.Slice(e.Plans, func(i, j int) bool {
		a, z := e.Plans[i], e.Plans[j]
		if a.Paid != z.Paid {
			return !a.Paid
		}
		pa, pz := cheapest(a), cheapest(z)
		if pa != pz {
			return pa < pz
		}
		return a.Key < z.Key
	})
	names := make([]string, 0, len(b.Packs))
	for name := range b.Packs {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		pk := c.Packs[name]
		annual := map[string]int64{}
		for cur, v := range b.Packs[name] {
			annual[cur] = v
		}
		e.Packs = append(e.Packs, publicPack{Key: name, Adds: pk.Adds, MaxQuantity: pk.MaxQuantity, AnnualMinor: annual})
	}
	out, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

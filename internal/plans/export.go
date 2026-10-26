package plans

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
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

// The public export, schema 2: the catalog and the book joined into what a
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
}

type publicPack struct {
	Key         string           `json:"key"`
	Adds        Limits           `json:"adds"`
	MaxQuantity int              `json:"max_quantity"`
	AnnualMinor map[string]int64 `json:"annual_minor"`
}

// PublicExport joins a catalog and the book that prices it into the public
// export (schema 2): byte-stable, two-space indented, ending in a newline.
// It carries no billing provider's identifiers: the book has none.
func PublicExport(c *Catalog, b *PriceBook) ([]byte, error) {
	if b.CatalogVersion != c.Version {
		return nil, fmt.Errorf("price book %s prices catalog %q, not %q", b.Version, b.CatalogVersion, c.Version)
	}
	e := publicExport{
		Schema:                2,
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
		e.Plans = append(e.Plans, publicPlan{
			Key: name, Paid: p.Paid, Default: name == c.DefaultPlan, AnnualMinor: annual,
			MemoryMB: TierMemoryMB[p.Limits.MemoryTier], Limits: p.Limits, Packs: packs,
		})
	}
	sort.Slice(e.Plans, func(i, j int) bool {
		a, z := e.Plans[i], e.Plans[j]
		if a.Paid != z.Paid {
			return !a.Paid
		}
		pa, pz := a.AnnualMinor[b.DefaultCurrency], z.AnnualMinor[b.DefaultCurrency]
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

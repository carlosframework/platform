package host

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/carlosframework/platform/internal/boxroles"
)

const roleRegionConfigPath = "/etc/carlos/region-config.json"

// RegionCode is the operator's canonical deployment code. Placement keeps
// the record scope, including the empty home scope, without translation.
type roleRegionConfig struct {
	V          int     `json:"v"`
	RegionCode string  `json:"region_code"`
	Placement  *string `json:"placement"`
}

func parseRoleRegionConfig(body []byte, placement string) (roleRegionConfig, error) {
	var c roleRegionConfig
	if len(body) > 4096 {
		return c, errors.New("boxroles: region config exceeds 4096 bytes")
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return c, err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return c, errors.New("boxroles: trailing region config")
	}
	if c.V != 1 || !boxroles.ValidLabel(c.RegionCode, 32) || c.Placement == nil || *c.Placement != placement || (placement != "" && c.RegionCode != placement) {
		return c, errors.New("boxroles: invalid canonical region or placement")
	}
	return c, nil
}

package host

import (
	"bytes"
	"encoding/json"
	"io"
)

func strictGroupJSON(b []byte, out any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if len(b) > 65536 || d.Decode(out) != nil || d.Decode(new(any)) != io.EOF {
		return errGroupLaunch
	}
	return nil
}

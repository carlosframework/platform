package managedboot

import (
	_ "embed"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"text/template"
)

//go:embed cloudinit_v1.sh.tmpl
var cloudInitV1 string

// templates maps each Format to its script. A format, once shipped, never
// changes: boxes frozen at it must re-render the same bytes on retry.
var templates = map[int]*template.Template{
	FormatV1: template.Must(template.New("v1").Funcs(template.FuncMap{"sq": shellQuote}).Option("missingkey=error").Parse(cloudInitV1)),
}

// shellQuote single-quotes an already allowlisted value. A quote in it is
// a renderer bug, never something to escape.
func shellQuote(v string) (string, error) {
	if strings.ContainsAny(v, "'\x00\n\r") {
		return "", errors.New("managedboot: unquotable value")
	}
	return "'" + v + "'", nil
}

type renderData struct {
	Origin, SeedSHA256, BootInput, SeedRequest, Expires string
}

// RenderUserData renders in's cloud-init script. It is pure: the same
// input always yields the same bytes, plain text with no compression, and
// any field outside its allowlist or a script over MaxUserDataBytes is
// refused with nothing rendered.
func RenderUserData(in LaunchInput) (string, error) {
	if err := in.Validate(); err != nil {
		return "", err
	}
	t := templates[in.Frozen.Format]
	if t == nil {
		return "", invalid("format")
	}
	input, err := encodeLaunchInput(in)
	if err != nil {
		return "", errInvalid
	}
	request, err := json.Marshal(struct {
		Token string `json:"token"`
	}{in.Token})
	if err != nil {
		return "", errInvalid
	}
	var out strings.Builder
	if err = t.Execute(&out, renderData{Origin: in.Frozen.ConsoleOrigin, SeedSHA256: in.Frozen.SeedSHA256, BootInput: string(input), SeedRequest: string(request), Expires: strconv.FormatInt(in.Expires.Unix(), 10)}); err != nil {
		return "", errInvalid
	}
	if out.Len() > MaxUserDataBytes {
		return "", errors.New("managedboot: user data is too large")
	}
	return out.String(), nil
}

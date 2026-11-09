package console

import (
	_ "embed"
	"html/template"
)

// configSealSource is the browser sealing script (configseal.js): it seals a
// secret with the app's public key in the envelope format appconfig opens,
// so the settings page never posts a secret's plaintext. The page inlines it
// because customer pages load no /static assets.
//
//go:embed configseal.js
var configSealSource string

// configSealJS is configSealSource typed for an inline <script> in
// html/template. It is trusted as code because it is this package's own
// embedded file and nothing else.
var configSealJS = template.JS(configSealSource)

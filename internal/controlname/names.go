package controlname

import names "amadan.net/carlos/platform.git/launchctx/controlname"

func ValidAccount(s string) bool   { return names.ValidAccount(s) }
func ValidApp(s string) bool       { return names.ValidApp(s) }
func ValidLabel(s string) bool     { return names.ValidLabel(s) }
func ValidHostShape(s string) bool { return names.ValidHostShape(s) }

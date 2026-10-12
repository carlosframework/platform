package fencerelease

import "testing"

func TestTokenScopeAndSingleUse(t *testing.T) {
	for _, mode := range []string{"ok", "host", "incarnation", "generation", "operation", "rollback", "target", "zero", "revoked"} {
		t.Run(mode, func(t *testing.T) {
			token := New("host", "inc", 7, "op", "rb", "target")
			host, inc, op, rb, target := "host", "inc", "op", "rb", "target"
			gen := uint64(7)
			switch mode {
			case "host":
				host = "other"
			case "incarnation":
				inc = "other"
			case "generation":
				gen++
			case "operation":
				op = "other"
			case "rollback":
				rb = "other"
			case "target":
				target = "other"
			case "zero":
				token = Token{}
			case "revoked":
				token.Revoke()
			}
			if token.Consume(host, inc, gen, op, rb, target) != (mode == "ok") {
				t.Fatal("wrong token scope")
			}
			if mode == "ok" && token.Consume(host, inc, gen, op, rb, target) {
				t.Fatal("reused token")
			}
		})
	}
}

package apperr

import "testing"

func TestSanitize(t *testing.T) {
	cases := map[string]string{
		"user paul@tito.io not found":                         "user <email> not found",
		"Authorization: Bearer abc.def-ghi":                   "Authorization: Bearer <redacted>",
		"basic dXNlcjpwYXNz failed":                           "basic <redacted> failed",
		"GET /x?token=abc123&y=1":                             "GET /x?token=<redacted>&y=1",
		`{"password": "hunter2", "n": 3}`:                     `{"password": "<redacted>", "n": 3}`,
		"api_key=sk-live-1234 ok":                             "api_key=<redacted> ok",
		"digest 0123456789abcdef0123456789abcdef done":        "digest <hex> done",
		"b64 QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVo0MTIzNA== ok": "b64 <hex> ok",
		"short 4123 stays":                                    "short 4123 stays",
		"nothing here":                                        "nothing here",
	}
	for in, want := range cases {
		if got := Sanitize(in); got != want {
			t.Errorf("Sanitize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSanitizePath(t *testing.T) {
	cases := map[string]string{
		"/reset/8f3a9c1e2b4d6f708a9b0c1d2e3f4a5b?x=1#frag": "/reset/:token",
		"/users/paul@tito.io/edit":                         "/users/:token/edit",
		"/items/550e8400-e29b-41d4-a716-446655440000":      "/items/:token",
		"/s/QUJDREVGR0hJSktMTU5PUFFSU1RV":                  "/s/:token",
		"/blog/2024-review":                                "/blog/2024-review",
		"/api/v2/orders/42":                                "/api/v2/orders/42",
		"/":                                                "/",
		"":                                                 "/",
	}
	for in, want := range cases {
		if got := SanitizePath(in); got != want {
			t.Errorf("SanitizePath(%q) = %q, want %q", in, got, want)
		}
	}
}

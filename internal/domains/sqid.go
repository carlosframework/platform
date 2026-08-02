// Package domains is the platform-domains machinery: the account-sqid
// encoder and the agent's reconcile pass that mints platform domains, stamps
// DNS/TLS health, and materializes bucket account manifests into the
// registry. See docs/superpowers/specs/2026-08-02-custom-domains-design.md.
package domains

// sqidAlphabet is FROZEN FOREVER: lowercase base-23 with the lookalikes
// i, l, o removed. Every platform domain ever minted embeds a sqid over this
// alphabet — changing it (or the offset below) re-homes every one of them.
// The golden test (sqid_test.go) exists to make that impossible to do by
// accident. Deliberately not configurable: vanity account names in the
// platform domain invite squatting; custom domains are the vanity mechanism.
const sqidAlphabet = "abcdefghjkmnpqrstuvwxyz"

// sqidOffset guarantees a minimum length of 3: encoding id+23² in plain
// base-23 means every id ≥ 1 needs at least three digits, with no padding
// case-split (a single strictly-monotonic bijection, so distinct ids can
// never collide). Frozen with the alphabet, for the same reason.
const sqidOffset = 23 * 23

// Sqid encodes an account's registry row id as its frozen domain label —
// e.g. the built-in ops account (id 1) is Sqid(1) forever, on every
// deployment.
func Sqid(id int64) string {
	n := id + sqidOffset
	var buf [16]byte // 23^16 dwarfs int64; never grows
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = sqidAlphabet[n%23]
		n /= 23
	}
	return string(buf[i:])
}

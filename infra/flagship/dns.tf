# Flagship addressing (spec §11 naming, resolved 2026-08-01):
#   platform.carlosframework.com  -> the flagship edge (control-plane surface)
#   <sqid>.oncarlos.com           -> tenant apps, region-neutral addresses
#
# carlosframework.com stays on GitHub Pages at the apex (the website repo)
# until it migrates onto the platform's static class; only the `platform`
# subdomain points here. oncarlos.com is NOT yet registered — the wildcard
# block below activates once it exists in DNSimple (operator queue).

# platform.carlosframework.com: the carlosframework.com zone lives in the
# Paul Campbell DNSimple account (285), not the Team Tito account this
# stack's provider uses — the A record (-> the flagship EIP) was created
# there directly on 2026-08-01 and is managed outside this state.

# oncarlos.com registered 2026-08-01 in account 74881 (registration
# id 557301, auto-renew, whois privacy).
resource "dnsimple_zone_record" "oncarlos_wildcard" {
  zone_name = "oncarlos.com"
  name      = "*"
  type      = "A"
  value     = module.host_ie.eip_public_ip
  ttl       = 300
}

resource "dnsimple_zone_record" "oncarlos_apex" {
  zone_name = "oncarlos.com"
  name      = ""
  type      = "A"
  value     = module.host_ie.eip_public_ip
  ttl       = 300
}

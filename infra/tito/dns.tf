# Static DNS skeleton in the existing tito.io Route53 zone. ONLY the
# regional alias is created here — go.tito.io and *.go.tito.io keep
# pointing at the Hetzner box until cutover (Tito infra spec §12), and
# the cutover flip is deliberately NOT a tofu change (it is the
# platform/operator's dynamic-DNS territory; nothing account-shaped in
# tofu state).

data "aws_route53_zone" "tito" {
  name = "tito.io."
}

resource "aws_route53_record" "ie_alias" {
  zone_id = data.aws_route53_zone.tito.zone_id
  name    = "ie.go.tito.io"
  type    = "A"
  ttl     = 300
  records = [module.host_ie.eip_public_ip]
}

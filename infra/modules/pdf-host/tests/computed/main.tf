# Test fixture: a standby group id that is unknown at plan time, as when the
# same apply creates the standby console's group. terraform_data is built in,
# so the mock provider does not fill its id in at plan.
resource "terraform_data" "standby" {}

module "pdf" {
  source                               = "../.."
  name                                 = "carlos-test-pdf"
  ami_id                               = "ami-0123456789abcdef0"
  client_security_group_id             = "sg-0123456789abcdef0"
  additional_client_security_group_ids = ["sg-${substr(replace(terraform_data.standby.id, "-", ""), 0, 17)}"]
  region                               = "eu-west-1"
}

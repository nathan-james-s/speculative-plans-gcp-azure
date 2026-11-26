# vpc_id is generated at apply and recorded only in this unit's state, so it
# showing up in any payments-dev output would mean another workspace's state
# was read.
resource "terraform_data" "vpc" {
  input = "10.0.0.0/16"
}

output "vpc_id" {
  value = terraform_data.vpc.id
}

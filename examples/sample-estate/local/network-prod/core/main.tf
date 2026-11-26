# A unit of another workspace, network-prod. A payments-dev plan must never read
# its state, even through a `dependency`: a dependency on it needs mock outputs,
# and with one, no dependency outputs are read in that run at all.
terraform {
  backend "gcs" {
    bucket = "specplan-sample-state"
    prefix = "network-prod/core"
  }
}

resource "terraform_data" "vpc" {
  input = "10.0.0.0/16"
}

output "vpc_id" {
  value = terraform_data.vpc.id
}

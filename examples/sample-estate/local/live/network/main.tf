# A Terragrunt unit whose outputs live/api reads through a `dependency`. Both are
# in the payments-dev workspace, so the outputs come from this unit's real state
# (FR-043): subnet_id is the id recorded in state, which no configuration knows.
#
# The backend is declared here rather than with remote_state, so that in the dev
# harness, which has no cloud, Terragrunt reads the outputs from the runner's
# local copy of this unit's state.
terraform {
  backend "gcs" {
    bucket = "specplan-sample-state"
    prefix = "payments-dev/network"
  }
}

resource "terraform_data" "subnet" {
  input = "10.20.0.0/24"
}

output "subnet_id" {
  value = terraform_data.subnet.id
}

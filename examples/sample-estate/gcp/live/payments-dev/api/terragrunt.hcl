# A Terragrunt unit with no state that depends on payments-dev/network in the
# same workspace, with no mock outputs (FR-043). Its plan can only succeed by
# reading subnet_id from network's real state, which the runner does read-only:
# without a lock and with a plan identity that can't write.
include "root" {
  path = find_in_parent_folders("root.hcl")
}

dependency "network" {
  config_path = "../network"
}

inputs = {
  subnet_id = dependency.network.outputs.subnet_id
}

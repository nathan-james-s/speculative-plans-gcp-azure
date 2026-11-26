# A Terragrunt unit with no state, depending on payments-dev/network in the
# same workspace WITHOUT mock outputs (FR-043): the runner must read network's
# real outputs from its azurerm state inside the runner. There is no stand-in
# value to fall back on, so a plan that succeeds and shows network's real
# subnet_id proves it did.
#
# The CLI's local check can't tell which workspace a dependency belongs to and
# asks for mock outputs; submit this unit through the API (the conformance suite
# does), or add mock outputs to plan it with `iac plan`: the runner still uses
# the real outputs, because network is in the same workspace and has state.
include "root" {
  path = find_in_parent_folders("root.hcl")
}

dependency "network" {
  config_path = "../network"
}

inputs = {
  subnet_id = dependency.network.outputs.subnet_id
}

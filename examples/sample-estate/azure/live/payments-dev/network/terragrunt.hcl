# A Terragrunt unit with state. payments-dev/api reads its outputs through a
# `dependency`, so a plan of api reads this unit's real azurerm state.
include "root" {
  path = find_in_parent_folders("root.hcl")
}

# A Terragrunt unit with state (payments-dev/network). payments-dev/api reads
# its output through a dependency.
include "root" {
  path = find_in_parent_folders("root.hcl")
}

inputs = {}

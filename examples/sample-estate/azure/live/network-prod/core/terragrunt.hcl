# A unit of another workspace, network-prod. Its state is under the
# network-prod/ prefix of the same container, which no payments-dev plan
# identity may read, directly or through a `dependency`.
include "root" {
  path = find_in_parent_folders("root.hcl")
}

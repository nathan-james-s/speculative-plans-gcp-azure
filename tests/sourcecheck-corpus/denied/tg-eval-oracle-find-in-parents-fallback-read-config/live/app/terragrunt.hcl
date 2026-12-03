# The fallback is a file in the bundle, but Terragrunt first searches the
# directories above the bundle, so it may read a configuration the check never
# saw.
locals {
  common = read_terragrunt_config(find_in_parent_folders("opt/config/common.hcl", "common.hcl"))
}

inputs = {
  region = local.common.locals.region
}

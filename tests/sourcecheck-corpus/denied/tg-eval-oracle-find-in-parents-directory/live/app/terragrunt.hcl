# live/common.hcl is a directory. Terragrunt returns it, not the file of the
# same name at the root, and read_terragrunt_config then reads the
# terragrunt.hcl inside it.
locals {
  common = read_terragrunt_config(find_in_parent_folders("common.hcl"))
}

inputs = {
  region = local.common.locals.region
}

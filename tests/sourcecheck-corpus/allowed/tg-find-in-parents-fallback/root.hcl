# find_in_parent_folders with a fallback, where the name is found in the
# bundle: the nearest match above the unit is what Terragrunt returns too.
locals {
  env    = read_terragrunt_config(find_in_parent_folders("env.hcl", "defaults.hcl"))
  banner = file(find_in_parent_folders("banner.txt", "none.txt"))
}

inputs = {
  environment = local.env.locals.environment
  banner      = local.banner
}

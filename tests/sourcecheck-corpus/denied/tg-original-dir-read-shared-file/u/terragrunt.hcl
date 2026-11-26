locals {
  shared = read_terragrunt_config("../a/b/c/common.hcl")
}
inputs = {
  data = local.shared.locals.data
}

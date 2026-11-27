# Terragrunt refuses dependency in locals, but a configuration read in locals
# carries its own dependency's outputs.
locals {
  common = read_terragrunt_config("common.hcl")
}

exclude {
  if      = startswith(local.common.inputs.db_password, "a")
  actions = ["plan"]
}

inputs = {}

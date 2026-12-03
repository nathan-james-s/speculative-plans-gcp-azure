locals {
  common = read_terragrunt_config("common.hcl")
}

dependency "net" {
  config_path                             = "../db"
  mock_outputs                            = { password = local.common.inputs.db_password }
  mock_outputs_allowed_terraform_commands = ["plan"]
}

inputs = {}

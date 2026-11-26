# Shared Terragrunt settings for the Azure sample estate's Terragrunt units.
# Every unit keeps its state in the estate's one container, under its
# workspace's prefix: payments-dev/... or network-prod/...
#
# REPLACE_WITH_STATE_ACCOUNT is the estate's state account (the `state.account`
# output of examples/sample-estate/azure). Replace it in every file of live/
# when you copy the estate into a repository.

remote_state {
  backend = "azurerm"
  generate = {
    path      = "backend.tf"
    if_exists = "overwrite_terragrunt"
  }
  config = {
    storage_account_name = "REPLACE_WITH_STATE_ACCOUNT"
    container_name       = "tfstate"
    key                  = "${path_relative_to_include()}/terraform.tfstate"
    use_azuread_auth     = true
  }
}

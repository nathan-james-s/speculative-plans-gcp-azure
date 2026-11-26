data "terraform_remote_state" "other" {
  backend = "azurerm"
  config = {
    storage_account_name = "acct"
    container_name       = "tfstate"
    key                  = "other-team.tfstate"
  }
}

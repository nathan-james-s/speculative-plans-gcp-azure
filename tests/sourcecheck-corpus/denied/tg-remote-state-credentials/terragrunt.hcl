remote_state {
  backend = "azurerm"
  config = {
    storage_account_name = "acct"
    container_name       = "tfstate"
    key                  = "app.tfstate"
    sas_token            = "sv=2020&sig=x"
  }
}

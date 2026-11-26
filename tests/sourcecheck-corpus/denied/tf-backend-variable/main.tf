variable "key" {
  default = "other-team/terraform.tfstate"
}
terraform {
  backend "azurerm" {
    storage_account_name = "acct"
    container_name       = "tfstate"
    key                  = var.key
  }
}

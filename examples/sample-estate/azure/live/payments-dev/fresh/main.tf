# A plain OpenTofu root that was never applied: no state object exists. Its
# plan is all-new, and no state is created: the runner plans it on an empty
# local backend inside the run, discarded at exit (FR-040).
#
# REPLACE_WITH_STATE_ACCOUNT: see ../../root.hcl.
terraform {
  backend "azurerm" {
    storage_account_name = "REPLACE_WITH_STATE_ACCOUNT"
    container_name       = "tfstate"
    key                  = "payments-dev/fresh/terraform.tfstate"
    use_azuread_auth     = true
  }
}

resource "terraform_data" "queue" {
  input = "orders-events"
}

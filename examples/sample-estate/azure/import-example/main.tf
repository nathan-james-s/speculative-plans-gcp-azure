# Configuration generation for an existing resource (spec US8), as in
# examples/sample-estate/local/import-example. `iac generate import-example`
# plans the import block below with configuration generation, read-only:
# nothing is imported and no state object is created (this unit has none, so the
# runner plans it on an empty local backend inside the run). What comes back is
# the configuration for terraform_data.imported, with every comment removed and
# any sensitive or write-only attribute replaced by a variable reference.
#
# terraform_data is built into OpenTofu, so the import needs no cloud resource.
# It sits outside live/ because a plain `plan` of an import block with no
# configuration fails: only `generate` plans it.
#
# REPLACE_WITH_STATE_ACCOUNT: see ../live/root.hcl.
terraform {
  backend "azurerm" {
    storage_account_name = "REPLACE_WITH_STATE_ACCOUNT"
    container_name       = "tfstate"
    key                  = "payments-dev/import-example/terraform.tfstate"
    use_azuread_auth     = true
  }
}

import {
  to = terraform_data.imported
  id = "existing-resource-1"
}
